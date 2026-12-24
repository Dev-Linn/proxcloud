package externalservice

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

func pveRow(name string, cfg map[string]any) ExternalService {
	cfg["provider"] = "proxmox"
	return ExternalService{ID: name, Name: name, Type: TypeCloud, Config: cfg}
}

func regions(names ...string) map[string]any {
	out := map[string]any{}
	for _, n := range names {
		out[n] = map[string]any{}
	}
	return out
}

func on(region string) map[string]any {
	return map[string]any{"compute": map[string]any{region: true}}
}

// A new Proxmox provider has one region key, the same in the three places, that no other one has. The region of a provider
// that names none is the default one, for the new one and for those it is compared with.
func TestSetNewPVERegion(t *testing.T) {
	a := pveRow("a", map[string]any{"region": "sg1"})
	old := pveRow("old", map[string]any{}) // names none: it is in the default region
	fromMap := pveRow("map", map[string]any{"regions": regions("sg9")})
	for _, tc := range []struct {
		name   string
		cfg    map[string]any
		others []ExternalService
		want   string // the region stored, or the refusal
	}{
		{"the installer's body", map[string]any{"region": "pve", "regions": regions("pve"), "services": on("pve")}, nil, "pve"},
		{"no region at all", map[string]any{}, nil, "default"},
		{"only the map", map[string]any{"regions": regions("sg2")}, []ExternalService{a}, "sg2"},
		{"another key in the map", map[string]any{"region": "sg2", "regions": regions("sg3")}, nil, "must have one entry"},
		{"two regions", map[string]any{"region": "sg2", "regions": regions("sg2", "sg3")}, nil, "must have one entry"},
		{"a switch of another region", map[string]any{"region": "sg2", "services": on("sg3")}, nil, "config.services.compute"},
		{"a blank around it", map[string]any{"region": " sg2 "}, nil, "sg2"},
		{"taken but for a blank", map[string]any{"region": "sg1 "}, []ExternalService{a}, "already the one"},
		{"taken", map[string]any{"region": "sg1"}, []ExternalService{a}, "already the one of the Proxmox provider \"a\""},
		{"taken by the default", map[string]any{"region": "default"}, []ExternalService{old}, "already the one"},
		{"the default is taken", map[string]any{}, []ExternalService{pveRow("d", map[string]any{"region": "default"})}, "already the one"},
		{"taken by the map", map[string]any{"region": "sg9"}, []ExternalService{fromMap}, "already the one"},
	} {
		es := pveRow("new", tc.cfg)
		err := es.SetNewPVERegion(tc.others, "default")
		got := str(es.Config["region"])
		if err != nil {
			got = err.Error()
		} else if names := es.RegionNames(); len(names) != 1 || names[0] != got {
			t.Errorf("%s: regions %v with region %s", tc.name, names, got)
		}
		if err == nil && got != tc.want || err != nil && !strings.Contains(got, tc.want) {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestPVERegionChange(t *testing.T) {
	for _, tc := range []struct {
		name         string
		stored, next map[string]any
		refused      bool
	}{
		{"nothing", map[string]any{"region": "sg1", "regions": regions("sg1")}, map[string]any{"region": "sg1", "regions": regions("sg1")}, false},
		{"another key", map[string]any{"region": "sg1", "regions": regions("sg1")}, map[string]any{"region": "sg2", "regions": regions("sg2")}, true},
		{"through regions alone", map[string]any{"regions": regions("sg1")}, map[string]any{"regions": regions("sg2")}, true},
		{"through the switches", map[string]any{"regions": regions("sg1", "sg2"), "services": on("sg1")}, map[string]any{"regions": regions("sg1", "sg2"), "services": on("sg2")}, true},
		{"one more", map[string]any{"region": "sg1", "regions": regions("sg1")}, map[string]any{"region": "sg1", "regions": regions("sg1", "sg2")}, true},
		{"none left", map[string]any{"region": "sg1", "regions": regions("sg1")}, map[string]any{"region": "sg1", "regions": map[string]any{}}, true},
		{"an old one drops a region", map[string]any{"region": "sg1", "regions": regions("sg1", "sg2")}, map[string]any{"region": "sg1", "regions": regions("sg1")}, false},
		{"the default written down", map[string]any{}, map[string]any{"region": "default", "regions": regions("default")}, false},
		{"another than the default", map[string]any{}, map[string]any{"region": "sg1"}, true},
		{"a blank more", map[string]any{"region": "sg1", "services": on("sg1")}, map[string]any{"region": "sg1 ", "services": on("sg1")}, true},
		{"a blank less", map[string]any{"region": "sg1 ", "services": on("sg1 ")}, map[string]any{"region": "sg1", "services": on("sg1 ")}, true},
		{"an old key with a blank", map[string]any{"region": "sg1 ", "services": on("sg1 ")}, map[string]any{"region": "sg1 ", "services": on("sg1 ")}, false},
		{"a switch of another region", map[string]any{"region": "sg1", "services": on("sg1")}, map[string]any{"region": "sg1", "services": map[string]any{"compute": map[string]any{"sg1": true, "sg2": true}}}, true},
		{"an old switch of another region", map[string]any{"region": "sg1", "services": map[string]any{"compute": map[string]any{"sg1": true, "x": true}}}, map[string]any{"region": "sg1", "services": map[string]any{"compute": map[string]any{"sg1": true, "x": false}}}, false},
		{"a switch of an old region", map[string]any{"region": "sg1", "regions": regions("sg1", "x"), "services": on("sg1")}, map[string]any{"region": "sg1", "regions": regions("sg1", "x"), "services": map[string]any{"compute": map[string]any{"sg1": true}, "image": map[string]any{"x": true}}}, false},
		{"an old one whose map never had it", map[string]any{"region": "sg1", "regions": regions("x")}, map[string]any{"region": "sg1", "regions": regions("x")}, false},
	} {
		stored, next := pveRow("a", tc.stored), pveRow("a", tc.next)
		if err := PVERegionChange(&stored, &next, "default"); (err != nil) != tc.refused {
			t.Errorf("%s: %v, refused %v", tc.name, err, tc.refused)
		}
	}
}

func net4(pool string, zones map[string]any, pubs ...map[string]any) map[string]any {
	n := map[string]any{"cidrPool": pool, "zones": zones}
	var list []any
	for _, p := range pubs {
		list = append(list, p)
	}
	n["publicNetworks"] = list
	return n
}

func vlans(min, max int) map[string]any {
	return map[string]any{"tenants": map[string]any{"kind": "vlan", "bridge": "vmbr0", "vlanMin": min, "vlanMax": max}}
}

func evpn(asn any) map[string]any {
	return map[string]any{"overlay": map[string]any{"kind": "evpn", "asn": asn}}
}

func public(cidr string, rest ...string) map[string]any { // gateway, then ranges, then "-" and exclusions
	p := map[string]any{"id": "vmbr1", "cidr": cidr}
	var ranges, exclude []any
	at := &ranges
	for i, r := range rest {
		switch {
		case i == 0:
			p["gateway"] = r
		case r == "-":
			at = &exclude
		default:
			*at = append(*at, r)
		}
	}
	p["ranges"], p["exclude"] = ranges, exclude
	return p
}

func TestPVENetworkOverlaps(t *testing.T) {
	const poolA, poolB = "10.100.0.0/16", "10.101.0.0/16"
	for _, tc := range []struct {
		name           string
		other          map[string]any
		stored, next   map[string]any // stored nil = a create
		refused, asked string         // a part of the one message; "" = none
		held           []string       // addresses A's servers have
	}{
		{"nothing in common", net4(poolA, vlans(100, 199), public("203.0.113.0/24", "203.0.113.1")), nil, net4(poolB, vlans(200, 299), public("198.51.100.0/24", "198.51.100.1")), "", "", nil},
		{"the same tenant range", net4(poolA, nil), nil, net4(poolA, nil), "cidrPool 10.100.0.0/16 overlaps", "", nil},
		{"a part of it", net4("10.0.0.0/8", nil), nil, net4(poolA, nil), "cidrPool", "", nil},
		{"public addresses", net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.10-203.0.113.20")), nil, net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.20-203.0.113.30")), "203.0.113.20, which", "", nil},
		{"one subnet, shared out", net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.10-203.0.113.20")), nil, net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.21")), "", "", nil},
		{"excluded", net4("", nil, public("203.0.113.0/29", "203.0.113.1", "203.0.113.2-203.0.113.3")), nil, net4("", nil, public("203.0.113.0/29", "203.0.113.1", "-", "203.0.113.2", "203.0.113.3")), "", "", nil},
		{"only the gateway", net4("", nil, public("203.0.113.0/30", "203.0.113.1", "203.0.113.2")), nil, net4("", nil, public("203.0.113.0/30", "203.0.113.1", "203.0.113.1")), "", "", nil},
		{"private addresses", net4("", nil, public("192.168.7.0/24", "192.168.7.1")), nil, net4("", nil, public("192.168.7.0/24", "192.168.7.1")), "", "192.168.7.2 to 192.168.7.254", nil},
		{"shared address space", net4("", nil, public("100.64.0.0/24", "100.64.0.1")), nil, net4("", nil, public("100.64.0.0/24", "100.64.0.1")), "", "100.64.0.2", nil},
		{"VLAN tags", net4("", vlans(100, 199)), nil, net4("", vlans(199, 250)), "", "VLAN 199 to 250", nil},
		{"the default ASN", net4("", evpn(nil)), nil, net4("", evpn(65000)), "", "the ASN 65000", nil},
		{"an ASN each", net4("", evpn(nil)), nil, net4("", evpn(65001)), "", "", nil},
		{"VLAN and EVPN", net4("", vlans(100, 199)), nil, net4("", evpn(100)), "", "", nil},
		// Only a new problem: what the stored block has already passes, less of it too, more of it not.
		{"stored so", net4(poolA, vlans(100, 199)), net4(poolA, vlans(100, 199)), net4(poolA, vlans(100, 199)), "", "", nil},
		{"less of it", net4("", vlans(100, 199)), net4("", vlans(100, 199)), net4("", vlans(150, 160)), "", "", nil},
		{"more of it", net4("", vlans(100, 199)), net4("", vlans(150, 160)), net4("", vlans(150, 161)), "", "VLAN 150 to 161", nil},
		{"another kind of it", net4(poolA, vlans(100, 199)), net4(poolB, vlans(100, 199)), net4(poolA, vlans(100, 199)), "cidrPool", "", nil},
		// An address a server has is taken until it is released, also outside the ranges of today.
		{"a server still has it", net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.10")), nil, net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.20-203.0.113.30")), "203.0.113.25, which a server on the provider", "", []string{"203.0.113.25"}},
		{"of a network that is gone", nil, nil, net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.25")), "203.0.113.25, which a server on the provider", "", []string{"203.0.113.25"}},
		{"a private one", nil, nil, net4("", nil, public("192.168.7.0/24", "192.168.7.1")), "", "192.168.7.9, which a server on the provider", []string{"192.168.7.9"}},
		{"named once", net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.10")), nil, net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.10")), "hands out too", "", []string{"203.0.113.10"}},
		{"stored so with a server's", nil, net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.25")), net4("", nil, public("203.0.113.0/24", "203.0.113.1", "203.0.113.25")), "", "", []string{"203.0.113.25"}},
	} {
		network := func(n map[string]any) PVENetwork {
			e := pveRow("B", map[string]any{"network": n})
			return e.PVENetworkConfig()
		}
		var stored *PVENetwork
		if tc.stored != nil {
			n := network(tc.stored)
			stored = &n
		}
		others := []PVEPeer{{Name: "A", Network: network(tc.other), Held: tc.held}}
		refused, asked := PVENetworkOverlaps(network(tc.next), stored, others)
		for _, x := range []struct {
			got  []string
			want string
		}{{refused, tc.refused}, {asked, tc.asked}} {
			if len(x.got) > 1 || (len(x.got) == 1) != (x.want != "") || len(x.got) == 1 && !strings.Contains(x.got[0], x.want) {
				t.Errorf("%s: refused %q, asked %q; want %q and %q", tc.name, refused, asked, tc.refused, tc.asked)
				break
			}
		}
	}
}

