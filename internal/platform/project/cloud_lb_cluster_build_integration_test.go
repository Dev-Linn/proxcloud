//go:build integration

package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/lbgw"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// lbBuildWire is the pair's wire fake on a cluster that has no appliance yet: two nodes, a template on shared storage,
// the public bridge vmbr1 and the vnet v1 of a simple zone without DHCP. A clone makes the VM, which is a guest of the
// pair's fake from then on; what an apply asks of a guest is the pair fake's to answer.
type lbBuildWire struct {
	*pairWire
	vm      sync.Mutex
	vms     map[string]*lbBuiltVM
	refuse  string // while set, every clone is refused with it
	booting bool   // while set, a VM that is made has no guest agent yet
	clones  int
	lags    bool // while set, the list does not show a VM that was made
	imageGb int  // the disk of the template
	// listsImage: the list states the template's disk too, and not only its config.
	listsImage bool
	// cloning, while set, runs as a clone is asked for, before the VM is there.
	cloning func()
	// destroyed, while set, runs once a VM is gone, before its delete is answered.
	destroyed func()
	workers   []string // the node of each worker of cluster c1
	asleep    int      // how many of workers, from the first on, are stopped
	down      string   // a node that is offline
	keep      int      // how many deletes of a VM are refused from now on
	taken     bool     // while set, a VM whose delete is refused is a tenant's server afterwards: the number changed hands
	gpus      []any    // the PCI mappings the token sees
}

type lbBuiltVM struct {
	node, pool string
	cfg        map[string]string
	sets       map[string][]string
}

func newLBBuildWire(t *testing.T) *lbBuildWire {
	f := &lbBuildWire{pairWire: newPairWire(t, ""), vms: map[string]*lbBuiltVM{}, workers: []string{"n1", "n1"}, imageGb: 4}
	clear(f.guests)
	return f
}

func (f *lbBuildWire) refuseClones(why string) {
	f.vm.Lock()
	defer f.vm.Unlock()
	f.refuse = why
}

// built is the VMs there are, by id.
func (f *lbBuildWire) built() map[string]lbBuiltVM {
	f.vm.Lock()
	defer f.vm.Unlock()
	out := map[string]lbBuiltVM{}
	for id, vm := range f.vms {
		out[id] = lbBuiltVM{node: vm.node, pool: vm.pool, cfg: maps.Clone(vm.cfg)}
	}
	return out
}

func (f *lbBuildWire) nodeStatus(node string) string {
	if node == f.down {
		return "offline"
	}
	return "online"
}

func (f *lbBuildWire) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	say := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"data": v}) }
	fail := func(msg string) {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "errors": map[string]string{"error": msg}})
	}
	path := strings.TrimPrefix(r.URL.Path, "/api2/json")
	f.vm.Lock()
	defer f.vm.Unlock()
	if cloning := f.cloning; cloning != nil && strings.HasSuffix(path, "/9000/clone") {
		f.vm.Unlock()
		cloning()
		f.vm.Lock()
	}
	switch path {
	case "/cluster/resources":
		switch r.Form.Get("type") {
		case "node":
			say([]any{map[string]any{"type": "node", "node": "n1", "status": f.nodeStatus("n1")}, map[string]any{"type": "node", "node": "n2", "status": f.nodeStatus("n2")}})
		case "storage":
			row := func(node string) map[string]any {
				return map[string]any{"type": "storage", "storage": "shared", "node": node, "status": "available", "shared": 1,
					"disk": 0, "maxdisk": int64(1) << 40, "content": "images", "plugintype": "nfs"}
			}
			say([]any{row("n1"), row("n2")})
		default:
			image := map[string]any{"id": "qemu/9000", "type": "qemu", "vmid": 9000, "node": "n1", "pool": "templates", "name": "debian", "template": 1, "status": "stopped"}
			if f.listsImage {
				image["maxdisk"] = int64(f.imageGb) << 30
			}
			rows := []any{image}
			for i, node := range f.workers {
				status := "running"
				if i < f.asleep {
					status = "stopped"
				}
				rows = append(rows, map[string]any{"id": fmt.Sprintf("qemu/%d", 201+i), "type": "qemu", "vmid": 201 + i, "node": node, "pool": "pc-p1", "name": fmt.Sprintf("c1-w%d", i),
					"status": status, "tags": "proxcloud;pc-k8s-c1", "maxcpu": 2, "maxmem": int64(8) << 30})
			}
			for id, vm := range f.vms {
				if f.lags {
					break
				}
				f.mu.Lock()
				status := map[bool]string{true: "stopped", false: "running"}[f.guests[id].stopped]
				f.mu.Unlock()
				n, _ := strconv.Atoi(id)
				rows = append(rows, map[string]any{"id": "qemu/" + id, "type": "qemu", "vmid": n, "node": vm.node, "pool": vm.pool, "name": vm.cfg["name"],
					"status": status, "tags": vm.cfg["tags"], "maxcpu": 1, "maxmem": int64(1) << 30})
			}
			say(rows)
		}
		return
	case "/cluster/nextid":
		if id := r.Form.Get("vmid"); id != "" {
			if f.vms[id] != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"errors": map[string]string{"vmid": "VM " + id + " already exists"}})
				return
			}
			say(id)
			return
		}
		id := 301
		for f.vms[strconv.Itoa(id)] != nil {
			id++
		}
		say(strconv.Itoa(id))
		return
	case "/nodes":
		node := func(n string) map[string]any {
			return map[string]any{"node": n, "status": f.nodeStatus(n), "maxcpu": 16, "maxmem": int64(64) << 30, "mem": int64(1) << 30}
		}
		say([]any{node("n1"), node("n2")})
		return
	case "/storage":
		say([]any{map[string]any{"storage": "shared", "type": "nfs", "shared": 1, "content": "images"}})
		return
	case "/cluster/status":
		say([]any{map[string]any{"type": "node", "name": "n1", "ip": "192.0.2.1"}, map[string]any{"type": "node", "name": "n2", "ip": "192.0.2.2"}})
		return
	case "/nodes/n1/network", "/nodes/n2/network":
		say([]any{map[string]any{"iface": "vmbr0", "type": "bridge", "address": "192.0.2." + path[len("/nodes/n"):][:1], "cidr": "192.0.2." + path[len("/nodes/n"):][:1] + "/24", "gateway": "192.0.2.254"},
			map[string]any{"iface": "vmbr1", "type": "bridge"}})
		return
	case "/cluster/sdn/zones":
		say([]any{map[string]any{"zone": "z1", "type": "simple"}})
		return
	case "/cluster/sdn/vnets":
		say([]any{map[string]any{"vnet": "v1", "zone": "z1"}})
		return
	case "/cluster/sdn/vnets/v1/subnets":
		say([]any{map[string]any{"subnet": "z1-10.0.0.0-24", "cidr": "10.0.0.0/24", "gateway": "10.0.0.1", "vnet": "v1", "zone": "z1"}})
		return
	case "/cluster/replication", "/cluster/firewall/ipset", "/cluster/ha/resources":
		say([]any{})
		return
	case "/cluster/mapping/pci":
		say(append([]any{}, f.gpus...))
		return
	case "/pools/pc-p1":
		say(map[string]any{"poolid": "pc-p1", "members": []any{}})
		return
	case "/nodes/n1/qemu/9000/config":
		say(map[string]any{"name": "debian", "template": 1, "scsi0": fmt.Sprintf("shared:base-9000-disk-0,size=%dG", f.imageGb), "net0": "virtio=BC:24:11:AA:AA:AA,bridge=vmbr0"})
		return
	case "/nodes/n1/qemu/9000/clone":
		if f.refuse != "" {
			fail(f.refuse)
			return
		}
		id, node := r.PostForm.Get("newid"), r.PostForm.Get("target")
		if node == "" {
			node = "n1"
		}
		f.clones++
		f.vms[id] = &lbBuiltVM{node: node, pool: r.PostForm.Get("pool"), sets: map[string][]string{},
			cfg: map[string]string{"name": r.PostForm.Get("name"), "scsi0": fmt.Sprintf("shared:vm-%s-disk-0,size=%dG", id, f.imageGb), "net0": "virtio=BC:24:11:AA:AA:AA,bridge=vmbr0"}}
		f.mu.Lock()
		f.guests[id] = &lbGuest{stopped: true, agentDown: f.booting, packages: "installed", haproxy: true} // fresh from its image: no keepalived, no role
		f.mu.Unlock()
		say("UPID:n1:00000001:00000002:00000003:qmclone:9000:t@pve:")
		return
	}
	p := strings.Split(strings.TrimPrefix(path, "/nodes/"), "/") // n, qemu, vmid, ...
	if len(p) < 3 || p[1] != "qemu" || f.vms[p[2]] == nil {
		f.pairWire.ServeHTTP(w, r)
		return
	}
	id, vm, rest := p[2], f.vms[p[2]], strings.Join(p[3:], "/")
	if vm.node != p[0] {
		f.t.Errorf("%s %s: VM %s is on %s", r.Method, path, id, vm.node)
	}
	upid := func(kind string) string {
		return "UPID:" + p[0] + ":00000001:00000002:00000003:" + kind + ":" + id + ":t@pve:"
	}
	set, inSet := strings.CutPrefix(rest, "firewall/ipset")
	switch {
	case r.Method == http.MethodGet && rest == "config":
		cfg := map[string]any{}
		for k, v := range vm.cfg {
			if nic, ok := strings.CutPrefix(k, "net"); ok { // PVE gives a NIC its address
				v = strings.Replace(v, "virtio,", fmt.Sprintf("virtio=bc:24:11:00:0%s:%s,", nic, id[1:]), 1)
			}
			cfg[k] = v
		}
		say(cfg)
	case (r.Method == http.MethodPost || r.Method == http.MethodPut) && rest == "config":
		for k := range r.PostForm {
			if k != "delete" && k != "digest" {
				vm.cfg[k] = r.PostForm.Get(k)
			}
		}
		say(upid("qmconfig"))
	case r.Method == http.MethodPut && rest == "resize":
		vm.cfg["scsi0"] = "shared:vm-" + id + "-disk-0,size=" + r.PostForm.Get("size")
		say(upid("resize"))
	case r.Method == http.MethodPost && (rest == "status/stop" || rest == "status/shutdown"):
		f.mu.Lock()
		f.guests[id].stopped = true
		f.mu.Unlock()
		say(upid("qmstop"))
	case r.Method == http.MethodDelete && rest == "" && f.keep > 0:
		f.keep--
		if f.taken {
			vm.cfg["name"], vm.cfg["tags"] = "web-1", "proxcloud"
			f.lags = true // the list shows the new server some seconds later
			time.AfterFunc(3*time.Second, func() {
				f.vm.Lock()
				defer f.vm.Unlock()
				f.lags = false
			})
		}
		fail("the storage is busy")
	case r.Method == http.MethodDelete && rest == "":
		delete(f.vms, id)
		f.mu.Lock()
		delete(f.guests, id)
		delete(f.rules, id)
		f.mu.Unlock()
		if destroyed := f.destroyed; destroyed != nil {
			f.vm.Unlock()
			destroyed()
			f.vm.Lock()
		}
		say(upid("qmdestroy"))
	case rest == "firewall/options":
		say(map[string]any{})
	case rest == "snapshot" || rest == "firewall/aliases":
		say([]any{})
	case inSet && set == "" && r.Method == http.MethodGet:
		out := []any{}
		for name := range vm.sets {
			out = append(out, map[string]any{"name": name})
		}
		say(out)
	case inSet && set == "" && r.Method == http.MethodPost:
		vm.sets[r.PostForm.Get("name")] = nil
		say(nil)
	case inSet:
		name, cidr, _ := strings.Cut(strings.TrimPrefix(set, "/"), "/")
		if _, there := vm.sets[name]; !there {
			fail("no such ipset '" + name + "'")
			return
		}
		switch {
		case r.Method == http.MethodGet:
			out := []any{}
			for _, c := range vm.sets[name] {
				out = append(out, map[string]any{"cidr": c})
			}
			say(out)
		case r.Method == http.MethodPost:
			vm.sets[name] = append(vm.sets[name], strings.TrimSuffix(r.PostForm.Get("cidr"), "/32"))
			say(nil)
		case cidr == "":
			delete(vm.sets, name)
			say(nil)
		default:
			vm.sets[name] = slices.DeleteFunc(vm.sets[name], func(c string) bool { return c == strings.TrimSuffix(cidr, "/32") })
			say(nil)
		}
	default:
		f.pairWire.ServeHTTP(w, r)
	}
}

