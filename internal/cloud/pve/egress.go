package pve

// egress.go — a server's outbound filter (egressPolicy). A server is `allow` (policy_out ACCEPT, what every server ran
// with before) or `deny`: policy_out DROP, so only what its groups' outbound rules name leaves, plus the platform's
// own ACCEPTs: UDP and TCP 53 to the resolver the server was really given (spike V4; DHCP needs no rule, `dhcp: 1`
// lets the lease through). Rule A11: this file is the one place a tenant server's policy_out is written, by
// SET_EGRESS_POLICY, by CreateServer and by the sync's repair; every other path leaves the option as it is.

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
)

// EgressRuleComment marks the direct VM rules the platform writes on a server whose outbound traffic is filtered.
const EgressRuleComment = "proxcloud:egress"

// EgressServer is a server whose outbound policy may be changed: never a worker node or a load balancer's VM.
type EgressServer struct {
	Node string
	VMID int
	// UUID is the VM's smbios uuid: the record names it, so a vmid that changed hands is never filtered for the old VM.
	UUID string
}

// EgressTarget resolves a server of the project for an outbound policy change and refuses what the platform owns:
// a worker's firewall is the cluster's, a load balancer's VM carries its listeners' rules.
func (s *Service) EgressTarget(ctx context.Context, projectID, serverExtID string) (EgressServer, error) {
	vm, err := s.ResolveVM(ctx, projectID, serverExtID)
	if err != nil {
		return EgressServer{}, err
	}
	if vm == nil {
		return EgressServer{}, fmt.Errorf("%w: server %s", ErrNotInProject, serverExtID)
	}
	if vm.NodeDown || vm.StatusErr != nil {
		return EgressServer{}, conflictf("Server %s cannot be read right now: its node does not answer", vm.Name)
	}
	if IsWorkerVM(vm.Tags) {
		return EgressServer{}, conflictf("This server is a worker node of a Kubernetes cluster. Its firewall is the cluster's: its outbound traffic cannot be filtered here")
	}
	if err := refuseAppliance(vm); err != nil {
		return EgressServer{}, err
	}
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	if err != nil {
		return EgressServer{}, err
	}
	return EgressServer{Node: vm.Node, VMID: vm.VMID, UUID: vmConfigUUID(cfg)}, nil
}

// EgressResolvers is where the server sends DNS: on a DHCP zone the vnet's gateway (the node's dnsmasq hands it out),
// otherwise the VM's own cloud-init nameserver, else the node's DNS, which Proxmox's cloud-init drive gives a server
// that sets none (spike V4: 1.1.1.1 on the lab). IPv4 only: networks are IPv4 only.
// ponytail: the node's DNS is read on the node the server runs on now; a site whose nodes resolve through different
// servers would see a moved server's rule follow the new node (with an audit row) while the guest keeps what its
// first boot was given. Read the guest's own resolv.conf through the agent if that ever matters.
func (s *Service) EgressResolvers(ctx context.Context, node string, cfg VMConfig) ([]string, error) {
	var out []string
	if br := nicBridge(cfg.Str("net0")); br != "" {
		vnets, err := s.C.ListSDNVnets(ctx)
		if err != nil {
			return nil, err
		}
		if i := slices.IndexFunc(vnets, func(v SDNVnet) bool { return v.Vnet == br }); i >= 0 {
			zones, err := s.C.ListSDNZones(ctx)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(zones, func(z SDNZone) bool { return z.Zone == vnets[i].Zone && z.DHCP != "" }) {
				subs, err := s.C.ListSDNSubnets(ctx, br)
				if err != nil {
					return nil, err
				}
				for _, sub := range subs {
					out = append(out, sub.Gateway)
				}
				return ipv4Only(out), nil
			}
		}
	}
	dns, err := s.C.GuestDNS(ctx, node, cfg)
	if err != nil {
		return nil, err
	}
	return ipv4Only(dns), nil
}

