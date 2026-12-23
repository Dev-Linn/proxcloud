package platformlife

// nodeleg.go — the node leg command of an installation (GET /admin/setup/proxmox-script?installation=<id>&leg=…):
// pve.LegScript with the values of this site, and refused where the command does not belong. Reads only.

import (
	"context"
	"fmt"
	"net/netip"
	"slices"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// LegRefused is a node leg command that was not made: the layout has no use for it, or the address is not free for it.
type LegRefused struct{ Message string }

func (e *LegRefused) Error() string { return e.Message }

// LegScript is the node leg command for this installation: leg is the node's address on the platform network, "" to
// keep the one the node has. Every other error than LegRefused is a Proxmox that could not be read.
func (in *Installation) LegScript(ctx context.Context, c *pve.Client, tenants externalservice.PVENetwork, leg string) (string, error) {
	no := func(format string, a ...any) (string, error) {
		return "", &LegRefused{Message: fmt.Sprintf(format, a...)}
	}
	zones, vnets, err := sdnLayout(ctx, c)
	if err != nil {
		return "", err
	}
	if _, why := in.legZone(tenants, zones, vnets); why != "" {
		return no("%s", why)
	}
	n := in.Spec.Network
	prefix, err := netip.ParsePrefix(n.Prefix)
	if err != nil {
		return no("spec.network.prefix %q is not an IPv4 network.", n.Prefix)
	}
	pool, err := externalservice.ParseCIDRPool(tenants.CIDRPool)
	if err != nil {
		return no("The provider has no usable tenant pool (config.network.cidrPool): %s.", err)
	}
	var addr netip.Addr
	if leg != "" {
		if addr, err = netip.ParseAddr(leg); err != nil || !prefix.Contains(addr) || addr == prefix.Addr() || addr == lastAddr(prefix) {
			return no("leg %q is not a host address in %s.", leg, prefix)
		}
		if what := in.uses(addr, prefix); what != "" {
			return no("leg %s is %s. Choose an address of %s that nothing uses.", addr, what, prefix)
		}
	}
	script, err := pve.LegScript(n.Bridge, prefix, pool, addr)
	if err != nil {
		return no("%s.", err)
	}
	return script, nil
}

func sdnLayout(ctx context.Context, c *pve.Client) (zones []pve.SDNZone, vnets []pve.SDNVnet, err error) {
	if zones, err = c.ListSDNZones(ctx); err == nil {
		vnets, err = c.ListSDNVnets(ctx)
	}
	return zones, vnets, err
}

// legZone is the SDN zone of the platform bridge when a node may need a leg on it, else why none does. The node leg
// command and the guard of an SDN apply (legBridges) share it: what pauses a site's network changes, the command
// repairs. tenants is the network config of the installation's provider.
func (in *Installation) legZone(tenants externalservice.PVENetwork, zones []pve.SDNZone, vnets []pve.SDNVnet) (zone, why string) {
	n := in.Spec.Network
	if n.Routed() {
		return "", "The platform network is of mode routed: the node holds its gateway and needs no leg."
	}
	if n.VLAN != 0 {
		return "", fmt.Sprintf("The platform network is the VLAN tag %d on the bridge %s. An address on that bridge is not in the VLAN, so the node leg command does not cover this layout.", n.VLAN, n.Bridge)
	}
	kind := func(zone string) string {
		if i := slices.IndexFunc(zones, func(z pve.SDNZone) bool { return z.Zone == zone }); i >= 0 {
			return zones[i].Type
		}
		return ""
	}
	i := slices.IndexFunc(vnets, func(v pve.SDNVnet) bool { return v.Vnet == n.Bridge })
	if i < 0 || kind(vnets[i].Zone) != "vlan" {
		return "", fmt.Sprintf("The platform bridge %s is not a vnet of a VLAN zone in Proxmox. The node leg command is made for that layout only: on another bridge the node may route the platform network itself.", n.Bridge)
	}
	// A tenant's network stays in its zone when the operator makes another one the default, and is translated as before.
	if slices.ContainsFunc(vnets, func(v pve.SDNVnet) bool {
		_, _, tenant := pve.SplitOwnershipAlias(v.Alias)
		return tenant && kind(v.Zone) != "vlan"
	}) {
		return vnets[i].Zone, ""
	}
	def, ok := tenants.Zones[tenants.DefaultZone]
	if !ok {
		return "", "The provider names no default zone (config.network.defaultZone), so there is no tenant traffic to send over a leg."
	}
	// As Proxmox has it, as for the tenant-path row: a zone made by hand may be of another kind than the config says.
	if k := kind(def.Key); k == "vlan" || (k == "" && def.Type() == "vlan") {
		return "", fmt.Sprintf("The provider's default zone %s is a VLAN zone: no Proxmox node translates tenant traffic there, your router carries it. No node needs a leg.", def.Key)
	}
	return vnets[i].Zone, ""
}

// legBridges are the platform bridges of all on which a node of c's cluster may need a leg, with their zones. provider
// answers an installation's provider, nil when it is gone. A removed installation has no machine left that a lost leg
// cuts off.
func legBridges(ctx context.Context, c *pve.Client, all []Installation, provider func(context.Context, string) (*externalservice.ExternalService, error)) (map[string]string, error) {
	all = slices.DeleteFunc(all, func(in Installation) bool { return in.Status.Phase == PhaseRemoved })
	if len(all) == 0 {
		return nil, nil
	}
	zones, vnets, err := sdnLayout(ctx, c)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, in := range all {
		es, err := provider(ctx, in.ServiceID)
		if err != nil {
			return nil, err
		}
		if es == nil {
			continue
		}
		if zone, _ := in.legZone(es.PVENetworkConfig(), zones, vnets); zone != "" {
			out[in.Spec.Network.Bridge] = zone
		}
	}
	return out, nil
}

// uses says what of the installation a holds or may come to hold, "" for nothing.
func (in *Installation) uses(a netip.Addr, prefix netip.Prefix) string {
	s := in.Spec
	points := [][2]string{{s.Network.Gateway, "the gateway of the platform network"}, {s.Seed.Address, "the seed's address"}}
	var ranges [][2]string
	for _, c := range s.Clusters {
		points = append(points, [2]string{c.Endpoint, "the platform's API address"})
		ranges = append(ranges, [2]string{c.NodeRange, "node"}, [2]string{c.MetalLBRange, "load balancer"})
	}
	if s.Sandbox != nil {
		points = append(points, [2]string{s.Sandbox.ProxyAddress, "the address of sandbox-proxy"})
		if p, err := netip.ParsePrefix(s.Sandbox.NodeRange); err == nil && p.Contains(a) {
			return "in the sandbox node range " + s.Sandbox.NodeRange
		}
	}
	for _, p := range points {
		if v, err := netip.ParseAddr(p[0]); err == nil && v == a {
			return p[1]
		}
	}
	for _, r := range ranges {
		if v, ok := parseRange("", r[0], prefix, func(string, ...any) {}); ok && v.contains(a) {
			return "in the " + r[1] + " range " + r[0]
		}
	}
	return ""
}