// lbBuildSite is a portal with one project, one cluster of it without a balancer, and the Proxmox fake it builds on.
type lbBuildSite struct {
	t     *testing.T
	h     *Handler
	db    *pgdoc.DB
	f     *lbBuildWire
	ps    *pve.Service
	cred  lbgw.Credential
	nodes []lbgw.Node
	ext   string
	boom  atomic.Bool // while set, the next step that needs Proxmox panics
}

// newLBBuildSite wires the portal's parts as cmd/api does. servers is the project's server quota, and network how
// the cluster's credential names its network.
func newLBBuildSite(t *testing.T, servers int, network string) *lbBuildSite {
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
	t.Cleanup(func() { db.Close(ctx) })
	s := &lbBuildSite{t: t, db: db, f: newLBBuildWire(t), ext: lbClusterExternalID("c1")}
	srv := httptest.NewServer(s.f)
	t.Cleanup(srv.Close)
	if s.ps, err = pve.NewService(pve.Config{APIURL: srv.URL, TokenID: "t", Secret: "s"}, "svc", "pc-"); err != nil {
		t.Fatal(err)
	}
	for coll, docs := range map[string][]pgdoc.M{
		"externalService": {
			{"_id": "svc", "type": "CLOUD", "config": pgdoc.M{"provider": "proxmox", "lbImage": "debian", "templates": pgdoc.M{"debian": pgdoc.M{"vmid": 9000, "node": "n1"}},
				"network": pgdoc.M{"publicNetworks": []any{
					pgdoc.M{"id": "vmbr1", "cidr": "203.0.113.0/24", "gateway": "203.0.113.1", "ranges": []any{"203.0.113.10-203.0.113.20"}}}}}},
			{"_id": "k8s", "type": "CLOUD", "config": pgdoc.M{"provider": "kamaji", "cluster": pgdoc.M{"loadBalancer": pgdoc.M{"publicNetworkId": "vmbr1", "flavorId": "lb-small"}}}},
		},
		"project": {{"_id": "p1", "name": "p1", "status": StatusEnabled, "services": []any{}, "quota": pgdoc.M{"servers": servers, "floatingIps": 5}}},
	} {
		for _, d := range docs {
			if _, err := db.C(coll).InsertOne(ctx, d); err != nil {
				t.Fatal(err)
			}
		}
	}
	flavors := pveflavor.New(db)
	if err := flavors.Save(ctx, &pveflavor.Flavor{Slug: "lb-small", Name: "lb-small", VCPUs: 1, RAMMb: 1024, DiskGb: 10, Active: true}); err != nil {
		t.Fatal(err)
	}
	store := lbgw.NewStore(db)
	h := &Handler{svc: NewService(NewRepo(db), nil, nil, nil, nil), cloud: cloud.NewRepo(db), sdnLock: lock.New(db),
		esSvc: externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k")), pveFlavors: flavors, lbGW: store, audit: audit.NewService(audit.NewRepo(db), nil),
		pveFor: func(*externalservice.ExternalService) (*pve.Service, error) {
			if s.boom.Load() {
				panic("a fault of the test")
			}
			return s.ps, nil
		}}
	h.SetPublicIPs(NewPublicIPRepo(db))
	h.SetPVEReservations(NewPVEReservationRepo(db))
	s.h = h
	net, err := h.cloud.Insert(ctx, &cloud.CloudResource{ExternalID: "net-1", ServiceID: "svc", ProjectID: "p1", Type: cloud.TypeNetwork,
		Data: map[string]any{"network": map[string]any{"id": "net-1", "name": "workers", "vnet": "v1", "zone": "z1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if network == "" {
		network = net.ID
	}
	s.cred = lbgw.Credential{ID: "c1", ProjectID: "p1", ComputeServiceID: "svc", KubernetesServiceID: "k8s", NetworkID: network, Vnet: "v1"}
	if _, _, err := store.MintCredential(ctx, s.cred); err != nil {
		t.Fatal(err)
	}
	vnet := externalservice.PVEPublicNetwork{ID: "v1", CIDR: "10.0.0.0/24", Gateway: "10.0.0.1", Ranges: []string{"10.0.0.2-10.0.0.254"}}
	reserved, err := h.publicIPs.Reserve(ctx, "svc", "p1", kamajiReservation("c1"), vnet, kamajiWorkerAddrs+kamajiLBAddrs)
	if err != nil {
		t.Fatal(err)
	}
	s.nodes = []lbgw.Node{{Name: "w1", Address: reserved[0]}, {Name: "w2", Address: reserved[1]}}
	return s
}

func (s *lbBuildSite) row() *loadBalancer {
	s.t.Helper()
	cr, err := s.h.cloud.FindByServiceIDAndExternalID(context.Background(), "svc", s.ext)
	if err != nil {
		s.t.Fatal(err)
	}
	if cr == nil {
		return nil
	}
	lb, err := lbOfRow(cr)
	if err != nil {
		s.t.Fatal(err)
	}
	return lb
}

// put is the controller's call with the Services named by uids, each a TCP port of its own.
func (s *lbBuildSite) put(uids ...string) []lbgw.ServiceStatus {
	s.t.Helper()
	var services []lbgw.Service
	for i, uid := range uids {
		services = append(services, lbgw.Service{UID: uid, Namespace: "default", Name: uid, ExternalTrafficPolicy: "Cluster",
			Ports: []lbgw.Port{{Protocol: "TCP", Port: 80 + i, NodePort: 30080 + i}}})
	}
	ans, err := s.h.LBClusterState(context.Background(), &s.cred, services, s.nodes, nil, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	return ans.Services
}

// until sends the state as the controller does while the portal builds, over and over, until done says so.
func (s *lbBuildSite) until(what string, uids []string, done func([]lbgw.ServiceStatus) bool) []lbgw.ServiceStatus {
	s.t.Helper()
	var ans []lbgw.ServiceStatus
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if ans = s.put(uids...); done(ans) {
			return ans
		}
	}
	raw, _ := json.Marshal(s.row())
	s.t.Fatalf("%s: %+v\nrow %s\n%s", what, ans, raw, strings.Join(s.f.log, "\n"))
	return nil
}

// quiet waits until no pass of the cluster's balancer runs.
func (s *lbBuildSite) quiet() {
	s.t.Helper()
	release, ok, err := s.h.sdnLock.Hold(context.Background(), "lbc-c1", lbcLease, 30*time.Second)
	if err != nil || !ok {
		s.t.Fatalf("a pass still runs: %v", err)
	}
	release()
}

// aged lets the next pass build again after a build that failed, as lbClusterBuildRetry does.
func (s *lbBuildSite) aged() {
	s.t.Helper()
	es, err := s.h.esSvc.Get(context.Background(), "svc")
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.h.lbEdit(context.Background(), es, s.ext, func(lb *loadBalancer) {
		lb.Cluster.BuildFailedAt = time.Now().Add(-lbClusterBuildRetry).UTC().Format(time.RFC3339)
	}); err != nil {
		s.t.Fatal(err)
	}
}

func (s *lbBuildSite) reservations() int {
	s.t.Helper()
	var rows []PVEReservation
	if err := s.h.pveReservations.col.Find(context.Background(), pgdoc.M{}, &rows); err != nil {
		s.t.Fatal(err)
	}
	return len(rows)
}

// audited waits for n events of the builds of the cluster's appliances (they are written in the background), and checks
// that each names the platform as the one who acted, and the balancer, the project and the cluster it acted for.
func (s *lbBuildSite) audited(n int) (out []audit.AuditEvent) {
	s.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		out = nil
		if err := s.db.C("auditEvent").Find(context.Background(), pgdoc.M{"action": "CLOUD_RESOURCE_CREATE"}, &out); err != nil {
			s.t.Fatal(err)
		}
		if len(out) >= n || time.Now().After(deadline) {
			break
		}
	}
	if len(out) != n {
		s.t.Fatalf("%d audit events of builds, want %d: %+v", len(out), n, out)
	}
	for _, ev := range out {
		if ev.Actor == nil || ev.Actor.Type != audit.ActorSystem || ev.Actor.ID != "system" || ev.RequestInterface != audit.InterfaceSystemJob || ev.EventContext != audit.ContextProject ||
			ev.ResourceType != audit.ResourceLoadBalancer || ev.ResourceID != s.ext || ev.ResourceDisplayName != "k8s-"+s.ext[len("lb-"):] || ev.ProjectID != "p1" || ev.ResourceMetadata["clusterId"] != "c1" {
			s.t.Fatalf("the event of a build: %+v", ev)
		}
	}
	return out
}

func lbAllReady(ans []lbgw.ServiceStatus) bool {
	return len(ans) > 0 && !slices.ContainsFunc(ans, func(s lbgw.ServiceStatus) bool { return s.State != lbgw.StateReady || s.Address == "" })
}

// lbLogs collects what the portal logs until the test ends.
func lbLogs(t *testing.T) func() string {
	var mu sync.Mutex
	var buf bytes.Buffer
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), nil)))
	t.Cleanup(func() { slog.SetDefault(was) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

// A cluster's balancer from its first Service to its release, with nothing built before: the portal builds both
// appliances with no user behind the request, plugs them, gives the Service its address and answers "ready" (issue
// #1195: the build of the platform's own servers read the name of a user there was none of, and the API ended with
// it). The two modes a cluster's controller runs in differ here in how the credential names the network: a cluster made
// with the controller names it as its create did, by the row's id too; one enabled later by the external id.
func TestLBClusterBuildsItsPair(t *testing.T) {
	for mode, network := range map[string]string{"default": "", "class-only": "net-1"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := newLBBuildSite(t, 2, network)
			if ans := s.put("web"); ans[0].State != lbgw.StateBuilding || ans[0].Message != "" {
				t.Fatalf("the first answer: %+v", ans)
			}
			ans := s.until("the first Service", []string{"web"}, lbAllReady)
			web := ans[0].Address
			lb := s.row()
			vms := s.f.built()
			if len(lb.Appliances) != 2 || lb.Status != lbStatusActive || len(vms) != 2 || s.f.clones != 2 || !slices.Equal(lb.VIPs, []string{web}) {
				t.Fatalf("the pair: %s %q %+v, VMs %+v", lb.Status, lb.StatusMessage, lb.Appliances, vms)
			}
			// Both on the workers' node, which is the fuller one: a simple zone's traffic stays on its node.
			if lb.Appliances[0].Node != "n1" || lb.Appliances[1].Node != "n1" {
				t.Fatalf("a pair on a simple zone away from its workers: %+v", lb.Appliances)
			}
			for _, a := range lb.Appliances {
				vm := vms[a.ServerID]
				if vm.pool != "pc-p1" || vm.cfg["name"] != "lb-k8s-"+lb.ID || pve.LBOfTags(vm.cfg["tags"]) != lb.ID || a.State != lbAppUp ||
					!strings.Contains(vm.cfg["net0"], "bridge=v1") || !strings.Contains(vm.cfg["net1"], "bridge=vmbr1") || !strings.Contains(vm.cfg["ipconfig0"], "ip="+a.PrivateIP+"/24,gw=10.0.0.1") {
					t.Fatalf("appliance %+v is VM %+v", a, vm)
				}
				row, err := s.h.cloud.FindByServiceIDAndExternalID(ctx, "svc", a.ServerID)
				if err != nil || row == nil || row.ProjectID != "p1" || row.Type != cloud.TypeServer || row.Data["server"].(map[string]any)["loadBalancerId"] != lb.ID {
					t.Fatalf("the row of appliance %s: %+v %v", a.ServerID, row, err)
				}
			}
			if n := s.reservations(); n != 0 {
				t.Fatalf("%d quota reservations after the builds", n)
			}
			// The audit log has each of them, with the platform as the actor (#1195).
			built := map[any]bool{}
			for _, ev := range s.audited(2) {
				built[ev.ResourceMetadata["serverId"]] = ev.Outcome == audit.OutcomeSuccess
			}
			if !built[lb.Appliances[0].ServerID] || !built[lb.Appliances[1].ServerID] {
				t.Fatalf("the audited appliances %v, the pair %+v", built, lb.Appliances)
			}
			if fips, err := s.h.cloud.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeFloatingIP); err != nil || len(fips) != 1 {
				t.Fatalf("the address's row: %d %v", len(fips), err)
			}

			// What the appliances were given: the Service's listener on its address, to the workers' node port.
			s.f.mu.Lock()
			config := s.f.files[len(s.f.files)-1]
			s.f.mu.Unlock()
			if !strings.Contains(config, "bind "+web+":80") || !strings.Contains(config, s.nodes[0].Address+":30080 check") || !strings.Contains(config, s.nodes[1].Address+":30080 check") {
				t.Fatalf("the config:\n%s", config)
			}

			// A second Service, on an address of its own; the first one keeps its address.
			ans = s.until("the second Service", []string{"web", "api"}, lbAllReady)
			if ans[0].Address != web || ans[1].Address == web || len(s.row().Appliances) != 2 || s.f.clones != 2 {
				t.Fatalf("two Services: %+v", ans)
			}
			// The first Service goes, and its address with it.
			s.until("a Service that goes", []string{"api"}, func(ans []lbgw.ServiceStatus) bool {
				lb := s.row()
				held, err := s.h.publicIPs.ForServer(ctx, "svc", LBAddressOwner(lb.ID))
				return err == nil && lbAllReady(ans) && len(held) == 1 && held[0].IP == ans[0].Address && lb.Status == lbStatusActive
			})

			// The cluster goes: no VM, no row, no address, no state.
			s.quiet()
			if err := s.h.LBReleaseCluster(ctx, "svc", "p1", "c1"); err != nil {
				t.Fatal(err)
			}
			if vms := s.f.built(); len(vms) != 0 || s.row() != nil {
				t.Fatalf("after the release: VMs %+v, row %+v", vms, s.row())
			}
			for _, owner := range []string{LBAddressOwner(lb.ID), "301", "302"} {
				if held, err := s.h.publicIPs.ForServer(ctx, "svc", owner); err != nil || len(held) != 0 {
					t.Fatalf("%s still holds %+v %v", owner, held, err)
				}
			}
			rows, err := s.h.cloud.FindAllByProjectID(ctx, "p1")
			if err != nil || len(rows) != 1 || rows[0].Type != cloud.TypeNetwork {
				t.Fatalf("rows after the release: %+v %v", rows, err)
			}
			if st, err := s.h.lbGW.State(ctx, "c1"); err != nil || st != nil {
				t.Fatalf("state after the release: %+v %v", st, err)
			}
		})
	}
}

