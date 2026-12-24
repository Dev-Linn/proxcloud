package externalservice

// clusters.go: the rules between the Proxmox providers of one portal. One provider is one cluster and one region. The
// region key is set once: rows, volume handles and Kubernetes labels carry it. No two clusters may hand out the same
// public address or cut tenant networks from the same range, and what depends on how they are wired (VLAN tags, the
// EVPN ASN, private ranges) is asked. All of it is checked by the admin API when a provider is saved, under
// PVEProvidersLock.

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// PVEProvidersLock is the advisory lock (pgdoc.DB.LockXact) of every write that compares Proxmox providers with each
// other, of every write of the one a Kubernetes provider names and of every delete of a provider: what a write has checked
// is still there when it commits. It is taken before the lock of any provider's row, and after the one of a platform run.
const PVEProvidersLock = "proxmox-providers"

// DefaultASN is the ASN of an EVPN zone that names none (pve.Service.EnsureZone).
const DefaultASN = 65000

// PVERegionInEffect is the region the provider's resources carry: its own, or fallback (PROXCLOUD_DEFAULT_REGION),
// which a project is bound with when the provider names none. It is the key as the callers use it, blanks and all: they
// look the switches in services up by it.
func (e *ExternalService) PVERegionInEffect(fallback string) string {
	if r := e.PVERegion(); strings.TrimSpace(r) != "" {
		return r
	}
	return fallback
}

// SetNewPVERegion checks the region of a Proxmox provider that is about to be stored and writes the one in effect into
// its config: one key, the same in region, regions and the switches of services, that no other Proxmox provider has.
func (e *ExternalService) SetNewPVERegion(others []ExternalService, fallback string) error {
	region := strings.TrimSpace(e.PVERegionInEffect(fallback))
	switch names := e.RegionNames(); {
	case len(names) == 0:
		e.Config["regions"] = map[string]any{region: map[string]any{}}
	case len(names) > 1 || names[0] != region:
		return fmt.Errorf("config.regions must have one entry, the region in config.region (%q), not %s: one Proxmox cluster is one region", region, strings.Join(names, ", "))
	}
	if err := e.switchesOnlyFor(region, func(string, string) bool { return false }); err != nil {
		return err
	}
	for i := range others {
		if strings.TrimSpace(others[i].PVERegionInEffect(fallback)) == region {
			return fmt.Errorf("the region %q is already the one of the Proxmox provider %q. Give this cluster a short key of its own, for example sg2: it is set once and never changes. The name customers see is config.regions.<region>.displayName", region, others[i].Name)
		}
	}
	e.Config["region"] = region
	return nil
}

// switchesOnlyFor refuses a switch in config.services for another region than the provider's, but for those old allows.
func (e *ExternalService) switchesOnlyFor(region string, old func(slug, region string) bool) error {
	services, _ := e.Config["services"].(map[string]any)
	for _, slug := range sortedKeys(services) {
		on, _ := services[slug].(map[string]any)
		for _, r := range sortedKeys(on) {
			if r != region && !old(slug, r) {
				return fmt.Errorf("config.services.%s names the region %q, but the provider's region is %q", slug, r, region)
			}
		}
	}
	return nil
}

// PVERegionChange refuses a save that gives a stored Proxmox provider another region, or one more, in region, regions or
// services. Names and countries of its region may change, and an old provider with several regions may keep them, or drop
// those that are not in effect.
func PVERegionChange(stored, next *ExternalService, fallback string) error {
	region := stored.PVERegionInEffect(fallback)
	if r := next.PVERegionInEffect(fallback); r != region {
		return fmt.Errorf("the region of a Proxmox provider is set once: it is %q and cannot become %q. The name customers see can change (config.regions.%s.displayName). "+
			"If the key is wrong and nobody uses this cluster yet, delete the provider and add it again", region, r, region)
	}
	old, names := stored.RegionNames(), next.RegionNames()
	for _, n := range names {
		if n != region && !slices.Contains(old, n) {
			return fmt.Errorf("config.regions cannot get the region %q: one Proxmox cluster is one region, and this one is %q", n, region)
		}
	}
	if slices.Contains(old, region) && !slices.Contains(names, region) {
		return fmt.Errorf("config.regions must keep the provider's region %q", region)
	}
	switches, _ := stored.Config["services"].(map[string]any)
	return next.switchesOnlyFor(region, func(slug, r string) bool {
		on, _ := switches[slug].(map[string]any)
		_, had := on[r]
		return had || slices.Contains(old, r)
	})
}