func TestPublicPool(t *testing.T) {
	for _, tc := range []struct {
		pn   PVEPublicNetwork
		want string
	}{
		{PVEPublicNetwork{CIDR: "203.0.113.0/29", Gateway: "203.0.113.1", Exclude: []string{"203.0.113.4"}}, "203.0.113.2 to 203.0.113.3, 203.0.113.5 to 203.0.113.6"},
		{PVEPublicNetwork{CIDR: "203.0.113.0/29", Ranges: []string{"203.0.113.5", "203.0.113.0-203.0.113.2"}}, "203.0.113.5, 203.0.113.1 to 203.0.113.2"},
		{PVEPublicNetwork{CIDR: "255.255.255.0/24", Ranges: []string{"255.255.255.254-255.255.255.255"}}, "255.255.255.254"},
		{PVEPublicNetwork{CIDR: "203.0.113.0/31"}, "no"},
		{PVEPublicNetwork{CIDR: "2001:db8::/64"}, "no"},
		{PVEPublicNetwork{CIDR: "203.0.113.0/24", Ranges: []string{"203.0.114.5"}}, "no"},
		{PVEPublicNetwork{CIDR: "203.0.113.0/24", Ranges: []string{"203.0.113.9-203.0.113.5"}}, "no"},
		{PVEPublicNetwork{}, "no"},
	} {
		spans, _, ok := tc.pn.Pool()
		got := "no"
		if ok {
			var parts []string
			for _, s := range spans {
				parts = append(parts, addresses(s))
			}
			got = strings.Join(parts, ", ")
		}
		if got != tc.want {
			t.Errorf("%+v: %s, want %s", tc.pn, got, tc.want)
		}
	}
}

