package project

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
)

// Addresses come from the top of the range, the taken ones skipped, and a range too small is refused.
func TestFreeAddresses(t *testing.T) {
	pn := externalservice.PVEPublicNetwork{ID: "v1", CIDR: "192.0.2.0/24", Gateway: "192.0.2.1", Ranges: []string{"192.0.2.2-192.0.2.6"}}
	got, prefix, herr := freeAddresses(pn, []string{"192.0.2.6"}, 2)
	if herr != nil || prefix != 24 {
		t.Fatalf("freeAddresses: %v prefix %d", herr, prefix)
	}
	if len(got) != 2 || got[0] != "192.0.2.5" || got[1] != "192.0.2.4" {
		t.Errorf("got %v, want the two highest free", got)
	}
	if _, _, herr := freeAddresses(pn, nil, 6); herr == nil {
		t.Error("6 addresses out of 5: want a refusal")
	}
}

// The CSI config is a manifest inside a Secret inside a ClusterResourceSet: it must survive as YAML
// and carry the provider mode that resolves a CAPMOX machine's provider id.
func TestKamajiCSIManifest(t *testing.T) {
	m := kamajiCSIManifest("https://192.0.2.60:8006/", "csi@pve!pc-c-1", `se"cret`, "r1")
	for _, want := range []string{"kind: Namespace", "name: proxmox-csi-plugin", "namespace: csi-proxmox", "config.yaml: "} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest lacks %q:\n%s", want, m)
		}
	}
	line := m[strings.Index(m, "config.yaml: ")+len("config.yaml: "):]
	var raw string
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &raw); err != nil {
		t.Fatalf("config.yaml is not one quoted scalar: %v", err)
	}
	var cfg struct {
		Features struct {
			Provider string `json:"provider"`
		} `json:"features"`
		Clusters []struct {
			URL         string `json:"url"`
			TokenID     string `json:"token_id"`
			TokenSecret string `json:"token_secret"`
			Region      string `json:"region"`
		} `json:"clusters"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Features.Provider != "capmox" || len(cfg.Clusters) != 1 {
		t.Fatalf("cfg = %+v", cfg)
	}
	c := cfg.Clusters[0]
	if c.URL != "https://192.0.2.60:8006/api2/json" || c.TokenID != "csi@pve!pc-c-1" || c.TokenSecret != `se"cret` || c.Region != "r1" {
		t.Errorf("cluster = %+v", c)
	}
}

// Workers count against the quota like servers, and an edit asks only for its difference.
func TestKamajiWorkerDemand(t *testing.T) {
	flavor := func(id string) (*pveflavor.Flavor, error) {
		if id == "gone" {
			return nil, nil
		}
		return &pveflavor.Flavor{VCPUs: 2, RAMMb: 2048, DiskGb: 20}, nil
	}
	got, err := kamajiWorkerDemand([]kamaji.NodeGroup{{FlavorID: "a", Count: 3}, {FlavorID: "a", Count: 1, RootVolumeGiB: 50}}, nil, 30, flavor)
	if err != nil {
		t.Fatal(err)
	}
	if want := (pveQuotaDemand{Servers: 4, VCPUs: 8, RAMMb: 8192, DiskGb: 140}); got != want {
		t.Errorf("create: %+v, want %+v", got, want)
	}
	got, _ = kamajiWorkerDemand([]kamaji.NodeGroup{{FlavorID: "a", Count: 3}}, []kamaji.NodeGroup{{FlavorID: "a", Count: 2}, {FlavorID: "gone", Count: 9}}, 30, flavor)
	if want := (pveQuotaDemand{Servers: 1, VCPUs: 2, RAMMb: 2048, DiskGb: 30}); got != want {
		t.Errorf("scale up: %+v, want %+v", got, want)
	}
	got, _ = kamajiWorkerDemand([]kamaji.NodeGroup{{FlavorID: "a", Count: 1}}, []kamaji.NodeGroup{{FlavorID: "a", Count: 3}}, 30, flavor)
	if got.Servers >= 0 || got.VCPUs >= 0 {
		t.Errorf("scale down must ask for nothing: %+v", got)
	}
}

