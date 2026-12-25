package pve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// egressVM is a server as CreateServer leaves it: firewall on, outbound open.
func egressVM(f *sandboxFake, vmid int, bridge string) *fakeVM {
	vm := f.addVM(vmid, "web", "pc-p1", "virtio=BC:24:11:00:00:01,bridge="+bridge+",firewall=1")
	vm.cfg["smbios1"] = fmt.Sprintf("uuid=00000000-0000-4000-8000-%012d", vmid)
	vm.opts = map[string]any{"enable": "1", "ipfilter": "1", "policy_in": "DROP", "policy_out": "ACCEPT"}
	return vm
}

func platformRules(vm *fakeVM) []FirewallRule {
	var out []FirewallRule
	for _, r := range vm.rules {
		if r.Comment == EgressRuleComment {
			out = append(out, r)
		}
	}
	return out
}

// dnsOpen reports the addresses a VM's rules let port 53 out to.
func dnsOpen(vm *fakeVM) []string {
	var out []string
	for _, r := range vm.rules {
		if r.Type == "out" && r.Action == "ACCEPT" && r.DPort == "53" {
			out = append(out, r.Proto+" "+r.Dest)
		}
	}
	slices.Sort(out)
	return out
}

// The resolver a server was really given (spike V4): on a DHCP zone the vnet's gateway, on a zone without DHCP the
// node's DNS from Proxmox's cloud-init drive, or the VM's own cloud-init nameserver. IPv4 only.
func TestEgressResolversByZoneKind(t *testing.T) {
	ctx := context.Background()
	f, s := newSandboxFake(t)
	for _, tt := range []struct {
		name, bridge, nameserver string
		want                     []string
	}{
		{"DHCP zone: the vnet's gateway", "vdhcp", "", []string{"10.121.2.1"}},
		{"DHCP zone: a cloud-init nameserver does not win over the lease", "vdhcp", "9.9.9.9", []string{"10.121.2.1"}},
		{"zone without DHCP: the node's DNS, IPv4 only", "vtenant", "", []string{"1.1.1.1"}},
		{"zone without DHCP: the VM's own nameserver", "vtenant", "9.9.9.9 2620:fe::fe", []string{"9.9.9.9"}},
		{"zone without DHCP: several nameservers, sorted for the rules", "vtenant", "9.9.9.9 8.8.8.8", []string{"8.8.8.8", "9.9.9.9"}},
		{"zone without DHCP: nameservers with commas", "vtenant", "9.9.9.9,8.8.8.8", []string{"8.8.8.8", "9.9.9.9"}},
	} {
		vm := egressVM(f, 101, tt.bridge)
		if tt.nameserver != "" {
			vm.cfg["nameserver"] = tt.nameserver
		}
		got, err := s.EgressResolvers(ctx, "pve1", vm.cfg)
		if err != nil || !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v %v, want %v", tt.name, got, err, tt.want)
		}
	}
}

