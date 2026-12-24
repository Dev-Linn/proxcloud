package pve

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestLBSpecValidate(t *testing.T) {
	good := func() LBSpec {
		return LBSpec{
			Listeners: []LBListener{{Port: 80, Pool: "web"}},
			Pools:     []LBPool{{Name: "web", Members: []LBMember{{ServerID: "101", Port: 8080}}}},
		}
	}
	s := good()
	if msg := s.Validate(); msg != "" {
		t.Fatal(msg)
	}
	if s.Pools[0].Protocol != "http" || s.Pools[0].Algorithm != "roundrobin" || s.Pools[0].Members[0].Weight != 1 {
		t.Fatalf("defaults not filled: %+v", s.Pools[0])
	}
	bad := map[string]func(*LBSpec){
		"newline in pool name": func(s *LBSpec) { s.Pools[0].Name = "web\n  bind :22"; s.Listeners[0].Pool = s.Pools[0].Name },
		"space in pool name":   func(s *LBSpec) { s.Pools[0].Name = "a b" },
		"protocol":             func(s *LBSpec) { s.Pools[0].Protocol = "http\nglobal" },
		"algorithm":            func(s *LBSpec) { s.Pools[0].Algorithm = "first" },
		"port":                 func(s *LBSpec) { s.Listeners[0].Port = 70000 },
		"dangling pool":        func(s *LBSpec) { s.Listeners[0].Pool = "other" },
		"member id":            func(s *LBSpec) { s.Pools[0].Members[0].ServerID = "101 check" },
		"member port":          func(s *LBSpec) { s.Pools[0].Members[0].Port = 0 },
		"weight":               func(s *LBSpec) { s.Pools[0].Members[0].Weight = 300 },
		"twice":                func(s *LBSpec) { s.Pools[0].Members = append(s.Pools[0].Members, s.Pools[0].Members[0]) },
	}
	for name, breakIt := range bad {
		s := good()
		breakIt(&s)
		if s.Validate() == "" {
			t.Errorf("%s: accepted", name)
		}
	}
	// An address in a request is dropped: only the platform fills it in.
	s = good()
	s.Pools[0].Members[0].Address = "203.0.113.9"
	if msg := s.Validate(); msg != "" || s.Pools[0].Members[0].Address != "" {
		t.Fatalf("request address kept: %+v %q", s.Pools[0].Members[0], msg)
	}
}

// The renderer sees stored rows, so it must be safe on its own, even with a row validation never saw.
func TestRenderHAProxyNoInjection(t *testing.T) {
	evil := "x\n  bind :22\nglobal\n"
	cfg := RenderHAProxy(LBSpec{
		Listeners: []LBListener{{Port: 80, Pool: evil}},
		Pools: []LBPool{{
			Name: evil, Protocol: "tcp\n" + evil, Algorithm: "source\n" + evil,
			Members: []LBMember{
				{ServerID: "101", Port: 8080, Address: "10.0.0.5"},
				{ServerID: "102", Port: 8080, Address: "10.0.0.6\nserver x 1.1.1.1:1"},
				{ServerID: "103\n" + evil, Port: 8080, Address: "10.0.0.7"},
				{ServerID: "104", Port: 8080, Address: "10.0.0.8", Missing: true},
			},
		}},
	})
	for _, bad := range []string{":22", "1.1.1.1", "10.0.0.7", "10.0.0.8", evil} {
		if strings.Contains(cfg, bad) {
			t.Errorf("config holds %q:\n%s", bad, cfg)
		}
	}
	if !strings.Contains(cfg, "server m101p8080 10.0.0.5:8080 check weight 1") {
		t.Errorf("good member missing:\n%s", cfg)
	}
}