func ipv4Only(addrs []string) []string {
	var out []string
	for _, a := range addrs {
		if ip, err := netip.ParseAddr(a); err == nil && ip.Is4() && !slices.Contains(out, ip.String()) {
			out = append(out, ip.String())
		}
	}
	slices.Sort(out)
	return out
}

// egressRules is what the platform opens on a filtered server: UDP and TCP 53 to each resolver, nothing else (A18).
func egressRules(resolvers []string) []FirewallRule {
	var out []FirewallRule
	for _, r := range resolvers {
		for _, proto := range []string{"udp", "tcp"} {
			out = append(out, FirewallRule{Type: "out", Action: "ACCEPT", Proto: proto, Dest: r, DPort: "53", Enable: 1, Comment: EgressRuleComment})
		}
	}
	return out
}

func sameEgressRule(a, b FirewallRule) bool {
	return a.Type == b.Type && a.Action == b.Action && a.Proto == b.Proto && a.Dest == b.Dest && a.DPort == b.DPort &&
		a.Source == "" && b.Source == "" && a.SPort == "" && b.SPort == "" && a.Macro == "" && b.Macro == "" &&
		a.ICMPType == "" && b.ICMPType == "" && a.Enable == 1
}

// egressRulesMatch reports whether the VM's rules marked as the platform's are exactly want.
func egressRulesMatch(rules, want []FirewallRule) bool {
	var ours []FirewallRule
	for _, r := range rules {
		if r.Comment == EgressRuleComment {
			ours = append(ours, r)
		}
	}
	if len(ours) != len(want) {
		return false
	}
	for _, w := range want {
		if !slices.ContainsFunc(ours, func(r FirewallRule) bool { return sameEgressRule(r, w) }) {
			return false
		}
	}
	return true
}

