//go:build integration

package integration

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/syncjob"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/internal/platformlife"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// sdnSite is a one-node Proxmox (pve1) as far as a tenant's network needs it: the simple zone pcm0, the platform's
// vnet plat140 in the VLAN zone lan, tenant vnets with one subnet each, and what the apply guard reads.
type sdnSite struct {
	mu         sync.Mutex
	vnets      []map[string]any            // tenants' and the platform's
	subnets    map[string][]map[string]any // by vnet
	leg        bool                        // plat140 has a leg that was added by hand
	stale      bool                        // the node has not loaded the running SDN configuration
	unreadable bool                        // the node's networks answer 500
	staged     bool                        // somebody changed plat140 in Proxmox and did not apply it
	task       string                      // how an apply task ends, "" = OK; "?" = the question answers 500
	onWrite    func(write string)          // called before a write is answered, with the lock held
	writes     []string                    // every write under /cluster/sdn
	vms        []any                       // /cluster/resources
}

func (s *sdnSite) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
}

// taken answers the SDN writes since the last call.
func (s *sdnSite) taken() (w []string) {
	s.set(func() { w, s.writes = s.writes, nil })
	return w
}

func (s *sdnSite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = r.ParseForm()
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	write := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	if sdn, ok := strings.CutPrefix(path, "/cluster/sdn"); ok && r.Method != http.MethodGet {
		s.writes = append(s.writes, r.Method+" "+sdn)
		if s.onWrite != nil {
			s.onWrite(r.Method + " " + sdn)
		}
		p := strings.Split(sdn, "/")
		switch {
		case r.Method == http.MethodPut && sdn == "":
			write("UPID:pve1:00000001:00000001:00000001:reloadnetworkall::t@pve!x:")
			return
		case r.Method == http.MethodPost && sdn == "/vnets":
			s.vnets = append(s.vnets, map[string]any{"vnet": r.Form.Get("vnet"), "zone": r.Form.Get("zone"), "alias": r.Form.Get("alias")})
		case r.Method == http.MethodPost: // /vnets/{vnet}/subnets
			s.subnets[p[2]] = append(s.subnets[p[2]], map[string]any{"subnet": strings.ReplaceAll("pcm0-"+r.Form.Get("subnet"), "/", "-"),
				"cidr": r.Form.Get("subnet"), "gateway": r.Form.Get("gateway"), "snat": r.Form.Get("snat") == "1"})
		case r.Method == http.MethodDelete && len(p) == 3:
			s.vnets = slices.DeleteFunc(s.vnets, func(v map[string]any) bool { return v["vnet"] == p[2] })
		case r.Method == http.MethodDelete:
			s.subnets[p[2]] = slices.DeleteFunc(s.subnets[p[2]], func(v map[string]any) bool { return v["subnet"] == p[4] })
		case r.Method == http.MethodPut:
			for _, sub := range s.subnets[p[2]] {
				if sub["subnet"] == p[4] {
					sub["snat"] = r.Form.Get("snat") == "1"
				}
			}
		}
		write(nil)
		return
	}
	switch {
	case r.Method != http.MethodGet: // the cluster firewall's rules
		write(nil)
	case path == "/nodes":
		write([]any{map[string]any{"node": "pve1", "status": "online"}})
	case path == "/cluster/resources":
		write(s.vms)
	case path == "/nodes/pve1/network" && s.unreadable:
		w.WriteHeader(http.StatusInternalServerError)
	case path == "/nodes/pve1/sdn/zones/lan/content":
		row := map[string]any{"vnet": "plat140", "status": "available"}
		if s.leg {
			row = map[string]any{"vnet": "plat140", "status": "error", "statusmsg": "error plat140"}
		}
		if s.stale {
			row = map[string]any{"vnet": "plat140", "status": "pending", "statusmsg": "local sdn network configuration is too old, please reload"}
		}
		write([]any{row})
	case strings.HasPrefix(path, "/nodes/pve1/tasks/") && s.task == "?":
		w.WriteHeader(http.StatusInternalServerError)
	case strings.HasPrefix(path, "/nodes/pve1/tasks/"):
		write(map[string]any{"status": "stopped", "exitstatus": cmp.Or(s.task, "OK")})
	case path == "/nodes/pve1/firewall/options":
		write(map[string]any{"nftables": 1})
	case path == "/cluster/firewall/options":
		write(map[string]any{"enable": 1})
	case path == "/cluster/sdn/zones":
		write([]any{map[string]any{"zone": "pcm0", "type": "simple"}, map[string]any{"zone": "lan", "type": "vlan"}})
	case path == "/cluster/sdn/vnets" && s.staged && r.Form.Get("pending") == "1":
		write(append([]map[string]any{{"vnet": "plat140", "zone": "lan", "tag": 140, "state": "changed", "pending": map[string]any{"tag": 141}}}, s.vnets[1:]...))
	case path == "/cluster/sdn/vnets":
		write(s.vnets)
	case strings.HasSuffix(path, "/subnets"):
		out := []any{}
		for _, sub := range s.subnets[strings.Split(path, "/")[4]] {
			row := map[string]any{"subnet": sub["subnet"], "cidr": sub["cidr"], "gateway": sub["gateway"], "snat": 0}
			if sub["snat"] == true {
				row["snat"] = 1
			}
			out = append(out, row)
		}
		write(out)
	case strings.HasPrefix(path, "/pools/"):
		write(map[string]any{"members": []any{}})
	default:
		write([]any{})
	}
}