// A member the stored config holds and the running HAProxy does not is said so, and so is its listener: "" would
// read as nothing wrong (drill N2-2: HAProxy ran the package's config, every member read ""). A member the config
// leaves out, as its server left, keeps "".
func TestParseHAProxyStat(t *testing.T) {
	spec := LBSpec{
		Listeners: []LBListener{{Port: 80, Pool: "web"}, {Port: 443, Pool: "web"}, {Port: 80, Pool: "web", VIP: "203.0.113.11"}, {Port: 81, Pool: "none"}},
		Pools: []LBPool{{Name: "web", Members: []LBMember{{ServerID: "101", Port: 80, Address: "10.0.0.1"}, {ServerID: "102", Port: 80, Address: "10.0.0.2"},
			{ServerID: "103", Port: 80, Address: "10.0.0.3"}, {ServerID: "104", Port: 80, Address: "10.0.0.4", Missing: true}}}}}
	out := "# pxname,svname,status,weight\nl80,FRONTEND,OPEN,\np-web,m101p80,UP,1\np-web,m102p80,DOWN,1\np-web,BACKEND,UP,1\n"
	got, notLoaded, err := ParseHAProxyStat(out, spec)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"UP", "DOWN", LBNotLoaded, ""}
	for i, h := range got {
		if h.Status != want[i] || h.Pool != "web" {
			t.Errorf("member %d: %+v", i, h)
		}
	}
	if !slices.Equal(notLoaded, []string{"443", "203.0.113.11:80"}) {
		t.Errorf("listeners not loaded: %q", notLoaded)
	}
	// The package's own config, as the drill's appliance ran it: no proxy at all.
	got, notLoaded, err = ParseHAProxyStat("# pxname,svname,status,weight\n", spec)
	if err != nil || len(notLoaded) != 3 || got[0].Status != LBNotLoaded {
		t.Errorf("default config: %+v %q %v", got, notLoaded, err)
	}
}

// A member's state lives through a reload under the names of its backend and of the member (HAProxy's
// server_state.c), so a pool's backend keeps its name whatever happens to the pools around it: drill N3-8 lost
// requests of one Service at each change of another, whose port had moved every backend after it one place on.
func TestBackendNamesDoNotMoveWithOtherPools(t *testing.T) {
	member := []LBMember{{Node: true, Address: "10.0.0.250", Port: 30080, Weight: 1}}
	a, b, c := LBPool{Name: "s1a2b3c4d-30080", Members: member}, LBPool{Name: "s1a2b3c4d-30443", Members: member}, LBPool{Name: "s9f8e7d6c-31080", Members: member}
	backendOf := func(pools []LBPool, name string) string {
		t.Helper()
		cfg := RenderClusterHAProxy(LBSpec{Listeners: []LBListener{{Port: 80, Pool: name, VIP: "203.0.113.10"}}, Pools: pools}, []string{"203.0.113.10"})
		_, rest, ok := strings.Cut(cfg, "default_backend ")
		backend, _, _ := strings.Cut(rest, "\n")
		if !ok || !strings.Contains(cfg, "\nbackend "+backend+"\n") {
			t.Fatalf("no backend for pool %s:\n%s", name, cfg)
		}
		return backend
	}
	want := backendOf([]LBPool{a, b, c}, c.Name)
	for when, pools := range map[string][]LBPool{"a pool before it left": {a, c}, "it is the only one": {c}, "one came before it": {b, a, c}} {
		if got := backendOf(pools, c.Name); got != want {
			t.Errorf("%s: backend %s, was %s", when, got, want)
		}
	}
	// The health read finds a member under the same name.
	health, _, err := ParseHAProxyStat("# pxname,svname,status\n"+want+",n10.0.0.250p30080,DOWN\n", LBSpec{Pools: []LBPool{a, c}})
	if err != nil || health[0].Status != LBNotLoaded || health[1].Status != "DOWN" {
		t.Fatalf("health = %+v %v", health, err)
	}
	// A name off the rule never reaches the config, and two pools of one name do not share a backend.
	names := lbBackends([]LBPool{{Name: "web"}, {Name: "x\n  bind :22"}, {Name: "web"}, {Name: ""}})
	if names[0] != "p-web" || names[2] != "p2" || slices.Contains(names[:3], names[3]) || strings.ContainsAny(names[1]+names[3], " \n:") {
		t.Fatalf("backends = %q", names)
	}
}

