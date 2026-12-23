package platformlife

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// routed puts the whole lab profile on pve1 with a routed network on the vnet pcplat0.
func routed(in *Installation) {
	in.Spec.Network.Mode, in.Spec.Network.Bridge = NetworkRouted, "pcplat0"
	for i := range in.Spec.Clusters[0].NodeGroups {
		in.Spec.Clusters[0].NodeGroups[i].Nodes = []string{"pve1"}
	}
}

// The network modes: a spec without a mode is a bridge, as before the field; a VLAN tag goes with a bridge; a routed
// network names a vnet and keeps every machine on one node.
func TestValidateNetworkModes(t *testing.T) {
	for name, tc := range map[string]struct {
		mut  func(*Installation)
		want string // "" = valid
	}{
		"no mode":                {func(*Installation) {}, ""},
		"bridge":                 {func(in *Installation) { in.Spec.Network.Mode = NetworkBridge }, ""},
		"bridge with a VLAN":     {func(in *Installation) { in.Spec.Network.VLAN = 140 }, ""},
		"VLAN 4095":              {func(in *Installation) { in.Spec.Network.VLAN = 4095 }, "spec.network.vlan 4095"},
		"negative VLAN":          {func(in *Installation) { in.Spec.Network.VLAN = -1 }, "spec.network.vlan -1"},
		"unknown mode":           {func(in *Installation) { in.Spec.Network.Mode = "vlan" }, `spec.network.mode "vlan"`},
		"routed":                 {routed, ""},
		"routed on two nodes":    {func(in *Installation) { routed(in); in.Spec.Clusters[0].ControlPlane.Node = "pve2" }, "one Proxmox node, and the settings place machines on pve1, pve2"},
		"routed, seed elsewhere": {func(in *Installation) { routed(in); in.Spec.Seed.Node = "pve3" }, "pve1, pve3"},
		"routed with a VLAN":     {func(in *Installation) { routed(in); in.Spec.Network.VLAN = 5 }, "spec.network.vlan goes with mode bridge"},
		"routed, a bridge name":  {func(in *Installation) { routed(in); in.Spec.Network.Bridge = "vmbr1.140" }, "names the vnet ProxCloud makes"},
		"routed, nine letters":   {func(in *Installation) { routed(in); in.Spec.Network.Bridge = "platform0" }, "at most 8"},
	} {
		in := validInstallation(t)
		tc.mut(in)
		err := in.Validate()
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// The network stays fixed after the first install, the mode and the tag with it; a client that names the mode of an
// installation stored without one changes nothing.
func TestFixedNetworkMode(t *testing.T) {
	old := validInstallation(t)
	old.Status.BOM = &BOMRef{Release: "0.8.1", SHA256: "x"}
	next := func(mut func(*Network)) *Installation {
		n := *old
		mut(&n.Spec.Network)
		return &n
	}
	if f := FixedChanges(old, next(func(n *Network) { n.Mode = NetworkBridge })); len(f) != 0 {
		t.Errorf("naming the mode bridge of a stored spec without one: %v", f)
	}
	for name, mut := range map[string]func(*Network){
		"mode": func(n *Network) { n.Mode = NetworkRouted },
		"vlan": func(n *Network) { n.VLAN = 140 },
	} {
		if f := FixedChanges(old, next(mut)); !slices.Equal(f, []string{"spec.network"}) {
			t.Errorf("%s changed after the install: %v", name, f)
		}
	}
}

// The seed's NIC carries the tag next to the bridge, and an older tag of the clone never survives.
func TestWithNet0VLAN(t *testing.T) {
	if got := withNet0("virtio=BC:24:11:00:00:01,bridge=vmbr0,tag=7", "vmbr1", 140, 1450); got != "virtio=BC:24:11:00:00:01,bridge=vmbr1,firewall=1,tag=140,mtu=1450" {
		t.Errorf("tagged: %s", got)
	}
	if got := withNet0("virtio=BC:24:11:00:00:01,bridge=vmbr0,tag=7", "vmbr1", 0, 0); got != "virtio=BC:24:11:00:00:01,bridge=vmbr1,firewall=1" {
		t.Errorf("untagged: %s", got)
	}
}

// The cluster values name the VLAN only with a tag and only for a chart that reads it: an older chart would leave
// the machines untagged on the bridge, so the render is refused. Without a tag the values hold no such key, under
// this BOM and under a previous one.
func TestClusterValuesVLAN(t *testing.T) {
	network := func(b *BOM, vlan int) (map[string]any, error) {
		in := renderInput()
		in.Network.VLAN = vlan
		v, err := ClusterValues(b, in)
		if err != nil {
			return nil, err
		}
		return v["proxmox"].(map[string]any)["network"].(map[string]any), nil
	}
	withChart := func(version string) *BOM {
		b := *embedded(t)
		b.Components = slices.Clone(b.Components)
		for i := range b.Components {
			if b.Components[i].Name == ClusterName {
				b.Components[i].Chart.Version = version
			}
		}
		return &b
	}
	for _, version := range []string{"0.1.13", "0.1.14"} {
		n, err := network(withChart(version), 0)
		if _, has := n["vlan"]; err != nil || has {
			t.Errorf("chart %s without a tag: %v %v", version, n, err)
		}
	}
	if n, err := network(withChart("0.1.14"), 140); err != nil || n["vlan"] != 140 || n["bridge"] != "vmbr1" {
		t.Errorf("chart 0.1.14 with a tag: %v %v", n, err)
	}
	if _, err := network(withChart("0.1.13"), 140); err == nil || !strings.Contains(err.Error(), "names cluster chart 0.1.13, which cannot tag a NIC") {
		t.Errorf("chart 0.1.13 with a tag must be refused: %v", err)
	}
}

// Stage 3 with a routed network: the zone limited to the node, the vnet with the installation's alias and the subnet
// with the platform gateway and SNAT, applied once, before the seed is cloned onto the vnet.
func TestSeedVMMakesTheRoutedNetwork(t *testing.T) {
	e := newEnv(t, RunApply)
	e.only(StageSeedVM)
	e.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
	var order []string
	e.pve.onWrite = func(w string) {
		if w == "PUT /cluster/sdn" || strings.HasSuffix(w, "/clone") {
			order = append(order, w)
		}
	}
	if end := e.until(5); end != "complete" {
		t.Fatalf("end %s; logs %s", end, e.logs)
	}
	f := e.pve
	if len(f.zones) != 1 || f.zones[0].Zone != RoutedZone || f.zones[0].Type != "simple" || f.zones[0].Nodes != "pve1" || f.zones[0].State != "" {
		t.Errorf("zones %+v", f.zones)
	}
	if len(f.vnets) != 1 || f.vnets[0].Vnet != "pcplat0" || f.vnets[0].Zone != RoutedZone || f.vnets[0].Alias != "proxcloud-platform:"+inID {
		t.Errorf("vnets %+v", f.vnets)
	}
	if subs := f.subnets["pcplat0"]; len(subs) != 1 || subs[0].CIDR != "10.200.200.0/24" || subs[0].Gateway != "10.200.200.1" || subs[0].SNAT != 1 {
		t.Errorf("subnets %+v", subs)
	}
	if !slices.Equal(order, []string{"PUT /cluster/sdn", "POST /nodes/pve1/qemu/9100/clone"}) {
		t.Errorf("the network is applied once, before the clone: %v", order)
	}
	if net0, _ := f.vms[120].cfg["net0"].(string); !strings.Contains(net0, "bridge=pcplat0,firewall=1") {
		t.Errorf("the seed's net0 %q", net0)
	}
}

// A vnet of that name that the installation did not make is never used or changed, and a bridge network makes none.
func TestSeedVMRoutedNetworkRefusals(t *testing.T) {
	e := newEnv(t, RunApply)
	e.only(StageSeedVM)
	e.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
	e.pve.vnets = []pve.SDNVnet{{Vnet: "pcplat0", Zone: "lan", Alias: "the owner's"}}
	if end := e.until(3); !strings.HasPrefix(end, "fail") {
		t.Fatalf("end %s", end)
	}
	if run, _, _ := e.state.snapshot(); run.Code != CodePlatformNetwork || !strings.Contains(run.Message, "this installation did not make") {
		t.Errorf("run %s %q", run.Code, run.Message)
	}
	if n := e.pve.writeCount(""); n != 0 {
		t.Errorf("writes to Proxmox: %v", e.pve.writes)
	}

	e = newEnv(t, RunApply)
	e.only(StageSeedVM)
	if end := e.until(5); end != "complete" || e.pve.writeCount("POST /cluster/sdn") != 0 || e.pve.writeCount("PUT /cluster/sdn") != 0 {
		t.Errorf("a bridge network wrote to SDN: end %s, %v", end, e.pve.writes)
	}
}

// Remove deletes the routed network after the seed: subnet, vnet and the zone it alone was in, applied. A vnet with
// another alias stays.
func TestRemoveSeedDeletesTheRoutedNetwork(t *testing.T) {
	for _, alias := range []string{"proxcloud-platform:" + inID, "someone else's"} {
		e := newEnv(t, RunRemove)
		e.only(StageRemoveSeed)
		e.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
		e.pve.zones = []pve.SDNZone{{Zone: RoutedZone, Type: "simple"}}
		e.pve.vnets = []pve.SDNVnet{{Vnet: "pcplat0", Zone: RoutedZone, Alias: alias}}
		e.pve.subnets = map[string][]pve.SDNSubnet{"pcplat0": {{Subnet: "z-10.200.200.0-24", CIDR: "10.200.200.0/24", Gateway: "10.200.200.1"}}}
		if end := e.until(5); end != "complete" {
			t.Fatalf("%s: end %s; logs %s", alias, end, e.logs)
		}
		it := item(e.stage(StageRemoveSeed), "network")
		if ours := strings.HasPrefix(alias, "proxcloud-platform:"); ours {
			if len(e.pve.vnets) != 0 || len(e.pve.zones) != 0 || len(e.pve.subnets["pcplat0"]) != 0 || e.pve.writeCount("PUT /cluster/sdn") != 1 || it == nil || it.State != "gone" {
				t.Errorf("ours: vnets %v zones %v item %+v writes %v", e.pve.vnets, e.pve.zones, it, e.pve.writes)
			}
		} else if len(e.pve.vnets) != 1 || e.pve.writeCount("PUT /cluster/sdn") != 0 || it == nil || it.State != "left" {
			t.Errorf("foreign: vnets %v item %+v writes %v", e.pve.vnets, it, e.pve.writes)
		}
	}
}

// A run that stopped between the creates and the apply (the apply failed, or the API restarted) left a zone, a vnet
// and a subnet that Proxmox lists like applied ones. The next attempt applies them before the seed goes on the vnet,
// and creates nothing twice.
func TestSeedVMAppliesAnInterruptedNetwork(t *testing.T) {
	e := newEnv(t, RunApply)
	e.only(StageSeedVM)
	e.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
	e.pve.failOnce["PUT /cluster/sdn"] = `{"errors":{"sdn":"reload failed"}}`
	var order []string
	e.pve.onWrite = func(w string) {
		if w == "PUT /cluster/sdn" || strings.HasSuffix(w, "/clone") {
			order = append(order, w)
		}
	}
	if end := e.once(); end != "defer:retry_seed_vm" {
		t.Fatalf("the failed apply: %s; logs %s", end, e.logs)
	}
	if len(e.pve.vnets) != 1 || e.pve.vnets[0].State != "new" || len(e.pve.vms) != 0 {
		t.Fatalf("after the failed apply: vnets %+v, VMs %v", e.pve.vnets, e.pve.vms)
	}
	if end := e.until(5); end != "complete" {
		t.Fatalf("end %s; logs %s", end, e.logs)
	}
	if !slices.Equal(order, []string{"PUT /cluster/sdn", "PUT /cluster/sdn", "POST /nodes/pve1/qemu/9100/clone"}) {
		t.Errorf("the retry applies before the clone: %v", order)
	}
	if e.pve.vnets[0].State != "" || e.pve.writeCount("POST /cluster/sdn/zones") != 1 || e.pve.writeCount("POST /cluster/sdn/vnets") != 2 {
		t.Errorf("vnets %+v, writes %v", e.pve.vnets, e.pve.writes) // POST …/vnets counts the vnet and its subnet
	}
}

// A vnet name that an interface of a node holds is refused before anything is written: the vnet id's pattern admits
// vmbr1 and eno1, and an SDN apply would take the interface over.
func TestSeedVMRefusesAnInterfaceName(t *testing.T) {
	for _, name := range []string{"vmbr1", "eno1"} {
		e := newEnv(t, RunApply)
		e.only(StageSeedVM)
		e.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in); in.Spec.Network.Bridge = name })
		if end := e.until(3); !strings.HasPrefix(end, "fail") {
			t.Fatalf("%s: end %s", name, end)
		}
		if run, _, _ := e.state.snapshot(); run.Code != CodePlatformNetwork || !strings.Contains(run.Message, "The name "+name+" is an interface of pve1") {
			t.Errorf("%s: run %s %q", name, run.Code, run.Message)
		}
		if n := e.pve.writeCount(""); n != 0 {
			t.Errorf("%s: writes to Proxmox: %v", name, e.pve.writes)
		}
	}
}