// SharedRangesError refuses to attach a project to a provider that would give it a file server and two Proxmox clusters
// whose tenant networks use the same addresses (project.Handler.BootstrapOnto). Msg is for the operator.
type SharedRangesError struct{ Msg string }

func (e *SharedRangesError) Error() string { return e.Msg }

// Span is a range of numbers with both ends in it: IPv4 addresses, VLAN tags or an ASN.
type Span struct{ Lo, Hi uint32 }

func u32(a netip.Addr) uint32 {
	b := a.As4()
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func addrOf(n uint32) string {
	return netip.AddrFrom4([4]byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}).String()
}

func prefixSpan(p netip.Prefix) Span {
	lo := u32(p.Masked().Addr())
	return Span{lo, lo | uint32(uint64(1)<<(32-p.Bits())-1)}
}

// Pool is what ProxCloud may hand out of the network, in the order of its ranges: the ranges, or the whole CIDR, without
// the network and broadcast address, the gateway and the excluded addresses. ok is false for an unusable pool. IPv4 only.
func (pn PVEPublicNetwork) Pool() (spans []Span, prefix int, ok bool) {
	cidr, err := netip.ParsePrefix(pn.CIDR)
	if err != nil || !cidr.Addr().Is4() || cidr.Bits() > 30 {
		return nil, 0, false
	}
	whole := prefixSpan(cidr)
	spans = []Span{whole}
	if len(pn.Ranges) > 0 {
		spans = nil
		for _, r := range pn.Ranges {
			lo, hi, _ := strings.Cut(r, "-")
			a, aerr := netip.ParseAddr(strings.TrimSpace(lo))
			b, berr := netip.ParseAddr(strings.TrimSpace(cmp.Or(hi, lo)))
			if aerr != nil || berr != nil || !cidr.Contains(a) || !cidr.Contains(b) || b.Less(a) {
				return nil, 0, false
			}
			spans = append(spans, Span{u32(a), u32(b)})
		}
	}
	taken := []uint32{whole.Lo, whole.Hi}
	for _, s := range append([]string{pn.Gateway}, pn.Exclude...) {
		if a, err := netip.ParseAddr(s); err == nil && a.Is4() {
			taken = append(taken, u32(a))
		}
	}
	for _, n := range taken {
		spans = without(spans, n)
	}
	return spans, cidr.Bits(), true
}

// Offers reports whether ProxCloud may hand out the address now.
func (pn PVEPublicNetwork) Offers(ip string) bool {
	a, err := netip.ParseAddr(ip)
	spans, _, ok := pn.Pool()
	return ok && err == nil && a.Is4() && Span{u32(a), u32(a)}.within(spans)
}

// without takes one number out of the spans.
func without(spans []Span, n uint32) (out []Span) {
	for _, s := range spans {
		if n < s.Lo || n > s.Hi {
			out = append(out, s)
			continue
		}
		if n > s.Lo {
			out = append(out, Span{s.Lo, n - 1})
		}
		if n < s.Hi {
			out = append(out, Span{n + 1, s.Hi})
		}
	}
	return out
}

func common(a, b []Span) (out []Span) {
	for _, x := range a {
		for _, y := range b {
			if lo, hi := max(x.Lo, y.Lo), min(x.Hi, y.Hi); lo <= hi {
				out = append(out, Span{lo, hi})
			}
		}
	}
	return out
}