// A build that fails: the Service's Event says so and what happens next, never the backend's words, the operator's log
// has them, and the build's quota is free at once. The next build that works ends all of it. The row stands as the
// crash of v0.16.0 left it on a site, in BUILD since long ago with no appliance: while the new appliances boot it does
// not read ERROR "did not become ready" for the age of the row.
func TestLBClusterBuildThatFails(t *testing.T) {
	ctx := context.Background()
	logs := lbLogs(t)
	s := newLBBuildSite(t, 2, "net-1")
	id := s.ext[len("lb-"):]
	old := time.Now().Add(-48 * time.Hour).UTC()
	row := &cloud.CloudResource{ExternalID: s.ext, ServiceID: "svc", ProjectID: "p1", Type: cloud.TypeLoadBalancer, CreatedAt: &old}
	if err := setLBRow(row, &loadBalancer{ID: id, Name: "k8s-" + id, Status: lbStatusBuild, NetworkID: "v1", NetworkRef: "net-1", PublicNetworkID: "vmbr1",
		HA: true, FlavorID: "lb-small", Cluster: &lbCluster{ID: "c1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.cloud.Insert(ctx, row); err != nil {
		t.Fatal(err)
	}

	s.f.refuseClones("storage 'shared' is not online on 192.0.2.1")
	failed := func(ans []lbgw.ServiceStatus) (string, bool) {
		i := slices.IndexFunc(ans[0].Events, func(e lbgw.Event) bool { return e.Reason == lbgw.ReasonBalancerNotReady })
		if i < 0 || ans[0].State != lbgw.StateBuilding || ans[0].Events[i].Type != "Warning" {
			return "", false
		}
		return ans[0].Events[i].Message, true
	}
	ans := s.until("the build that fails", []string{"web"}, func(ans []lbgw.ServiceStatus) bool { _, ok := failed(ans); return ok })
	const says = "The cluster's load balancer could not be built: its virtual machine could not be made. The portal tries again every 5 minutes. If this stays, ask your operator."
	if msg, _ := failed(ans); msg != says {
		t.Fatalf("the Event: %q", msg)
	}
	s.quiet()
	if lb := s.row(); lb.Status != lbStatusError || lb.StatusMessage != says {
		t.Fatalf("the row: %s %q", lb.Status, lb.StatusMessage)
	}
	if n := s.reservations(); n != 0 {
		t.Fatalf("%d quota reservations after a build that failed", n)
	}
	if out := logs(); !strings.Contains(out, "an appliance could not be built") || !strings.Contains(out, "storage 'shared' is not online") {
		t.Fatalf("the operator's log does not say why:\n%s", out)
	}
	// One event for the reason, however often the build is tried again: the backend's words are the operator's alone.
	s.aged()
	s.until("the second try", []string{"web"}, func([]lbgw.ServiceStatus) bool {
		at, _ := time.Parse(time.RFC3339, s.row().Cluster.BuildFailedAt)
		return time.Since(at) < lbClusterBuildRetry/2
	})
	s.quiet()
	if ev := s.audited(1)[0]; ev.Outcome != audit.OutcomeFailure || ev.ErrorMessage != "its virtual machine could not be made" || !strings.Contains(ev.InternalReason, "storage 'shared' is not online") {
		t.Fatalf("the audit event of a build that failed: %+v", ev)
	}

	s.f.refuseClones("")
	s.f.vm.Lock()
	s.f.booting = true
	s.f.vm.Unlock()
	s.aged()
	ans = s.until("the next build", []string{"web"}, func([]lbgw.ServiceStatus) bool {
		lb := s.row()
		return len(lb.Appliances) == 2 && lb.Appliances[1].Reason == "it is booting"
	})
	if _, still := failed(ans); still {
		t.Fatalf("the Event outlived the failure: %+v", ans)
	}
	if lb := s.row(); lb.Status != lbStatusBuild || lb.StatusMessage != "" || lb.Cluster.BuildFault != "" {
		t.Fatalf("the row while the appliances boot: %s %q", lb.Status, lb.StatusMessage)
	}
	for _, a := range s.row().Appliances {
		s.f.set(a.ServerID, func(g *lbGuest) { g.agentDown = false })
	}
	s.until("the Service after a build that failed", []string{"web"}, lbAllReady)
}

// The provider names an image the site does not have: the Event says so in plain words, and the operator's log has the
// image's name and what to do. A catalog that cannot be read is not taken for one without the image.
func TestLBClusterImageMissing(t *testing.T) {
	ctx := context.Background()
	logs := lbLogs(t)
	s := newLBBuildSite(t, 2, "net-1")
	if _, err := s.db.C("externalService").SetByID(ctx, "svc", pgdoc.M{"config.lbImage": "debian-12"}, nil); err != nil {
		t.Fatal(err)
	}
	ans := s.until("the build that fails", []string{"web"}, func(ans []lbgw.ServiceStatus) bool { return len(ans[0].Events) > 0 })
	const says = "The cluster's load balancer could not be built: The image that load balancers run on is missing on this site, and only your operator can add it. " +
		"The portal tries again every 5 minutes. If this stays, ask your operator."
	if e := ans[0].Events[0]; e.Reason != lbgw.ReasonBalancerNotReady || e.Message != says {
		t.Fatalf("the Event: %+v", e)
	}
	s.quiet()
	if out := logs(); !strings.Contains(out, "The image a load balancer runs on, debian-12, is not in this site's image catalog.") || !strings.Contains(out, "lbImage") {
		t.Fatalf("the operator's log does not name the image:\n%s", out)
	}

	es, _ := s.site()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer down.Close()
	ps, err := pve.NewService(pve.Config{APIURL: down.URL, TokenID: "t", Secret: "s"}, "svc", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	if herr := lbImageErr(ctx, ps, es); herr.Status != http.StatusServiceUnavailable || herr.Cause == nil {
		t.Fatalf("a catalog that cannot be read: %+v, cause %v", herr, herr.Cause)
	}
}

// Proxmox leaves the mappings a token has no right on out of its answer, without an error: every create of a GPU server
// answered "No capacity available", which sent the operator looking for a free card.
func TestGPUCreateWithoutVisibleMappings(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 5, "net-1")
	s.f.workers = nil
	if err := s.h.pveFlavors.Save(ctx, &pveflavor.Flavor{Slug: "gpu-2", Name: "gpu-2", VCPUs: 1, RAMMb: 1024, DiskGb: 10, GPUModel: "nvidia-a6000", GPUCount: 2, Active: true}); err != nil {
		t.Fatal(err)
	}
	es, proj := s.site()
	es.Config["gpus"] = map[string]any{"gpu1": map[string]any{"alias": "nvidia-a6000"}, "gpu2": map[string]any{"alias": "nvidia-a6000"}}
	create := func() *httpx.HTTPError {
		t.Helper()
		_, _, _, err := s.h.pvePlanServer(ctx, nil, proj, es, map[string]any{"name": "one", "flavorId": "gpu-2", "imageId": "debian", "networkIds": []any{"net-1"}}, nil)
		var herr *httpx.HTTPError
		if !errors.As(err, &herr) || herr.Status != http.StatusConflict {
			t.Fatalf("got %v, want a 409", err)
		}
		return herr
	}
	herr := create()
	if !strings.Contains(herr.Msg, `GPU model "nvidia-a6000" is not set up correctly on this site`) || !strings.Contains(herr.Msg, "Ask your operator") ||
		strings.Contains(herr.Msg, "gpu1") || strings.Contains(herr.Msg, "apping") {
		t.Fatalf("the customer reads %q", herr.Msg)
	}
	if herr.Cause == nil || !strings.Contains(herr.Cause.Error(), "(gpu1, gpu2)") || !strings.Contains(herr.Cause.Error(), "Mapping.Audit and Mapping.Use on /mapping/pci") {
		t.Fatalf("the operator reads %v", herr.Cause)
	}
	// One card is there and the flavor takes two: that is a question of capacity.
	s.f.gpus = []any{map[string]any{"id": "gpu1", "map": []any{"id=10de:2230,node=n1,path=0000:41:00.0"}}}
	if herr := create(); !strings.HasPrefix(herr.Msg, "No capacity available for this flavor") {
		t.Fatalf("with one card of two: %q", herr.Msg)
	}
	if n := s.reservations(); n != 0 {
		t.Fatalf("%d quota reservations after creates that were refused", n)
	}
}

// A project with room for one more server: the first appliance serves alone, and the row says why there is no second.
func TestLBClusterQuotaForOneAppliance(t *testing.T) {
	s := newLBBuildSite(t, 1, "net-1")
	// What an attempt whose process ended left behind does not stand in the way of the next one.
	if _, _, herr := s.h.reservePVEServer(context.Background(), &Project{ID: "p1"}, &externalservice.ExternalService{ID: "svc"}, pveQuotaDemand{Servers: 1}, "", 0, s.ext[len("lb-"):]); herr != nil {
		t.Fatal(herr.Msg)
	}
	ans := s.until("one appliance", []string{"web"}, lbAllReady)
	s.quiet()
	if lb := s.row(); len(lb.Appliances) != 1 || lb.Status != lbStatusDegraded || !strings.Contains(lb.StatusMessage, "The last build failed: Quota exceeded for servers: 1 in use, 1 requested, limit 1.") {
		t.Fatalf("the row: %s %q %+v", lb.Status, lb.StatusMessage, lb.Appliances)
	}
	if len(ans[0].Events) != 0 || s.reservations() != 0 {
		t.Fatalf("a Service that is served: %+v, %d reservations", ans, s.reservations())
	}
}

// quota sets the project's limits.
func (s *lbBuildSite) quota(limits pgdoc.M) {
	s.t.Helper()
	if _, err := s.db.C("project").SetByID(context.Background(), "p1", pgdoc.M{"quota": limits}, nil); err != nil {
		s.t.Fatal(err)
	}
}

// site reads the provider and the project as a request does.
func (s *lbBuildSite) site() (*externalservice.ExternalService, *Project) {
	s.t.Helper()
	es, err := s.h.esSvc.Get(context.Background(), "svc")
	if err != nil {
		s.t.Fatal(err)
	}
	proj, err := s.h.svc.GetProjectByID(context.Background(), "p1")
	if err != nil {
		s.t.Fatal(err)
	}
	return es, proj
}

// While the platform builds an appliance, a replace of the appliances is refused: two builds of one balancer at a time
// would take each other's hold on the quota, and pass it. The row reads ERROR meanwhile, after a build that failed.
func TestLBClusterReplaceWaitsForABuild(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 1, "net-1")
	s.f.refuseClones("no space left")
	s.until("a build that fails", []string{"web"}, func([]lbgw.ServiceStatus) bool { lb := s.row(); return lb != nil && lb.Status == lbStatusError })
	s.quiet()
	s.f.refuseClones("")
	s.aged()

	es, proj := s.site()
	started, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.f.vm.Lock()
	s.f.cloning = func() { once.Do(func() { close(started); <-goOn }) }
	s.f.vm.Unlock()
	s.put("web")
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("no build started")
	}
	cr, err := s.h.cloud.FindByServiceIDAndExternalID(ctx, "svc", s.ext)
	if err != nil {
		t.Fatal(err)
	}
	herr := s.h.pveLBReplace(ctx, nil, es, proj, cr)
	held := s.reservations()
	close(goOn)
	if herr == nil || herr.Status != http.StatusConflict || !strings.Contains(herr.Msg, "is being built") || held != 1 {
		t.Fatalf("a replace during a build: %+v, %d reservations", herr, held)
	}
	s.until("the build goes on", []string{"web"}, lbAllReady)
	s.quiet()
	if n := len(s.f.built()); n != 1 {
		t.Fatalf("%d VMs with a quota of one server", n)
	}

	// With no build at work the replace runs, and holds the platform's own builds back.
	s.quota(pgdoc.M{"servers": 5, "floatingIps": 5})
	started, goOn, once = make(chan struct{}), make(chan struct{}), sync.Once{}
	if cr, err = s.h.cloud.FindByServiceIDAndExternalID(ctx, "svc", s.ext); err != nil {
		t.Fatal(err)
	}
	_, proj = s.site()
	if herr := s.h.pveLBReplace(ctx, nil, es, proj, cr); herr != nil {
		t.Fatal(herr.Msg)
	}
	<-started
	_, _, free, err := s.h.lbBuildLock(ctx, s.ext)
	close(goOn)
	if err != nil || free {
		t.Fatalf("a replace does not hold the builds: %v %v", free, err)
	}
	s.until("the replace", []string{"web"}, func(ans []lbgw.ServiceStatus) bool {
		lb := s.row()
		return lb.Replacing == "" && len(lb.Appliances) == 2 && lbAllReady(ans)
	})
	if vms := s.f.built(); len(vms) != 2 || s.f.clones != 3 || s.reservations() != 0 {
		t.Fatalf("after the replace: VMs %+v, %d clones, %d reservations", vms, s.f.clones, s.reservations())
	}
}