// While another network change holds the site's SDN lock the stage waits and writes nothing; and a vnet this
// installation made under another name is not joined by a second one.
func TestSeedVMRoutedNetworkWaitsAndKeepsOneVnet(t *testing.T) {
	e := newEnv(t, RunApply)
	e.only(StageSeedVM)
	e.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
	e.r.SDNLock = func(context.Context) (func(), bool, error) { return nil, false, nil }
	if end := e.once(); !strings.HasPrefix(end, "defer:") {
		t.Fatalf("a held lock: %s", end)
	}
	if s := e.stage(StageSeedVM); !strings.Contains(s.Message, "Another network change is being applied") || e.pve.writeCount("") != 0 {
		t.Errorf("stage %q, writes %v", s.Message, e.pve.writes)
	}

	e = newEnv(t, RunApply)
	e.only(StageSeedVM)
	e.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
	e.pve.vnets = []pve.SDNVnet{{Vnet: "first0", Zone: RoutedZone, Alias: "proxcloud-platform:" + inID}}
	if end := e.until(3); !strings.HasPrefix(end, "fail") {
		t.Fatalf("end %s", end)
	}
	if run, _, _ := e.state.snapshot(); !strings.Contains(run.Message, "already made the vnet first0") || e.pve.writeCount("") != 0 {
		t.Errorf("run %q, writes %v", run.Message, e.pve.writes)
	}
}