// Rules A13 and A18: deny writes the platform's DNS rules, then firewall=1 on every NIC, then policy_out DROP; the DNS
// opening is UDP and TCP 53 to the server's resolver and nothing else; a rule that is not the platform's stays; a
// platform rule to an old resolver goes. Both zone kinds.
func TestDenyEgressRulesThenPolicy(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct{ bridge, resolver string }{{"vtenant", "1.1.1.1"}, {"vdhcp", "10.121.2.1"}} {
		f, s := newSandboxFake(t)
		vm := egressVM(f, 101, tt.bridge)
		vm.cfg["net1"] = "virtio=BC:24:11:00:00:02,bridge=vmbr1"
		own := FirewallRule{Type: "in", Action: "ACCEPT", Proto: "tcp", DPort: "22", Enable: 1}
		stale := FirewallRule{Type: "out", Action: "ACCEPT", Proto: "udp", Dest: "8.8.8.8", DPort: "53", Enable: 1, Comment: EgressRuleComment}
		vm.rules = []FirewallRule{groupRef("gaaa"), own, stale}
		f.writes = nil

		got, err := s.DenyEgress(ctx, "pve1", 101)
		if err != nil || !slices.Equal(got, []string{tt.resolver}) {
			t.Fatalf("%s: DenyEgress %v %v", tt.bridge, got, err)
		}
		if want := []string{"tcp " + tt.resolver, "udp " + tt.resolver}; !slices.Equal(dnsOpen(vm), want) {
			t.Errorf("%s: port 53 open to %v, want %v alone", tt.bridge, dnsOpen(vm), want)
		}
		if !slices.Contains(vm.rules, own) || !slices.Contains(vm.rules, groupRef("gaaa")) || len(platformRules(vm)) != 2 {
			t.Errorf("%s: rules after deny %+v", tt.bridge, vm.rules)
		}
		if vm.opts["policy_out"] != "DROP" || vm.opts["enable"] != "1" || !strings.Contains(vm.cfg.Str("net1"), "firewall=1") {
			t.Errorf("%s: options %v, net1 %q", tt.bridge, vm.opts, vm.cfg.Str("net1"))
		}
		last := slices.IndexFunc(f.writes, func(w string) bool { return strings.HasSuffix(w, "/firewall/options") })
		if last != len(f.writes)-1 || slices.ContainsFunc(f.writes[:last], func(w string) bool { return strings.HasSuffix(w, "/firewall/options") }) {
			t.Errorf("%s: writes %v: the policy must be the one and last write", tt.bridge, f.writes)
		}
	}

	// A failed rule write stops before the policy: the server stays open and is never cut off from its resolver.
	f, s := newSandboxFake(t)
	vm := egressVM(f, 101, "vtenant")
	f.fail = func(method, path string) bool { return method == "POST" && strings.HasSuffix(path, "/firewall/rules") }
	f.writes = nil
	if _, err := s.DenyEgress(ctx, "pve1", 101); err == nil {
		t.Fatal("a failed rule write answered ok")
	}
	if vm.opts["policy_out"] != "ACCEPT" || len(f.writes) != 0 {
		t.Fatalf("after a failed rule write: options %v, writes %v", vm.opts, f.writes)
	}
}

// Rule A13, the way back: policy_out ACCEPT first, then the platform's rules go; a failed policy write changes nothing.
func TestAllowEgressPolicyFirst(t *testing.T) {
	ctx := context.Background()
	f, s := newSandboxFake(t)
	vm := egressVM(f, 101, "vtenant")
	if _, err := s.DenyEgress(ctx, "pve1", 101); err != nil {
		t.Fatal(err)
	}
	f.fail = func(method, path string) bool { return method == "PUT" && strings.HasSuffix(path, "/firewall/options") }
	f.writes = nil
	if err := s.AllowEgress(ctx, "pve1", 101); err == nil {
		t.Fatal("a failed policy write answered ok")
	}
	if vm.opts["policy_out"] != "DROP" || len(platformRules(vm)) != 2 || len(f.writes) != 0 {
		t.Fatalf("after a failed policy write: options %v, rules %+v, writes %v", vm.opts, vm.rules, f.writes)
	}
	f.fail = nil
	if err := s.AllowEgress(ctx, "pve1", 101); err != nil {
		t.Fatal(err)
	}
	if vm.opts["policy_out"] != "ACCEPT" || len(platformRules(vm)) != 0 || !strings.HasSuffix(f.writes[0], "/firewall/options") {
		t.Fatalf("allow: options %v, rules %+v, writes %v (the policy first)", vm.opts, vm.rules, f.writes)
	}
}

// Rule A14 (inside the service): a worker node's and a load balancer's firewall are the platform's.
func TestEgressTargetRefusesWhatThePlatformOwns(t *testing.T) {
	ctx := context.Background()
	f, s := newSandboxFake(t)
	egressVM(f, 101, "vtenant")
	worker := egressVM(f, 102, "vtenant")
	worker.tags = "proxcloud;" + WorkerTagPrefix + "c1"
	lb := egressVM(f, 103, "vtenant")
	lb.tags = "proxcloud;" + LBTag("lb1")
	if srv, err := s.EgressTarget(ctx, "p1", "101"); err != nil || srv.VMID != 101 || srv.UUID == "" {
		t.Fatalf("a server: %+v %v", srv, err)
	}
	var ce *ConflictError
	for _, id := range []string{"102", "103"} {
		if _, err := s.EgressTarget(ctx, "p1", id); !errors.As(err, &ce) {
			t.Errorf("vm %s: %v, want a 409", id, err)
		}
	}
	if _, err := s.EgressTarget(ctx, "p2", "101"); !errors.Is(err, ErrNotInProject) {
		t.Errorf("another project's server: %v", err)
	}
}