// What a sibling cluster's live values ask Proxmox for, read as the chart renders it: machineCount at the size the
// values carry (machineCores, machineMemoryMiB, machineRootVolume.diskSize).
func TestKamajiWorkerValuesDemand(t *testing.T) {
	got := kamajiWorkerValuesDemand(map[string]any{"nodeGroups": []any{
		map[string]any{"name": "w", "machineCount": float64(3), "machineCores": float64(2), "machineMemoryMiB": float64(4096),
			"machineRootVolume": map[string]any{"diskSize": float64(40)}},
		map[string]any{"name": "big", "machineCount": 1, "machineCores": 4, "machineMemoryMiB": 8192,
			"machineRootVolume": map[string]any{"diskSize": 100}},
	}})
	if want := (pveQuotaDemand{Servers: 4, VCPUs: 10, RAMMb: 20480, DiskGb: 220}); got != want {
		t.Errorf("kamajiWorkerValuesDemand = %+v, want %+v", got, want)
	}
	// A group that autoscales counts at its maximum.
	got = kamajiWorkerValuesDemand(map[string]any{"nodeGroups": []any{map[string]any{"name": "w", "autoscale": true, "machineCount": 1.0, "machineCountMin": 1.0,
		"machineCountMax": 5.0, "machineCores": 2.0, "machineMemoryMiB": 4096.0, "machineRootVolume": map[string]any{"diskSize": 40.0}}}})
	if want := (pveQuotaDemand{Servers: 5, VCPUs: 10, RAMMb: 20480, DiskGb: 200}); got != want {
		t.Errorf("autoscale 1-5: %+v, want %+v", got, want)
	}
	// While more run than a lowered maximum allows, its shares sum to what runs, and that is what it counts at, here and
	// on the cluster's row.
	lowered := map[string]any{"nodeGroups": []any{map[string]any{"name": "w", "autoscale": true, "machineCount": 1.0, "machineCountMin": 1.0,
		"machineCountMax": 2.0, "machinePlacementMax": map[string]any{"pve1": 3.0, "pve2": 1.0}, "machineCores": 2.0, "machineMemoryMiB": 4096.0, "machineRootVolume": map[string]any{"diskSize": 40.0}}}}
	got = kamajiWorkerValuesDemand(lowered)
	if want := (pveQuotaDemand{Servers: 4, VCPUs: 8, RAMMb: 16384, DiskGb: 160}); got != want {
		t.Errorf("autoscale 1-2 with 4 running: %+v, want %+v", got, want)
	}
	if row := kamaji.NodeGroupsFromValues(lowered); row[0]["max"] != 2.0 || nodeGroupsOf(row, false)[0].Most() != 4 {
		t.Errorf("the row of autoscale 1-2 with 4 running: %v", row)
	}
	if g := kamajiWorkerValuesDemand(map[string]any{}); g != (pveQuotaDemand{}) {
		t.Errorf("no node groups: %+v", g)
	}
}

// The switch that keeps PVE tokens out of tenant clusters. Without the gateway no class goes out, so the tenant-side
// controller is never rendered with a token; a regression here hands tenants other projects' disks without failing
// anything.
func TestKamajiTenantClasses(t *testing.T) {
	classes := []kamaji.StorageClass{{Name: "std", Storage: "local-zfs"}}
	shared := &kamaji.SharedWorkers{Pool: "p"}
	for _, c := range []struct {
		name    string
		gateway bool
		d       kamaji.ClusterDefaults
		want    int
	}{
		{"no gateway", false, kamaji.ClusterDefaults{}, 0},
		{"gateway", true, kamaji.ClusterDefaults{}, 1},
		{"shared workers", false, kamaji.ClusterDefaults{Shared: shared}, 1},
	} {
		if got := kamajiTenantClasses(c.gateway, c.d, classes); len(got) != c.want {
			t.Errorf("%s: %v, want %d classes", c.name, got, c.want)
		}
	}
}

