//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/providerattach"
)

// memberPVE is a Proxmox cluster that knows its nodes and its EVPN controllers and takes every write.
type memberPVE struct {
	url    string
	calls  atomic.Int64
	writes atomic.Int64
	asked  func()      // called while its nodes are read
	hidden atomic.Bool // its controllers cannot be read
}

func newMemberPVE(t *testing.T, asn int, nodes ...string) *memberPVE { // nodes as "name=address"
	t.Helper()
	m := &memberPVE{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.calls.Add(1)
		var data any
		switch path := strings.TrimPrefix(r.URL.Path, "/api2/json"); {
		case r.Method != http.MethodGet:
			m.writes.Add(1)
		case path == "/version":
			data = map[string]any{"version": "9.2.1"}
		case path == "/cluster/status":
			if m.asked != nil {
				m.asked()
			}
			rows := []any{map[string]any{"type": "cluster", "name": "c"}}
			for _, n := range nodes {
				name, ip, _ := strings.Cut(n, "=")
				rows = append(rows, map[string]any{"type": "node", "name": name, "ip": ip})
			}
			data = rows
		case path == "/cluster/sdn/controllers" && m.hidden.Load():
			w.WriteHeader(http.StatusForbidden)
		case path == "/cluster/sdn/controllers" && asn > 0:
			data = []any{map[string]any{"controller": "overlay", "type": "evpn", "asn": asn}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

const deadPVE = "http://127.0.0.1:1"

// pveBody is what an add of a Proxmox provider sends.
func pveBody(name, region, url string, cfg, top pgdoc.M) string {
	c := pgdoc.M{"provider": "proxmox", "region": region, "regions": pgdoc.M{region: pgdoc.M{"displayName": strings.ToUpper(region)}},
		"services": pgdoc.M{"compute": pgdoc.M{region: true}}, "apiUrl": url, "tokenId": "t@pve!t"}
	for k, v := range cfg {
		c[k] = v
	}
	body := pgdoc.M{"name": name, "type": "CLOUD", "status": "PUBLIC", "config": c, "secret": pgdoc.M{"tokenSecret": "s"}}
	for k, v := range top {
		body[k] = v
	}
	b, _ := json.Marshal(body)
	return string(b)
}

// provider adds a Proxmox provider and answers its id, or the refusal.
func (rig *attachRig) addPVE(t *testing.T, body string) (id string, code int, refusal string) {
	t.Helper()
	code, out := rig.do(t, http.MethodPost, "/admin/service", body)
	data, _ := out["data"].(map[string]any)
	id, _ = data["id"].(string)
	return id, code, fmt.Sprint(out["errors"])
}

func (rig *attachRig) mustAddPVE(t *testing.T, body string) string {
	t.Helper()
	id, code, refusal := rig.addPVE(t, body)
	if code != http.StatusOK || id == "" {
		t.Fatalf("add %s: %d %s", body, code, refusal)
	}
	return id
}

func (rig *attachRig) stored(t *testing.T, id string) pgdoc.M {
	t.Helper()
	var doc pgdoc.M
	if ok, err := rig.db.C("externalService").Get(t.Context(), id, &doc); err != nil || !ok {
		t.Fatalf("provider %s: %v %v", id, ok, err)
	}
	return doc
}

// answered waits for the audit event of an operator's answer about a provider.
func (rig *attachRig) answered(t *testing.T, id, operation string) audit.AuditEvent {
	t.Helper()
	for range 100 {
		var evs []audit.AuditEvent
		if err := rig.db.C("auditEvent").Find(t.Context(), pgdoc.M{"resourceId": id}, &evs); err != nil {
			t.Fatal(err)
		}
		if i := slices.IndexFunc(evs, func(e audit.AuditEvent) bool { return e.ResourceMetadata["operation"] == operation }); i >= 0 {
			return evs[i]
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no audit event %s of %s", operation, id)
	return audit.AuditEvent{}
}

// The region of a Proxmox provider is a key that is set once: one save of it wins, no second provider has it, and only
// the names customers see can change. The other fields of the provider stay editable.
func TestProxmoxRegionIsSetOnce(t *testing.T) {
	rig := newAttachRig(t)
	a := rig.mustAddPVE(t, pveBody("A", "sg1", deadPVE, nil, nil))
	put := func(cfg string, want int) {
		t.Helper()
		if code, out := rig.do(t, http.MethodPut, "/admin/service/"+a, `{"config":`+cfg+`}`); code != want {
			t.Errorf("PUT %s: %d %v, want %d", cfg, code, out, want)
		}
	}
	put(`{"region":"sg9"}`, http.StatusConflict)
	put(`{"region":"sg9","regions":{"sg9":{}}}`, http.StatusConflict)
	put(`{"region":"","regions":{"sg9":{}}}`, http.StatusConflict)
	put(`{"regions":{"sg1":{},"sg9":{}}}`, http.StatusConflict)
	put(`{"region":"sg1 "}`, http.StatusConflict) // the switches in services are looked up by the exact key
	put(`{"services":{"compute":{"sg1":true,"sg9":true}}}`, http.StatusConflict)
	put(`{"provider":"dbaas"}`, http.StatusBadRequest)
	put(`{"regions":{"sg1":{"displayName":"Singapore 1","country":"SG"}}}`, http.StatusOK)
	put(`{"apiUrl":"http://127.0.0.1:2","tokenId":"t@pve!t"}`, http.StatusOK) // what the Connection tab sends
	cfg := rig.stored(t, a)["config"].(map[string]any)
	if got := fmt.Sprintf("%v %v", cfg["region"], cfg["regions"]); got != "sg1 map[sg1:map[country:SG displayName:Singapore 1]]" {
		t.Fatalf("stored: %s", got)
	}
	if _, set := cfg["attachToNewProjects"]; set {
		t.Error("the first Proxmox provider was held back from new projects")
	}

	if _, code, refusal := rig.addPVE(t, pveBody("B", "sg1", deadPVE, nil, nil)); code != http.StatusBadRequest || !strings.Contains(refusal, `"A"`) {
		t.Fatalf("a second provider with the region of A: %d %s", code, refusal)
	}

	// While the save asks its cluster, another provider appears, or A takes the range the save has: the checks before the
	// question no longer hold.
	late := newMemberPVE(t, 0, "n5=192.0.2.5")
	network := pgdoc.M{"network": pgdoc.M{"cidrPool": "10.7.0.0/16"}}
	if _, err := rig.db.C("externalService").SetByID(t.Context(), a, pgdoc.M{"config.apiUrl": newMemberPVE(t, 0, "n6=192.0.2.6").url, "config.network": pgdoc.M{}}, nil); err != nil {
		t.Fatal(err)
	}
	late.asked = func() {
		if _, err := rig.db.C("externalService").SetByID(context.Background(), a, pgdoc.M{"config.network": network["network"]}, nil); err != nil {
			t.Error(err)
		}
	}
	if _, code, refusal := rig.addPVE(t, pveBody("late", "late", late.url, network, nil)); code != http.StatusBadRequest || !strings.Contains(refusal, "cidrPool") {
		t.Errorf("a range that was taken meanwhile: %d %s", code, refusal)
	}
	late.asked = func() {
		mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": "meanwhile", "name": "meanwhile", "type": externalservice.TypeCloud, "config": pgdoc.M{"provider": "proxmox", "region": "other"}})
	}
	if _, code, refusal := rig.addPVE(t, pveBody("late", "late", late.url, nil, nil)); code != http.StatusConflict || !strings.Contains(refusal, `"meanwhile" was added at the same time`) {
		t.Errorf("a cluster that was added meanwhile and not compared: %d %s", code, refusal)
	}

	if _, err := rig.db.C("externalService").DeleteByID(t.Context(), "meanwhile"); err != nil {
		t.Fatal(err)
	}
	// Or A is pointed at the cluster that is being added.
	late.asked = func() {
		if _, err := rig.db.C("externalService").SetByID(context.Background(), a, pgdoc.M{"config.apiUrl": late.url}, nil); err != nil {
			t.Error(err)
		}
	}
	if _, code, refusal := rig.addPVE(t, pveBody("late", "late", late.url, nil, nil)); code != http.StatusConflict || !strings.Contains(refusal, "at the same time") {
		t.Errorf("a cluster that another provider was moved to meanwhile: %d %s", code, refusal)
	}

	// Two saves of one key at once, 20 times: one wins.
	one, two := newMemberPVE(t, 0, "n1=192.0.2.1"), newMemberPVE(t, 0, "n1=192.0.2.2")
	for i := range 20 {
		region := fmt.Sprintf("race%d", i)
		codes := make(chan int, 2)
		for k, c := range []*memberPVE{one, two} {
			go func() {
				_, code, _ := rig.addPVE(t, pveBody(fmt.Sprintf("%s-%d", region, k), region, c.url, nil, pgdoc.M{"differentCluster": true}))
				codes <- code
			}()
		}
		if got := []int{<-codes, <-codes}; (got[0] == http.StatusOK) == (got[1] == http.StatusOK) {
			t.Fatalf("round %d: %v, want one 200", i, got)
		}
	}
}

// A cluster is one provider. The nodes say so, by name and address; a machine that stands alone is a cluster of one.
func TestOneProxmoxProviderPerCluster(t *testing.T) {
	rig := newAttachRig(t)
	a := newMemberPVE(t, 0, "n1=192.0.2.1", "n2=192.0.2.2")
	alone := newMemberPVE(t, 0, "n1=198.51.100.1") // a clone of n1 at another address
	idA := rig.mustAddPVE(t, pveBody("A", "sg1", a.url, nil, nil))
	if a.calls.Load() != 0 {
		t.Fatal("the only provider was compared with something")
	}
	refused := func(name, body, want string) {
		t.Helper()
		if _, code, refusal := rig.addPVE(t, body); code != http.StatusConflict || !strings.Contains(refusal, want) || !strings.Contains(refusal, "reason:same_cluster") {
			t.Errorf("%s: %d %s, want a question with %q", name, code, refusal, want)
		}
	}
	other := newMemberPVE(t, 0, "n2=192.0.2.2", "n1=192.0.2.1") // another address of the same cluster
	refused("a node of A", pveBody("B", "sg2", other.url, nil, nil), `already registered as "A"`)
	refused("a cluster that does not answer", pveBody("B", "sg2", deadPVE, nil, nil), "Could not check")
	idB := rig.mustAddPVE(t, pveBody("B", "sg2", alone.url, nil, nil))
	refused("the same single machine", pveBody("C", "sg3", newMemberPVE(t, 0, "n1=198.51.100.1").url, nil, nil), `already registered as "B"`)

	// The operator knows better: two sites behind address translation look alike.
	idC := rig.mustAddPVE(t, pveBody("C", "sg3", other.url, nil, pgdoc.M{"differentCluster": true}))
	rig.answered(t, idC, "differentCluster")
	if doc := rig.stored(t, idC); doc["differentCluster"] != nil {
		t.Errorf("the answer is stored: %v", doc)
	}
	// A further provider is not open to new projects unless the save says so.
	if on := rig.stored(t, idB)["config"].(map[string]any)["attachToNewProjects"]; on != false {
		t.Errorf("the second provider's attach policy: %v, want false", on)
	}
	open := rig.mustAddPVE(t, pveBody("D", "sg4", newMemberPVE(t, 0, "n9=192.0.2.9").url, pgdoc.M{"attachToNewProjects": true}, nil))
	if on := rig.stored(t, open)["config"].(map[string]any)["attachToNewProjects"]; on != true {
		t.Errorf("a policy that was sent: %v, want true", on)
	}

	// A stored provider cannot be pointed at another one's cluster either, but its address can be repaired while a third
	// cluster is down.
	move := func(url string, want int) {
		t.Helper()
		if code, out := rig.do(t, http.MethodPut, "/admin/service/"+idB, fmt.Sprintf(`{"config":{"apiUrl":%q}}`, url)); code != want {
			t.Errorf("B moved to %s: %d %v, want %d", url, code, out, want)
		}
	}
	move(a.url, http.StatusConflict)
	if _, err := rig.db.C("externalService").SetByID(t.Context(), idA, pgdoc.M{"config.apiUrl": deadPVE}, nil); err != nil {
		t.Fatal(err)
	}
	move(newMemberPVE(t, 0, "n1=198.51.100.1").url, http.StatusOK)
}

// The only provider is compared with nothing: a save of an address, of a node that is down too, waits for no cluster. That
// it is the only one must still hold when the save is stored.
func TestTheOnlyProxmoxProviderIsNotCompared(t *testing.T) {
	rig := newAttachRig(t)
	a, other := newMemberPVE(t, 0, "n1=192.0.2.1"), newMemberPVE(t, 0, "x1=192.0.2.91")
	silent, err := net.Listen("tcp", "127.0.0.1:0") // takes the connection and never answers
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	id := rig.mustAddPVE(t, pveBody("A", "sg1", a.url, nil, nil))
	put := func(urls ...string) (int, map[string]any) {
		body, _ := json.Marshal(pgdoc.M{"config": pgdoc.M{"apiUrls": urls}})
		return rig.do(t, http.MethodPut, "/admin/service/"+id, string(body))
	}
	for _, url := range []string{other.url, "http://" + silent.Addr().String()} {
		start := time.Now()
		if code, out := put(url); code != http.StatusOK || time.Since(start) > 10*time.Second {
			t.Errorf("apiUrls %s: %d %v after %s", url, code, out, time.Since(start))
		}
	}
	if n := a.calls.Load() + other.calls.Load(); n != 0 {
		t.Errorf("the only provider asked the clusters %d times", n)
	}

	// Another provider is stored while the save waits for the lock.
	type answer struct {
		code int
		out  map[string]any
	}
	saved := make(chan answer, 1)
	if err := rig.db.WithTx(t.Context(), func(ctx context.Context) error {
		if err := rig.db.LockXact(ctx, externalservice.PVEProvidersLock); err != nil {
			return err
		}
		go func() {
			code, out := put(other.url)
			saved <- answer{code, out}
		}()
		for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
			if err := rig.db.Pool.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
				AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&waiting); err != nil {
				return err
			}
			if len(saved) > 0 {
				return fmt.Errorf("the save did not wait for the lock")
			}
		}
		_, err := rig.db.C("externalService").InsertOne(ctx, pgdoc.M{"_id": "b", "name": "B", "type": externalservice.TypeCloud, "config": pgdoc.M{"provider": "proxmox", "region": "sg2", "apiUrl": other.url}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := <-saved; got.code != http.StatusConflict || !strings.Contains(fmt.Sprint(got.out["errors"]), `"B" was added at the same time`) {
		t.Errorf("a provider that was added meanwhile and not compared: %d %v", got.code, got.out)
	}
}

// Two saves that each move a provider to one third cluster: what the second one asked no longer holds.
func TestTwoProvidersMovedToOneCluster(t *testing.T) {
	rig := newAttachRig(t)
	third := newMemberPVE(t, 0, "t1=192.0.2.31")
	rig.mustAddPVE(t, pveBody("A", "sg1", newMemberPVE(t, 0, "a1=192.0.2.11").url, nil, nil))
	b := rig.mustAddPVE(t, pveBody("B", "sg2", newMemberPVE(t, 0, "b1=192.0.2.21").url, nil, nil))
	c := rig.mustAddPVE(t, pveBody("C", "sg3", newMemberPVE(t, 0, "c1=192.0.2.41").url, nil, nil))
	move := `{"config":{"apiUrl":"` + third.url + `"}}`
	inner := 0
	third.asked = func() {
		if third.asked = nil; inner == 0 {
			inner, _ = rig.do(t, http.MethodPut, "/admin/service/"+c, move)
		}
	}
	code, out := rig.do(t, http.MethodPut, "/admin/service/"+b, move)
	if inner != http.StatusOK || code != http.StatusConflict {
		t.Errorf("C moved: %d, then B: %d %v", inner, code, out)
	}
	// So does a save that read the addresses of its own provider before they changed.
	more := newMemberPVE(t, 0, "b1=192.0.2.21")
	more.asked = func() {
		if _, err := rig.db.C("externalService").SetByID(context.Background(), b, pgdoc.M{"config.apiUrl": deadPVE}, nil); err != nil {
			t.Error(err)
		}
	}
	if code, out := rig.do(t, http.MethodPut, "/admin/service/"+b, `{"config":{"apiUrls":["`+more.url+`"]}}`); code != http.StatusConflict || !strings.Contains(fmt.Sprint(out["errors"]), "were changed at the same time") {
		t.Errorf("a save over other addresses than it read: %d %v", code, out)
	}
}

// Every address is asked by itself: a wrong one behind a good one would show only on the day the good one is down.
func TestEveryAddressLeadsToTheCluster(t *testing.T) {
	rig := newAttachRig(t)
	a := newMemberPVE(t, 0, "n1=192.0.2.1", "n2=192.0.2.2")
	b := newMemberPVE(t, 0, "b1=192.0.2.21", "b2=192.0.2.22")
	bToo := newMemberPVE(t, 0, "b1=192.0.2.21", "b2=192.0.2.22")
	rig.mustAddPVE(t, pveBody("A", "sg1", a.url, nil, nil))
	if _, code, refusal := rig.addPVE(t, pveBody("B", "sg2", b.url, pgdoc.M{"apiUrls": []string{a.url}}, nil)); code != http.StatusBadRequest || !strings.Contains(refusal, "two clusters") {
		t.Errorf("a node of A behind one of B: %d %s", code, refusal)
	}
	if _, code, refusal := rig.addPVE(t, pveBody("B", "sg2", b.url, pgdoc.M{"apiUrls": []string{deadPVE}}, nil)); code != http.StatusConflict || !strings.Contains(refusal, "this cluster at "+deadPVE) {
		t.Errorf("an address that does not answer at a create: %d %s", code, refusal)
	}
	id := rig.mustAddPVE(t, pveBody("B", "sg2", b.url, pgdoc.M{"apiUrls": []string{bToo.url}}, nil))
	for _, tc := range []struct {
		urls []string
		want int
	}{
		{[]string{bToo.url, a.url}, http.StatusBadRequest},
		{[]string{bToo.url, newMemberPVE(t, 0, "x1=192.0.2.91").url}, http.StatusBadRequest},
		{[]string{bToo.url, deadPVE}, http.StatusOK}, // a node that is down now
		{[]string{newMemberPVE(t, 0, "b1=192.0.2.21", "b2=").url}, http.StatusOK},
	} {
		body, _ := json.Marshal(pgdoc.M{"config": pgdoc.M{"apiUrls": tc.urls}})
		if code, out := rig.do(t, http.MethodPut, "/admin/service/"+id, string(body)); code != tc.want {
			t.Errorf("apiUrls %v: %d %v, want %d", tc.urls, code, out, tc.want)
		}
	}
}

// A site that has one cluster registered twice goes on as before: a save that changes no address asks no cluster, and an
// address can be repaired. It is no way onto a third provider's cluster.
func TestAClusterRegisteredTwiceStaysEditable(t *testing.T) {
	rig := newAttachRig(t)
	one, two := newMemberPVE(t, 0, "n1=192.0.2.1", "n2=192.0.2.2"), newMemberPVE(t, 0, "n1=192.0.2.1", "n2=192.0.2.2")
	other := newMemberPVE(t, 0, "o1=192.0.2.51")
	rig.mustAddPVE(t, pveBody("one", "sg1", one.url, nil, nil))
	rig.mustAddPVE(t, pveBody("other", "sg3", other.url, nil, nil))
	twin := rig.stored(t, rig.mustAddPVE(t, pveBody("twin", "sg2", one.url, nil, pgdoc.M{"differentCluster": true})))
	id, _ := twin["_id"].(string)
	put := func(cfg pgdoc.M, want int, say string) {
		t.Helper()
		body, _ := json.Marshal(pgdoc.M{"config": cfg})
		if code, out := rig.do(t, http.MethodPut, "/admin/service/"+id, string(body)); code != want || !strings.Contains(fmt.Sprint(out["errors"]), say) {
			t.Errorf("PUT %v: %d %v, want %d %q", cfg, code, out, want, say)
		}
	}
	before := one.calls.Load() + other.calls.Load()
	put(pgdoc.M{"apiUrl": one.url + "/", "apiUrls": []string{}, "tokenId": "t@pve!t", "insecureTls": false}, http.StatusOK, "") // the Connection tab, nothing changed
	if after := one.calls.Load() + other.calls.Load(); after != before {
		t.Errorf("an unchanged save asked the clusters %d times", after-before)
	}
	put(pgdoc.M{"apiUrl": two.url}, http.StatusOK, "")
	put(pgdoc.M{"apiUrl": other.url}, http.StatusConflict, `registered as "other"`)
	// With no stored address that answers, nobody can tell that it was so before, and the answer says it.
	if _, err := rig.db.C("externalService").SetByID(t.Context(), id, pgdoc.M{"config.apiUrl": deadPVE}, nil); err != nil {
		t.Fatal(err)
	}
	put(pgdoc.M{"apiUrl": two.url}, http.StatusConflict, "registered twice before")
}

// An address a server still has is taken, whatever its provider's config says now.
func TestAnAddressInUseIsNotGivenToAnotherCluster(t *testing.T) {
	rig := newAttachRig(t)
	network := func(rng string) pgdoc.M {
		return pgdoc.M{"network": pgdoc.M{"publicNetworks": []any{pgdoc.M{"id": "vmbr1", "cidr": "203.0.113.0/24", "gateway": "203.0.113.1", "ranges": []string{rng}}}}}
	}
	a := rig.mustAddPVE(t, pveBody("A", "sg1", newMemberPVE(t, 0, "a1=192.0.2.11").url, network("203.0.113.10-203.0.113.19"), nil))
	ips := project.NewPublicIPRepo(rig.db)
	asRead := func() externalservice.PVEPublicNetwork {
		es, err := rig.esSvc.Get(t.Context(), a)
		if err != nil {
			t.Fatal(err)
		}
		return es.PVENetworkConfig().PublicNetworks[0]
	}
	wide := asRead()
	if got, err := ips.Allocate(t.Context(), a, "p1", "101", "net1", wide); err != nil || got.IP != "203.0.113.10" {
		t.Fatalf("%+v %v", got, err)
	}
	narrow, _ := json.Marshal(pgdoc.M{"config": network("203.0.113.15-203.0.113.19")})
	if code, out := rig.do(t, http.MethodPut, "/admin/service/"+a, string(narrow)); code != http.StatusOK {
		t.Fatalf("A narrowed: %d %v", code, out)
	}
	// A request that read the wide range before takes nothing of it now.
	if got, err := ips.Allocate(t.Context(), a, "p1", "102", "net1", wide); err == nil {
		t.Errorf("an address that is no longer handed out was given: %+v", got)
	}
	if _, err := ips.Allocate(t.Context(), a, "p1", "102", "net1", asRead()); err != nil {
		t.Errorf("an address of the range of today: %v", err)
	}
	b := pveBody("B", "sg2", newMemberPVE(t, 0, "b1=192.0.2.21").url, network("203.0.113.10-203.0.113.14"), nil)
	if _, code, refusal := rig.addPVE(t, b); code != http.StatusBadRequest || !strings.Contains(refusal, `203.0.113.10, which a server on the provider "A" still has`) {
		t.Fatalf("an address in use: %d %s", code, refusal)
	}
	if err := ips.ReleaseServer(t.Context(), a, "101"); err != nil {
		t.Fatal(err)
	}
	rig.mustAddPVE(t, b)
}

// What the API fills in and what the operator answers for is stored with its audit event, or not at all.
func TestProviderFieldsAndTheirAuditAreOneWrite(t *testing.T) {
	rig := newAttachRig(t)
	vlan := func(pool string) pgdoc.M {
		return pgdoc.M{"network": pgdoc.M{"cidrPool": pool, "defaultZone": "t", "zones": pgdoc.M{"t": pgdoc.M{"kind": "vlan", "bridge": "vmbr0", "vlanMin": 100, "vlanMax": 199}}}}
	}
	a := rig.mustAddPVE(t, pveBody("A", "sg1", newMemberPVE(t, 0, "a1=192.0.2.11").url, vlan("10.100.0.0/16"), nil))
	for _, id := range []string{"db1", "db2"} {
		mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": id, "name": id, "type": externalservice.TypeCloud, "config": pgdoc.M{"provider": "dbaas"}})
	}
	links := func() string {
		return fmt.Sprintf("%v %v", rig.stored(t, "db1")["config"].(map[string]any)["proxmoxServiceId"], rig.stored(t, "db2")["config"].(map[string]any)["proxmoxServiceId"])
	}
	events := func() int64 {
		n, err := rig.db.C("auditEvent").Count(t.Context(), pgdoc.M{"action": audit.ActionUpdate}) // the creates have an event of their own
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	audits := audit.NewService(rig.auditRepo, nil)
	n := 0
	filled, _, err := rig.esSvc.FillLocations(t.Context(), "r1", nil, func(ctx context.Context, ev audit.AuditEvent) error {
		if n++; n == 2 {
			return fmt.Errorf("no room")
		}
		return audits.Log(ctx, ev)
	})
	if err == nil || len(filled) != 0 || links() != "<nil> <nil>" || events() != 0 {
		t.Errorf("a failed audit write: %v, filled %v, links %s, %d events", err, filled, links(), events())
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := rig.db.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	b := pveBody("B", "sg2", newMemberPVE(t, 0, "b1=192.0.2.21").url, vlan("10.101.0.0/16"), pgdoc.M{"acknowledgeOverlap": true})
	exec(`ALTER TABLE "auditEvent" ADD CONSTRAINT full_disk CHECK (doc->'resourceMetadata'->>'operation' IS NULL) NOT VALID`)
	if _, code, _ := rig.addPVE(t, b); code != http.StatusInternalServerError || links() != "<nil> <nil>" || events() != 0 {
		t.Errorf("an answer that could not be recorded: %d, links %s, %d events", code, links(), events())
	}
	exec(`ALTER TABLE "auditEvent" DROP CONSTRAINT full_disk`)
	rig.mustAddPVE(t, b)
	if links() != a+" "+a || events() != 3 {
		t.Errorf("links %s and %d events, want %s twice and 3", links(), events(), a)
	}
}

// A save keeps what the API filled in while it ran, or before a page it comes from was opened. Who a provider belongs to
// is the operator's to change, but for a row of a managed-services installation.
func TestASaveKeepsTheFilledFields(t *testing.T) {
	rig := newAttachRig(t)
	rig.mustAddPVE(t, pveBody("A", "sg1", newMemberPVE(t, 0, "a1=192.0.2.11").url, nil, nil))
	row := func(id string, cfg pgdoc.M) {
		mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": id, "name": id, "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": cfg, "secret": pgdoc.M{"tokenSecret": rig.enc.Encrypt("s")}})
	}
	put := func(path, body string, want int) {
		t.Helper()
		if code, out := rig.do(t, http.MethodPut, "/admin/service/"+path, body); code != want {
			t.Errorf("PUT %s %s: %d %v, want %d", path, body, code, out, want)
		}
	}
	cfg := func(id string) map[string]any { return rig.stored(t, id)["config"].(map[string]any) }

	// While this save asks the cluster, an API that starts writes the region.
	row("old", pgdoc.M{"provider": "proxmox", "tokenId": "t@pve!t", "apiUrl": deadPVE})
	next := newMemberPVE(t, 0, "o1=192.0.2.61")
	next.asked = func() {
		if _, _, err := rig.esSvc.FillRegions(context.Background(), "r1", nil); err != nil {
			t.Error(err)
		}
	}
	put("old", `{"config":{"apiUrl":"`+next.url+`"}}`, http.StatusOK)
	if got := cfg("old")["region"]; got != "r1" {
		t.Errorf("the region written meanwhile is gone: %v", got)
	}

	row("k8s", pgdoc.M{"provider": "kamaji", "cluster": pgdoc.M{"proxmoxServiceId": "old", "pveApiUrl": "https://pve"}})
	pin := func() any { return cfg("k8s")["cluster"].(map[string]any)["proxmoxServiceId"] }
	put("k8s", `{"config":{"cluster":{"pveApiUrl":"https://pve","dnsZone":"k.example"}}}`, http.StatusOK)
	if pin() != "old" {
		t.Errorf("a block without the link took it away: %v", pin())
	}
	if code, out := rig.do(t, http.MethodDelete, "/admin/service/old", ""); code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(out["errors"]), "k8s") {
		t.Errorf("a cluster that another provider names was deleted: %d %v", code, out)
	}
	put("k8s", `{"config":{"cluster":{"proxmoxServiceId":""}}}`, http.StatusOK)
	if pin() != "" {
		t.Errorf("an empty link: %v", pin())
	}
	if code, out := rig.do(t, http.MethodDelete, "/admin/service/old", ""); code != http.StatusOK {
		t.Errorf("delete: %d %v", code, out)
	}

	row("db", pgdoc.M{"provider": "dbaas", "platformInstallationId": "pi-a"})
	for _, marker := range []string{`"pi-b"`, `""`, `null`} {
		put("db", `{"config":{"platformInstallationId":`+marker+`}}`, http.StatusOK)
		put("db/update", `{"config":{"platformInstallationId":`+marker+`}}`, http.StatusOK)
		if got := cfg("db")["platformInstallationId"]; got != "pi-a" {
			t.Errorf("the installation of the row became %v with %s", got, marker)
		}
	}
	if code, out := rig.do(t, http.MethodPost, "/admin/service", `{"name":"x","config":{"provider":"dbaas","platformInstallationId":"pi-a"}}`); code != http.StatusBadRequest {
		t.Errorf("a row added to an installation by hand: %d %v", code, out)
	}
	for _, path := range []string{"db", "db/update"} { // the rules of a new Proxmox provider are those of a create
		put(path, `{"config":{"provider":"proxmox"}}`, http.StatusBadRequest)
	}
}

// Two clusters must not hand out one public address or cut tenants' networks from one range. VLAN tags, ASN and private
// ranges are the operator's to judge, and what a site has already is not asked about again.
func TestProxmoxProvidersCompareRanges(t *testing.T) {
	rig := newAttachRig(t)
	network := func(pool, public string, vlanMin int) pgdoc.M {
		return pgdoc.M{"network": pgdoc.M{"defaultZone": "tenants", "cidrPool": pool,
			"zones":          pgdoc.M{"tenants": pgdoc.M{"kind": "vlan", "bridge": "vmbr0", "vlanMin": vlanMin, "vlanMax": vlanMin + 99}},
			"publicNetworks": []any{pgdoc.M{"id": "vmbr1", "cidr": public, "gateway": strings.Replace(public, ".0/24", ".1", 1)}}}}
	}
	b := newMemberPVE(t, 0, "b1=192.0.2.21")
	rig.mustAddPVE(t, pveBody("A", "sg1", newMemberPVE(t, 0, "a1=192.0.2.11").url, network("10.100.0.0/16", "203.0.113.0/24", 100), nil))
	for name, tc := range map[string]struct {
		cfg  pgdoc.M
		want int
		say  string
	}{
		"tenant range":   {network("10.100.0.0/20", "198.51.100.0/24", 300), http.StatusBadRequest, "cidrPool"},
		"public address": {network("10.101.0.0/16", "203.0.113.0/24", 300), http.StatusBadRequest, "203.0.113.2"},
		"VLAN tags":      {network("10.101.0.0/16", "198.51.100.0/24", 150), http.StatusConflict, "reason:overlap"},
	} {
		for _, top := range []pgdoc.M{nil, {"acknowledgeOverlap": true}} {
			if tc.want == http.StatusConflict && top != nil {
				continue
			}
			if _, code, refusal := rig.addPVE(t, pveBody("B", "sg2", b.url, tc.cfg, top)); code != tc.want || !strings.Contains(refusal, tc.say) {
				t.Errorf("%s, answer %v: %d %s, want %d %s", name, top, code, refusal, tc.want, tc.say)
			}
		}
	}
	idB := rig.mustAddPVE(t, pveBody("B", "sg2", b.url, network("10.101.0.0/16", "198.51.100.0/24", 150), pgdoc.M{"acknowledgeOverlap": true}))
	if ev := rig.answered(t, idB, "acknowledgeOverlap"); !strings.Contains(fmt.Sprint(ev.ResourceMetadata["about"]), "VLAN 150 to 249") || ev.Actor.ID != "op-sub" {
		t.Errorf("audit: %+v", ev)
	}
	put := func(cfg pgdoc.M, top string, want int) {
		t.Helper()
		c, _ := json.Marshal(cfg)
		if code, out := rig.do(t, http.MethodPut, "/admin/service/"+idB, `{"config":`+string(c)+top+`}`); code != want {
			t.Errorf("PUT %s%s: %d %v, want %d", c, top, code, out, want)
		}
	}
	put(network("10.101.0.0/16", "198.51.100.0/24", 150), "", http.StatusOK)
	put(network("10.101.0.0/16", "198.51.100.0/24", 140), "", http.StatusConflict)
	put(network("10.101.0.0/16", "198.51.100.0/24", 140), `,"acknowledgeOverlap":true`, http.StatusOK)
	put(network("10.100.0.0/16", "198.51.100.0/24", 140), `,"acknowledgeOverlap":true`, http.StatusBadRequest)
	if doc := rig.stored(t, idB); doc["acknowledgeOverlap"] != nil {
		t.Errorf("the answer is stored: %v", doc)
	}
}

// What a site had before there was a check is a warning in Test connection, with the ASN the cluster really has. A site
// with one Proxmox provider has no such row.
func TestConnectionTestComparesProxmoxProviders(t *testing.T) {
	rig := newAttachRig(t)
	evpn := func(asn int) pgdoc.M {
		return pgdoc.M{"defaultZone": "overlay", "zones": pgdoc.M{"overlay": pgdoc.M{"kind": "evpn", "asn": asn}}, "cidrPool": "10.100.0.0/16"}
	}
	row := func(id, url string, regions pgdoc.M, network pgdoc.M) {
		mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": id, "name": id, "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
			"config": pgdoc.M{"provider": "proxmox", "region": "pve", "regions": regions, "apiUrl": url, "tokenId": "t@pve!t", "network": network},
			"secret": pgdoc.M{"tokenSecret": rig.enc.Encrypt("s")}})
	}
	check := func() string {
		t.Helper()
		_, out := rig.do(t, http.MethodPost, "/admin/service/proxmox/auth?checks=all&externalServiceId=a", `{}`)
		data, _ := out["data"].(map[string]any)
		checks, _ := data["checks"].([]any)
		for _, c := range checks {
			if c := c.(map[string]any); c["id"] == "other-clusters" {
				return fmt.Sprint(c["status"], " ", c["message"])
			}
		}
		return ""
	}
	a := newMemberPVE(t, 65007, "n1=192.0.2.1")
	row("a", a.url, pgdoc.M{"pve": pgdoc.M{}, "old": pgdoc.M{}}, evpn(65000))
	if got := check(); got != "" {
		t.Fatalf("one provider: %s", got)
	}
	// Only the other one's controller differs from its config, and only by its real ASN are the two alike.
	peer := newMemberPVE(t, 65007, "p1=192.0.2.71")
	mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": "peer", "name": "peer", "type": externalservice.TypeCloud, "config": pgdoc.M{"provider": "proxmox", "region": "p", "apiUrl": peer.url, "tokenId": "t@pve!t",
		"network": pgdoc.M{"defaultZone": "overlay", "zones": pgdoc.M{"overlay": pgdoc.M{"kind": "evpn", "asn": 65002}}}}, "secret": pgdoc.M{"tokenSecret": rig.enc.Encrypt("s")}})
	if got := check(); !strings.Contains(got, `has the ASN 65007, like the zone overlay of the provider "peer"`) {
		t.Errorf("an ASN that only the other cluster's controller shows: %s", got)
	}
	peer.hidden.Store(true)
	if got := check(); !strings.HasPrefix(got, "warn ") || !strings.Contains(got, `controllers of the provider "peer" could not be read`) {
		t.Errorf("controllers that cannot be read: %s", got)
	}
	if _, err := rig.db.C("externalService").DeleteByID(t.Context(), "peer"); err != nil {
		t.Fatal(err)
	}
	row("b", newMemberPVE(t, 65007, "n1=192.0.2.1").url, pgdoc.M{"pve": pgdoc.M{}}, evpn(65007))
	got := check()
	for _, want := range []string{"warn ", `already registered as "b"`, `has the region "pve" too`, "several regions (old, pve)", "ASN 65007 in Proxmox, but", "has the ASN 65007, like", "cidrPool 10.100.0.0/16"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in: %s", want, got)
		}
	}
}

// The start of a release that knows locations writes them where they are certain, once, and leaves the rest open.
func TestProviderLocationsAreFilled(t *testing.T) {
	for _, tc := range []struct {
		name    string
		proxmox map[string]string // id → region
		want    map[string]string // row → its location, "" = open
	}{
		{"one Proxmox provider", map[string]string{"a": "sg1"},
			map[string]string{"k8s-all": "", "k8s": "a", "db": "a", "sbx": "a", "store": "a", "store-us": "", "nas": "", "platform-k8s": "a", "platform-db": "a", "named": "x"}},
		{"two, one of the region", map[string]string{"a": "sg1", "b": "sg2"},
			map[string]string{"k8s-all": "", "k8s": "", "db": "a", "sbx": "a", "store": "a", "store-us": "", "nas": "", "platform-k8s": "a", "platform-db": "a", "named": "x"}},
		{"two of the region", map[string]string{"a": "sg1", "b": "sg1"},
			map[string]string{"k8s-all": "", "k8s": "", "db": "", "sbx": "", "store": "", "store-us": "", "nas": "", "platform-k8s": "a", "platform-db": "a", "named": "x"}},
		{"none of the region", map[string]string{"a": "us-east-1", "b": "sg2"},
			map[string]string{"k8s-all": "", "k8s": "", "db": "", "sbx": "", "store": "", "store-us": "", "nas": "", "platform-k8s": "a", "platform-db": "a", "named": "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAttachRig(t)
			row := func(id string, cfg pgdoc.M) {
				mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": id, "name": id, "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": cfg})
			}
			sg1 := pgdoc.M{"sg1": pgdoc.M{}}
			for id, region := range tc.proxmox {
				row(id, pgdoc.M{"provider": "proxmox", "region": region})
			}
			mustInsert(t, rig.db, "platformInstallation", pgdoc.M{"_id": "pi", "serviceId": "a"})
			row("k8s", pgdoc.M{"provider": "kamaji", "region": "sg1", "regions": sg1, "cluster": pgdoc.M{"pveApiUrl": "https://pve"}})
			row("db", pgdoc.M{"provider": "dbaas", "region": "sg1", "regions": sg1})
			row("sbx", pgdoc.M{"provider": "sandbox", "region": "sg1", "regions": sg1, "sandbox": pgdoc.M{"mode": "separate"}})
			row("store", pgdoc.M{"provider": "rustfs", "region": "us-east-1", "regions": sg1})                    // the installer's
			row("store-us", pgdoc.M{"provider": "ceph-s3", "region": "us-east-1"})                                // its signing region is no location
			row("nas", pgdoc.M{"provider": "truenas", "region": "elsewhere", "regions": pgdoc.M{"x": pgdoc.M{}}}) // no word of a location
			row("platform-k8s", pgdoc.M{"provider": "kamaji", "platformInstallationId": "pi", "cluster": pgdoc.M{"pveApiUrl": "https://pve"}})
			row("k8s-all", pgdoc.M{"provider": "kamaji", "region": "sg1", "regions": sg1, "cluster": pgdoc.M{}}) // no address of its own: it serves every one
			row("platform-db", pgdoc.M{"provider": "dbaas", "platformInstallationId": "pi"})
			row("named", pgdoc.M{"provider": "dbaas", "region": "sg1", "regions": sg1, "proxmoxServiceId": "x"})
			row("dns", pgdoc.M{"provider": "powerdns", "regions": sg1})
			written := 0
			for range 2 {
				filled, open, err := rig.esSvc.FillLocations(t.Context(), "r1", nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(open, "k8s-all") {
					t.Error("a Kubernetes provider that serves every Proxmox provider is called open")
				}
				if written > 0 && len(filled) > 0 {
					t.Errorf("the second start wrote %v", filled)
				}
				written += len(filled)
			}
			for id, want := range tc.want {
				es, err := rig.esSvc.Get(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if got, err := rig.esSvc.LocationOf(t.Context(), es); err != nil || got != want {
					t.Errorf("%s belongs to %q (%v), want %q", id, got, err, want)
				}
			}
			if es, _ := rig.esSvc.Get(t.Context(), "platform-k8s"); es.KamajiConfig().Defaults.ProxmoxServiceID != "a" {
				t.Error("the Kubernetes provider of an installation does not name its Proxmox provider")
			}
		})
	}
}

// The locations are written before a second Proxmox provider is stored: after that nobody could tell.
func TestLocationsAreFilledBeforeASecondCluster(t *testing.T) {
	rig := newAttachRig(t)
	a := rig.mustAddPVE(t, pveBody("A", "sg1", newMemberPVE(t, 0, "a1=192.0.2.11").url, nil, nil))
	mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": "k8s", "name": "k8s", "type": externalservice.TypeCloud, "config": pgdoc.M{"provider": "kamaji", "cluster": pgdoc.M{"pveApiUrl": "https://pve"}}})
	b := rig.mustAddPVE(t, pveBody("B", "sg2", newMemberPVE(t, 0, "b1=192.0.2.21").url, nil, nil))
	es, err := rig.esSvc.Get(t.Context(), "k8s")
	if err != nil || es.KamajiConfig().Defaults.ProxmoxServiceID != a {
		t.Fatalf("the Kubernetes provider names %q, want %s (%v)", es.KamajiConfig().Defaults.ProxmoxServiceID, a, err)
	}
	for id, want := range map[string]int{b: http.StatusOK, "k8s": http.StatusBadRequest, "gone": http.StatusBadRequest} {
		body := fmt.Sprintf(`{"name":"db","config":{"provider":"dbaas","proxmoxServiceId":%q}}`, id)
		if code, out := rig.do(t, http.MethodPost, "/admin/service", body); code != want {
			t.Errorf("a database provider in %s: %d %v, want %d", id, code, out, want)
		}
	}
}

// A provider without a region gets the one in effect, so that another default cannot move it, unless something of it
// carries another region.
func TestProxmoxRegionIsFilled(t *testing.T) {
	rig := newAttachRig(t)
	row := func(id string, cfg pgdoc.M) {
		cfg["provider"] = "proxmox"
		mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": id, "name": id, "type": externalservice.TypeCloud, "config": cfg})
	}
	row("plain", pgdoc.M{})
	row("map", pgdoc.M{"regions": pgdoc.M{"sg1": pgdoc.M{}}})
	row("bound", pgdoc.M{})
	row("rows", pgdoc.M{})
	row("set", pgdoc.M{"region": "sg7"})
	mustInsert(t, rig.db, "project", pgdoc.M{"_id": "p1", "services": []any{pgdoc.M{"serviceId": "plain", "region": "r1"}, pgdoc.M{"serviceId": "bound", "region": "before"}}})
	mustInsert(t, rig.db, "cloudResource", pgdoc.M{"serviceId": "rows", "externalId": "101", "type": cloud.TypeServer, "region": "before"})
	mustInsert(t, rig.db, "cloudResource", pgdoc.M{"serviceId": "plain", "externalId": "101", "type": cloud.TypeServer, "region": ""})
	filled, open, err := rig.esSvc.FillRegions(t.Context(), "r1", nil)
	if err != nil || len(filled) != 2 || len(open) != 2 {
		t.Fatalf("filled %v, open %v, %v", filled, open, err)
	}
	if again, _, err := rig.esSvc.FillRegions(t.Context(), "changed", nil); err != nil || len(again) != 0 {
		t.Errorf("another default wrote %v (%v)", again, err)
	}
	for id, want := range map[string]any{"plain": "r1", "map": "sg1", "bound": nil, "rows": nil, "set": "sg7"} {
		if got := rig.stored(t, id)["config"].(map[string]any)["region"]; got != want {
			t.Errorf("%s: region %v, want %v", id, got, want)
		}
	}
	// The operator says what the resources carry, and nothing else.
	for region, want := range map[string]int{"other": http.StatusConflict, "before": http.StatusOK} {
		if code, out := rig.do(t, http.MethodPut, "/admin/service/bound", fmt.Sprintf(`{"config":{"region":%q}}`, region)); code != want {
			t.Errorf("bound to %s: %d %v, want %d", region, code, out, want)
		}
	}
}

// A project with a file server does not get two clusters with one tenant range, in whatever order: the portal opens the
// project's shares to its subnets on both, and on the other one a subnet can be another customer's. What it has stays.
func TestFileServerAndTwoClustersOfOneRange(t *testing.T) {
	rig := newAttachRig(t)
	fake := newMemberPVE(t, 0, "n1=192.0.2.1")
	rig.projectH.SetProxmox(func(es *externalservice.ExternalService) (*pve.Service, error) {
		c, err := pve.New(pve.Config{APIURL: fake.url, TokenID: "t@pve!t", Secret: "s"})
		return &pve.Service{C: c, ServiceID: es.ID, PoolPrefix: "pc-"}, err
	})
	for id, cfg := range map[string]pgdoc.M{
		"a": {"provider": "proxmox", "region": "a", "network": pgdoc.M{"cidrPool": "10.100.0.0/16"}},
		"b": {"provider": "proxmox", "region": "b", "network": pgdoc.M{"cidrPool": "10.100.0.0/16"}},
		"c": {"provider": "proxmox", "region": "c", "network": pgdoc.M{"cidrPool": "10.101.0.0/16"}},
		"d": {"provider": "proxmox", "region": "d", "network": pgdoc.M{"cidrPool": "10.102.0.0/16"}},
		"n": {"provider": "truenas", "region": "a"},
	} {
		mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": id, "name": id, "type": externalservice.TypeCloud, "status": externalservice.StatusPublic, "config": cfg})
	}
	// d was once on the range of c: a network of another project there is still in it.
	mustInsert(t, rig.db, "cloudResource", pgdoc.M{"serviceId": "d", "externalId": "vnet1", "projectId": "other", "type": cloud.TypeNetwork, "data": pgdoc.M{"network": pgdoc.M{"cidr": "10.101.7.0/24"}}})
	for i, tc := range []struct{ has, last, want string }{
		{"a n", "b", "refused"}, {"b n", "a", "refused"}, {"a b", "n", "refused"},
		{"a b", "c", "attached"}, {"a", "b", "attached"}, {"a", "n", "attached"}, {"a n", "c", "attached"}, {"a c", "n", "attached"},
		{"c n", "d", "refused"}, {"a n", "d", "attached"},
		{"a b n", "b", "already_attached"}, {"a b n", "c", "attached"},
	} {
		id := fmt.Sprintf("p%d", i)
		rig.project(t, id, "o1", project.StatusEnabled, strings.Fields(tc.has)...)
		es, err := rig.esSvc.Get(t.Context(), tc.last)
		if err != nil {
			t.Fatal(err)
		}
		before := fake.writes.Load()
		got, err := rig.projectH.AttachByOperator(t.Context(), id, es)
		if err != nil {
			got = "refused"
			if !strings.Contains(err.Error(), "file server") || fake.writes.Load() != before || rig.load(t, id).HasService(tc.last) {
				t.Errorf("%s on %s: %v, %d writes", tc.last, tc.has, err, fake.writes.Load()-before)
			}
		}
		if got != tc.want {
			t.Errorf("a project on %s gets %s: %s (%v), want %s", tc.has, tc.last, got, err, tc.want)
		}
	}

	// The operator reads why, on the project's page and in the result of a bulk attach.
	rig.project(t, "why", "o1", project.StatusEnabled, "a", "n")
	if code, out := rig.do(t, http.MethodPost, "/admin/project/why/external-service/b", ""); code != http.StatusConflict || !strings.Contains(fmt.Sprint(out["errors"]), "file server") || !strings.Contains(fmt.Sprint(out["errors"]), "reason:shared_tenant_range") {
		t.Errorf("the attach by hand: %d %v", code, out)
	}
	run := rig.start(t, "b", `{"scope":{"mode":"projects","projectIds":["why"]}}`)
	rig.drain(t)
	if v := rig.view(t, "b", run); v.Counts.Failed != 1 || v.Counts.ByCode[providerattach.CodeSharedRange] != 1 {
		t.Errorf("the bulk attach: %+v", v.Counts)
	}
	if rig.load(t, "why").HasService("b") {
		t.Error("the project was attached")
	}

	// The first bootstrap stores the binding of b and then fails to read it back: the file server that comes next is
	// compared with what is stored.
	for _, id := range []string{"c", "d"} {
		if _, err := rig.db.C("externalService").SetByID(t.Context(), id, pgdoc.M{"config.attachToNewProjects": false}, nil); err != nil {
			t.Fatal(err)
		}
	}
	bound := 0
	rig.projectH.SetAfterBindForTest(func(context.Context, string) error {
		if bound++; bound == 2 {
			return fmt.Errorf("the database did not answer")
		}
		return nil
	})
	defer rig.projectH.SetAfterBindForTest(nil)
	rig.project(t, "new", "o1", project.StatusEnabled)
	if err := rig.projectH.EnableAndBootstrap(t.Context(), rig.load(t, "new")); err != nil {
		t.Fatal(err)
	}
	if p := rig.load(t, "new"); !p.HasService("a") || !p.HasService("b") || p.HasService("n") || !strings.Contains(p.ProvisionFailures["n"].Message, "file server") {
		t.Errorf("a new project: %v, failures %v", p.ServiceIDs(), p.ProvisionFailures)
	}
}

// The callers that take the first provider of a kind get the same one at every read, whichever row was written last.
func TestProvidersAreListedInAFixedOrder(t *testing.T) {
	rig := newAttachRig(t)
	for _, id := range []string{"3", "1", "2"} {
		mustInsert(t, rig.db, "externalService", pgdoc.M{"_id": id, "name": map[string]string{"1": "same", "2": "same", "3": "a"}[id], "type": externalservice.TypeCloud, "config": pgdoc.M{}})
	}
	for _, touched := range []string{"1", "3", "2"} {
		if _, err := rig.db.C("externalService").SetByID(t.Context(), touched, pgdoc.M{"status": externalservice.StatusPublic}, nil); err != nil {
			t.Fatal(err)
		}
		list, err := rig.esSvc.ListByType(t.Context(), externalservice.TypeCloud)
		if err != nil || len(list) != 3 || list[0].ID+list[1].ID+list[2].ID != "312" {
			t.Fatalf("after a write of %s: %+v %v", touched, list, err)
		}
	}
}