// What keeps a request when a member goes away or HAProxy is reloaded is in every config (drill N3-8): the members'
// state is read back at a reload from the file the apply saves it to, a connection a member does not take is tried on
// another one, and the connect timeout is what that costs a client.
func TestRenderHAProxyKeepsRequests(t *testing.T) {
	for name, cfg := range map[string]string{"single": RenderHAProxy(legacyGoldenSpec()), "pair": RenderHAProxyOn(legacyGoldenSpec(), []string{"203.0.113.10"}),
		"cluster": RenderClusterHAProxy(LBSpec{}, nil)} {
		global, defaults, _ := strings.Cut(cfg, "\ndefaults\n")
		defaults, _, _ = strings.Cut(defaults, "\n\n")
		if !strings.Contains(global, "\n  server-state-file "+haproxyState+"\n") {
			t.Errorf("%s: global names no state file:\n%s", name, global)
		}
		for _, want := range []string{"  load-server-state-from-file global\n", "  option redispatch 1\n", "  retries 3\n", "  timeout connect 2s\n"} {
			if !strings.Contains(defaults+"\n", want) {
				t.Errorf("%s: defaults lack %q:\n%s", name, want, defaults)
			}
		}
		if strings.Contains(cfg, "init-state") { // HAProxy 3.1 or newer; Debian 13 ships 3.0
			t.Errorf("%s: the config needs HAProxy 3.1", name)
		}
	}
	// The apply saves the state before it checks and reloads, and a save that fails leaves no file behind.
	save, check := strings.Index(haproxyReload, "show servers state"), strings.Index(haproxyReload, "haproxy -c")
	if save < 0 || check < save || !strings.Contains(haproxyReload, "> $S.new") || !strings.Contains(haproxyReload, "rm -f $S $S.new") {
		t.Errorf("the apply does not save the members' state before its reload:\n%s", haproxyReload)
	}
}

// The config replaces Debian's, so it has to say itself that HAProxy does not stay root on the public NIC.
func TestRenderHAProxyDropsRoot(t *testing.T) {
	cfg := RenderHAProxy(LBSpec{})
	for _, want := range []string{"\n  user haproxy\n", "\n  group haproxy\n", "\n  chroot /var/lib/haproxy\n"} {
		if !strings.Contains(cfg, want) {
			t.Errorf("config lacks %q:\n%s", want, cfg)
		}
	}
}

// The largest spec Validate takes has to be caught by the caller's check: it renders past what PVE can write.
func TestLBMaxConfigIsReachable(t *testing.T) {
	var s LBSpec
	for i := 0; i < lbMaxPools; i++ {
		p := LBPool{Name: "p" + strconv.Itoa(i), Protocol: "http", Algorithm: "roundrobin"}
		for j := 0; j < lbMaxMembers; j++ {
			p.Members = append(p.Members, LBMember{ServerID: strconv.Itoa(100000 + j), Port: 10000 + j, Address: "10.100.200.250", Weight: 256})
		}
		s.Pools = append(s.Pools, p)
	}
	if msg := s.Validate(); msg != "" {
		t.Fatal(msg)
	}
	for i := range s.Pools { // Validate clears what the platform fills in
		for j := range s.Pools[i].Members {
			s.Pools[i].Members[j].Address = "10.100.200.250"
		}
	}
	if n := len(RenderHAProxy(s)); n <= LBMaxConfig {
		t.Fatalf("largest spec renders to %d, under the cap of %d", n, LBMaxConfig)
	}
}

const lbCreatePath = "/api2/json/nodes/pve1/qemu/500"

// lbCreateCluster fakes a create up to the read-back, which fails: the clone and every step before the boot work.
func lbCreateCluster(t *testing.T, del, resources, nextid func(http.ResponseWriter, *http.Request)) *Service {
	t.Helper()
	task := say(`{"data":"UPID:pve1:0:0:0:qm:500:u:"}`)
	_, c := fakePVE(t, fakeRoutes{
		"GET /api2/json/cluster/nextid":                                    nextid,
		"POST /api2/json/nodes/pve1/qemu/9000/clone":                       task,
		"GET /api2/json/nodes/pve1/tasks/UPID:pve1:0:0:0:qm:500:u:/status": say(`{"data":{"status":"stopped","exitstatus":"OK"}}`),
		"GET " + lbCreatePath + "/config":                                  say(`{"data":{"scsi0":"local-zfs:vm-500-disk-0,size=10G","smbios1":"uuid=ours"}}`),
		"POST " + lbCreatePath + "/config":                                 task,
		"PUT " + lbCreatePath + "/config":                                  task,
		"PUT " + lbCreatePath + "/resize":                                  task,
		"GET " + lbCreatePath + "/firewall/rules":                          say(`{"data":[]}`),
		"PUT " + lbCreatePath + "/firewall/options":                        say(`{"data":null}`),
		"GET /api2/json/cluster/sdn/vnets":                                 say(`{"data":[]}`),
		"GET /api2/json/cluster/sdn/zones":                                 say(`{"data":[]}`),
		"GET " + lbCreatePath + "/firewall/ipset":                          say(`{"data":[]}`),
		"POST " + lbCreatePath + "/status/start":                           task,
		"POST " + lbCreatePath + "/status/stop":                            task,
		"GET " + lbCreatePath + "/status/current":                          refuse,
		"DELETE " + lbCreatePath:                                           del,
		"GET /api2/json/cluster/resources":                                 resources,
	})
	return &Service{C: c, PoolPrefix: "tp-"}
}