// within reports whether every number of s is in one of the spans of all.
func (s Span) within(all []Span) bool {
	at := uint64(s.Lo) // past the last number of a uint32 at the end
	for at <= uint64(s.Hi) {
		i := slices.IndexFunc(all, func(o Span) bool { return uint64(o.Lo) <= at && at <= uint64(o.Hi) })
		if i < 0 {
			return false
		}
		at = uint64(all[i].Hi) + 1
	}
	return true
}

// The kinds of number space two clusters are compared in.
const (
	claimPublic  = "public"  // an address of the internet
	claimPrivate = "private" // an address of a public network that is not unique in the world
	claimPool    = "pool"    // the tenant range
	claimVLAN    = "vlan"
	claimASN     = "asn"
)

// claim is one part of a provider's network config that takes numbers of a kind. held: not the config but servers take
// them, which got them before the config changed.
type claim struct {
	kind, what string
	spans      []Span
	held       bool
}

var sharedAddressSpace = netip.MustParsePrefix("100.64.0.0/10")

func addressKind(a netip.Addr) string {
	if a.IsPrivate() || sharedAddressSpace.Contains(a) {
		return claimPrivate
	}
	return claimPublic
}

// PVEPeer is another Proxmox provider as a network config is compared with it: its config, and the public addresses its
// servers have. One that is no longer in the config is taken until it is released.
type PVEPeer struct {
	Name    string
	Network PVENetwork
	Held    []string
}

func (p PVEPeer) claims() []claim {
	out := p.Network.claims()
	var pools []Span
	for _, c := range out {
		if c.kind == claimPublic || c.kind == claimPrivate {
			pools = append(pools, c.spans...)
		}
	}
	held := map[string][]Span{}
	for _, ip := range p.Held {
		if a, err := netip.ParseAddr(ip); err == nil && a.Is4() {
			if s := (Span{u32(a), u32(a)}); !s.within(pools) {
				held[addressKind(a)] = append(held[addressKind(a)], s)
			}
		}
	}
	for _, kind := range sortedKeys(held) {
		out = append(out, claim{kind: kind, spans: held[kind], held: true})
	}
	return out
}

func (n PVENetwork) claims() (out []claim) {
	for _, pn := range n.PublicNetworks {
		spans, _, ok := pn.Pool()
		if !ok {
			continue // nothing is handed out of it
		}
		out = append(out, claim{kind: addressKind(netip.MustParsePrefix(pn.CIDR).Addr()), what: "the public network " + pn.ID, spans: spans})
	}
	if p, err := ParseCIDRPool(n.CIDRPool); err == nil {
		out = append(out, claim{kind: claimPool, what: p.String(), spans: []Span{prefixSpan(p)}})
	}
	for _, key := range sortedKeys(n.Zones) {
		switch z := n.Zones[key]; z.Type() {
		case "vlan":
			if z.VlanMin > 0 && z.VlanMin <= z.VlanMax {
				out = append(out, claim{kind: claimVLAN, what: fmt.Sprintf("the zone %s (VLAN %d to %d on %s)", key, z.VlanMin, z.VlanMax, z.Bridge), spans: []Span{{uint32(z.VlanMin), uint32(z.VlanMax)}}})
			}
		case "evpn":
			asn := uint32(cmp.Or(z.ASN, DefaultASN))
			out = append(out, claim{kind: claimASN, what: "the zone " + key, spans: []Span{{asn, asn}}})
		}
	}
	return out
}