// A balancer is not destroyed while a replace clones: the clone has no tag yet, so it would be missed, and the quota it
// holds given back while it is being made. The cluster's release says so and is run again; it ends all of it then.
func TestLBClusterReleaseWaitsForAReplace(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 2, "net-1")
	s.until("the pair", []string{"web"}, func(ans []lbgw.ServiceStatus) bool { return lbAllReady(ans) && len(s.row().Appliances) == 2 })
	s.quiet()
	started, goOn := make(chan struct{}), make(chan struct{})
	var once, end sync.Once
	defer end.Do(func() { close(goOn) })
	s.f.vm.Lock()
	s.f.cloning = func() { once.Do(func() { close(started); <-goOn }) }
	s.f.vm.Unlock()
	es, proj := s.site()
	before, err := s.h.cloud.FindByServiceIDAndExternalID(ctx, "svc", s.ext)
	if err != nil {
		t.Fatal(err)
	}
	if herr := s.h.pveLBReplace(ctx, nil, es, proj, before); herr != nil {
		t.Fatal(herr.Msg)
	}
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("no build started")
	}
	for what, destroy := range map[string]func() error{
		"the cluster's release":                      func() error { return s.h.LBReleaseCluster(ctx, "svc", "p1", "c1") },
		"a delete that read the row before its mark": func() error { return s.h.pveDeleteLoadBalancer(ctx, es, proj, before) },
	} {
		if err := destroy(); err == nil || !strings.Contains(err.Error(), "is being built") || s.reservations() != 1 || len(s.f.built()) != 1 {
			t.Errorf("%s during a replace: %v, %d reservations, VMs %+v", what, err, s.reservations(), s.f.built())
		}
	}
	end.Do(func() { close(goOn) })
	deadline := time.Now().Add(60 * time.Second)
	for err = s.h.LBReleaseCluster(ctx, "svc", "p1", "c1"); err != nil && time.Now().Before(deadline); err = s.h.LBReleaseCluster(ctx, "svc", "p1", "c1") {
		time.Sleep(200 * time.Millisecond)
	}
	if vms := s.f.built(); err != nil || len(vms) != 0 || s.reservations() != 0 || s.row() != nil {
		t.Fatalf("the release after the replace: %v, VMs %+v, %d reservations, row %+v", err, vms, s.reservations(), s.row())
	}
}