// Rule A9, the server part, as the sync reads it: a filtered server reads as enforced; ACCEPT, enable=0 or a NIC
// without firewall=1 (a restore of a backup taken before the flip, a hand edit) does not; a changed resolver shows.
func TestReadEgress(t *testing.T) {
	ctx := context.Background()
	f, s := newSandboxFake(t)
	vm := egressVM(f, 101, "vtenant")
	if _, err := s.DenyEgress(ctx, "pve1", 101); err != nil {
		t.Fatal(err)
	}
	f.writes = nil
	st, err := s.ReadEgress(ctx, "pve1", 101)
	if err != nil || !st.Enforced || !st.RulesMatch || st.UUID == "" || len(f.writes) != 0 {
		t.Fatalf("a filtered server: %+v %v, writes %v", st, err, f.writes)
	}
	for name, edit := range map[string]func(){
		"policy ACCEPT":      func() { vm.opts["policy_out"] = "ACCEPT" },
		"firewall off":       func() { vm.opts["enable"] = "0" },
		"a NIC not filtered": func() { vm.cfg["net0"] = "virtio=BC:24:11:00:00:01,bridge=vtenant" },
	} {
		edit()
		if st, err := s.ReadEgress(ctx, "pve1", 101); err != nil || st.Enforced {
			t.Errorf("%s: %+v %v, want not enforced", name, st, err)
		}
		// The sync's repair: the same write as a deny, and the server reads as filtered again.
		if _, err := s.DenyEgress(ctx, "pve1", 101); err != nil {
			t.Fatal(err)
		}
		if st, err := s.ReadEgress(ctx, "pve1", 101); err != nil || !st.Enforced {
			t.Errorf("%s, repaired: %+v %v", name, st, err)
		}
	}
	vm.cfg["nameserver"] = "9.9.9.9"
	if st, _ := s.ReadEgress(ctx, "pve1", 101); !st.Enforced || st.RulesMatch {
		t.Errorf("a changed resolver: %+v, want enforced with rules to rewrite", st)
	}
	// A second copy of a platform rule (a create and the sync's repair adding it at once) does not read as matching,
	// and the repair leaves one copy: without that every later pass would write and audit the server again.
	if _, err := s.DenyEgress(ctx, "pve1", 101); err != nil {
		t.Fatal(err)
	}
	vm.rules = append(vm.rules, platformRules(vm)...)
	if st, _ := s.ReadEgress(ctx, "pve1", 101); st.RulesMatch {
		t.Errorf("duplicated platform rules read as matching: %+v", vm.rules)
	}
	if _, err := s.DenyEgress(ctx, "pve1", 101); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.ReadEgress(ctx, "pve1", 101); !st.Enforced || !st.RulesMatch || len(platformRules(vm)) != 2 {
		t.Errorf("after the repair of a duplicate: %+v, rules %+v", st, vm.rules)
	}
}