// PVENetworkOverlaps compares the network config of a Proxmox provider with those of the others. refused is what no site
// needs: a public address or a tenant range in two clusters. asked is what only the operator can judge, because it is
// harmless between clusters that share no switch and no route reflector. An overlap that stored (the config being
// replaced, nil on a create) has already is not named again: the console sends the stored block back with every save, and
// a site may have run like that for long.
func PVENetworkOverlaps(next PVENetwork, stored *PVENetwork, others []PVEPeer) (refused, asked []string) {
	var before []claim
	if stored != nil {
		before = stored.claims()
	}
	for i := range others {
		theirs := others[i].claims()
		known := map[string][]Span{}
		for _, a := range before {
			for _, b := range theirs {
				if a.kind == b.kind {
					known[a.kind] = append(known[a.kind], common(a.spans, b.spans)...)
				}
			}
		}
		for _, a := range next.claims() {
			for _, b := range theirs {
				if a.kind != b.kind {
					continue
				}
				shared := slices.DeleteFunc(common(a.spans, b.spans), func(s Span) bool { return s.within(known[a.kind]) })
				if len(shared) == 0 {
					continue
				}
				s, other := shared[0], others[i].Name
				if b.held {
					msg := fmt.Sprintf("%s could hand out %s, which a server on the provider %q still has: exclude it, or release it there first", a.what, addresses(s), other)
					if a.kind == claimPublic {
						refused = append(refused, msg)
					} else {
						asked = append(asked, msg)
					}
					continue
				}
				switch a.kind {
				case claimPublic:
					refused = append(refused, fmt.Sprintf("%s could hand out %s, which the provider %q hands out too (%s): narrow the ranges or exclude the addresses in one of them", a.what, addresses(s), other, b.what))
				case claimPool:
					refused = append(refused, fmt.Sprintf("config.network.cidrPool %s overlaps %s of the provider %q: choose a range no other cluster uses, or a file share or database opened to one customer's network would open to another customer's", a.what, b.what, other))
				case claimPrivate:
					asked = append(asked, fmt.Sprintf("%s could hand out %s, and so could the provider %q (%s): on one network, two servers would get the same address", a.what, addresses(s), other, b.what))
				case claimVLAN:
					asked = append(asked, fmt.Sprintf("%s shares tags with %s of the provider %q: on one switch, networks of two customers would be one segment", a.what, b.what, other))
				case claimASN:
					asked = append(asked, fmt.Sprintf("%s has the ASN %d, like %s of the provider %q: if the clusters peer with each other or with one route reflector, networks of two customers can join", a.what, s.Lo, b.what, other))
				}
			}
		}
	}
	return refused, asked
}

func addresses(s Span) string {
	if s.Lo == s.Hi {
		return addrOf(s.Lo)
	}
	return addrOf(s.Lo) + " to " + addrOf(s.Hi)
}

// WithLiveASNs is the network config with the ASN each EVPN zone's controller has in Proxmox, and what differs from the
// config: ProxCloud never changes a controller that exists.
func (n PVENetwork) WithLiveASNs(controllers []pve.SDNController) (live PVENetwork, differs []string) {
	live, live.Zones = n, map[string]pve.ZoneConfig{}
	for _, key := range sortedKeys(n.Zones) {
		z := n.Zones[key]
		controller := cmp.Or(z.Controller, z.Key)
		if n.Isolation == pve.IsolationEVPN && key == n.DefaultZone { // the one the zones of the projects use (EnsureProjectZone)
			controller = cmp.Or(n.EVPNController, controller)
		}
		i := slices.IndexFunc(controllers, func(c pve.SDNController) bool { return c.Controller == controller })
		if z.Type() == "evpn" && i >= 0 && controllers[i].ASN > 0 && controllers[i].ASN != cmp.Or(z.ASN, DefaultASN) {
			differs = append(differs, fmt.Sprintf("The EVPN controller %s has the ASN %d in Proxmox, but config.network.zones.%s says %d. ProxCloud never changes a controller that exists: correct the config, or the controller while no network uses it.",
				controllers[i].Controller, controllers[i].ASN, key, cmp.Or(z.ASN, DefaultASN)))
			z.ASN = controllers[i].ASN
		}
		live.Zones[key] = z
	}
	return live, differs
}