// The row is what a node group edit subtracts: losing a group's disk size made a scale-down ask for more disk.
func TestNodeGroupsFromCache(t *testing.T) {
	cr := &cloud.CloudResource{Data: map[string]any{"cluster": map[string]any{"node_groups": []any{
		map[string]any{"name": "big", "flavor_id": "f", "count": float64(9), "replicas": float64(3), "root_volume_gib": float64(100)},
		map[string]any{"name": "plain", "flavor_id": "f", "count": float64(2)},
	}}}}
	got := nodeGroupsFromCache(cr)
	if len(got) != 2 || got[0].Name != "big" || got[0].Count != 3 || got[0].RootVolumeGiB != 100 || got[1].Count != 2 || got[1].RootVolumeGiB != 0 {
		t.Fatalf("%+v", got)
	}
	// What the groups keep is the count of their values, not the Machines that exist: a group holds more of those
	// while it replaces its workers.
	if kept := nodeGroupsWanted(cr); len(kept) != 2 || kept[0].Count != 9 || kept[0].RootVolumeGiB != 100 || kept[1].Count != 2 {
		t.Fatalf("%+v", kept)
	}
	// A group that autoscales runs its replicas and may keep up to its maximum.
	auto := &cloud.CloudResource{Data: map[string]any{"cluster": map[string]any{"node_groups": []any{
		map[string]any{"name": "a", "flavor_id": "f", "count": 1.0, "autoscale": true, "min": 1.0, "max": 5.0, "replicas": 3.0}}}}}
	if live, most := nodeGroupsFromCache(auto), nodeGroupsWanted(auto); live[0].Most() != 3 || most[0].Most() != 5 || !most[0].Autoscale {
		t.Fatalf("live %+v, wanted %+v", live, most)
	}
	flavor := func(string) (*pveflavor.Flavor, error) {
		return &pveflavor.Flavor{VCPUs: 2, RAMMb: 2048, DiskGb: 20}, nil
	}
	want, err := kamajiWorkerDemand([]kamaji.NodeGroup{{Name: "big", FlavorID: "f", Count: 2, RootVolumeGiB: 100}}, got[:1], 30, flavor)
	if err != nil || want.DiskGb != -100 {
		t.Fatalf("scale-down of a 100 GiB group: %+v %v", want, err)
	}
}