// ProxCloud leaves a controller that exists alone, so the ASN that counts is the one the cluster has.
func TestWithLiveASNs(t *testing.T) {
	n := PVENetwork{DefaultZone: "z", Zones: map[string]pve.ZoneConfig{"z": {Key: "z", Kind: "evpn", Controller: "own"}}}
	have := func(asn int) []pve.SDNController {
		return []pve.SDNController{{Controller: "own", ASN: asn}, {Controller: "shared", ASN: 65009}}
	}
	for _, tc := range []struct {
		isolation string
		asn, want int
		differs   int
	}{{pve.IsolationShared, 65000, 0, 0}, {pve.IsolationShared, 65002, 65002, 1}, {pve.IsolationEVPN, 65000, 65009, 1}} {
		n.Isolation, n.EVPNController = tc.isolation, "shared"
		live, differs := n.WithLiveASNs(have(tc.asn))
		if live.Zones["z"].ASN != tc.want || len(differs) != tc.differs || n.Zones["z"].ASN != 0 {
			t.Errorf("%+v: %d %v", tc, live.Zones["z"].ASN, differs)
		}
	}
	if fmt.Sprint(n.claims()[0].spans) != "[{65000 65000}]" {
		t.Errorf("an EVPN zone without an ASN: %v", n.claims())
	}
}