// #1167 end to end over real PostgreSQL and a fake Proxmox: while a node holds a leg on the platform bridge that was
// added by hand, every tenant network change answers the same 409 without a name of the site, and stages nothing; the
// services sync says so once to the operator; and all of it ends by itself when the leg is taken over.
func TestNetworkChangesPauseWhileALegIsHandMade(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	site := &sdnSite{vnets: []map[string]any{{"vnet": "plat140", "zone": "lan"}}, subnets: map[string][]map[string]any{}}
	srv := httptest.NewServer(site)
	t.Cleanup(srv.Close)
	const sub = "owner-sub"
	mustInsert(t, db, "users", pgdoc.M{"sub": sub, "email": "o@example.org"})
	mustInsert(t, db, "organization", pgdoc.M{"_id": "o1", "name": "o", "billingProfileId": "bp1"})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": "o1", "sub": sub, "roles": []string{"OWNER"}})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "pve", "name": "site one", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "proxmox", "apiUrl": srv.URL, "region": "r1", "poolPrefix": "pc-", "regions": pgdoc.M{"r1": pgdoc.M{}},
			"network": pgdoc.M{"cidrPool": "10.100.0.0/16", "defaultZone": "pcm0", "zones": pgdoc.M{"pcm0": pgdoc.M{"kind": "simple", "dhcp": false}}}}})
	for _, id := range []string{"p1", "p2", "p3"} {
		mustInsert(t, db, "project", pgdoc.M{"_id": id, "name": id, "status": "ENABLED", "organizationId": "o1",
			"memberships": []pgdoc.M{{"sub": sub, "role": project.RoleOwner}},
			"services":    []any{pgdoc.M{"serviceId": "pve", "provider": "proxmox", "region": "r1", "pool": "pc-" + id}}})
	}

	ps, err := pve.NewService(pve.Config{APIURL: srv.URL, TokenID: "portal@pve!t", Secret: "key"}, "pve", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	// The platform is another provider's, on the same cluster: the changes below are all made through the provider "pve".
	// Its row names no provider kind, so the sync below passes it by.
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "pve-2", "name": "site one again", "type": externalservice.TypeCloud,
		"config": pgdoc.M{"network": pgdoc.M{"zones": pgdoc.M{"pcm0": pgdoc.M{"kind": "simple"}}}}})
	installations := platformlife.NewStore(db, textcrypt.New("k"))
	if err := installations.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if err := installations.Create(ctx, &platformlife.Installation{Name: "lab", ServiceID: "pve-2",
		Spec: platformlife.Spec{Network: platformlife.Network{Bridge: "plat140"}}}); err != nil {
		t.Fatal(err)
	}
	ps.LegBridges = installations.LegBridges
	pveFor := func(*externalservice.ExternalService) (*pve.Service, error) { return ps, nil }
	esSvc := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k"))
	auditSvc := audit.NewService(audit.NewRepo(db), slog.Default())
	orgRepo, billingRepo, users, rows := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db), cloud.NewRepo(db)
	h := project.NewHandler(project.NewService(project.NewRepo(db), orgRepo, billingRepo, users, nil), project.NewPolicy(org.NewPolicy(orgRepo)),
		org.NewService(orgRepo, billingRepo, nil), users, auditSvc, billingRepo, rows, esSvc, nil, nil, "r1")
	h.SetProxmox(pveFor)
	h.SetSDNLock(lock.New(db))
	h.SetPublicIPs(project.NewPublicIPRepo(db))
	router := chi.NewRouter()
	h.Routes(router)
	call := func(ctx context.Context, method, path string, body any) (int, string, map[string]any) {
		t.Helper()
		b, _ := json.Marshal(body)
		req := httptest.NewRequest(method, "/project/p1/cloud"+path, bytes.NewReader(b))
		req = req.WithContext(httpx.WithRC(ctx, &httpx.RequestContext{Sub: sub}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var out struct {
			Data map[string]any `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, w.Body.String(), out.Data
	}
	create := func(ctx context.Context, name string) (int, string, map[string]any) {
		return call(ctx, http.MethodPost, "", map[string]any{"type": "NETWORK", "serviceId": "pve", "data": map[string]any{"name": name}})
	}
	applies := func(w []string) (n int) {
		for _, s := range w {
			if s == "PUT " {
				n++
			}
		}
		return n
	}

	// The site as it should be: a network, and a client that goes away while it is applied changes nothing about it.
	gone, cancel := context.WithCancel(ctx)
	site.set(func() {
		site.onWrite = func(w string) {
			if w == "PUT " {
				cancel()
			}
		}
	})
	code, body, netRow := create(gone, "web")
	if code != http.StatusOK || applies(site.taken()) != 1 {
		t.Fatalf("create whose client left during the apply: %d %s", code, body)
	}
	site.set(func() { site.onWrite = nil })
	rowID, _ := netRow["id"].(string)
	action := func(name string, data map[string]any) (int, string, map[string]any) {
		return call(ctx, http.MethodPost, "/"+rowID+"/action", map[string]any{"action": name, "data": data})
	}
	row, err := rows.FindByServiceIDAndExternalID(ctx, "pve", site.vnets[1]["vnet"].(string))
	if err != nil || row == nil {
		t.Fatalf("no row for the network: %v", err)
	}
	cidr, _ := row.Data["network"].(map[string]any)["cidr"].(string)

	// SET_SNAT to what the subnet has reloads no node; to the other value it does, once.
	for _, tc := range []struct{ snat, applied bool }{{true, false}, {false, true}, {false, false}, {true, true}} {
		if code, body, _ := action("SET_SNAT", map[string]any{"cidr": cidr, "snat": tc.snat}); code != http.StatusOK {
			t.Fatalf("SET_SNAT %v: %d %s", tc.snat, code, body)
		}
		if w := site.taken(); (applies(w) == 1) != tc.applied || !tc.applied && len(w) != 0 {
			t.Fatalf("SET_SNAT %v wrote %v", tc.snat, w)
		}
	}
	if code, body, _ := action("ADD_SUBNET", map[string]any{"cidr": "10.100.9.0/24"}); code != http.StatusOK || applies(site.taken()) != 1 {
		t.Fatalf("ADD_SUBNET: %d %s", code, body)
	}

	// The leg appears after the create's own check: no apply, and what the create staged goes again.
	site.set(func() {
		site.onWrite = func(w string) {
			if w == "POST /vnets" {
				site.leg = true
			}
		}
	})
	code, body, _ = create(ctx, "late")
	if w := site.taken(); code != http.StatusConflict || applies(w) != 0 || len(site.vnets) != 2 {
		t.Fatalf("a leg found by the apply itself: %d %s, writes %v, vnets %v", code, body, w, site.vnets)
	}
	site.set(func() { site.onWrite = nil })

	// An apply whose task failed had committed the new vnet, so its removal is applied too. One of unknown end may still
	// reload the nodes: no second apply runs into it.
	site.set(func() { site.leg = false })
	for end, want := range map[string]int{"reload failed": 2, "?": 1} {
		site.set(func() { site.task = end })
		code, body, _ = create(ctx, "failed")
		if w := site.taken(); code < 500 || applies(w) != want || len(site.vnets) != 2 {
			t.Errorf("an apply that ends %q: %d %s, writes %v, vnets %v, want %d applies", end, code, body, w, site.vnets, want)
		}
	}
	site.set(func() { site.task = "" })

	// Somebody's staged edit of the platform vnet is not a customer's to commit, and staging nothing is all that happens.
	site.set(func() { site.staged = true })
	code, body, _ = create(ctx, "second")
	if w := site.taken(); code != http.StatusConflict || len(w) != 0 || strings.Contains(body, "plat140") {
		t.Errorf("create over a staged edit: %d %s, writes %v", code, body, w)
	}
	site.set(func() { site.leg, site.staged = true, false })

	// Paused: every caller, the same answer, nothing staged.
	for name, do := range map[string]func() (int, string, map[string]any){
		"create":     func() (int, string, map[string]any) { return create(ctx, "second") },
		"delete":     func() (int, string, map[string]any) { return call(ctx, http.MethodDelete, "/"+rowID, nil) },
		"ADD_SUBNET": func() (int, string, map[string]any) { return action("ADD_SUBNET", map[string]any{}) },
		"REMOVE_SUBNET": func() (int, string, map[string]any) {
			return action("REMOVE_SUBNET", map[string]any{"cidr": "10.100.9.0/24"})
		},
		"SET_SNAT": func() (int, string, map[string]any) {
			return action("SET_SNAT", map[string]any{"cidr": cidr, "snat": false})
		},
	} {
		code, body, _ := do()
		if code != http.StatusConflict || !strings.Contains(body, "Network changes are paused on this site until its operator finishes a repair. Try again after that.") {
			t.Errorf("%s while paused: %d %s", name, code, body)
		}
		if strings.Contains(body, "pve1") || strings.Contains(body, "plat140") {
			t.Errorf("%s names the site to a tenant: %s", name, body)
		}
		if w := site.taken(); len(w) != 0 {
			t.Errorf("%s while paused wrote %v", name, w)
		}
	}
	// A project's teardown stops before its first network, and one without networks is not held up. p3's network has no
	// row: the teardown finds it in Proxmox, and does not wait for the row to go.
	site.set(func() {
		site.vnets = append(site.vnets, map[string]any{"vnet": "vp3", "zone": "pcm0", "alias": "st:p3:x"})
	})
	if err := h.TeardownProject(ctx, "p3"); err == nil {
		t.Error("the teardown of a project with a network went through")
	}
	if err := h.TeardownProject(ctx, "p2"); err != nil {
		t.Errorf("the teardown of a project without networks: %v", err)
	}
	if w := site.taken(); len(w) != 0 {
		t.Errorf("a teardown while paused wrote %v", w)
	}
	site.set(func() { site.leg = false })
	if err := h.TeardownProject(ctx, "p3"); err != nil || applies(site.taken()) != 1 || len(site.vnets) != 2 {
		t.Errorf("the teardown after the repair: %v, vnets %v", err, site.vnets)
	}

	// The services sync, pass by pass.
	var logged bytes.Buffer
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	sdnLock := lock.New(db)
	job := syncjob.New(project.NewRepo(db), esSvc, rows, slog.New(slog.NewTextHandler(&logged, nil))).WithSDNLock(sdnLock).
		WithProxmoxFactory(pveFor).WithAudit(auditSvc).WithNow(func() time.Time { return now })
	pass := func(change func()) externalservice.PVENetworkChanges {
		t.Helper()
		site.set(change)
		now = now.Add(15 * time.Minute)
		if _, err := job.Run(ctx); err != nil {
			t.Fatal(err)
		}
		es, err := esSvc.Get(ctx, "pve")
		if err != nil {
			t.Fatal(err)
		}
		st, _ := es.PVENetworkChanges()
		return st
	}
	said := func(paused, resumed int) {
		t.Helper()
		evs := auditRows(t, db, audit.Filter{Action: "NETWORK_CHANGES_PAUSED"}, paused)
		if paused > 0 && (evs[0].ResourceID != "pve" || evs[0].Outcome != audit.OutcomeFailure || !strings.Contains(evs[0].ErrorMessage, "pve1")) {
			t.Errorf("audit row %+v", evs[0])
		}
		auditRows(t, db, audit.Filter{Action: "NETWORK_CHANGES_RESUMED"}, resumed)
		if n := strings.Count(logged.String(), "alert=network_changes_paused"); n != paused {
			t.Errorf("%d alert lines, want %d", n, paused)
		}
	}
	if st := pass(func() { site.leg = false }); !st.OK || !st.At.Equal(now) {
		t.Fatalf("a good site: %+v", st)
	}
	said(0, 0)
	// A change in progress holds the lock, and the node has not loaded it yet: no news, and no operator is called.
	good, start := now, sdnLock.Now(ctx)
	if ok, err := sdnLock.Lock(ctx, project.SDNApplyLockName, project.SDNApplyMaxFor, start); err != nil || !ok {
		t.Fatalf("take the lock of a change: %v %v", ok, err)
	}
	if st := pass(func() { site.stale = true }); !st.OK || !st.At.Equal(good) {
		t.Fatalf("a sync during a network change: %+v", st)
	}
	said(0, 0)
	if err := sdnLock.Unlock(ctx, project.SDNApplyLockName, 0, start, sdnLock.Now(ctx)); err != nil {
		t.Fatal(err)
	}
	if st := pass(func() { site.leg, site.stale = true, false }); st.OK || !strings.Contains(st.Reason, `"error plat140" on node pve1`) || !strings.Contains(st.Reason, "node leg command") {
		t.Fatalf("a hand-made leg: %+v", st)
	}
	said(1, 0)
	pass(func() {})
	said(1, 0)
	if st := pass(func() { site.leg, site.unreadable = false, true }); st.OK || !strings.Contains(st.Reason, "node pve1 could not be read") {
		t.Fatalf("an unreadable node: %+v", st)
	}
	said(2, 0)
	if st := pass(func() { site.unreadable = false }); !st.OK || st.Reason != "" {
		t.Fatalf("after the repair: %+v", st)
	}
	said(2, 1)
	pass(func() {})
	said(2, 1)
	if w := site.taken(); len(w) != 0 {
		t.Errorf("the sync wrote %v", w)
	}

	// Repaired: the next change goes through.
	if code, body, _ := call(ctx, http.MethodDelete, "/"+rowID, nil); code != http.StatusAccepted || applies(site.taken()) != 1 || len(site.vnets) != 1 {
		t.Errorf("delete after the repair: %d %s, vnets %v", code, body, site.vnets)
	}
}

// tenantWorkers is a management cluster as far as kamaji.Service.Workers reads it: one worker.
type tenantWorkers struct {
	kamaji.K8sAPI
	status, reason string
	since          time.Time
	hangs          bool // it answers nothing until the caller gives up
}

func (k *tenantWorkers) ListCRsAllNamespaces(ctx context.Context, _, _, _, _ string) ([]map[string]any, error) {
	if k.hangs {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return []map[string]any{{"metadata": map[string]any{"name": "pc-c-a-workers-pve1-x"}, "status": map[string]any{"nodeRef": map[string]any{"name": "pc-c-a-workers-pve1-x"},
		"conditions": []any{map[string]any{"type": "NodeReady", "status": k.status, "reason": k.reason, "lastTransitionTime": k.since.Format(time.RFC3339)}}}}}, nil
}

// A leg that the guard does not see is lost at an apply (#1167): the worker of a tenant cluster stops reporting, and the
// state sync says so once, keeps saying it on the provider, and says when the worker is back. Without an apply it asks
// nobody. A second Kubernetes provider whose management cluster hangs hides nothing.
func TestLostTenantPathIsSaidAfterAnApply(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	site := &sdnSite{subnets: map[string][]map[string]any{}, vms: []any{map[string]any{"type": "qemu", "vmid": 101, "name": "pc-c-a-workers-pve1-x", "node": "pve1", "status": "running"}}}
	srv := httptest.NewServer(site)
	t.Cleanup(srv.Close)
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "pve", "name": "site one", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "proxmox", "apiUrl": srv.URL, "region": "r1", "regions": pgdoc.M{"r1": pgdoc.M{}}}})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "k8s", "name": "k8s", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "kamaji", "region": "r1"}})
	hanging := &tenantWorkers{}
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "k8s-off", "name": "a second one", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "kamaji", "region": "r1"}})
	esSvc := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k"))
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	ps, err := pve.NewService(pve.Config{APIURL: srv.URL, TokenID: "portal@pve!t", Secret: "key"}, "pve", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	ps.Applying = func(ctx context.Context) { // as cmd/api
		if err := esSvc.NotePVENetworkApply(ctx, "pve", now); err != nil {
			t.Error(err)
		}
	}
	kube := &tenantWorkers{status: "True", reason: "NodeReady", since: now.Add(-time.Hour)}
	asked := 0
	var logged bytes.Buffer
	job := syncjob.New(project.NewRepo(db), esSvc, cloud.NewRepo(db), slog.New(slog.NewTextHandler(&logged, nil))).
		WithProxmoxFactory(func(*externalservice.ExternalService) (*pve.Service, error) { return ps, nil }).
		WithKamajiFactory(func(es *externalservice.ExternalService) (*kamaji.Service, error) {
			asked++
			if es.ID == "k8s-off" {
				return kamaji.NewWithAPI(hanging, es.KamajiConfig(), es.ID), nil
			}
			return kamaji.NewWithAPI(kube, es.KamajiConfig(), es.ID), nil
		}).WithAudit(audit.NewService(audit.NewRepo(db), slog.Default())).WithNow(func() time.Time { return now })
	look := func(after time.Duration) externalservice.PVETenantPath {
		t.Helper()
		now = now.Add(after)
		if _, err := job.RunPVEState(ctx); err != nil {
			t.Fatal(err)
		}
		es, err := esSvc.Get(ctx, "pve")
		if err != nil {
			t.Fatal(err)
		}
		return es.PVETenantPath()
	}
	said := func(lost, restored int) {
		t.Helper()
		evs := auditRows(t, db, audit.Filter{Action: "TENANT_PATH_LOST"}, lost)
		if lost > 0 && (evs[0].ResourceID != "pve" || !strings.Contains(evs[0].ErrorMessage, "node pve1")) {
			t.Errorf("audit row %+v", evs[0])
		}
		auditRows(t, db, audit.Filter{Action: "TENANT_PATH_RESTORED"}, restored)
		if n := strings.Count(logged.String(), "alert=tenant_path_lost"); n != lost {
			t.Errorf("%d alert lines, want %d", n, lost)
		}
	}
	apply := func() {
		t.Helper()
		if err := ps.ApplyAndWait(ctx); err != nil {
			t.Fatal(err)
		}
	}

	if st := look(time.Minute); !st.At.IsZero() || asked != 0 {
		t.Fatalf("no apply yet: %+v, %d looks", st, asked)
	}
	apply()
	if st := look(15 * time.Second); !st.OK || !st.At.Equal(now) {
		t.Fatalf("a path that works: %+v", st)
	}
	said(0, 0)
	kube.status, kube.reason, kube.since = "Unknown", "NodeReadyUnknown", now.Add(35*time.Second)
	hanging.hangs = true
	if st := look(time.Minute); st.OK || !slices.Equal(st.Nodes, []string{"pve1"}) || !strings.Contains(st.Reason, "node leg command") || !strings.Contains(st.Reason, "2026-12-24 10:01 UTC") {
		t.Fatalf("the worker went silent: %+v", st)
	}
	said(1, 0)
	hanging.hangs = false
	// The operator stops the worker's server and starts it again, long after the apply.
	server := site.vms[0].(map[string]any)
	for _, status := range []string{"stopped", "running"} {
		site.set(func() { server["status"] = status })
		if st := look(20 * time.Minute); st.OK {
			t.Fatalf("the server is %s and its worker silent: %+v", status, st)
		}
	}
	said(1, 0)
	// The operator disables the Kubernetes providers: their clusters go on running, so nothing says that the path is back.
	status := func(v string) {
		t.Helper()
		for _, id := range []string{"k8s", "k8s-off"} {
			if _, err := db.C("externalService").SetFields(ctx, pgdoc.M{"_id": id}, pgdoc.M{"status": v}, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	status(string(externalservice.StatusDisabled))
	if st := look(time.Minute); st.OK || !slices.Equal(st.Nodes, []string{"pve1"}) {
		t.Fatalf("with the Kubernetes providers disabled: %+v", st)
	}
	status(string(externalservice.StatusPublic))
	said(1, 0)
	apply()
	if st := look(3 * time.Hour); st.OK || !strings.Contains(st.Reason, "2026-12-24 10:01 UTC") {
		t.Fatalf("hours and an apply later: %+v", st)
	}
	said(1, 0)
	kube.status, kube.reason, kube.since = "True", "NodeReady", now
	if st := look(time.Minute); !st.OK || len(st.Nodes) != 0 || st.Reason != "" {
		t.Fatalf("after the repair: %+v", st)
	}
	said(1, 1)
	asked = 0
	if look(time.Minute); asked != 0 {
		t.Error("it still looks hours after the last apply")
	}
	// Applies in a row count from the first of them, at most a window back, and one on its own from itself.
	for _, step := range []struct{ after, back time.Duration }{{0, 0}, {9 * time.Minute, 9 * time.Minute}, {9 * time.Minute, externalservice.PVENetworkWindow}, {time.Hour, 0}} {
		now = now.Add(step.after)
		apply()
		es, err := esSvc.Get(ctx, "pve")
		if err != nil {
			t.Fatal(err)
		}
		if a := es.PVENetworkApplied(); !a.Since.Equal(now.Add(-step.back)) || !a.At.Equal(now) {
			t.Errorf("%s after the apply before: %+v, want since %s before", step.after, a, step.back)
		}
	}
}
