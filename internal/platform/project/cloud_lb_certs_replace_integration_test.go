//go:build integration

package project

import (
	"context"
	"crypto/elliptic"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve/lbcerttest"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// certFixture is project p1 with a pair of load balancers, lb-abc, on the wire fake, and a real PostgreSQL.
type certFixture struct {
	t  *testing.T
	db *pgdoc.DB
	h  *Handler
	// handler makes another one on the same database and appliances, as a second replica of the API.
	handler func() *Handler
	f       *pairWire
	es      *externalservice.ExternalService
	proj    *Project
	// before, when set, sees every request to the Proxmox API before it is answered, and may hold it.
	before atomic.Pointer[func(method, path string)]
}

func newCertFixture(t *testing.T) *certFixture {
	t.Helper()
	ctx := context.Background()
	pgc, err := tcpostgres.Run(ctx, "postgres:17-alpine", tcpostgres.WithDatabase("lb"), tcpostgres.WithUsername("u"), tcpostgres.WithPassword("p"), tcpostgres.BasicWaitStrategies())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = testcontainers.TerminateContainer(pgc) })
	dsn, _ := pgc.ConnectionString(ctx, "sslmode=disable")
	db, err := pgdoc.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	f := newPairWire(t, "")
	x := &certFixture{t: t, db: db, f: f, proj: &Project{ID: "p1", Status: StatusEnabled}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fn := x.before.Load(); fn != nil {
			(*fn)(r.Method, r.URL.Path)
		}
		f.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ps, err := pve.NewService(pve.Config{APIURL: srv.URL, TokenID: "t", Secret: "s"}, "svc", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := textcrypt.NewBlobKeys("default-v1", map[string]string{"default-v1": strings.Repeat("k", 32)})
	if err != nil {
		t.Fatal(err)
	}
	x.handler = func() *Handler {
		users, orgs := user.NewRepo(db), org.NewRepo(db)
		h := &Handler{svc: NewService(NewRepo(db), orgs, nil, users, nil), users: users, policy: NewPolicy(org.NewPolicy(orgs)), cloud: cloud.NewRepo(db), sdnLock: lock.New(db), publicIPs: NewPublicIPRepo(db), audit: audit.NewService(audit.NewRepo(db), nil),
			esSvc:  externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k")),
			pveFor: func(*externalservice.ExternalService) (*pve.Service, error) { return ps, nil }}
		h.SetLBCertificates(db.C("lb_certificates"), keys)
		return h
	}
	x.h = x.handler()
	if _, err := db.C("externalService").InsertOne(ctx, pgdoc.M{"_id": "svc", "type": "CLOUD", "config": pgdoc.M{"provider": "proxmox", "network": pgdoc.M{"publicNetworks": []any{
		pgdoc.M{"id": "vmbr1", "cidr": "203.0.113.0/24", "gateway": "203.0.113.1", "ranges": []any{"203.0.113.10-203.0.113.20"}}}}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.C("project").InsertOne(ctx, pgdoc.M{"_id": "p1", "name": "p1", "status": StatusEnabled, "services": []any{}, "organizationId": "org",
		"memberships": []any{pgdoc.M{"sub": "owner", "role": RoleOwner}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.C("organization_members").InsertOne(ctx, pgdoc.M{"organizationId": "org", "sub": "owner", "roles": []string{"MEMBER"}}); err != nil {
		t.Fatal(err)
	}
	if x.es, err = x.h.esSvc.Get(ctx, "svc"); err != nil {
		t.Fatal(err)
	}
	return x
}

// balancer inserts the row of the pair; its appliances hold nothing yet.
func (x *certFixture) balancer(id string, vips ...string) *cloud.CloudResource {
	x.t.Helper()
	row := &cloud.CloudResource{ExternalID: "lb-" + id, ServiceID: "svc", ProjectID: "p1", Type: cloud.TypeLoadBalancer}
	if err := setLBRow(row, &loadBalancer{ID: id, Name: "web-" + id, Status: lbStatusBuild, NetworkID: "v1", PublicNetworkID: "vmbr1", HA: true,
		ServerID: "301", PrivateIP: "10.0.0.31", PrivatePrefix: 24, PublicIP: vips[0], VIPs: vips,
		Appliances: []lbAppliance{{ServerID: "301", PrivateIP: "10.0.0.31"}, {ServerID: "302", PrivateIP: "10.0.0.32", HoldsVIP: true}},
		LBSpec:     pve.LBSpec{Listeners: []pve.LBListener{{Port: 80, Protocol: "http", Pool: "web"}}, Pools: []pve.LBPool{{Name: "web", Protocol: "http", Algorithm: "roundrobin"}}}}); err != nil {
		x.t.Fatal(err)
	}
	row, err := x.h.cloud.Insert(context.Background(), row)
	if err != nil {
		x.t.Fatal(err)
	}
	return row
}

func (x *certFixture) row(id string) *loadBalancer {
	x.t.Helper()
	cr, err := x.h.cloud.FindByServiceIDAndExternalID(context.Background(), "svc", "lb-"+id)
	if err != nil || cr == nil {
		x.t.Fatalf("row of %s: %v", id, err)
	}
	lb, err := lbOfRow(cr)
	if err != nil {
		x.t.Fatal(err)
	}
	return lb
}

// tlsListener is an https listener on port that presents certs.
func tlsListener(port int, certs ...string) map[string]any {
	return map[string]any{"port": port, "protocol": "https", "pool": "web", "certificates": certs}
}

func (x *certFixture) save(row *cloud.CloudResource, listeners ...any) error {
	return x.h.pveLBUpdateConfig(context.Background(), x.es, x.proj, row, map[string]any{"listeners": listeners, "pools": []any{map[string]any{"name": "web", "protocol": "http"}}})
}

func (x *certFixture) apply(want string) {
	x.t.Helper()
	if status, err := x.h.pveLBApply(context.Background(), x.es, x.proj, "lb-abc"); err != nil || status != want {
		x.t.Fatalf("apply: %q %v, want %q: %s", status, err, want, x.row("abc").StatusMessage)
	}
}

// place is what the certificate says of the pair.
func (x *certFixture) place(id string) lbCertPlace {
	x.t.Helper()
	p, err := x.h.svc.GetProjectByID(context.Background(), "p1")
	if err != nil {
		x.t.Fatal(err)
	}
	v, err := x.h.lbCertAnswer(context.Background(), p, id)
	if err != nil || len(v.Places) != 1 {
		x.t.Fatalf("places of %s: %+v %v", id, v, err)
	}
	return v.Places[0]
}

func (x *certFixture) settle(id, want string) {
	x.t.Helper()
	for end := time.Now().Add(20 * time.Second); x.place(id).State != want; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			x.t.Fatalf("the place does not get to %s: %+v", want, x.place(id))
		}
	}
}

// delivered waits until no delivery to the pair is at work, neither of x.h nor of the replicas others.
func (x *certFixture) delivered(others ...*Handler) {
	x.t.Helper()
	atWork := func(h *Handler) bool { _, running := h.lbRetries.Load("certs-lb-abc"); return running }
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if !atWork(x.h) && !slices.ContainsFunc(others, atWork) {
			return
		}
		if time.Now().After(end) {
			x.t.Fatal("the delivery of a certificate does not end")
		}
	}
}

// replace stores new content and answers its generation; nothing is delivered.
func (x *certFixture) replace(id string, c lbcerttest.Cert, accepted int) *lbCertificate {
	x.t.Helper()
	got, changed, _, err := x.h.lbCertNewContent(context.Background(), "p1", id, c.Chain, c.Key, accepted)
	if err != nil || !changed {
		x.t.Fatalf("new content: changed %v, %v", changed, err)
	}
	return got
}

// serves is whether HAProxy on the appliance runs with the certificate's content.
func (x *certFixture) serves(vm string, c *lbCertificate) (yes bool) {
	x.f.set(vm, func(g *lbGuest) { yes = g.haproxy && strings.Contains(g.loaded, "/"+c.File+".pem") })
	return yes
}

func (x *certFixture) status(want string) {
	x.t.Helper()
	if ok, err := x.db.C("project").SetByID(context.Background(), "p1", pgdoc.M{"status": want}, nil); err != nil || !ok {
		x.t.Fatalf("project to %s: %v", want, err)
	}
}

func (x *certFixture) writes() int {
	x.f.mu.Lock()
	defer x.f.mu.Unlock()
	return len(x.f.log)
}

func (x *certFixture) reloads() int {
	return x.f.count("301 haproxy reload") + x.f.count("302 haproxy reload")
}

func (x *certFixture) upload(name string, c lbcerttest.Cert) *lbCertificate {
	x.t.Helper()
	made, _, err := x.h.lbCertStore(context.Background(), "p1", "sub", name, c.Chain, c.Key)
	if err != nil {
		x.t.Fatal(err)
	}
	return made
}

// pending inserts a certificate that is still being issued.
func (x *certFixture) pending(id, status string) string {
	x.t.Helper()
	if _, err := x.h.lbCerts.InsertOne(context.Background(), &lbCertificate{ID: id, ProjectID: "p1", Name: id, Status: status}); err != nil {
		x.t.Fatal(err)
	}
	return id
}

func statusOf(err error) int {
	var he *httpx.HTTPError
	if errors.As(err, &he) {
		return he.Status
	}
	return 0
}

// New content under the id of a certificate a pair serves: checked, then one push to each appliance with no listener
// changed, and the place reads CURRENT only once both were seen with it. A row from before generations serves on
// without a push, and a suspended project gets neither a push nor a start.
func TestLBCertificateNewContent(t *testing.T) {
	ctx := context.Background()
	every := lbRetryEvery
	lbRetryEvery = 50 * time.Millisecond
	defer func() { lbRetryEvery = every }()
	x := newCertFixture(t)
	h, f := x.h, x.f
	key := lbcerttest.EC(t, elliptic.P256())
	until := time.Now().Add(72 * time.Hour)
	issue := func(names ...string) lbcerttest.Cert { return lbcerttest.New(t, key, until, names...) }
	first := issue("www.example.org", "example.org")
	leaf, _, _ := strings.Cut(first.Chain, "-----END CERTIFICATE-----\n")
	cert := x.upload("web", lbcerttest.Cert{Chain: leaf + "-----END CERTIFICATE-----\n", Key: first.Key}) // the server's certificate alone
	// As the release before stored it, and the balancer as that release left it.
	if ok, err := h.lbCerts.SetByID(ctx, cert.ID, pgdoc.M{"name": "web"}, []string{"generation"}); err != nil || !ok {
		t.Fatal(err)
	}
	row := x.balancer("abc", "203.0.113.10")
	if err := x.save(row, tlsListener(443, cert.ID)); err != nil {
		t.Fatal(err)
	}
	if p := x.place(cert.ID); p.State != lbPlaceUpdating || p.Kind != "load-balancer" || p.Name != "web-abc" || p.Ref != row.ID {
		t.Fatalf("before the first apply: %+v", p)
	}
	x.apply(lbStatusActive)
	mark := x.writes()
	x.apply(lbStatusActive)
	if p := x.place(cert.ID); p.State != lbPlaceCurrent || x.writes() != mark {
		t.Fatalf("a certificate from before: %+v, a pass wrote %v", p, f.log[mark:])
	}

	// What is refused, and changes nothing.
	expired := lbcerttest.New(t, key, time.Now().Add(-time.Hour), "www.example.org", "example.org")
	other := issue("www.example.org")
	for name, c := range map[string]struct {
		project, id, chain, key string
		status                  int
		want                    string
	}{
		"expired":               {"p1", cert.ID, expired.Chain, expired.Key, 400, "expired on"},
		"another key's":         {"p1", cert.ID, first.Root, first.Key, 400, "does not belong to the certificate"},
		"a name lost":           {"p1", cert.ID, other.Chain, other.Key, 409, "not valid for example.org,"},
		"another project's":     {"p2", cert.ID, first.Chain, first.Key, 404, "not found"},
		"one that is not there": {"p1", "nope", first.Chain, first.Key, 404, "not found"},
		"no key":                {"p1", cert.ID, first.Chain, other.Chain, 400, "one key in it"},
	} {
		_, changed, _, err := h.lbCertNewContent(ctx, c.project, c.id, c.chain, c.key, 0)
		if changed || statusOf(err) != c.status || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v %v", name, changed, err)
		}
		var he *httpx.HTTPError
		if name == "a name lost" && (!errors.As(err, &he) || !slices.Equal(he.Details.(map[string]any)["lostNames"].([]string), []string{"example.org"})) {
			t.Errorf("the names that would be lost: %+v", he)
		}
	}
	if p := x.place(cert.ID); p.State != lbPlaceCurrent {
		t.Fatalf("after refused content: %+v", p)
	}

	// Only the chain changes: the server's certificate is the same one, and it is a new file and one push all the same,
	// the standby first. The listener names what it named.
	was, reloads := x.row("abc"), x.reloads()
	c, changed, _, err := h.lbCertNewContent(ctx, "p1", cert.ID, first.Chain, first.Key, 0)
	if err != nil || !changed || c.Generation != 2 || c.Fingerprint != cert.Fingerprint || c.File == cert.File || c.UpdatedAt == nil {
		t.Fatalf("new content: %+v %v %v", c, changed, err)
	}
	if p := x.place(cert.ID); p.State != lbPlaceUpdating {
		t.Fatalf("stored and not pushed yet: %+v", p)
	}
	f.mu.Lock()
	mark = len(f.log)
	f.mu.Unlock()
	h.lbCertDeliver(ctx, x.proj, cert.ID)
	settle := func(want string) { t.Helper(); x.settle(cert.ID, want) }
	settle(lbPlaceCurrent)
	now := x.row("abc")
	if x.reloads() != reloads+2 || !slices.Equal(now.Listeners[0].Certificates, []string{cert.ID}) || !slices.Equal(now.Listeners[0].CertFiles, []string{c.File}) ||
		was.AppliedHash == now.AppliedHash || now.Appliances[0].HAProxyHash == was.Appliances[0].HAProxyHash {
		t.Fatalf("one push to each appliance: %d reloads, %+v", x.reloads()-reloads, now.Listeners[0])
	}
	f.mu.Lock()
	order := strings.Join(f.log[mark:], "\n")
	f.mu.Unlock()
	if a, b := strings.Index(order, "301 haproxy reload"), strings.Index(order, "302 haproxy reload"); a < 0 || b < a {
		t.Fatalf("the standby does not come first:\n%s", order)
	}
	if _, changed, _, err := h.lbCertNewContent(ctx, "p1", cert.ID, first.Chain, first.Key, 0); err != nil || changed {
		t.Fatalf("the same content again: changed %v, %v", changed, err)
	}

	// Another apply holds the balancer, and may have read the certificate before its new content was stored: that is a
	// change that waits, which the platform's own retry brings.
	release, ok, err := h.lbLock(ctx, "lb-abc", 0)
	if err != nil || !ok {
		t.Fatalf("the balancer's lock: %v %v", ok, err)
	}
	was30 := lbLockWait
	lbLockWait = 10 * time.Millisecond
	if _, waiting, err := h.lbApplyOnce(ctx, x.es, x.proj, "lb-abc"); err != nil || !waiting {
		t.Errorf("an apply beside another one: waiting %v, %v", waiting, err)
	}
	lbLockWait = was30
	release()

	// The appliance that holds the address cannot take it: the standby has the new content, the holder the old one, and
	// the row's hash and ACTIVE alone would say "served". The platform's own retry brings it.
	f.set("302", func(g *lbGuest) { g.upgrading = true })
	if _, changed, _, err := h.lbCertNewContent(ctx, "p1", cert.ID, other.Chain, other.Key, 2); err != nil || !changed {
		t.Fatalf("content with a name lost, accepted: %v %v", changed, err)
	}
	if status, _, err := h.lbApplyOnce(ctx, x.es, x.proj, "lb-abc"); err != nil || status != lbStatusActive {
		t.Fatalf("apply with the holder held: %s %v", status, err)
	}
	if p := x.place(cert.ID); p.State != lbPlacePartial || !strings.Contains(p.Reason, "Seen on 1 of 2 appliances; the one that holds the address does not") {
		t.Fatalf("holder on the old content, standby on the new: %+v", p)
	}
	h.lbCertDeliver(ctx, x.proj, cert.ID)
	time.Sleep(100 * time.Millisecond)
	f.set("302", func(g *lbGuest) { g.upgrading = false })
	settle(lbPlaceCurrent)

	x.delivered()

	// Suspended: no push, and an appliance somebody stopped is not started, whoever calls the apply.
	x.status(StatusDisabled)
	if p := x.place(cert.ID); p.State != lbPlaceBehind || !strings.Contains(p.Reason, "project is not active") {
		t.Fatalf("the place of a suspended project, whose VMs were paused after the last look at them: %+v", p)
	}
	f.set("301", func(g *lbGuest) { g.stopped = true })
	mark = x.writes()
	if _, changed, _, err := h.lbCertNewContent(ctx, "p1", cert.ID, first.Chain, first.Key, 0); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	h.lbCertDeliver(ctx, x.proj, cert.ID)
	x.apply("")
	if err := h.ReconcileLoadBalancers(ctx, nil, x.es); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	f.mu.Lock()
	stopped, wrote := f.guests["301"].stopped, f.log[mark:]
	f.mu.Unlock()
	if !stopped || len(wrote) != 0 {
		t.Fatalf("a suspended project: appliance still stopped %v, written %v", stopped, wrote)
	}
	if p := x.place(cert.ID); p.State != lbPlaceBehind || !strings.Contains(p.Reason, "project is not active") {
		t.Fatalf("the place of a suspended project: %+v", p)
	}
	x.status(StatusEnabled)
	if err := h.ReconcileLoadBalancers(ctx, nil, x.es); err != nil {
		t.Fatal(err)
	}
	if f.set("301", func(g *lbGuest) { stopped = g.stopped }); stopped {
		t.Fatal("after the resume the stopped appliance was not started")
	}
	x.apply(lbStatusActive)
	settle(lbPlaceCurrent)
}

// A certificate that is still being issued: a listener may name it and waits, the others are served, and its first
// content is an ordinary push. It never takes the place of something that serves, and a configuration that would be too
// large once it is issued is refused at the save.
func TestLBListenerWaitsForACertificate(t *testing.T) {
	ctx := context.Background()
	x := newCertFixture(t)
	key := lbcerttest.EC(t, elliptic.P256())
	until := time.Now().Add(72 * time.Hour)
	a := x.upload("a", lbcerttest.New(t, key, until, "a.example.org"))
	c := x.upload("c", lbcerttest.New(t, key, until, "c.example.org"))
	pending, waiting := x.pending("pending", lbCertIssuing), x.pending("waiting", lbCertWaiting)
	row := x.balancer("abc", "203.0.113.10")
	plain := map[string]any{"port": 80, "protocol": "http", "pool": "web"}
	if err := x.save(row, plain, tlsListener(443, a.ID, c.ID)); err != nil {
		t.Fatal(err)
	}
	x.apply(lbStatusActive)
	mark := x.writes()

	for name, s := range map[string]struct {
		listeners []any
		status    int
		want      string
	}{
		"one that serves leaves for it":     {[]any{plain, tlsListener(443, pending, c.ID)}, 409, "served with certificate a, and a certificate that is still being issued cannot take its place"},
		"the only one that serves leaves":   {[]any{plain, tlsListener(443, waiting)}, 409, "cannot take its place"},
		"it becomes the default":            {[]any{plain, tlsListener(443, pending, a.ID, c.ID)}, 409, "Certificate pending is still being issued and cannot come first on the listener on port 443"},
		"a plain port ends TLS with it":     {[]any{tlsListener(80, pending), tlsListener(443, a.ID, c.ID)}, 409, "is served without TLS"},
		"a certificate that does not exist": {[]any{plain, tlsListener(443, a.ID, c.ID, "gone")}, 400, "not a certificate of this project"},
	} {
		if err := x.save(row, s.listeners...); statusOf(err) != s.status || !strings.Contains(err.Error(), s.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if !slices.Equal(x.row("abc").Listeners[1].Certificates, []string{a.ID, c.ID}) || x.writes() != mark {
		t.Fatal("a refused save changed something")
	}

	// Beside the ones that serve, and alone on a port of its own.
	if err := x.save(row, plain, tlsListener(443, a.ID, c.ID, pending), tlsListener(8443, pending)); err != nil {
		t.Fatal(err)
	}
	x.apply(lbStatusActive)
	config := func() string { x.f.mu.Lock(); defer x.f.mu.Unlock(); return x.f.guests["302"].loaded }
	if s := config(); strings.Contains(s, ":8443") || !strings.Contains(s, ":443 ssl crt /etc/haproxy/certs/"+a.File+".pem crt /etc/haproxy/certs/"+c.File+".pem alpn") || !strings.Contains(s, "bind 203.0.113.10:80\n") {
		t.Fatalf("the config while a certificate is issued:\n%s", s)
	}
	if p := x.place(pending); p.State != lbPlaceWaiting {
		t.Fatalf("the place of a certificate without content: %+v", p)
	}
	if v, err := x.h.lbCertAnswer(ctx, x.proj, pending); err != nil || v.Generation != 0 || v.DNSNames == nil || v.Status != lbCertIssuing {
		t.Fatalf("a certificate without content: %+v %v", v, err)
	}
	if p := x.place(a.ID); p.State != lbPlaceCurrent {
		t.Fatalf("the place of one that is served beside it: %+v", p)
	}
	health, herr := x.h.lbPairHealth(ctx, x.es, x.proj, x.row("abc"))
	if herr != nil {
		t.Fatal(herr)
	}
	if waits, _ := health["waitingForCertificate"].([]string); !slices.Equal(waits, []string{"8443"}) || health["notLoaded"] != nil || !strings.Contains(health["message"].(string), "Waiting for the certificate") {
		t.Fatalf("GET_HEALTH while a listener waits: %+v", health)
	}

	// Its first content is a change as any other.
	reloads := x.reloads()
	issued := lbcerttest.New(t, key, until, "new.example.org")
	got, changed, _, err := x.h.lbCertNewContent(ctx, "p1", pending, issued.Chain, issued.Key, 0)
	if err != nil || !changed || got.waits() || got.Generation != 1 {
		t.Fatalf("the first content: %+v %v", got, err)
	}
	x.apply(lbStatusActive)
	if s := config(); !strings.Contains(s, ":8443 ssl crt /etc/haproxy/certs/"+got.File+".pem alpn") || x.reloads() != reloads+2 || x.place(pending).State != lbPlaceCurrent {
		t.Fatalf("after the first issue, %d reloads:\n%s", x.reloads()-reloads, s)
	}
	if s := config(); !strings.Contains(s, ":443 ssl crt /etc/haproxy/certs/"+a.File+".pem ") {
		t.Fatalf("the default of a listener moved with the first issue:\n%s", s)
	}
	// Now it may take the place of the one before it.
	if err := x.save(row, plain, tlsListener(443, pending)); err != nil {
		t.Fatal(err)
	}

	// Two that wait on a listener, and the second is issued first: a save that leaves the order as it is goes through.
	early, late := x.pending("early", lbCertIssuing), x.pending("late", lbCertIssuing)
	if err := x.save(row, plain, tlsListener(8444, early, late)); err != nil {
		t.Fatal(err)
	}
	x.replace(late, issued, 0)
	if err := x.save(row, plain, tlsListener(8444, early, late, c.ID)); err != nil {
		t.Fatalf("a save that changes nothing about the default: %v", err)
	}
	if err := x.save(row, plain, tlsListener(8444, waiting, early, late)); statusOf(err) != 409 {
		t.Fatalf("one more before the default: %v", err)
	}

	// The size: ten certificates on twenty ports of three addresses do not fit, waiting or not.
	big := x.balancer("big", "203.0.113.11", "203.0.113.12", "203.0.113.13")
	var ids []string
	for i := range 10 {
		ids = append(ids, x.pending(fmt.Sprintf("p%d", i), lbCertIssuing))
	}
	var ports []any
	for i := range 20 {
		ports = append(ports, tlsListener(9000+i, ids...))
	}
	if err := x.save(big, ports...); statusOf(err) != 400 || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("a configuration too large once its certificates are issued: %v", err)
	}
	if err := x.save(big, ports[:5]...); err != nil {
		t.Fatalf("one that fits: %v", err)
	}
}

// A save that names a certificate and its delete at the same moment: one of them wins, and no saved listener names a
// certificate that is gone. Both wait for the one lock.
func TestLBCertificateAttachAgainstDelete(t *testing.T) {
	ctx := context.Background()
	x := newCertFixture(t)
	cert := lbcerttest.New(t, lbcerttest.EC(t, elliptic.P256()), time.Now().Add(72*time.Hour), "www.example.org")
	if _, err := x.h.lbCertRemove(ctx, "p1", x.upload("alone", cert).ID); err != nil { // before the project's first resource
		t.Fatalf("delete on a site without any cloud resource: %v", err)
	}
	row := x.balancer("abc", "203.0.113.10")
	plain := map[string]any{"port": 80, "protocol": "http", "pool": "web"}

	id := x.upload("held", cert).ID
	done := make(chan string, 2)
	if err := x.db.WithTx(ctx, func(tx context.Context) error {
		if err := x.db.LockXact(tx, "lb-certificates:p1"); err != nil {
			return err
		}
		go func() { _ = x.save(row, plain, tlsListener(443, id)); done <- "save" }()
		go func() { _, _ = x.h.lbCertRemove(ctx, "p1", id); done <- "delete" }()
		time.Sleep(time.Second)
		if n := len(done); n != 0 {
			t.Errorf("%d of the two did not wait for the lock", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	<-done
	<-done

	attached, deleted := 0, 0
	for i := range 100 {
		if err := x.save(row, plain); err != nil {
			t.Fatal(err)
		}
		id := x.upload(fmt.Sprintf("c%d", i), cert).ID
		var wg sync.WaitGroup
		var saveErr, delErr error
		wg.Go(func() { saveErr = x.save(row, plain, tlsListener(443, id)) })
		wg.Go(func() {
			time.Sleep(time.Duration(i%10) * 500 * time.Microsecond)
			_, delErr = x.h.lbCertRemove(ctx, "p1", id)
		})
		wg.Wait()
		switch {
		case saveErr == nil && statusOf(delErr) == http.StatusConflict:
			attached++
			if err := x.save(row, plain); err != nil {
				t.Fatal(err)
			}
			if _, err := x.h.lbCertRemove(ctx, "p1", id); err != nil {
				t.Fatal(err)
			}
		case delErr == nil && statusOf(saveErr) == http.StatusBadRequest:
			deleted++
		default:
			t.Fatalf("round %d: save %v, delete %v", i, saveErr, delErr)
		}
	}
	t.Logf("the save won %d rounds, the delete %d", attached, deleted)
}

// The project is suspended while an apply is at work: from then on no appliance is started and none gets a push, also in
// the middle of the pair, and the wait a suspension begins with ends after the apply, not before.
func TestLBApplyStopsWithTheProject(t *testing.T) {
	ctx := context.Background()
	x := newCertFixture(t)
	key, until := lbcerttest.EC(t, elliptic.P256()), time.Now().Add(72*time.Hour)
	cert := x.upload("web", lbcerttest.New(t, key, until, "www.example.org"))
	row := x.balancer("abc", "203.0.113.10")
	if err := x.save(row, tlsListener(443, cert.ID)); err != nil {
		t.Fatal(err)
	}
	x.apply(lbStatusActive)
	suspend := func() {
		if p, err := x.h.svc.repo.ApplyBillingSuspension(ctx, "p1", "bp1", true); err != nil || p.Status != StatusDisabled {
			t.Errorf("suspend: %+v %v", p, err)
		}
	}

	// During the read of the VM list, with a stopped standby and new content: neither a start nor a push.
	next := x.replace(cert.ID, lbcerttest.New(t, key, until.Add(time.Hour), "www.example.org"), 0)
	x.f.set("301", func(g *lbGuest) { g.stopped = true })
	held, letGo := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	defer release() // a failed test must not leave the request open
	var once sync.Once
	hold := func(_, path string) {
		if path == "/api2/json/cluster/resources" {
			once.Do(func() { close(held); <-letGo })
		}
	}
	x.before.Store(&hold)
	mark := x.writes()
	applied := make(chan string, 1)
	go func() { status, _, _ := x.h.lbApplyOnce(ctx, x.es, x.proj, "lb-abc"); applied <- status }()
	<-held
	suspend()
	waited := make(chan error, 1)
	go func() { waited <- x.handler().WaitForLoadBalancers(ctx, x.proj) }()
	select {
	case err := <-waited:
		t.Fatalf("the suspension did not wait for the apply at work: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	release()
	if status := <-applied; status != "" {
		t.Errorf("the apply of a project suspended meanwhile: %q", status)
	}
	if err := <-waited; err != nil {
		t.Error(err)
	}
	stopped := false
	if x.f.set("301", func(g *lbGuest) { stopped = g.stopped }); !stopped || x.writes() != mark || x.serves("302", next) {
		t.Fatalf("after a suspension in the middle: standby still stopped %v, written %v", stopped, x.f.log[mark:])
	}

	// The same with both up and a new port: not even a firewall rule is written.
	x.f.set("301", func(g *lbGuest) { g.stopped = false })
	x.status(StatusEnabled)
	if err := x.save(row, tlsListener(443, cert.ID), map[string]any{"port": 80, "protocol": "http", "pool": "web"}); err != nil {
		t.Fatal(err)
	}
	inList := func(_, path string) {
		if path == "/api2/json/cluster/resources" {
			x.status(StatusDisabled)
		}
	}
	x.before.Store(&inList)
	if status, waiting, err := x.h.lbApplyOnce(ctx, x.es, x.proj, "lb-abc"); status != "" || waiting || err != nil || x.writes() != mark {
		t.Fatalf("both up, suspended in the middle: %q %v %v, written %v", status, waiting, err, x.f.log[mark:])
	}

	// After the push to the standby: the holder gets none, and the row has what the standby took.
	x.before.Store(nil)
	x.status(StatusEnabled)
	reloads := x.f.count("302 haproxy reload")
	once = sync.Once{}
	afterStandby := func(_, _ string) {
		if x.serves("301", next) {
			once.Do(suspend)
		}
	}
	x.before.Store(&afterStandby)
	if status, waiting, err := x.h.lbApplyOnce(ctx, x.es, x.proj, "lb-abc"); status != "" || waiting || err != nil {
		t.Errorf("an apply whose project was suspended between the two pushes: %q %v %v", status, waiting, err)
	}
	x.before.Store(nil)
	if !x.serves("301", next) || x.serves("302", next) || x.f.count("302 haproxy reload") != reloads {
		t.Fatal("the push to the holder after the suspension")
	}
	if lb := x.row("abc"); lb.Appliances[0].HAProxyHash == lb.Appliances[1].HAProxyHash {
		t.Fatalf("the row lost what the standby took: %+v", lb.Appliances)
	}
	x.status(StatusEnabled)
	x.apply(lbStatusActive)
	if p := x.place(cert.ID); p.State != lbPlaceCurrent || x.f.count("302 haproxy reload") != reloads+1 {
		t.Fatalf("after the resume: %+v", p)
	}
}

// Content A, then B, then A again, on two replicas of the API, while the row still says what was seen of the first A: the
// place is CURRENT only once the appliances were seen with A after it came back.
func TestLBCertificateThatComesBack(t *testing.T) {
	ctx := context.Background()
	every := lbRetryEvery
	lbRetryEvery = 100 * time.Millisecond
	defer func() { lbRetryEvery = every }()
	x := newCertFixture(t)
	key, until := lbcerttest.EC(t, elliptic.P256()), time.Now().Add(72*time.Hour)
	a, b := lbcerttest.New(t, key, until, "www.example.org"), lbcerttest.New(t, key, until.Add(time.Hour), "www.example.org")
	cert := x.upload("web", a)
	row := x.balancer("abc", "203.0.113.10")
	if err := x.save(row, tlsListener(443, cert.ID)); err != nil {
		t.Fatal(err)
	}
	x.apply(lbStatusActive)
	if p := x.place(cert.ID); p.State != lbPlaceCurrent {
		t.Fatalf("%+v", p)
	}
	for round := range 4 {
		gotB := x.replace(cert.ID, b, 0)
		// The first replica has pushed B to both, and its last look at them, before it saves the row, is held.
		held, letGo := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(letGo) })
		defer release()
		var once sync.Once
		hold := func(_, _ string) {
			if x.serves("302", gotB) {
				once.Do(func() { close(held); <-letGo })
			}
		}
		x.before.Store(&hold)
		x.h.lbCertDeliver(ctx, x.proj, cert.ID)
		<-held
		second := x.handler()
		gotA, changed, _, err := second.lbCertNewContent(ctx, "p1", cert.ID, a.Chain, a.Key, 0)
		if err != nil || !changed || gotA.Generation != gotB.Generation+1 {
			t.Fatalf("A again: %+v %v %v", gotA, changed, err)
		}
		if p := x.place(cert.ID); p.State == lbPlaceCurrent || x.serves("302", gotA) {
			t.Fatalf("round %d: the holder serves the content of before and the place says %+v", round, p)
		}
		second.lbCertDeliver(ctx, x.proj, cert.ID)
		release()
		x.settle(cert.ID, lbPlaceCurrent)
		if !x.serves("301", gotA) || !x.serves("302", gotA) {
			t.Fatalf("round %d: CURRENT, and an appliance serves something else", round)
		}
		x.before.Store(nil)
		x.delivered(second)
	}
}

// A delivery goes on until every appliance was seen with the certificate, whatever kept it from one: a VM that had to be
// started, a reload that failed, a push that was held. One and the same delivery brings it; nobody sends anything again. It
// ends with the project, and when the balancer names the certificate no more. After the last try the same content sent
// again is what brings it.
func TestLBCertificateDeliveryGoesOn(t *testing.T) {
	ctx := context.Background()
	every, tries := lbRetryEvery, lbRetryTries
	defer func() { lbRetryEvery, lbRetryTries = every, tries }()
	lbRetryEvery, lbRetryTries = 100*time.Millisecond, 50
	x := newCertFixture(t)
	key, until := lbcerttest.EC(t, elliptic.P256()), time.Now().Add(72*time.Hour)
	n := 0
	next := func() lbcerttest.Cert { // the same names, another content
		n++
		return lbcerttest.New(t, key, until.Add(time.Duration(n)*time.Hour), "www.example.org")
	}
	cert := x.upload("web", next())
	row := x.balancer("abc", "203.0.113.10")
	if err := x.save(row, tlsListener(443, cert.ID)); err != nil {
		t.Fatal(err)
	}
	x.apply(lbStatusActive)
	refuse := func(why string) func() {
		return func() { x.f.set("301", func(g *lbGuest) { g.applyFails = why }) }
	}
	hold := func(on bool) func() { return func() { x.f.set("301", func(g *lbGuest) { g.upgrading = on }) } }
	for _, c := range []struct {
		name       string
		fault, end func()
	}{
		{"stopped", func() { x.f.set("301", func(g *lbGuest) { g.stopped = true }) }, nil},
		{"refused", refuse("haproxy: a fault that passes"), refuse("")},
		{"held", hold(true), hold(false)},
	} {
		c.fault()
		got := x.replace(cert.ID, next(), 0)
		x.h.lbCertDeliver(ctx, x.proj, cert.ID)
		if c.end != nil {
			time.Sleep(500 * time.Millisecond) // some tries in
			if p := x.place(cert.ID); p.State == lbPlaceCurrent {
				t.Fatalf("%s: %+v", c.name, p)
			}
			c.end()
		}
		x.settle(cert.ID, lbPlaceCurrent)
		x.delivered()
		if !x.serves("301", got) || !x.serves("302", got) {
			t.Fatalf("%s: an appliance does not serve the content of now", c.name)
		}
	}

	// It ends long before its tries are over: with the project, and with a listener that names the certificate no more.
	ends := func(what string, stop func()) {
		t.Helper()
		refuse("haproxy: a fault that stays")()
		x.replace(cert.ID, next(), 0)
		x.h.lbCertDeliver(ctx, x.proj, cert.ID)
		time.Sleep(300 * time.Millisecond)
		if _, running := x.h.lbRetries.Load("certs-lb-abc"); !running {
			t.Fatalf("%s: the delivery had ended before", what)
		}
		began := time.Now()
		stop()
		if x.delivered(); time.Since(began) > 2*time.Second {
			t.Errorf("%s: the delivery went on for %s", what, time.Since(began))
		}
		refuse("")()
	}
	ends("suspended", func() { x.status(StatusDisabled) })
	x.status(StatusEnabled)
	ends("detached", func() {
		if err := x.save(row, map[string]any{"port": 80, "protocol": "http", "pool": "web"}); err != nil {
			t.Fatal(err)
		}
	})
	if err := x.save(row, tlsListener(443, cert.ID)); err != nil {
		t.Fatal(err)
	}
	x.apply(lbStatusActive)

	// Held past the last try, on a site without the services sync: the same files again (the Replace button) bring it with
	// one reload, and once more changes nothing.
	lbRetryTries = 2
	content := next()
	raw, _ := json.Marshal(map[string]any{"certificate": content.Chain, "privateKey": content.Key})
	got := x.replace(cert.ID, content, 0)
	hold(true)()
	x.h.lbCertDeliver(ctx, x.proj, cert.ID)
	x.delivered()
	if p := x.place(cert.ID); p.State == lbPlaceCurrent || !strings.Contains(p.Reason, lbCertTryNow) {
		t.Fatalf("after the last try: %+v", p)
	}
	hold(false)()
	router := chi.NewRouter()
	x.h.Routes(router)
	again := func() {
		t.Helper()
		w := consoleSessionRequest(router, ctx, "owner", http.MethodPut, "/project/p1/certificates/"+cert.ID, string(raw))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), fmt.Sprintf(`"generation":%d`, got.Generation)) {
			t.Fatalf("the same files again: %d %s", w.Code, w.Body)
		}
	}
	reloads := x.f.count("301 haproxy reload")
	again()
	x.settle(cert.ID, lbPlaceCurrent)
	x.delivered()
	if !x.serves("301", got) || x.f.count("301 haproxy reload") != reloads+1 {
		t.Fatalf("%d reloads", x.f.count("301 haproxy reload")-reloads)
	}
	mark := x.writes()
	again()
	time.Sleep(300 * time.Millisecond)
	if x.delivered(); x.writes() != mark {
		t.Fatalf("a balancer that serves it already got %v", x.f.log[mark:])
	}
}

// A lost name that was accepted is accepted for the names that were shown: content that came since is asked about again.
func TestLBCertificateLossIsAcceptedForWhatWasShown(t *testing.T) {
	ctx := context.Background()
	x := newCertFixture(t)
	key, until := lbcerttest.EC(t, elliptic.P256()), time.Now().Add(72*time.Hour)
	ab, abc, onlyA := lbcerttest.New(t, key, until, "a.example.org", "b.example.org"), lbcerttest.New(t, key, until, "a.example.org", "b.example.org", "c.example.org"), lbcerttest.New(t, key, until, "a.example.org")
	id := x.upload("web", ab).ID
	try := func(accepted int) (lost []string, generation int) {
		t.Helper()
		_, changed, _, err := x.h.lbCertNewContent(ctx, "p1", id, onlyA.Chain, onlyA.Key, accepted)
		if err == nil && changed {
			return nil, 0
		}
		var he *httpx.HTTPError
		if !errors.As(err, &he) || he.Status != http.StatusConflict {
			t.Fatalf("accepted %d: %v", accepted, err)
		}
		d := he.Details.(map[string]any)
		return d["lostNames"].([]string), d["generation"].(int)
	}
	if lost, g := try(0); !slices.Equal(lost, []string{"b.example.org"}) || g != 1 {
		t.Fatalf("%v at %d", lost, g)
	}
	x.replace(id, abc, 0) // somebody else, meanwhile
	if lost, g := try(1); !slices.Equal(lost, []string{"b.example.org", "c.example.org"}) || g != 2 {
		t.Fatalf("a confirmation of before: %v at %d", lost, g)
	}
	if lost, _ := try(2); lost != nil {
		t.Fatalf("a confirmation of what is there: %v", lost)
	}
}

// The same on one VM: a certificate from before generations is served on without a push, and a VM that has to be started or a
// reload that failed keeps the delivery going until the VM was seen with the content of now.
func TestLBCertificateNewContentOnOneVM(t *testing.T) {
	ctx := context.Background()
	every, tries := lbRetryEvery, lbRetryTries
	defer func() { lbRetryEvery, lbRetryTries = every, tries }()
	lbRetryEvery, lbRetryTries = 100*time.Millisecond, 50
	x := newCertFixture(t)
	key, until := lbcerttest.EC(t, elliptic.P256()), time.Now().Add(72*time.Hour)
	cert := x.upload("web", lbcerttest.New(t, key, until, "www.example.org"))
	if ok, err := x.h.lbCerts.SetByID(ctx, cert.ID, pgdoc.M{"name": "web"}, []string{"generation"}); err != nil || !ok {
		t.Fatal(err)
	}
	row := x.balancer("abc", "203.0.113.10")
	if _, err := x.h.lbEdit(ctx, x.es, "lb-abc", func(lb *loadBalancer) { lb.HA, lb.VIPs, lb.Appliances = false, nil, nil }); err != nil {
		t.Fatal(err)
	}
	if err := x.save(row, tlsListener(443, cert.ID)); err != nil {
		t.Fatal(err)
	}
	x.apply(lbStatusActive)
	mark := x.writes()
	x.apply(lbStatusActive)
	if p := x.place(cert.ID); p.State != lbPlaceCurrent || x.writes() != mark || x.row("abc").CertGenerations != nil {
		t.Fatalf("a certificate from before: %+v, a pass wrote %v", p, x.f.log[mark:])
	}
	for i, c := range []struct {
		name       string
		fault, end func(*lbGuest)
	}{
		{"nothing", func(*lbGuest) {}, func(*lbGuest) {}},
		{"stopped", func(g *lbGuest) { g.stopped = true }, func(*lbGuest) {}},
		{"refused", func(g *lbGuest) { g.applyFails = "haproxy: a fault that passes" }, func(g *lbGuest) { g.applyFails = "" }},
	} {
		x.f.set("301", c.fault)
		got := x.replace(cert.ID, lbcerttest.New(t, key, until.Add(time.Duration(i+1)*time.Hour), "www.example.org"), 0)
		x.h.lbCertDeliver(ctx, x.proj, cert.ID)
		time.Sleep(300 * time.Millisecond)
		x.f.set("301", c.end)
		x.settle(cert.ID, lbPlaceCurrent)
		x.delivered()
		if seen := x.row("abc").CertGenerations[cert.ID]; !x.serves("301", got) || seen != i+2 {
			t.Fatalf("%s: served %v, seen with generation %d", c.name, x.serves("301", got), seen)
		}
	}
	// Suspended between the read of the VM list and the start or the push: neither.
	next := x.replace(cert.ID, lbcerttest.New(t, key, until.Add(9*time.Hour), "www.example.org"), 0)
	for _, stopped := range []bool{true, false} {
		x.status(StatusEnabled)
		x.f.set("301", func(g *lbGuest) { g.stopped = stopped })
		mark := x.writes()
		off := func(_, path string) {
			if path == "/api2/json/cluster/resources" {
				x.status(StatusDisabled)
			}
		}
		x.before.Store(&off)
		status, waiting, err := x.h.lbApplyOnce(ctx, x.es, x.proj, "lb-abc")
		x.before.Store(nil)
		if status != "" || waiting || err != nil || x.writes() != mark || x.serves("301", next) {
			t.Fatalf("suspended meanwhile, stopped %v: %q %v %v, wrote %v", stopped, status, waiting, err, x.f.log[mark:])
		}
	}
}

// An appliance that was seen with the certificate of now and is down since: the same files sent once, or one saved change of
// the balancer, end with it in order, HAProxy too when that did not come up with the VM. The two steps are what the page
// names (lbCertTryNow), on a site without the services sync. Also for a certificate from before generations, which no
// record of what was seen tells anything about. A balancer that is in order, or serves no certificate, is left alone.
func TestLBCertificateSameFilesAfterAStop(t *testing.T) {
	ctx := context.Background()
	every, tries := lbRetryEvery, lbRetryTries
	defer func() { lbRetryEvery, lbRetryTries = every, tries }()
	lbRetryEvery, lbRetryTries = 100*time.Millisecond, 50
	for _, pair := range []bool{true, false} {
		x := newCertFixture(t)
		content := lbcerttest.New(t, lbcerttest.EC(t, elliptic.P256()), time.Now().Add(72*time.Hour), "www.example.org")
		raw, _ := json.Marshal(map[string]any{"certificate": content.Chain, "privateKey": content.Key})
		cert := x.upload("web", content)
		row := x.balancer("abc", "203.0.113.10")
		vms := []string{"301", "302"} // the standby, and the one that holds the address
		if !pair {
			vms = vms[:1]
			if _, err := x.h.lbEdit(ctx, x.es, "lb-abc", func(lb *loadBalancer) { lb.HA, lb.VIPs, lb.Appliances = false, nil, nil }); err != nil {
				t.Fatal(err)
			}
		}
		if err := x.save(row, tlsListener(443, cert.ID)); err != nil {
			t.Fatal(err)
		}
		x.apply(lbStatusActive)
		x.settle(cert.ID, lbPlaceCurrent)
		router := chi.NewRouter()
		x.h.Routes(router)
		port := 8000
		saved := func(listeners ...any) {
			t.Helper()
			cr, err := x.h.cloud.FindByServiceIDAndExternalID(ctx, "svc", "lb-abc")
			if err != nil || cr == nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			x.h.pveLoadBalancerAction(w, httptest.NewRequest(http.MethodPost, "/", nil), &user.User{Sub: "owner"}, x.proj, x.es, cr, "UPDATE_CONFIG",
				map[string]any{"listeners": listeners, "pools": []any{map[string]any{"name": "web", "protocol": "http"}}})
			if w.Code != http.StatusOK {
				t.Fatalf("save: %d %s", w.Code, w.Body)
			}
		}
		steps := map[string]func(){
			"the same files": func() {
				if w := consoleSessionRequest(router, ctx, "owner", http.MethodPut, "/project/p1/certificates/"+cert.ID, string(raw)); w.Code != http.StatusOK {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
			},
			"a saved change": func() {
				port++
				saved(tlsListener(443, cert.ID), map[string]any{"port": port, "protocol": "http", "pool": "web"})
			},
		}
		for _, generations := range []bool{true, false} {
			if !generations {
				if ok, err := x.h.lbCerts.SetByID(ctx, cert.ID, pgdoc.M{"name": "web"}, []string{"generation"}); err != nil || !ok {
					t.Fatal(err)
				}
			}
			for name, step := range steps {
				for _, vm := range vms {
					x.f.set(vm, func(g *lbGuest) { g.stopped, g.haproxy = true, false })
					step()
					x.delivered()
					if p := x.place(cert.ID); p.State != lbPlaceCurrent || !x.serves(vm, cert) {
						t.Errorf("pair %v, generations %v, %s once, %s was stopped: serves %v, %+v", pair, generations, name, vm, x.serves(vm, cert), p)
						x.f.set(vm, func(g *lbGuest) { g.stopped = false })
						x.apply(lbStatusActive)
					}
				}
			}
		}
		// In order: a save is one push and starts no delivery. Without a certificate it starts none either.
		steps["a saved change"]()
		if _, running := x.h.lbRetries.Load("certs-lb-abc"); running {
			t.Error("a delivery to a balancer in order")
		}
		x.f.set("301", func(g *lbGuest) { g.stopped = true })
		saved(map[string]any{"port": 80, "protocol": "http", "pool": "web"})
		if _, running := x.h.lbRetries.Load("certs-lb-abc"); running {
			t.Error("a delivery of certificates to a balancer that serves none")
		}
	}
}