// A process that stops after an appliance's VM is whole and before the balancer's row names it leaves a server that
// takes the project's only slot. The next build removes it first, so the cluster gets its balancer.
func TestLBClusterBuildAfterAStop(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 1, "net-1")
	s.f.refuseClones("not yet")
	s.until("the row", []string{"web"}, func([]lbgw.ServiceStatus) bool { lb := s.row(); return lb != nil && lb.Status == lbStatusError })
	s.quiet()
	s.f.refuseClones("")
	es, proj := s.site()
	left, err := s.h.lbBuildAppliance(ctx, nil, proj, es, s.ps, s.row()) // and nothing records it
	if err != nil {
		t.Fatal(err)
	}
	s.aged()
	s.until("the build after the stop", []string{"web"}, lbAllReady)
	s.quiet()
	lb, vms := s.row(), s.f.built()
	if len(lb.Appliances) != 1 || len(vms) != 1 || s.f.clones != 2 {
		t.Fatalf("left was %s; row %+v, VMs %+v, %d clones", left.ServerID, lb.Appliances, vms, s.f.clones)
	}
	if servers, err := s.h.cloud.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeServer); err != nil || len(servers) != 1 {
		t.Fatalf("SERVER rows: %d %v", len(servers), err)
	}
}

// A process that stops after a Service's address is allocated and before the row says so leaves an address that is
// counted and billed. The next pass gives it to the Service; one that no Service needs goes back to the pool.
func TestLBClusterAddressAfterAStop(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 2, "net-1")
	s.f.refuseClones("not yet") // the addresses need no appliance
	s.put()
	s.quiet()
	owner := LBAddressOwner(s.ext[len("lb-"):])
	es, proj := s.site()
	pn := pveAllowedPublicNetwork(es, proj, "vmbr1")
	var left []string
	for range 2 {
		ip, err := s.h.publicIPs.Allocate(ctx, "svc", "p1", owner, publicNIC, *pn)
		if err != nil {
			t.Fatal(err)
		}
		left = append(left, ip.IP)
	}
	s.until("the address", []string{"web"}, func(ans []lbgw.ServiceStatus) bool { return ans[0].Address != "" })
	s.quiet()
	held, err := s.h.publicIPs.ForServer(ctx, "svc", owner)
	if err != nil || len(held) != 1 || !slices.Contains(left, held[0].IP) || s.row().Cluster.Services[0].VIP != held[0].IP {
		t.Fatalf("the balancer holds %+v (%v), its Services are %+v", held, err, s.row().Cluster.Services)
	}
	if fips, err := s.h.cloud.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeFloatingIP); err != nil || len(fips) != 1 {
		t.Fatalf("%d address rows are billed for one Service (%v)", len(fips), err)
	}
}

// The disk of an appliance counts in the quota from its build on, also while Proxmox does not list it yet (this fake
// never does): the second appliance does not pass a limit the first one has filled. An image larger than the flavor's
// disk counts as large as it is.
func TestLBClusterDiskQuota(t *testing.T) {
	for name, c := range map[string]struct {
		imageGb, minDiskGb, limit int
		says                      string
	}{
		"the flavor's disk":         {4, 4, 10, "10 in use, 10 requested, limit 10."},
		"a larger minimum":          {4, 20, 30, "20 in use, 20 requested, limit 30."},
		"a larger image, unsaid":    {20, 0, 30, "20 in use, 20 requested, limit 30."},
		"a larger image, said less": {20, 5, 30, "20 in use, 20 requested, limit 30."},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s := newLBBuildSite(t, 5, "net-1")
			if _, err := s.db.Pool.Exec(ctx, `UPDATE "externalService" SET doc = jsonb_set(doc, '{config,templates,debian,minDiskGb}', $1::text::jsonb) WHERE id = 'svc'`, strconv.Itoa(c.minDiskGb)); err != nil {
				t.Fatal(err)
			}
			s.f.imageGb = c.imageGb
			s.quota(pgdoc.M{"diskGb": c.limit, "floatingIps": 5})
			s.until("one appliance", []string{"web"}, lbAllReady)
			s.quiet()
			if vols, err := s.h.cloud.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeVolume); err != nil || len(vols) != 0 {
				t.Fatalf("the case needs a disk without a row: %d %v", len(vols), err)
			}
			if lb := s.row(); len(lb.Appliances) != 1 || !strings.Contains(lb.StatusMessage, "Quota exceeded for diskGb: "+c.says) {
				t.Fatalf("the row: %s %q %+v", lb.Status, lb.StatusMessage, lb.Appliances)
			}
		})
	}
}

// workers says where the cluster's workers are, how many of them, from the first on, are stopped, and which node is
// offline.
func (s *lbBuildSite) workers(down string, asleep int, nodes ...string) {
	s.f.vm.Lock()
	defer s.f.vm.Unlock()
	s.f.workers, s.f.asleep, s.f.down = nodes, asleep, down
}