// The quota keeps what the MachineDeployments of a cluster still allow until ArgoCD has applied less: for a lower maximum,
// a fixed size and a removed group. A group that moves counts once, and one that runs what its values ask for as before.
func TestKamajiDeployedLimitsCount(t *testing.T) {
	size := kamaji.MachineSize{Cores: 2, MemoryMiB: 8192, DiskGiB: 40}
	cluster := func(least, most int, live map[string]map[string]int) kamaji.ClusterValues {
		return kamaji.ClusterValues{ID: "pc-c-1", Values: scaleValues("pve1=9201", least, most, map[string]int{"pve1": least}), Live: live,
			LiveSize: map[string]kamaji.MachineSize{"workers": size, "burst": size}}
	}
	demand := func(n int) pveQuotaDemand {
		return pveQuotaDemand{Servers: n, VCPUs: n * 2, RAMMb: n * 8192, DiskGb: n * 40}
	}
	none := func(string, string) pveQuotaDemand { return pveQuotaDemand{} }
	workers := func(n int) map[string]map[string]int { return map[string]map[string]int{"workers": {"pve1": n}} }
	for name, c := range map[string]struct {
		c              kamaji.ClusterValues
		all, unapplied int
	}{
		"applied":           {cluster(1, 3, workers(3)), 3, 0},
		"a lower maximum":   {cluster(1, 1, workers(3)), 3, 2},
		"a fixed size":      {cluster(1, 0, workers(3)), 3, 2},
		"a group that left": {cluster(1, 1, map[string]map[string]int{"workers": {"pve1": 1}, "burst": {"pve1": 5}}), 6, 5},
		"a move":            {cluster(3, 3, map[string]map[string]int{"workers": {"pve1": 3, "pve2": 3}}), 3, 0},
		"never autoscaled":  {cluster(2, 0, nil), 2, 0},
	} {
		if got := kamajiClusterDemand(c.c); got != demand(c.all) {
			t.Errorf("%s: %+v, want %d machines", name, got, c.all)
		}
		if got, _ := kamajiUnapplied(c.c, kamajiValueGroups(c.c.Values), none); got != demand(c.unapplied) {
			t.Errorf("%s: an edit that changes nothing counts %+v beyond the values, want %d machines", name, got, c.unapplied)
		}
	}
	// Back to the maximum that is still deployed: nothing beyond what the edit itself asks for.
	group := func(most, mib int) []kamaji.NodeGroup {
		return []kamaji.NodeGroup{{Name: "workers", Autoscale: true, Min: 1, Max: most, Cores: 2, MemoryMiB: mib, RootVolumeGiB: 40}}
	}
	if got, _ := kamajiUnapplied(cluster(1, 1, workers(3)), group(3, 8192), none); got != (pveQuotaDemand{}) {
		t.Errorf("a raise back to 3: %+v", got)
	}
	// What the edit itself takes back is there as long, and so is the difference of a smaller machine at the same number. A
	// group it removes takes its room with it.
	if got, _ := kamajiUnapplied(cluster(1, 3, workers(3)), group(1, 8192), none); got != demand(2) {
		t.Errorf("the maximum lowered from 3 to 1 by the edit: %+v", got)
	}
	if got, _ := kamajiUnapplied(cluster(1, 3, workers(3)), group(3, 4096), none); got != (pveQuotaDemand{RAMMb: 3 * 4096}) {
		t.Errorf("machines of 8 GiB made 4 GiB: %+v", got)
	}
	if got, left := kamajiUnapplied(cluster(1, 3, workers(3)), nil, none); got != (pveQuotaDemand{}) || len(left) != 0 {
		t.Errorf("a group the edit removes: %+v, %v", got, left)
	}
	// One that left before keeps its workers, which the usage counts: the rest of its limit is on top of them.
	two := func(group, node string) pveQuotaDemand {
		if group != "burst" || node != "pve1" {
			t.Errorf("asked for the workers of %s on %s", group, node)
		}
		return demand(2)
	}
	if got, left := kamajiUnapplied(cluster(1, 1, map[string]map[string]int{"workers": {"pve1": 1}, "burst": {"pve1": 5}}), group(1, 8192), two); got != demand(3) || len(left) != 1 || left[0] != "burst" {
		t.Errorf("a group that left, with 2 of 5: %+v, %v", got, left)
	}
	// Larger machines that ArgoCD has not replaced the settings of.
	big := cluster(1, 3, workers(3))
	big.LiveSize["workers"] = kamaji.MachineSize{Cores: 2, MemoryMiB: 16384, DiskGiB: 40}
	if got := kamajiClusterDemand(big); got.RAMMb != 3*16384 || got.Servers != 3 {
		t.Errorf("larger machines still deployed: %+v", got)
	}
}

// A sibling whose workers are on the project's other Proxmox holds no room on this one, though the project's pool has the
// same name on both. One that has no worker row anywhere yet is counted.
func TestKamajiSiblingOnTheOtherProxmox(t *testing.T) {
	proj := &Project{ID: "p1"}
	compute := &externalservice.ExternalService{ID: "pve-b", Config: map[string]any{"provider": "proxmox"}}
	values := scaleValues("pve1=9201", 3, 0, nil)
	values["proxmox"] = map[string]any{"pool": compute.PoolFor("p1")}
	clusters := []kamaji.ClusterValues{{ID: "pc-c-1", Values: values}}
	worker := func(service string) cloud.CloudResource {
		return cloud.CloudResource{ServiceID: service, Type: cloud.TypeServer, ExternalID: "100",
			Data: map[string]any{"server": map[string]any{"name": "pc-c-1-workers-pve1-abcde", "flavor": map[string]any{"vcpus": 2.0, "ram": 8192.0}}}}
	}
	for name, c := range map[string]struct {
		rows []cloud.CloudResource
		want int
	}{
		"no worker yet":            {nil, 3},
		"one here":                 {[]cloud.CloudResource{worker("pve-b")}, 2},
		"one on the other Proxmox": {[]cloud.CloudResource{worker("pve-a")}, 0},
	} {
		if got := kamajiSiblingGap(proj, compute, clusters, c.rows, "").Servers; got != c.want {
			t.Errorf("%s: %d servers held, want %d", name, got, c.want)
		}
	}
}
