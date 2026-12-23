package platformlife

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// The node leg command carries this site's values, and each layout and address it is not for is refused with a reason
// and no script.
func TestInstallationLegScript(t *testing.T) {
	const (
		zones = `[{"zone":"pcm0","type":"simple"},{"zone":"lan","type":"vlan","bridge":"vmbr0"}]`
		vnets = `[{"vnet":"plat140","zone":"lan","tag":140},{"vnet":"platz","zone":"pcm0"}]`
	)
	for _, tc := range []struct {
		name, leg, wants string // wants: part of the refusal, or of the script when ok
		mut              func(*Installation)
		net              func(*externalservice.PVENetwork)
		zones            string
		ok               bool
	}{
		{name: "an address", leg: "10.200.200.5", ok: true, wants: "PC_BR='plat140'; PC_NET='10.200.200.0/24'; PC_POOL='10.100.0.0/16'; PC_ASKED='10.200.200.5'\n"},
		{name: "keep the node's own", ok: true, wants: "PC_ASKED=''\n"},
		{name: "an EVPN default zone", ok: true, wants: "PC_ASKED=''\n", zones: strings.Replace(zones, "simple", "evpn", 1)},
		{name: "a default zone not made yet", ok: true, wants: "PC_ASKED=''\n", zones: `[{"zone":"lan","type":"vlan"}]`},

		{name: "routed", wants: "mode routed", mut: func(in *Installation) { in.Spec.Network.Mode = NetworkRouted }},
		{name: "a VLAN tag", wants: "VLAN tag 140", mut: func(in *Installation) { in.Spec.Network.VLAN = 140 }},
		{name: "a plain bridge", wants: "vmbr1 is not a vnet of a VLAN zone", mut: func(in *Installation) { in.Spec.Network.Bridge = "vmbr1" }},
		{name: "a vnet of a simple zone", wants: "platz is not a vnet of a VLAN zone", mut: func(in *Installation) { in.Spec.Network.Bridge = "platz" }},
		{name: "a VLAN default zone", wants: "default zone lan is a VLAN zone", net: func(n *externalservice.PVENetwork) { n.DefaultZone = "lan" }},
		{name: "a VLAN default zone not made yet", wants: "default zone new is a VLAN zone", net: func(n *externalservice.PVENetwork) { n.DefaultZone = "new" }},
		{name: "no default zone", wants: "names no default zone", net: func(n *externalservice.PVENetwork) { n.DefaultZone = "" }},
		{name: "no tenant pool", wants: "no usable tenant pool", net: func(n *externalservice.PVENetwork) { n.CIDRPool = "" }},

		{name: "not an address", leg: "10.200.200.5'; id; '", wants: "is not a host address in 10.200.200.0/24"},
		{name: "IPv6 with a zone", leg: "fe80::1%$(id)", wants: "is not a host address"},
		{name: "outside the network", leg: "10.200.201.5", wants: "is not a host address"},
		{name: "the network address", leg: "10.200.200.0", wants: "is not a host address"},
		{name: "the broadcast address", leg: "10.200.200.255", wants: "is not a host address"},
		{name: "the gateway", leg: "10.200.200.1", wants: "the gateway"},
		{name: "the seed", leg: "10.200.200.10", wants: "the seed's address"},
		{name: "the API address", leg: "10.200.200.20", wants: "the platform's API address"},
		{name: "the node range", leg: "10.200.200.49", wants: "in the node range"},
		{name: "the load balancer range", leg: "10.200.200.200", wants: "in the load balancer range"},
		{name: "the sandbox node range", leg: "10.200.200.70", wants: "in the sandbox node range", mut: func(in *Installation) { in.Spec.Sandbox = separateSandbox() }},
		{name: "sandbox-proxy", leg: "10.200.200.150", wants: "sandbox-proxy", mut: func(in *Installation) { in.Spec.Sandbox = separateSandbox() }},
	} {
		in := validInstallation(t)
		in.Spec.Network.Bridge = "plat140"
		if tc.mut != nil {
			tc.mut(in)
		}
		net := externalservice.PVENetwork{DefaultZone: "pcm0", CIDRPool: "10.100.0.0/16", Zones: map[string]pve.ZoneConfig{
			"pcm0": {Key: "pcm0", Kind: "simple"}, "lan": {Key: "lan", Kind: "simple"}, "new": {Key: "new", Kind: "vlan"}}}
		if tc.net != nil {
			tc.net(&net)
		}
		f := &preflightPVE{zones: zones, vnets: vnets}
		if tc.zones != "" {
			f.zones = tc.zones
		}
		srv := httptest.NewServer(http.HandlerFunc(f.serve))
		s, err := in.LegScript(context.Background(), f.client(t, srv.URL, pve.DefaultPlatformTokenID), net, tc.leg)
		srv.Close()
		var refused *LegRefused
		if tc.ok && (err != nil || !strings.Contains(s, tc.wants)) {
			t.Errorf("%s: %v\n%s", tc.name, err, s)
		}
		if !tc.ok && (!errors.As(err, &refused) || s != "" || !strings.Contains(refused.Message, tc.wants)) {
			t.Errorf("%s: %v, want a refusal with %q\n%s", tc.name, err, tc.wants, s)
		}
	}

	// A Proxmox that cannot be read is an error, not a refusal: whether a node needs a leg is not known.
	in := validInstallation(t)
	f := &preflightPVE{zones: "!"}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	defer srv.Close()
	var refused *LegRefused
	if _, err := in.LegScript(context.Background(), f.client(t, srv.URL, pve.DefaultPlatformTokenID), externalservice.PVENetwork{CIDRPool: "10.100.0.0/16"}, ""); err == nil || errors.As(err, &refused) {
		t.Errorf("unreadable zones: %v", err)
	}
}