// On a simple zone the pair goes where the workers that run are. With none there is no right node: the build is
// refused, and the Service says why.
func TestLBClusterPairGoesToItsWorkers(t *testing.T) {
	s := newLBBuildSite(t, 5, "net-1")
	s.workers("n2", 1, "n1", "n2") // one is stopped, the other one's node is offline
	s.until("no worker that is up", []string{"web"}, func(ans []lbgw.ServiceStatus) bool {
		return slices.ContainsFunc(ans[0].Events, func(e lbgw.Event) bool { return strings.Contains(e.Message, "The cluster has no worker that is up") })
	})
	s.quiet()
	if n := len(s.f.built()); n != 0 {
		t.Fatalf("%d appliances with no worker to reach", n)
	}
	s.workers("", 2, "n1", "n1", "n2") // two that are stopped do not outweigh the one that runs
	s.aged()
	s.until("the pair", []string{"web"}, func(ans []lbgw.ServiceStatus) bool { return lbAllReady(ans) && len(s.row().Appliances) == 2 })
	for _, a := range s.row().Appliances {
		if a.Node != "n2" {
			t.Fatalf("appliance %s is on %s, the only worker that runs is on n2", a.ServerID, a.Node)
		}
	}
}

// onInsert makes the database refuse, or delay, the inserts into table that when matches, until the test undoes it.
func (s *lbBuildSite) onInsert(table, when, do string) (undo func()) {
	s.t.Helper()
	for _, sql := range []string{
		`CREATE FUNCTION on_insert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN ` + do + `; RETURN NEW; END $$`,
		`CREATE TRIGGER on_insert BEFORE INSERT ON "` + table + `" FOR EACH ROW WHEN (` + when + `) EXECUTE FUNCTION on_insert()`,
	} {
		if _, err := s.db.Pool.Exec(context.Background(), sql); err != nil {
			s.t.Fatal(err)
		}
	}
	return func() {
		if _, err := s.db.Pool.Exec(context.Background(), `DROP FUNCTION on_insert CASCADE`); err != nil {
			s.t.Fatal(err)
		}
	}
}

// An appliance whose SERVER row cannot be written is not one the quota counts: its VM goes, and the build failed.
func TestLBClusterApplianceWithoutARow(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 1, "net-1")
	undo := s.onInsert("cloudResource", `NEW.doc->>'type' = 'SERVER'`, `RAISE EXCEPTION 'no room for the row'`)
	s.until("the build that fails", []string{"web"}, func([]lbgw.ServiceStatus) bool { lb := s.row(); return lb != nil && lb.Status == lbStatusError })
	s.quiet()
	if vms := s.f.built(); len(vms) != 0 || s.f.clones != 1 || s.reservations() != 0 {
		t.Fatalf("after %d clones: VMs %+v, %d reservations", s.f.clones, vms, s.reservations())
	}
	undo()
	s.aged()
	s.until("the next build", []string{"web"}, lbAllReady)
	s.quiet()
	servers, err := s.h.cloud.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeServer)
	if vms := s.f.built(); err != nil || len(vms) != 1 || len(servers) != 1 {
		t.Fatalf("a quota of one server: VMs %+v, %d rows, %v", vms, len(servers), err)
	}
}

// While the first delete of such a VM fails, the quota that is held for it stands. The delete after that ends both: the
// build's own second one, the next build's, also when that one finds no place for a new VM, or the balancer's.
func TestLBClusterApplianceThatIsRemovedLater(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 1, "net-1")
	undo := s.onInsert("cloudResource", `NEW.doc->>'type' = 'SERVER'`, `RAISE EXCEPTION 'no room for the row'`)
	build := func(refused int, uids ...string) {
		t.Helper()
		s.f.vm.Lock()
		s.f.keep = refused
		clones := s.f.clones
		s.f.vm.Unlock()
		s.until("the build that fails", uids, func([]lbgw.ServiceStatus) bool {
			s.f.vm.Lock()
			defer s.f.vm.Unlock()
			lb := s.row()
			return s.f.clones > clones && lb != nil && lb.Status == lbStatusError
		})
		s.quiet()
	}
	left := func(what string, want int) {
		t.Helper()
		if vms := s.f.built(); len(vms) != want || s.reservations() != want {
			t.Fatalf("%s: VMs %+v, %d reservations, want %d of each", what, vms, s.reservations(), want)
		}
	}
	build(1, "web")
	left("the build's second delete", 0)

	s.aged()
	build(2, "web")
	left("two deletes that fail", 1)
	s.workers("", 2, "n1", "n1")
	s.aged()
	s.until("a build without a place", []string{"web"}, func([]lbgw.ServiceStatus) bool {
		return strings.Contains(s.row().StatusMessage, "no worker that is up")
	})
	s.quiet()
	left("a build without a place", 0)

	s.workers("", 0, "n1", "n1")
	s.aged()
	build(2, "web")
	left("two deletes that fail again", 1)
	if err := s.h.LBReleaseCluster(ctx, "svc", "p1", "c1"); err != nil {
		t.Fatal(err)
	}
	left("the balancer goes", 0)
	undo()
}

// lag makes the list leave out the VMs that are made, as Proxmox does for some seconds after a clone, or shows them.
func (s *lbBuildSite) lag(on bool) {
	s.f.vm.Lock()
	defer s.f.vm.Unlock()
	s.f.lags = on
}

// A VM without a row that Proxmox does not list yet is not gone: the delete waits for the list, and takes it.
func TestLBClusterApplianceWithoutARowNotListedYet(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 1, "net-1")
	defer s.onInsert("cloudResource", `NEW.doc->>'type' = 'SERVER'`, `RAISE EXCEPTION 'no room for the row'`)()
	s.lag(true)
	time.AfterFunc(10*time.Second, func() { s.lag(false) })
	s.until("the build that fails", []string{"web"}, func([]lbgw.ServiceStatus) bool { lb := s.row(); return lb != nil && lb.Status == lbStatusError })
	s.quiet()
	held, err := s.h.publicIPs.ForServer(ctx, "svc", "301")
	if vms := s.f.built(); err != nil || len(vms) != 0 || s.f.clones != 1 || s.reservations() != 0 || len(held) != 0 {
		t.Fatalf("after %d clones: VMs %+v, %d reservations, addresses %+v, %v", s.f.clones, vms, s.reservations(), held, err)
	}
}

// While Proxmox neither lists such a VM nor says that its id is free, its address and its quota stay held, and the
// balancer stays as what removes it: the next build of a cluster's, the delete of a person's.
func TestLBApplianceThatIsNeverListed(t *testing.T) {
	defer func(d time.Duration) { lbListWait = d }(lbListWait)
	lbListWait = time.Second
	ctx := context.Background()
	stays := func(s *lbBuildSite, id string) {
		t.Helper()
		held, err := s.h.publicIPs.ForServer(ctx, "svc", id)
		if vms := s.f.built(); err != nil || len(vms) != 1 || s.reservations() != 1 || len(held) == 0 {
			t.Fatalf("VMs %+v, %d reservations, addresses of %s %+v, %v: want one of each", vms, s.reservations(), id, held, err)
		}
	}
	s := newLBBuildSite(t, 1, "net-1")
	undo := s.onInsert("cloudResource", `NEW.doc->>'type' = 'SERVER'`, `RAISE EXCEPTION 'no room for the row'`)
	s.lag(true)
	s.until("the build that fails", []string{"web"}, func([]lbgw.ServiceStatus) bool { lb := s.row(); return lb != nil && lb.Status == lbStatusError })
	s.quiet()
	stays(s, "301")
	s.lag(false)
	undo()
	s.aged()
	s.until("the next build", []string{"web"}, lbAllReady)
	s.quiet()
	if vms := s.f.built(); len(vms) != 1 || s.reservations() != 0 || s.f.clones != 2 {
		t.Fatalf("after %d clones: VMs %+v, %d reservations", s.f.clones, vms, s.reservations())
	}

	// A person's, as a pair and on one VM. Its message says to delete it: that too waits until the VM can be found.
	for _, ha := range []bool{true, false} {
		s := newLBBuildSite(t, 2, "net-1")
		undo := s.onInsert("cloudResource", `NEW.doc->>'type' = 'SERVER'`, `RAISE EXCEPTION 'no room for the row'`)
		s.lag(true)
		es, proj := s.site()
		w := httptest.NewRecorder()
		s.h.pveCreateLoadBalancer(w, httptest.NewRequest(http.MethodPost, "/", nil), &user.User{Sub: "u1", FirstName: "Ada"}, proj, es,
			map[string]any{"name": "web", "flavorId": "lb-small", "networkId": "net-1", "publicNetworkId": "vmbr1", "ha": ha})
		undo()
		row := func() *cloud.CloudResource {
			t.Helper()
			rows, err := s.h.cloud.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeLoadBalancer)
			if err != nil || len(rows) != 1 {
				t.Fatalf("ha %v: %d balancers, %v: want the row that removes the VM", ha, len(rows), err)
			}
			return &rows[0]
		}
		if row(); w.Code < 400 {
			t.Fatalf("ha %v: a create that fails: %d %s", ha, w.Code, w.Body)
		}
		stays(s, "301")
		for range 2 {
			var he *httpx.HTTPError
			if err := s.h.pveDeleteLoadBalancer(ctx, es, proj, row()); !errors.As(err, &he) || he.Status != http.StatusConflict {
				t.Fatalf("ha %v: a delete while the VM is not listed: %v, want 409", ha, err)
			}
			stays(s, "301")
			if _, err := s.h.pveLBApply(ctx, es, proj, row().ExternalID); err != nil { // a sync's pass changes nothing about it
				t.Fatal(err)
			}
		}
		s.lag(false)
		if err := s.h.pveDeleteLoadBalancer(ctx, es, proj, row()); err != nil {
			t.Fatal(err)
		}
		held, err := s.h.publicIPs.ForServer(ctx, "svc", "301")
		if vms := s.f.built(); err != nil || len(vms) != 0 || s.reservations() != 0 || len(held) != 0 {
			t.Fatalf("ha %v: after the delete: VMs %+v, %d reservations, addresses %+v, %v", ha, vms, s.reservations(), held, err)
		}
	}
}

