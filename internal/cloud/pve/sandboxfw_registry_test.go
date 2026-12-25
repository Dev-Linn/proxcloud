package pve

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The registry's opening comes to machines that run, one after the other. The release gate takes a machine with the new
// rules, one with the same rules without the registry, one that holds both groups for a moment, and any mix of them, and
// nothing else: before, cold starts and creates were refused from the setting to the last machine.
func TestFenceGateWhileTheRegistryOpens(t *testing.T) {
	ctx := context.Background()
	for name, before := range map[string]SandboxFirewall{"shared": sharedSandbox(), "separate": separateSandbox()} {
		t.Run(name, func(t *testing.T) {
			f, s := newSandboxFake(t)
			a := f.addVM(121, "w1", SandboxPool, "virtio=BC:24:11:00:00:01,bridge=vmbr0,tag=140")
			f.addVM(122, "w2", SandboxPool, "virtio=BC:24:11:00:00:02,bridge=vmbr0,tag=140")
			open := map[string]string{"w1": "192.168.140.66", "w2": "192.168.140.67"}
			secure := func(fw SandboxFirewall, names ...string) string {
				t.Helper()
				p, err := s.StartSandboxPass(ctx, fw)
				if err != nil {
					t.Fatal(err)
				}
				for _, w := range p.Workers {
					if slices.Contains(names, w.Name) {
						if st, err := p.Secure(ctx, w, open[w.Name]); err != nil || !st.Secured {
							t.Fatalf("%s: %+v %v", w.Name, st, err)
						}
					}
				}
				return p.Group()
			}
			after := before
			after.RegistryAddress, after.RegistryPort = "192.168.140.250", 443
			gate := func(what string, ok, all bool) {
				t.Helper()
				if err := s.CheckSandboxFence(ctx, after, open); (err == nil) != ok {
					t.Errorf("%s: the gate says %v", what, err)
				}
				if err := s.CheckSandboxFenceCurrent(ctx, after, open); (err == nil) != all {
					t.Errorf("%s: every machine has the opening: %v", what, err)
				}
			}
			old := secure(before, "w1", "w2")
			gate("the setting is written, no pass has run", true, false)
			group := secure(after) // the group is there, no machine has it
			gate("the new group is made", true, false)
			a.rules = append([]FirewallRule{{Type: "group", Action: group, Enable: 1}}, a.rules...)
			gate("a machine holds both groups", true, false)
			secure(after, "w1")
			gate("one machine moved", true, false)

			// Not taken: the old group with another rule in it, a group of another setting, a rule beside the group, the
			// old group switched off, the options, and the address the machine is pinned to.
			whole := f.groups[old]
			f.groups[old] = append(slices.Clone(whole), FirewallRule{Type: "out", Action: "ACCEPT", Proto: "tcp", Dest: "198.51.100.7", Enable: 1, Comment: sandboxComment})
			if err := s.CheckSandboxFence(ctx, after, open); !errors.Is(err, ErrSandboxDrift) {
				t.Errorf("a rule more in the group before: %v", err)
			}
			f.groups[old] = whole
			b := f.vms[122]
			for what, change := range map[string]func(){
				"a rule beside the group": func() { b.rules = append(b.rules, FirewallRule{Type: "in", Action: "ACCEPT", Enable: 1}) },
				"the group switched off":  func() { b.rules[0].Enable = 0 },
				"no group":                func() { b.rules = nil },
				"the filter off":          func() { b.opts["ipfilter"] = "0" },
			} {
				rules, filter := slices.Clone(b.rules), b.opts["ipfilter"]
				change()
				gate(what, false, false)
				b.rules, b.opts["ipfilter"] = rules, filter
			}
			gate("as it was", true, false)
			for what, other := range map[string]func(*SandboxFirewall){
				"another registry":      func(fw *SandboxFirewall) { fw.RegistryAddress = "192.168.140.101" },
				"another port":          func(fw *SandboxFirewall) { fw.RegistryPort = 5000 },
				"a resolver more":       func(fw *SandboxFirewall) { fw.DNS = append(slices.Clone(fw.DNS), "198.51.100.53") },
				"a denied network less": func(fw *SandboxFirewall) { fw.Deny = []string{"198.51.100.0/24"} },
			} {
				fw := after
				other(&fw)
				secure(fw, "w2")
				if err := s.CheckSandboxFence(ctx, after, open); err == nil || !strings.Contains(err.Error(), "does not carry the current firewall") {
					t.Errorf("a machine fenced for %s: %v", what, err)
				}
			}
			// Without a registry the gate is as strict as it was: a machine that still opens one is refused.
			secure(after, "w1", "w2")
			gate("every machine moved", true, true)
			if err := s.CheckSandboxFence(ctx, before, open); err == nil {
				t.Error("a machine wider than the setting passes")
			}
		})
	}
}