// setEgressRules makes the VM's platform rules exactly want: a rule of the platform's that is not wanted, or a second
// copy of one that is, goes (one delete per read, with that list's digest: a delete moves every rule below it), then
// each missing one is added. A rule that is not the platform's is never touched. Without the copy check a duplicate
// (a create and the sync's repair adding the same rule at once) would never match egressRulesMatch again, and every
// sync pass would write and audit the server for good.
func (s *Service) setEgressRules(ctx context.Context, node string, vmid int, want []FirewallRule) error {
	for {
		rules, err := s.C.ListVMFirewallRules(ctx, node, vmid)
		if err != nil {
			return err
		}
		i := -1
		for j, r := range rules {
			if r.Comment != EgressRuleComment {
				continue
			}
			wanted := slices.ContainsFunc(want, func(w FirewallRule) bool { return sameEgressRule(r, w) })
			copied := slices.ContainsFunc(rules[:j], func(p FirewallRule) bool { return p.Comment == EgressRuleComment && sameEgressRule(p, r) })
			if !wanted || copied {
				i = j
				break
			}
		}
		if i < 0 {
			for _, w := range want {
				if !slices.ContainsFunc(rules, func(r FirewallRule) bool { return r.Comment == EgressRuleComment && sameEgressRule(r, w) }) {
					if err := s.C.AddVMFirewallRule(ctx, node, vmid, w); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := s.C.DeleteVMFirewallRule(ctx, node, vmid, rules[i].Pos, rules[i].Digest); err != nil {
			return err
		}
	}
}

// DenyEgress puts a server's outbound filter in force, in this order (rule A13): the platform's DNS rules, firewall=1
// on every NIC, then enable and policy_out DROP. A failed step stops there: the policy is never written before the
// rules, so a server is never cut off from its resolver by a half-done change. It answers the resolvers it opened.
func (s *Service) DenyEgress(ctx context.Context, node string, vmid int) ([]string, error) {
	cfg, err := s.C.GetVMConfig(ctx, node, vmid)
	if err != nil {
		return nil, err
	}
	resolvers, err := s.EgressResolvers(ctx, node, cfg)
	if err != nil {
		return nil, err
	}
	if len(resolvers) == 0 {
		return nil, conflictf("The DNS servers of this server cannot be told (no IPv4 resolver on its network or its node): its outbound traffic is not filtered, or it could resolve no name")
	}
	if err := s.setEgressRules(ctx, node, vmid, egressRules(resolvers)); err != nil {
		return nil, err
	}
	if params := nicFirewallParams(cfg); len(params) > 0 {
		up, err := s.C.SetVMConfig(ctx, node, vmid, params)
		if err == nil {
			err = s.C.WaitTask(ctx, up)
		}
		if err != nil {
			return nil, err
		}
	}
	return resolvers, s.C.SetVMFirewallOptions(ctx, node, vmid, map[string]string{"enable": "1", "policy_out": "DROP"})
}

// AllowEgress opens a server's outbound traffic again: policy_out ACCEPT first (a failure changes nothing), then the
// platform's rules go. Rules left by a failure after the first step are ACCEPTs under an ACCEPT policy: no opening.
func (s *Service) AllowEgress(ctx context.Context, node string, vmid int) error {
	if err := s.writeOpenEgress(ctx, node, vmid); err != nil {
		return err
	}
	return s.setEgressRules(ctx, node, vmid, nil)
}

// writeOpenEgress is the policy every server is created with unless its create asks for deny. Written explicitly: a
// clone inherits its source's firewall options, and a server made from an image of a filtered server would otherwise
// start with DROP and none of the platform's rules.
func (s *Service) writeOpenEgress(ctx context.Context, node string, vmid int) error {
	return s.C.SetVMFirewallOptions(ctx, node, vmid, map[string]string{"policy_out": "ACCEPT"})
}

// EgressState is what one read of a filtered server found.
type EgressState struct {
	// UUID is the VM's smbios uuid as read now.
	UUID string
	// Enforced: the firewall is on, policy_out is DROP and every NIC has firewall=1.
	Enforced bool
	// RulesMatch: the platform's rules are exactly the DNS rules to the resolvers the server has now.
	RulesMatch bool
}

// ReadEgress reads what decides whether a filtered server is filtered: its firewall options, its NICs and its rules.
// A restore from a backup taken before the flip, or a hand edit, shows here (rule A9, the server part).
func (s *Service) ReadEgress(ctx context.Context, node string, vmid int) (EgressState, error) {
	cfg, err := s.C.GetVMConfig(ctx, node, vmid)
	if err != nil {
		return EgressState{}, err
	}
	opts, err := s.C.GetVMFirewallOptions(ctx, node, vmid)
	if err != nil {
		return EgressState{}, err
	}
	resolvers, err := s.EgressResolvers(ctx, node, cfg)
	if err != nil {
		return EgressState{}, err
	}
	rules, err := s.C.ListVMFirewallRules(ctx, node, vmid)
	if err != nil {
		return EgressState{}, err
	}
	return EgressState{
		UUID:       vmConfigUUID(cfg),
		Enforced:   fmt.Sprint(opts["enable"]) == "1" && fmt.Sprint(opts["policy_out"]) == "DROP" && len(nicFirewallParams(cfg)) == 0,
		RulesMatch: egressRulesMatch(rules, egressRules(resolvers)),
	}, nil
}

// GroupServers lists the vmids of the project's servers (not images) whose firewall references the group: the
// "N of M servers" an outbound rule of the group is enforced on.
func (s *Service) GroupServers(ctx context.Context, projectID, groupID string) ([]int, error) {
	vms, err := s.poolFirewallVMs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, vm := range vms {
		if vm.Template == 1 {
			continue
		}
		rules, err := s.C.ListVMFirewallRules(ctx, vm.Node, vm.VMID)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(rules, func(r FirewallRule) bool { return r.Type == "group" && r.Action == groupID }) {
			out = append(out, vm.VMID)
		}
	}
	return out, nil
}
