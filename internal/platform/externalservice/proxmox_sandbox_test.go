package externalservice

import (
	"slices"
	"testing"
	"time"
)

// The isolation's sandbox endpoints are the VM firewall's: registry, build storage, portal, port 443 when unset.
func TestPVESandboxEndpoints(t *testing.T) {
	if got := (&ExternalService{Config: map[string]any{}}).PVESandboxEndpoints(); got != nil {
		t.Fatalf("no sandbox pool: %v", got)
	}
	es := &ExternalService{Config: map[string]any{"sandbox": map[string]any{"pool": "proxcloud-sandbox",
		"registry":     map[string]any{"address": "10.89.0.227"},
		"buildStorage": map[string]any{"address": "10.88.0.41", "port": float64(9000)},
		"portal":       map[string]any{"address": "10.88.0.10", "port": float64(19459)}}}}
	if got, want := es.PVESandboxEndpoints(), []string{"10.89.0.227:443", "10.88.0.41:9000", "10.88.0.10:19459"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// A sandbox group of a platform cluster (the run writes controlPlane and peers): what the machines open toward
	// their own cluster is in the list too, from the list their VM firewall is made from. The installer's block names
	// no controlPlane and gets none.
	shared := &ExternalService{Config: map[string]any{"sandbox": map[string]any{"pool": "proxcloud-sbx", "mode": "shared",
		"controlPlane": "10.90.0.10:6443", "peers": []any{"10.90.0.20-10.90.0.23"}}}}
	if got, want := shared.PVESandboxEndpoints(), []string{"tcp 10.90.0.10 6443", "tcp 10.90.0.20/30 6443", "udp 10.90.0.20/30 8472", "tcp 10.90.0.20/30 4240", "icmp 10.90.0.20/30"}; !slices.Equal(got, want) {
		t.Fatalf("shared: got %q, want %q", got, want)
	}
	if cfg, _ := shared.PVESandboxConfig(); cfg.ControlPlane != "10.90.0.10:6443" {
		t.Fatalf("controlPlane %q", cfg.ControlPlane)
	}
}

func TestPVESandboxConfig(t *testing.T) {
	if _, ok := (&ExternalService{Config: map[string]any{}}).PVESandboxConfig(); ok {
		t.Fatal("no sandbox pool, no sandbox pass")
	}
	es := &ExternalService{
		Config: map[string]any{"sandbox": map[string]any{
			"pool": "proxcloud-sandbox", "nodes": []any{"192.0.2.10-192.0.2.29"}, "loadBalancers": []any{"192.0.2.200-192.0.2.209"},
			"dns": []any{"1.1.1.1"}, "kubeletSources": []any{"198.51.100.0/24"}, "snat": "203.0.113.50", "unsecuredMinAgeMinutes": float64(30),
		}},
		Secret: map[string]any{"sandboxKubeconfig": "apiVersion: v1"},
	}
	cfg, ok := es.PVESandboxConfig()
	if !ok || cfg.Pool != "proxcloud-sandbox" || len(cfg.Nodes) != 1 || len(cfg.LoadBalancers) != 1 || cfg.DNS[0] != "1.1.1.1" ||
		cfg.KubeletSources[0] != "198.51.100.0/24" || cfg.UnsecuredMinAge != 30*time.Minute || cfg.Kubeconfig != "apiVersion: v1" || cfg.SNAT != "203.0.113.50" {
		t.Fatalf("got %+v", cfg)
	}
	if cfg.MaxMachines != 0 {
		t.Fatalf("machines that do not autoscale: %d", cfg.MaxMachines)
	}
	es.Config["sandbox"].(map[string]any)["maxMachines"] = float64(6)
	if cfg, _ := es.PVESandboxConfig(); cfg.MaxMachines != 6 {
		t.Fatalf("maxMachines: %d", cfg.MaxMachines)
	}
	delete(es.Config["sandbox"].(map[string]any), "unsecuredMinAgeMinutes")
	if cfg, _ := es.PVESandboxConfig(); cfg.UnsecuredMinAge != 20*time.Minute {
		t.Fatalf("default min age: %v (CABPK's bootstrap token TTL plus a margin)", cfg.UnsecuredMinAge)
	}
	es.Config["sandbox"].(map[string]any)["proxy"] = map[string]any{"address": "192.0.2.200",
		"entry": map[string]any{"vmid": float64(9110), "pool": "proxcloud-sandbox-entry", "address": "192.0.2.5"}}
	if p := func() PVESandboxProxy { c, _ := es.PVESandboxConfig(); return c.Proxy }(); p != (PVESandboxProxy{Address: "192.0.2.200",
		Port: 443, EntryVMID: 9110, EntryPool: "proxcloud-sandbox-entry", EntryAddress: "192.0.2.5"}) {
		t.Fatalf("proxy: %+v", p)
	}
	es.Config["sandbox"].(map[string]any)["registry"] = map[string]any{"address": "198.51.100.226", "port": float64(443)}
	if c, _ := es.PVESandboxConfig(); c.Registry != (PVESandboxRegistry{Address: "198.51.100.226", Port: 443}) {
		t.Fatalf("registry: %+v", c.Registry)
	}
}

// What a platform run wrote for its own groups reaches every Proxmox client of the provider.
func TestPVEReservedPlatformMemory(t *testing.T) {
	es := &ExternalService{Config: map[string]any{"reservedPlatformMemory": map[string]any{"pve1": float64(16384), "pve2": float64(0), "pve3": "x"}}}
	if got := es.PVEConfig().ReservedPlatformMemory; len(got) != 1 || got["pve1"] != 16384 {
		t.Fatalf("reserved %v, want 16384 MiB on pve1 alone", got)
	}
}

// The registry of a managed platform changes nothing of the site's isolation rules: its address lies in the platform's
// load balancer range, which no DROP names, and a rewrite of the rules would refuse sandboxes meanwhile. The installer's
// registry, which may sit on a blocked network, stays in the list. Both are in the machines' own firewall.
func TestPVESandboxEndpointsLeaveThePlatformsRegistryOut(t *testing.T) {
	of := func(owner, registry bool) *ExternalService {
		sb := map[string]any{"pool": "proxcloud-sbx", "controlPlane": "10.90.0.10:6443", "peers": []any{"10.90.0.20/30"},
			"portal": map[string]any{"address": "10.88.0.10", "port": 443}}
		if owner {
			sb["platformInstallationId"] = "pi-1"
		}
		if registry {
			sb["registry"] = map[string]any{"address": "10.90.0.206", "port": 443}
		}
		return &ExternalService{Config: map[string]any{"sandbox": sb}}
	}
	if got, want := of(true, true).PVESandboxEndpoints(), of(true, false).PVESandboxEndpoints(); len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("a platform's registry changes the isolation rules: %v, before %v", got, want)
	}
	if got := of(false, true).PVESandboxEndpoints(); !slices.Contains(got, "10.90.0.206:443") {
		t.Errorf("the installer's registry is missing: %v", got)
	}
	if cfg, _ := of(true, true).PVESandboxConfig(); cfg.Registry != (PVESandboxRegistry{Address: "10.90.0.206", Port: 443}) {
		t.Errorf("the machines' firewall does not see the registry: %+v", cfg.Registry)
	}
}