// The guard of an SDN apply (pve.Service.BeforeApply): the stage waits with the reason and stages nothing while a node
// has an unapplied network edit, or while the bridge of a draft that was switched to mode bridge has a leg added by
// hand; it goes on once that is repaired. The provider's applyGuard "off" switches it off.
func TestPlatformNetworkWaitsForTheApplyGuard(t *testing.T) {
	e := newEnv(t, RunApply)
	e.only(StageSeedVM)
	e.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
	e.pve.editedNode = "pve2"
	if end := e.once(); !strings.HasPrefix(end, "defer:") {
		t.Fatalf("an unapplied edit: %s", end)
	}
	if s := e.stage(StageSeedVM); !strings.Contains(s.Message, "node pve2 has a network edit") || e.pve.writeCount("") != 0 {
		t.Errorf("stage %q, writes %v", s.Message, e.pve.writes)
	}
	e.pve.editedNode = ""
	if end := e.until(5); end != "complete" || e.pve.writeCount("PUT /cluster/sdn") != 1 {
		t.Errorf("after the revert: end %s, writes %v", end, e.pve.writes)
	}

	// The leg is on the bridge of another provider's installation on the same cluster: this apply would remove it too.
	// Where that provider's default zone is a VLAN zone no node has a leg to lose, and the state (an IPv6 address from a
	// router advertisement, for one) holds nothing up.
	for _, kind := range []string{"simple", "vlan"} {
		e = newEnv(t, RunApply)
		e.only(StageSeedVM)
		e.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
		e.state.others = []Installation{{ServiceID: "svc-other", Spec: Spec{Network: Network{Bridge: "plat140"}}}}
		e.state.tenantZone = kind
		e.pve.legOn = "plat140"
		e.pve.zones, e.pve.vnets = []pve.SDNZone{{Zone: "lan", Type: "vlan"}}, []pve.SDNVnet{{Vnet: "plat140", Zone: "lan"}}
		if kind == "vlan" {
			if end := e.until(5); end != "complete" || e.pve.writeCount("PUT /cluster/sdn") != 1 {
				t.Errorf("no node translates: end %s, writes %v", end, e.pve.writes)
			}
			continue
		}
		end := e.once()
		if s := e.stage(StageSeedVM); !strings.HasPrefix(end, "defer:") || !strings.Contains(s.Message, "error plat140") || e.pve.writeCount("") != 0 {
			t.Errorf("a leg of another provider's platform: end %s, stage %q, writes %v", end, s.Message, e.pve.writes)
		}
	}

	for _, guard := range []string{"on", "off"} {
		e = newEnv(t, RunRemove)
		e.only(StageRemoveSeed)
		e.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Network.Bridge = "plat140" })
		provider := e.r.Provider
		e.r.Provider = func(ctx context.Context, id string) (*externalservice.ExternalService, error) {
			es, err := provider(ctx, id)
			c := *es
			c.Config = maps.Clone(es.Config)
			c.Config["network"] = map[string]any{"applyGuard": guard}
			return &c, err
		}
		e.pve.legOn = "plat140"
		e.pve.zones = []pve.SDNZone{{Zone: RoutedZone, Type: "simple"}, {Zone: "lan", Type: "vlan"}}
		e.pve.vnets = []pve.SDNVnet{{Vnet: "first0", Zone: RoutedZone, Alias: "proxcloud-platform:" + inID}, {Vnet: "plat140", Zone: "lan"}}
		end := e.until(5)
		s := e.stage(StageRemoveSeed)
		if guard == "off" {
			if end != "complete" || len(e.pve.vnets) != 1 {
				t.Errorf("the guard switched off: end %s, vnets %v", end, e.pve.vnets)
			}
		} else if !strings.HasPrefix(end, "defer:") || !strings.Contains(s.Message, "error plat140") || len(e.pve.vnets) != 2 || e.pve.writeCount("PUT /cluster/sdn") != 0 {
			t.Errorf("a leg on the bridge: end %s, stage %q, vnets %v", end, s.Message, e.pve.vnets)
		}
	}
}