// Left is forgotten once the VM is listed or its id is free: from then on a VM the token cannot see, maybe another
// one with that id, does not hold up a delete.
func TestLBLeftIsForgotten(t *testing.T) {
	ctx := context.Background()
	f := newLBBuildWire(t)
	f.vms["301"] = &lbBuiltVM{}
	srv := httptest.NewServer(f)
	defer srv.Close()
	ps, err := pve.NewService(pve.Config{APIURL: srv.URL, TokenID: "t", Secret: "s"}, "svc", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, id string
		vms      map[string]pve.ClusterResource
		unseen   bool
	}{
		{"none", "", nil, false},
		{"held and not listed", "301", nil, true},
		{"listed", "301", map[string]pve.ClusterResource{"301": {}}, false},
		{"its id is free", "302", nil, false},
	} {
		lb := &loadBalancer{Left: c.id}
		if got := lbLeftUnseen(ctx, ps, c.vms, lb); got != c.unseen || (lb.Left != "") != c.unseen {
			t.Errorf("%s: %v, Left %q", c.name, got, lb.Left)
		}
	}
}

// The image list states the disk of a pinned template whose setting does not, so that what a form takes from it as the
// default and the minimum is what the create accepts.
func TestPinnedImageStatesTheDiskACreateAccepts(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 5, "net-1")
	s.f.imageGb, s.f.listsImage = 20, true // the flavor has 10
	s.quota(pgdoc.M{"diskGb": 20})
	es, proj := s.site()
	w := httptest.NewRecorder()
	s.h.pveBulkAction(w, httptest.NewRequest(http.MethodPost, "/", nil), proj, es, "PUBLIC_IMAGES")
	var ans struct {
		Data struct {
			Result []struct {
				ID      string `json:"id"`
				MinDisk int    `json:"min_disk"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &ans); err != nil || len(ans.Data.Result) != 1 || ans.Data.Result[0].MinDisk != 20 {
		t.Fatalf("PUBLIC_IMAGES: %s (%v), want debian with min_disk 20", w.Body, err)
	}
	create := func(gib int) error {
		_, _, release, err := s.h.pvePlanServer(ctx, &user.User{Sub: "u1", FirstName: "Ada"}, proj, es, map[string]any{"name": "web", "flavorId": "lb-small",
			"imageId": ans.Data.Result[0].ID, "networkIds": []any{"net-1"}, "rootVolume": map[string]any{"sizeGiB": gib}}, &pveAppliance{loadBalancerID: "x"}) // the fake has no security groups
		if err == nil {
			release()
		}
		return err
	}
	if err := create(ans.Data.Result[0].MinDisk); err != nil {
		t.Fatalf("a create with the minimum the list states: %v", err)
	}
	if err := create(19); err == nil || !strings.Contains(err.Error(), "at least 20 GB") {
		t.Fatalf("a create below it: %v", err)
	}
}

// A build whose process stopped is cleaned up after also while there is no place for the next VM: the appliance that
// is whole and on no row would be billed for as long as that lasts.
func TestLBClusterLeftApplianceGoesWithoutAPlace(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 1, "net-1")
	s.f.refuseClones("not yet")
	s.until("the row", []string{"web"}, func([]lbgw.ServiceStatus) bool { lb := s.row(); return lb != nil && lb.Status == lbStatusError })
	s.quiet()
	s.f.refuseClones("")
	es, proj := s.site()
	if _, err := s.h.lbBuildAppliance(ctx, nil, proj, es, s.ps, s.row()); err != nil { // and nothing records it
		t.Fatal(err)
	}
	s.workers("", 2, "n1", "n1")
	s.aged()
	s.until("a build without a place", []string{"web"}, func([]lbgw.ServiceStatus) bool {
		return strings.Contains(s.row().StatusMessage, "no worker that is up")
	})
	s.quiet()
	servers, err := s.h.cloud.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeServer)
	if vms := s.f.built(); err != nil || len(vms) != 0 || len(servers) != 0 {
		t.Fatalf("what the stopped build left: VMs %+v, %d rows, %v", vms, len(servers), err)
	}
}

// A failed build tells the number of a VM it could not remove. By the time the pair's build removes it, the number can be
// a server of the same project, which Proxmox does not list yet: that one stays.
func TestLBClusterFailedBuildLeavesTheServerWithItsNumber(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 1, "net-1")
	s.f.refuseClones("not yet")
	s.until("the row", []string{"web"}, func([]lbgw.ServiceStatus) bool { lb := s.row(); return lb != nil && lb.Status == lbStatusError })
	s.quiet()
	s.f.refuseClones("")
	defer s.onInsert("cloudResource", `NEW.doc->>'type' = 'SERVER'`, `RAISE EXCEPTION 'no room for the row'`)()
	s.f.vm.Lock()
	s.f.keep, s.f.taken = 1, true
	s.f.vm.Unlock()
	es, proj := s.site()
	if _, err := s.h.lbBuildAppliance(ctx, nil, proj, es, s.ps, s.row()); err == nil {
		t.Fatal("the build did not fail")
	}
	s.f.vm.Lock()
	keep := s.f.keep
	s.f.vm.Unlock()
	if vms := s.f.built(); keep != 0 || len(vms) != 1 || vms["301"].cfg["name"] != "web-1" {
		t.Fatalf("%d refusals left, VMs %+v: want the server that took number 301 left alone", keep, vms)
	}
}

// The number of a destroyed VM is free before the portal hears of the destroy. Another create can have it by then, with an
// address and an egress record of its own: they stay, whether a build without a row, a balancer or a server goes.
func TestLBDeletedVMLeavesTheNextServerOfItsNumber(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 5, "net-1")
	s.f.refuseClones("not yet")
	s.until("the row", []string{"web"}, func([]lbgw.ServiceStatus) bool { lb := s.row(); return lb != nil && lb.Status == lbStatusError })
	s.quiet()
	s.f.refuseClones("")
	es, proj := s.site()
	vnet := externalservice.PVEPublicNetwork{ID: "v1", CIDR: "10.0.0.0/24", Gateway: "10.0.0.1", Ranges: []string{"10.0.0.2-10.0.0.254"}}
	next := func(id string) string {
		a, err := s.h.publicIPs.Allocate(ctx, "svc", "p1", id, "net0", vnet)
		if err != nil {
			t.Error(err)
			return ""
		}
		vmid, _ := strconv.Atoi(id)
		if err := s.h.egressCreateStep(es, proj, &user.User{Sub: "bob"})(ctx, vmid, "theirs"); err != nil {
			t.Error(err)
		}
		return a.IP
	}
	for name, remove := range map[string]func() error{
		"a build without a row": func() error {
			defer s.onInsert("cloudResource", `NEW.doc->>'type' = 'SERVER'`, `RAISE EXCEPTION 'no room for the row'`)()
			if _, err := s.h.lbBuildAppliance(ctx, nil, proj, es, s.ps, s.row()); err == nil {
				return errors.New("the build did not fail")
			}
			return nil
		},
		"a balancer": func() error {
			s.f.vm.Lock()
			s.f.vms["301"] = &lbBuiltVM{node: "n1", pool: "pc-p1", cfg: map[string]string{"name": "lb", "tags": "proxcloud;pc-lb-one"}, sets: map[string][]string{}}
			s.f.vm.Unlock()
			s.f.mu.Lock()
			s.f.guests["301"] = &lbGuest{}
			s.f.mu.Unlock()
			next("301")
			return s.h.lbDestroy(ctx, s.ps, es, proj, &loadBalancer{ID: "one", ServerID: "301"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			theirs := ""
			s.f.vm.Lock()
			s.f.destroyed = func() { theirs = next("301") }
			s.f.vm.Unlock()
			if err := remove(); err != nil {
				t.Fatal(err)
			}
			held, err := s.h.publicIPs.ForServer(ctx, "svc", "301")
			if err != nil || len(s.f.built()) != 0 || theirs == "" || len(held) != 1 || held[0].IP != theirs {
				t.Fatalf("number 301 holds %+v (%v), VMs %+v; want only the next server's %q", held, err, s.f.built(), theirs)
			}
			var rec serverEgress
			if found, err := egressStore(s.db).Get(ctx, egressID("svc", "301"), &rec); err != nil || !found || rec.VMUUID != "theirs" {
				t.Fatalf("egress record %+v (%v), want the next server's", rec, err)
			}
			if err := s.h.publicIPs.ReleaseServer(ctx, "svc", "301"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// In a project whose clusters may grow, an appliance's quota is checked under the place lock, after what is decided was
// read. What the build of a process that stopped held on the workers' node is no server to come: it does not take the
// room of the build that follows, nor of the quota.
func TestLBClusterBuildBesideAutoscaling(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 2, "net-1")
	if err := s.h.kamajiMarkScaled(ctx, "k8s", []kamaji.NodeGroup{{Name: "w", Autoscale: true, Min: 1, Max: 2}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.cloud.Insert(ctx, &cloud.CloudResource{ExternalID: "c1", ServiceID: "k8s", ProjectID: "p1", Type: cloud.TypeKubernetesCluster}); err != nil {
		t.Fatal(err)
	}
	es, proj := s.site()
	if reads, err := s.h.kamajiQuotaReads(ctx, proj, es); err != nil || !reads {
		t.Fatalf("the case needs a quota check that reads the clusters: %v %v", reads, err)
	}
	id, _, herr := s.h.reservePVEServer(ctx, proj, es, pveQuotaDemand{Servers: 1, RAMMb: 63 << 10}, "", 0, s.ext[len("lb-"):])
	if herr != nil {
		t.Fatal(herr.Msg)
	}
	if err := s.h.pvePlaced(ctx, id, "n1", nil); err != nil {
		t.Fatal(err)
	}
	s.until("the pair", []string{"web"}, func(ans []lbgw.ServiceStatus) bool { return lbAllReady(ans) && len(s.row().Appliances) == 2 })
	s.quiet()
	if s.f.clones != 2 || s.reservations() != 0 {
		t.Fatalf("%d clones, %d reservations", s.f.clones, s.reservations())
	}
}

// An appliance a stopped build left on a node that is down does not hold the pair up. It is removed once the node is
// back, by the sync's apply, though the pair is complete and builds nothing: a cluster's pair and a tenant's.
func TestLBLeftApplianceGoesWhenItsNodeIsBack(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 5, "net-1")
	s.f.refuseClones("not yet")
	s.until("the row", []string{"web"}, func([]lbgw.ServiceStatus) bool { lb := s.row(); return lb != nil && lb.Status == lbStatusError })
	s.quiet()
	s.f.refuseClones("")
	es, proj := s.site()
	left, err := s.h.lbBuildAppliance(ctx, nil, proj, es, s.ps, s.row()) // and nothing records it
	if err != nil {
		t.Fatal(err)
	}
	move := func(vm, down string) {
		s.f.vm.Lock()
		defer s.f.vm.Unlock()
		s.f.vms[vm].node, s.f.down = "n2", down
	}
	move(left.ServerID, "n2")
	s.aged()
	s.until("the pair beside a node that is down", []string{"web"}, func(ans []lbgw.ServiceStatus) bool { return lbAllReady(ans) && len(s.row().Appliances) == 2 })
	s.quiet()
	gone := func(what string) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			if err := s.h.ReconcileLoadBalancers(ctx, s.ps, es); err != nil {
				t.Fatal(err)
			}
			servers, err := s.h.cloud.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeServer)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.f.built()) == 2 && len(servers) == 2 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %d VMs and %d rows for two appliances", what, len(s.f.built()), len(servers))
			}
		}
	}
	if n := len(s.f.built()); n != 3 {
		t.Fatalf("the case needs the VM that was left: %d VMs", n)
	}
	move(left.ServerID, "")
	gone("a cluster's pair")
	s.quiet()

	// The same for a pair no cluster owns: the row as a person's create writes it.
	cr, err := s.h.cloud.FindByServiceIDAndExternalID(ctx, "svc", s.ext)
	if err != nil {
		t.Fatal(err)
	}
	lb := s.row()
	lb.Cluster = nil
	if err := s.h.lbSave(ctx, cr, lb); err != nil {
		t.Fatal(err)
	}
	if left, err = s.h.lbBuildAppliance(ctx, nil, proj, es, s.ps, lb); err != nil {
		t.Fatal(err)
	}
	gone("a tenant's pair")
}

// Two clusters of a project ask for their first address at the same moment, and the quota has room for one.
func TestLBTwoClustersOneAddress(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 2, "net-1")
	s.f.refuseClones("not yet") // the addresses need no appliance
	s.quota(pgdoc.M{"servers": 2, "floatingIps": 1})
	other := s.cred
	other.ID = "c2"
	if _, _, err := s.h.lbGW.MintCredential(ctx, other); err != nil {
		t.Fatal(err)
	}
	defer s.onInsert("pvePublicIp", `NEW.doc->>'networkId' = 'vmbr1'`, `PERFORM pg_sleep(0.5)`)()
	services := []lbgw.Service{{UID: "web", Namespace: "default", Name: "web", ExternalTrafficPolicy: "Cluster", Ports: []lbgw.Port{{Protocol: "TCP", Port: 80, NodePort: 30080}}}}
	var got, refused int
	for deadline := time.Now().Add(30 * time.Second); got+refused < 2; time.Sleep(200 * time.Millisecond) {
		got, refused = 0, 0
		for _, cred := range []*lbgw.Credential{&s.cred, &other} {
			ans, err := s.h.LBClusterState(ctx, cred, services, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if ans.Services[0].Address != "" {
				got++
			} else if ans.Services[0].Reason == lbgw.ReasonQuotaExceeded {
				refused++
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d Services have an address, %d are refused", got, refused)
		}
	}
	if n, err := s.h.publicIPs.CountForProject(ctx, "svc", "p1"); err != nil || n != 1 || got != 1 {
		t.Fatalf("%d addresses at a limit of one, %d Services have one (%v)", n, got, err)
	}
}

// A person's pair in a project it fills to the limit: the create and a replace of both appliances, each build with its
// own hold. A create that loses its lock stops: another may build the balancer's appliances from then on.
func TestLBPairOfAPersonAtTheLimit(t *testing.T) {
	ctx := context.Background()
	s := newLBBuildSite(t, 2, "net-1")
	s.quota(pgdoc.M{"servers": 2, "vcpus": 2, "ramMb": 2048, "diskGb": 20, "floatingIps": 1})
	es, proj := s.site()
	u := &user.User{Sub: "u1", FirstName: "Ada"}
	create := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		s.h.pveCreateLoadBalancer(w, httptest.NewRequest(http.MethodPost, "/", nil), u, proj, es,
			map[string]any{"name": "web", "flavorId": "lb-small", "networkId": "net-1", "publicNetworkId": "vmbr1"})
		return w
	}
	rows := func() []cloud.CloudResource {
		t.Helper()
		out, err := s.h.cloud.FindByServiceProjectAndType(ctx, "svc", "p1", cloud.TypeLoadBalancer)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	lease := lbLease
	lbLease = 2 * time.Second
	defer func() { lbLease = lease }()
	s.f.vm.Lock()
	s.f.cloning = func() {
		if _, err := s.db.Pool.Exec(ctx, `UPDATE "shedLock" SET doc = doc || '{"lockedBy": "other-host"}' WHERE id LIKE 'lb-build-%'`); err != nil {
			t.Error(err)
		}
		time.Sleep(lbLease)
	}
	s.f.vm.Unlock()
	if w := create(); w.Code < 400 || len(rows()) != 0 || s.reservations() != 0 {
		t.Fatalf("a create without its lock: %d %s, %d balancers, %d reservations", w.Code, w.Body, len(rows()), s.reservations())
	}
	// The clone Proxmox goes on with, under its build name: the sync's to remove.
	for deadline := time.Now().Add(10 * time.Second); len(s.f.built()) == 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the clone that was asked for never came")
		}
	}
	s.f.vm.Lock()
	s.f.cloning, s.f.clones = nil, 0
	clear(s.f.vms)
	s.f.vm.Unlock()

	if w := create(); w.Code != http.StatusOK {
		t.Fatalf("the create: %d %s", w.Code, w.Body)
	}
	pair := func() *loadBalancer {
		t.Helper()
		lb, err := lbOfRow(&rows()[0])
		if err != nil {
			t.Fatal(err)
		}
		return lb
	}
	active := func(what string, clones int) {
		t.Helper()
		for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			lb := pair()
			if lb.Status == lbStatusActive && lb.Replacing == "" && len(lb.Appliances) == 2 && s.f.clones == clones {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: %s %q %+v, %d clones", what, lb.Status, lb.StatusMessage, lb.Appliances, s.f.clones)
			}
		}
		if vms := s.f.built(); len(vms) != 2 || s.reservations() != 0 {
			t.Fatalf("%s: VMs %+v, %d reservations", what, vms, s.reservations())
		}
	}
	active("the create", 2)
	if herr := s.h.pveLBReplace(ctx, u, es, proj, &rows()[0]); herr != nil {
		t.Fatal(herr.Msg)
	}
	active("the replace", 4)
}

// A panic in the work behind the gateway is one error line and no end of the API (this process is the test's): the
// build's becomes a build that failed and gives its quota back, the converge's leaves the next PUT to try again.
func TestLBClusterPanicStaysInItsWork(t *testing.T) {
	ctx := context.Background()
	logs := lbLogs(t)
	s := newLBBuildSite(t, 2, "net-1")
	panics := func() int { return strings.Count(logs(), "load balancer: panic") }
	s.put() // no Service, no pair
	s.quiet()

	es, err := s.h.esSvc.Get(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	proj, err := s.h.svc.GetProjectByID(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	real, calls := s.h.pveFor, 0
	s.h.pveFor = func(es *externalservice.ExternalService) (*pve.Service, error) {
		ps, err := real(es)
		if calls++; calls == 1 { // the plan's own: it breaks at its first read after the quota is held
			broken := *ps
			broken.C = nil
			return &broken, err
		}
		return ps, err
	}
	app, err := s.h.lbBuildAppliance(ctx, nil, proj, es, s.ps, &loadBalancer{ID: "abc", Name: "x", NetworkID: "v1", NetworkRef: "net-1", PublicNetworkID: "vmbr1", FlavorID: "lb-small"})
	s.h.pveFor = real
	if err == nil || app != nil || panics() != 1 || s.reservations() != 0 {
		t.Fatalf("a panic in a build: %+v %v, %d panics logged, %d reservations", app, err, panics(), s.reservations())
	}

	s.until("the pair", []string{"web"}, lbAllReady)
	s.quiet()
	before := panics()
	s.boom.Store(true)
	s.put("web", "api")
	for deadline := time.Now().Add(20 * time.Second); panics() == before; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the converge met no panic")
		}
	}
	s.boom.Store(false)
	s.until("the state after a panic", []string{"web", "api"}, lbAllReady)
}