// Rule A11: after deny, a NIC change (SecureVM), a group attach and detach, a power action and a sync's read leave
// DROP and the platform's rules in place.
func TestFilteredServerKeepsDropAcrossOtherWrites(t *testing.T) {
	ctx := context.Background()
	f, s := newSandboxFake(t)
	vm := egressVM(f, 101, "vtenant")
	if _, err := s.DenyEgress(ctx, "pve1", 101); err != nil {
		t.Fatal(err)
	}
	group, err := s.CreateSecurityGroup(ctx, "p1", "app")
	if err != nil {
		t.Fatal(err)
	}
	for name, step := range map[string]func() error{
		"NIC change": func() error { return s.SecureVM(ctx, "pve1", 101) },
		"group attach": func() error {
			return s.AttachSecurityGroup(ctx, "p1", "101", group)
		},
		"group detach": func() error { return s.DetachSecurityGroup(ctx, "p1", "101", group) },
		"power action": func() error { _, err := s.PowerAction(ctx, "p1", "101", "REBOOT"); return err },
		"sync read":    func() error { _, err := s.ReadEgress(ctx, "pve1", 101); return err },
	} {
		if err := step(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if vm.opts["policy_out"] != "DROP" || len(platformRules(vm)) != 2 {
			t.Fatalf("after %s: options %v, rules %+v", name, vm.opts, vm.rules)
		}
	}
}

// Rule A11 for a create: a server made from an image of a filtered server reads ACCEPT and has none of the platform's
// rules; a create with deny records the server, then writes the rules, then DROP, all before the first boot.
func TestCreateServerWritesItsOutboundPolicy(t *testing.T) {
	ctx := context.Background()
	f, s := newSandboxFake(t)
	tpl := egressVM(f, 9000, "vtenant")
	if _, err := s.DenyEgress(ctx, "pve1", 9000); err != nil {
		t.Fatal(err)
	}
	tpl.pool = "pc-templates"
	create := func(req CreateServerReq) *fakeVM {
		t.Helper()
		req.ProjectID, req.TemplateVMID, req.TemplateNode, req.Spec = "p1", 9000, "pve1", ServerSpec{Slug: "s", VCPUs: 1, RAMMb: 512}
		cr, err := s.CreateServer(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := strconv.Atoi(cr.ExternalID)
		return f.vms[id]
	}
	open := create(CreateServerReq{Name: "open"})
	if open.opts["policy_out"] != "ACCEPT" || len(platformRules(open)) != 0 {
		t.Fatalf("from an image of a filtered server: options %v, rules %+v", open.opts, open.rules)
	}

	var recorded []string
	filtered := create(CreateServerReq{Name: "filtered", EgressDeny: true, RecordEgress: func(_ context.Context, vmid int, uuid string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		vm := f.vms[vmid]
		// The record comes first: nothing of the filter is on the new VM yet.
		recorded = append(recorded, fmt.Sprintf("uuid=%s platform rules=%d", uuid, len(platformRules(vm))))
		return nil
	}})
	if filtered.opts["policy_out"] != "DROP" || len(platformRules(filtered)) != 2 || len(recorded) != 1 ||
		recorded[0] != "uuid=00000000-0000-4000-8000-000000009000 platform rules=0" {
		t.Fatalf("a create with deny: options %v, rules %+v, recorded %v", filtered.opts, filtered.rules, recorded)
	}

	// A failed record makes no filtered server: the create fails and its VM goes.
	_, err := s.CreateServer(ctx, CreateServerReq{ProjectID: "p1", Name: "x", TemplateVMID: 9000, TemplateNode: "pve1",
		Spec: ServerSpec{Slug: "s", VCPUs: 1, RAMMb: 512}, EgressDeny: true,
		RecordEgress: func(context.Context, int, string) error { return errors.New("db down") }})
	if err == nil {
		t.Fatal("a create whose record failed answered ok")
	}
}

// Rule A11 by construction: no Go file but egress.go names a tenant server's policy_out. The others are the platform's
// own VMs (Kubernetes workers, the sandbox workers and their entry), which are never a tenant's server.
func TestOnlyEgressNamesPolicyOut(t *testing.T) {
	allowed := map[string]bool{
		"internal/cloud/pve/egress.go":       true,
		"internal/cloud/pve/workerfw.go":     true,
		"internal/cloud/pve/sandboxfw.go":    true,
		"internal/cloud/pve/sandboxentry.go": true,
	}
	root := filepath.Join("..", "..", "..")
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			if strings.Contains(string(b), `"policy_out"`) && !allowed[filepath.ToSlash(rel)] {
				t.Errorf("%s names policy_out: only SET_EGRESS_POLICY and CreateServer may (egress.go)", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