// Which bridges the guard looks at: those of every provider on which a node may need a leg, by the default tenant zone of
// the installation's own provider, and not one of a removed platform. Where the guard looks, LegScript gives the command.
func TestLegBridges(t *testing.T) {
	kinds := map[string]string{"pcm0": "simple", "lan": "vlan", "ev": "evpn", "vx": "vxlan", "qq": "qinq"}
	providers := map[string]*externalservice.ExternalService{"none": {}, "new": providerWithZone("new", "vlan")} // new: not in Proxmox yet
	var zones []string
	for zone, kind := range kinds {
		zones = append(zones, fmt.Sprintf(`{"zone":%q,"type":%q}`, zone, kind))
		providers[zone] = providerWithZone(zone, "simple") // Proxmox's own kind counts
	}
	const vnets = `{"vnet":"plat140","zone":"lan"},{"vnet":"plat150","zone":"lan"},{"vnet":"plate","zone":"ev"},{"vnet":"platx","zone":"vx"},{"vnet":"platq","zone":"qq"},{"vnet":"plats","zone":"pcm0"}`
	for _, tc := range []struct {
		name, provider string
		net            Network
		phase, vnet    string // vnet: one more
		want           bool
	}{
		{name: "a simple tenant zone", provider: "pcm0", want: true},
		{name: "an EVPN tenant zone", provider: "ev", want: true},
		{name: "a VLAN tenant zone", provider: "lan"},
		{name: "a VLAN tenant zone not made yet", provider: "new"},
		{name: "a VLAN tenant zone, and a tenant's network from before in a simple one", provider: "lan", vnet: `,{"vnet":"v1","zone":"pcm0","alias":"st:p1:web"}`, want: true},
		{name: "a VLAN tenant zone with a tenant's network", provider: "lan", vnet: `,{"vnet":"v1","zone":"lan","alias":"st:p1:web"}`},
		{name: "a VLAN tenant zone, and a network that is no tenant's", provider: "lan", vnet: `,{"vnet":"v1","zone":"pcm0","alias":"office"}`},
		{name: "no default zone", provider: "none"},
		{name: "a provider that is gone", provider: "gone"},
		{name: "an EVPN platform vnet", provider: "pcm0", net: Network{Bridge: "plate"}},
		{name: "a VXLAN platform vnet", provider: "pcm0", net: Network{Bridge: "platx"}},
		{name: "a QinQ platform vnet", provider: "pcm0", net: Network{Bridge: "platq"}},
		{name: "a platform vnet of a simple zone", provider: "pcm0", net: Network{Bridge: "plats"}},
		{name: "a bridge that is no vnet", provider: "pcm0", net: Network{Bridge: "vmbr1"}},
		{name: "a VLAN tag", provider: "pcm0", net: Network{Bridge: "plat140", VLAN: 140}},
		{name: "routed", provider: "pcm0", net: Network{Bridge: "plat140", Mode: NetworkRouted}},
		{name: "removed", provider: "pcm0", phase: PhaseRemoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &preflightPVE{zones: "[" + strings.Join(zones, ",") + "]", vnets: "[" + vnets + tc.vnet + "]"}
			srv := httptest.NewServer(http.HandlerFunc(f.serve))
			defer srv.Close()
			c := f.client(t, srv.URL, pve.DefaultPlatformTokenID)
			if tc.net.Bridge == "" {
				tc.net.Bridge = "plat140"
			}
			in := validInstallation(t)
			in.ServiceID, in.Status.Phase = tc.provider, tc.phase
			in.Spec.Network.Bridge, in.Spec.Network.VLAN, in.Spec.Network.Mode = tc.net.Bridge, tc.net.VLAN, tc.net.Mode
			other := *in // another provider's platform on the same cluster is there whatever this one is
			other.ServiceID, other.Status.Phase = "pcm0", PhaseReady
			other.Spec.Network = Network{Bridge: "plat150"}
			want := map[string]string{"plat150": "lan"}
			if tc.want {
				want["plat140"] = "lan"
			}
			provider := func(_ context.Context, id string) (*externalservice.ExternalService, error) {
				return providers[id], nil
			}
			if got, err := legBridges(context.Background(), c, []Installation{*in, other}, provider); err != nil || !maps.Equal(got, want) {
				t.Errorf("bridges %v %v, want %v", got, err, want)
			}
			if es := providers[tc.provider]; es != nil && tc.phase == "" {
				tenants := es.PVENetworkConfig()
				tenants.CIDRPool = "10.100.0.0/16"
				if _, err := in.LegScript(context.Background(), c, tenants, ""); (err == nil) != tc.want {
					t.Errorf("the command: %v, want it given: %v", err, tc.want)
				}
			}
		})
	}
}