// A read-back that fails must not leave a running VM behind a failed create: the caller frees its addresses when told
// the VM is gone, and only then.
func TestCreateServerFailedReadBack(t *testing.T) {
	task := say(`{"data":"UPID:pve1:0:0:0:qm:500:u:"}`)
	listed := say(`{"data":[{"id":"qemu/500","type":"qemu","vmid":500,"node":"pve1"}]}`)
	unlisted := say(`{"data":[]}`)
	free := say(`{"data":"500"}`)
	held := func(w http.ResponseWriter, r *http.Request) { // free for the clone, and taken by it from then on
		if r.URL.Query().Get("vmid") == "" {
			free(w, r)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"errors":{"vmid":"VM 500 already exists"}}`))
	}
	req := CreateServerReq{ProjectID: "p1", Name: "a", TemplateVMID: 9000, TemplateNode: "pve1", Spec: ServerSpec{Slug: "s", VCPUs: 1, RAMMb: 512}}
	for _, c := range []struct {
		name                   string
		del, resources, nextid func(http.ResponseWriter, *http.Request)
		left                   bool
	}{
		{"destroy task ended well", task, listed, held, false},
		{"destroy answer lost, cluster no longer lists it", refuse, unlisted, free, false},
		{"destroy refused, not listed yet", refuse, unlisted, held, true},
		{"destroy refused, still listed", refuse, listed, held, true},
		{"destroy refused, cluster unreadable", refuse, refuse, free, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := lbCreateCluster(t, c.del, c.resources, c.nextid).CreateServer(context.Background(), req)
			var left *VMLeftError
			if err == nil || !strings.Contains(err.Error(), "read back") || errors.As(err, &left) != c.left {
				t.Fatalf("err = %v, want a failed read-back with left = %v", err, c.left)
			}
		})
	}
}

// Every route a tenant can name a VM in refuses a balancer's, and none offers it.
func TestApplianceIsNoTarget(t *testing.T) {
	writes := map[string][]url.Values{}
	const tagged = `{"data":{"status":"running","tags":"proxcloud;pc-lb-abc"}}`
	s := volCluster(t, cfgLocalUnused, writes, fakeRoutes{
		"GET /api2/json/nodes/pve1/qemu/102/status/current": say(tagged),
	})
	ctx := context.Background()
	var ce *ConflictError
	if _, err := s.AddVolume(ctx, "p1", "102", 1, "local-zfs", 0); !errors.As(err, &ce) {
		t.Errorf("AddVolume: %v", err)
	}
	if _, err := s.CreateImage(ctx, "p1", "102", "img"); !errors.As(err, &ce) {
		t.Errorf("CreateImage: %v", err)
	}
	if _, err := s.AttachVolume(ctx, "p1", 101, "local-zfs:vm-101-disk-1", "102"); !errors.As(err, &ce) {
		t.Errorf("AttachVolume: %v", err)
	}
	if len(writes) != 0 {
		t.Errorf("a refusal wrote: %v", writes)
	}
}

func TestAttachTargetsHideAppliance(t *testing.T) {
	writes := map[string][]url.Values{}
	s := volCluster(t, cfgLocalUnused, writes, fakeRoutes{
		"GET /api2/json/cluster/resources": func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"data":[
				{"id":"qemu/101","type":"qemu","vmid":101,"name":"a","node":"pve1","pool":"tp-p1"},
				{"id":"qemu/102","type":"qemu","vmid":102,"name":"lb","node":"pve1","pool":"tp-p1","tags":"proxcloud;pc-lb-abc"}]}`)
		},
	})
	vms, err := s.AttachTargets(context.Background(), "p1", 101, "local-zfs:vm-101-disk-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 1 || vms[0].VMID != 101 {
		t.Fatalf("targets = %+v", vms)
	}
}