// Remove finds the installation's vnet by its alias, not by the settings: a draft whose install failed after stage 3
// and was then switched to mode bridge (or renamed) leaves no vnet. The zone stays while someone else's vnet is in
// it, and no CAPI token is needed when no seed was ever recorded.
func TestRemoveFindsTheNetworkByAlias(t *testing.T) {
	for name, token := range map[string]bool{"with the CAPI token": true, "without it": false} {
		e := newEnv(t, RunRemove)
		e.only(StageRemoveSeed)
		e.mutate(func(_ *Run, in *Installation, sec *Secrets) { // the settings name the bridge vmbr1 now
			if !token {
				sec.CAPI = nil
			}
		})
		e.pve.zones = []pve.SDNZone{{Zone: RoutedZone, Type: "simple"}}
		e.pve.vnets = []pve.SDNVnet{{Vnet: "first0", Zone: RoutedZone, Alias: "proxcloud-platform:" + inID}, {Vnet: "other0", Zone: RoutedZone, Alias: "someone else's"}}
		e.pve.subnets = map[string][]pve.SDNSubnet{"first0": {{Subnet: "z-10.200.200.0-24", CIDR: "10.200.200.0/24"}}}
		if end := e.until(5); end != "complete" {
			t.Fatalf("%s: end %s; logs %s", name, end, e.logs)
		}
		it := item(e.stage(StageRemoveSeed), "network")
		if len(e.pve.vnets) != 1 || e.pve.vnets[0].Vnet != "other0" || len(e.pve.zones) != 1 || len(e.pve.subnets["first0"]) != 0 || it == nil || it.State != "gone" {
			t.Errorf("%s: vnets %+v zones %+v item %+v", name, e.pve.vnets, e.pve.zones, it)
		}
	}
	// A bridge network that made nothing writes nothing to SDN.
	e := newEnv(t, RunRemove)
	e.only(StageRemoveSeed)
	e.pve.vnets = []pve.SDNVnet{{Vnet: "other0", Zone: "lan", Alias: "someone else's"}}
	if end := e.until(5); end != "complete" || len(e.pve.vnets) != 1 || e.pve.writeCount("PUT /cluster/sdn") != 0 || item(e.stage(StageRemoveSeed), "network") != nil {
		t.Errorf("a bridge network: end %s, writes %v", end, e.pve.writes)
	}
	// Nor is there anything to do without a token, a seed or a vnet: the stage is skipped, as before the field.
	e = newEnv(t, RunRemove)
	e.only(StageRemoveSeed)
	e.mutate(func(_ *Run, _ *Installation, sec *Secrets) { sec.CAPI = nil })
	if end := e.until(5); end != "complete" || e.stage(StageRemoveSeed).State != StageSkipped || e.pve.writeCount("") != 0 {
		t.Errorf("nothing to remove: end %s, stage %+v, writes %v", end, e.stage(StageRemoveSeed), e.pve.writes)
	}
}

// A routed network is one the node routes: it must not be a range a node is already in. The gateway is the node's own
// address once the vnet is made, and a bridge network may be the node's network.
func TestSiteProblemsRoutedNetworkApartFromTheNodes(t *testing.T) {
	const want = "a routed network must be a range no Proxmox node is in"
	for name, tc := range map[string]struct {
		site   Site
		routed bool
		bad    bool
	}{
		"apart":                    {Site{Mgmt: []string{"192.0.2.11/24"}, NodeAddrs: []string{"192.0.2.11/32"}}, true, false},
		"a node's network":         {Site{Mgmt: []string{"10.200.0.5/16"}}, true, true},
		"a node's other address":   {Site{NodeAddrs: []string{"10.200.200.7/32"}}, true, true},
		"the gateway, once made":   {Site{NodeAddrs: []string{"10.200.200.1/32"}}, true, false},
		"a bridge on that network": {Site{NodeAddrs: []string{"10.200.200.7/32"}}, false, false},
	} {
		in := validInstallation(t)
		if tc.routed {
			routed(in)
		}
		got := strings.Join(in.SiteProblems(tc.site), "\n")
		if strings.Contains(got, want) != tc.bad {
			t.Errorf("%s: %q", name, got)
		}
	}
}
