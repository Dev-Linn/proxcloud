package project

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const placeGiB = int64(1) << 30

// placeSite is a site without shared storage: three nodes, each with its own pool "local-zfs".
func placeSite(memGiB ...int64) *kamajiCapacity {
	c := &kamajiCapacity{storage: map[string]pve.StorageNodeState{}, overcommit: 4, headroom: 10}
	for i, m := range memGiB {
		name := []string{"pve1", "pve2", "pve3"}[i]
		c.nodes = append(c.nodes, pve.Node{Node: name, Status: "online", MaxCPU: 16, MaxMem: m * placeGiB})
		c.storage[name] = pve.StorageNodeState{Active: true, Total: 1000 * placeGiB, Avail: 900 * placeGiB}
		// Every node holds the node image of two Kubernetes versions: 920x and 930x.
		c.vms = append(c.vms, pve.ClusterResource{Type: "qemu", Template: 1, Node: name, VMID: 9201 + i},
			pve.ClusterResource{Type: "qemu", Template: 1, Node: name, VMID: 9301 + i})
	}
	return c
}

func placeGroup(name string, count int, image string, placement map[string]int) kamaji.GroupPlacement {
	return kamaji.GroupPlacement{Name: name, Flavor: "small", Count: count, Image: image, Placement: placement, Cores: 2, MemoryMiB: 8192, DiskGiB: 40}
}

func TestKamajiPlaceGroups(t *testing.T) {
	const three = "pve1=9201,pve2=9202,pve3=9203"
	calls := 0
	snap := func(c *kamajiCapacity) func() (*kamajiCapacity, *httpx.HTTPError) {
		return func() (*kamajiCapacity, *httpx.HTTPError) { calls++; return c, nil }
	}
	one := func(prev, next kamaji.GroupPlacement, c *kamajiCapacity, unready map[string]int) (map[string]int, *httpx.HTTPError) {
		var p []kamaji.GroupPlacement
		if prev.Name != "" {
			p = []kamaji.GroupPlacement{prev}
		}
		out, herr := kamajiPlaceGroups(p, []kamaji.GroupPlacement{next}, snap(c), map[string]map[string]int{next.Name: unready}, nil)
		if herr != nil {
			return nil, herr
		}
		return out[0], nil
	}
	eq := func(name string, got map[string]int, want map[string]int) {
		t.Helper()
		for _, node := range []string{"pve1", "pve2", "pve3"} {
			if got[node] != want[node] {
				t.Errorf("%s: got %v, want %v", name, got, want)
				return
			}
		}
	}

	// Create: a full node gets nothing, where the even split gave it a third and its machines hung.
	site := placeSite(64, 64, 64)
	site.vms = append(site.vms, pve.ClusterResource{Type: "qemu", Node: "pve2", MaxCPU: 8, MaxMem: 60 * placeGiB})
	got, herr := one(kamaji.GroupPlacement{}, placeGroup("workers", 4, three, nil), site, nil)
	if herr != nil {
		t.Fatal(herr)
	}
	eq("create around a full node", got, map[string]int{"pve1": 2, "pve3": 2})

	// An unchanged count writes the baseline as it is and asks Proxmox nothing: an existing cluster's first edit
	// (no stored placement) gets the even split it already runs.
	calls = 0
	got, _ = one(placeGroup("workers", 5, three, nil), placeGroup("workers", 5, three, nil), nil, nil)
	eq("first edit, same count", got, map[string]int{"pve1": 2, "pve2": 2, "pve3": 1})
	got, _ = one(placeGroup("workers", 3, three, map[string]int{"pve1": 3}), placeGroup("workers", 3, three, nil), nil, nil)
	eq("stored placement kept", got, map[string]int{"pve1": 3})
	if calls != 0 {
		t.Errorf("an edit with nothing to place read the provider %d times", calls)
	}

	// Scale-up places only the new replicas: the three on pve1 stay.
	got, _ = one(placeGroup("workers", 3, three, map[string]int{"pve1": 3}), placeGroup("workers", 5, three, nil), placeSite(64, 64, 64), nil)
	eq("scale-up", got, map[string]int{"pve1": 3, "pve2": 1, "pve3": 1})

	// Scale-down needs no snapshot and takes the stuck replica first.
	calls = 0
	got, _ = one(placeGroup("workers", 3, three, map[string]int{"pve1": 2, "pve2": 1}), placeGroup("workers", 2, three, nil), nil, map[string]int{"pve2": 1})
	eq("scale-down", got, map[string]int{"pve1": 2})
	if calls != 0 {
		t.Errorf("scale-down read the provider %d times", calls)
	}

	// The image string gains a node: nothing moves, the new node starts at 0.
	got, _ = one(placeGroup("workers", 2, "pve1=9201,pve2=9202", map[string]int{"pve1": 1, "pve2": 1}), placeGroup("workers", 2, three, nil), nil, nil)
	eq("image on one more node", got, map[string]int{"pve1": 1, "pve2": 1})
	// It loses a node: that node's replicas are placed again by capacity, the others stay.
	got, _ = one(placeGroup("workers", 4, three, map[string]int{"pve1": 1, "pve2": 1, "pve3": 2}), placeGroup("workers", 4, "pve1=9301,pve2=9302", nil), placeSite(64, 64, 64), nil)
	eq("image dropped from a node", got, map[string]int{"pve1": 2, "pve2": 2})
	// With no room for them the edit is refused before anything is pruned.
	if _, herr := one(placeGroup("workers", 4, three, map[string]int{"pve1": 1, "pve2": 1, "pve3": 2}), placeGroup("workers", 4, "pve1=9301,pve2=9302", nil), placeSite(4, 4, 64), nil); herr == nil || herr.Status != http.StatusConflict {
		t.Errorf("dropped node without room elsewhere: %v", herr)
	}

	// Refusals name the group, how many fit and the size.
	_, herr = one(kamaji.GroupPlacement{}, placeGroup("batch", 5, three, nil), placeSite(8, 8, 4), nil)
	if herr == nil || herr.Status != http.StatusConflict || !strings.Contains(herr.Msg, `Node group "batch": only 2 of 5 new workers fit (flavor small: 2 vCPU, 8192 MB, 40 GiB disk)`) {
		t.Errorf("no capacity: %v", herr)
	}
	// The cluster's storage is on none of the image's nodes.
	bare := placeSite(64, 64, 64)
	bare.storage = map[string]pve.StorageNodeState{}
	_, herr = one(kamaji.GroupPlacement{}, placeGroup("workers", 1, three, nil), bare, nil)
	if herr == nil || herr.Status != http.StatusConflict || !strings.Contains(herr.Msg, "has the cluster's storage") {
		t.Errorf("no storage: %v", herr)
	}
	// A node without that storage is skipped; the others take the group.
	partial := placeSite(64, 64, 64)
	delete(partial.storage, "pve1")
	got, _ = one(kamaji.GroupPlacement{}, placeGroup("workers", 2, three, nil), partial, nil)
	eq("node without the storage", got, map[string]int{"pve2": 1, "pve3": 1})
	// A node that holds no image never gets a replica, however free.
	got, _ = one(kamaji.GroupPlacement{}, placeGroup("workers", 2, "pve1=9201", nil), placeSite(8, 64, 64), nil)
	if got != nil {
		t.Errorf("placed %v on a node without the image; pve1 has room for none", got)
	}

	// A node whose template is gone gets no new replica, whatever the version matrix still says: it could never clone.
	gone := placeSite(64, 64, 64)
	gone.vms = slices.DeleteFunc(gone.vms, func(r pve.ClusterResource) bool { return r.VMID == 9202 })
	got, herr = one(kamaji.GroupPlacement{}, placeGroup("workers", 2, "pve1=9201,pve2=9202", nil), gone, nil)
	if herr != nil {
		t.Fatal(herr)
	}
	eq("template gone from one node", got, map[string]int{"pve1": 2})
	// The VMID must be the template of that node, not a template of the same number elsewhere or a plain VM.
	gone.vms = append(gone.vms, pve.ClusterResource{Type: "qemu", Template: 1, Node: "pve3", VMID: 9202}, pve.ClusterResource{Type: "qemu", Node: "pve2", VMID: 9202})
	got, _ = one(kamaji.GroupPlacement{}, placeGroup("workers", 2, "pve1=9201,pve2=9202", nil), gone, nil)
	eq("the number on another node", got, map[string]int{"pve1": 2})
	// On no node at all: refused, and said so.
	_, herr = one(kamaji.GroupPlacement{}, placeGroup("workers", 1, "pve1=9401,pve2=9402", nil), placeSite(64, 64, 64), nil)
	if herr == nil || herr.Status != http.StatusConflict || !strings.Contains(herr.Msg, `Node group "workers": no node still holds the group's image`) {
		t.Errorf("no template left: %v", herr)
	}
	// Existing workers on a node that lost its template are left alone by an edit that places nothing.
	got, _ = one(placeGroup("workers", 2, "pve1=9201,pve2=9202", map[string]int{"pve1": 1, "pve2": 1}), placeGroup("workers", 2, "pve1=9201,pve2=9202", nil), nil, nil)
	eq("no placing, no template check", got, map[string]int{"pve1": 1, "pve2": 1})

	// A scale-down alone reads no snapshot; it asks for the nodes' free memory, once for the whole request, and takes
	// the replica off the node with the least. Without an answer that criterion is skipped: by name.
	asked := 0
	freeMem := func(m map[string]int64) func() map[string]int64 {
		return func() map[string]int64 { asked++; return m }
	}
	even := map[string]int{"pve1": 2, "pve2": 2}
	down := func(free func() map[string]int64) []map[string]int {
		calls = 0
		out, herr := kamajiPlaceGroups(
			[]kamaji.GroupPlacement{placeGroup("a", 4, "pve1=9201,pve2=9202", even), placeGroup("b", 4, "pve1=9201,pve2=9202", even)},
			[]kamaji.GroupPlacement{placeGroup("a", 3, "pve1=9201,pve2=9202", nil), placeGroup("b", 3, "pve1=9201,pve2=9202", nil)}, snap(nil), nil, free)
		if herr != nil || calls != 0 {
			t.Fatalf("scale-down: %v, %d snapshot reads", herr, calls)
		}
		return out
	}
	out := down(freeMem(map[string]int64{"pve1": 40 * placeGiB, "pve2": 4 * placeGiB}))
	eq("scale-down by free memory, group a", out[0], map[string]int{"pve1": 2, "pve2": 1})
	eq("scale-down by free memory, group b", out[1], map[string]int{"pve1": 2, "pve2": 1})
	if asked != 1 {
		t.Errorf("free memory read %d times for one request, want 1", asked)
	}
	eq("scale-down, Proxmox not read", down(freeMem(nil))[0], map[string]int{"pve1": 1, "pve2": 2})
	eq("scale-down, no reader", down(nil)[0], map[string]int{"pve1": 1, "pve2": 2})

	// Two groups of one request share the snapshot: the second sees what the first took.
	tight := placeSite(20, 20) // two 8 GiB workers per node
	out, herr = kamajiPlaceGroups(nil, []kamaji.GroupPlacement{placeGroup("first", 3, "pve1=9201,pve2=9202", nil), placeGroup("second", 2, "pve1=9201,pve2=9202", nil)}, snap(tight), nil, nil)
	if herr == nil {
		t.Errorf("five workers on room for four: %v", out)
	}
	out, herr = kamajiPlaceGroups(nil, []kamaji.GroupPlacement{placeGroup("first", 3, "pve1=9201,pve2=9202", nil), placeGroup("second", 1, "pve1=9201,pve2=9202", nil)}, snap(placeSite(20, 20)), nil, nil)
	if herr != nil || out[0]["pve1"]+out[1]["pve1"] != 2 || out[0]["pve2"]+out[1]["pve2"] != 2 {
		t.Errorf("four workers on room for four: %v %v", out, herr)
	}
	// The snapshot's failure is the request's.
	if _, herr := kamajiPlaceGroups(nil, []kamaji.GroupPlacement{placeGroup("workers", 1, three, nil)}, func() (*kamajiCapacity, *httpx.HTTPError) { return nil, errPVEUnavailable }, nil, nil); herr != errPVEUnavailable {
		t.Errorf("unavailable provider: %v", herr)
	}
}

// F58: the provider's token has NoAccess on the platform's pools, so the snapshot's VM list lacks their VMs. The
// node rows show the memory in use, and the placement goes by the larger of the two.
func TestKamajiPlacementCountsHiddenVMs(t *testing.T) {
	const three = "pve1=9201,pve2=9202,pve3=9203"
	// 32 GiB nodes. In use: pve1 30 GiB (full), pve2 20 GiB (one 8 GiB worker fits), pve3 8 GiB (three fit).
	site := func() *kamajiCapacity {
		c := placeSite(32, 32, 32)
		for i, used := range []int64{30, 20, 8} {
			c.nodes[i].Mem = used * placeGiB
		}
		return c
	}
	place := func(count int, prev []kamaji.GroupPlacement) ([]map[string]int, *httpx.HTTPError) {
		return kamajiPlaceGroups(prev, []kamaji.GroupPlacement{placeGroup("workers", count, three, nil)},
			func() (*kamajiCapacity, *httpx.HTTPError) { return site(), nil }, nil, nil)
	}
	out, herr := place(4, nil)
	if herr != nil || out[0]["pve1"] != 0 || out[0]["pve2"] != 1 || out[0]["pve3"] != 3 {
		t.Errorf("four workers: %v %v; want none on the full node, 1 on pve2, 3 on pve3", out, herr)
	}
	_, herr = place(8, nil)
	if herr == nil || herr.Status != http.StatusConflict || !strings.Contains(herr.Msg, "only 4 of 8 new workers fit") {
		t.Errorf("eight workers: %v; want 409 only 4 of 8", herr)
	}
	// Workers that run stay where they are, on the full node too; only the new one is placed.
	out, herr = place(3, []kamaji.GroupPlacement{placeGroup("workers", 2, three, map[string]int{"pve1": 2})})
	if herr != nil || out[0]["pve1"] != 2 || out[0]["pve2"]+out[0]["pve3"] != 1 {
		t.Errorf("scale-up next to a full node: %v %v", out, herr)
	}
	// The scale-down order reads the same memory: pve1 has the least free.
	if free := site().freeMem(); free["pve1"] != 2*placeGiB || free["pve3"] != 24*placeGiB {
		t.Errorf("free memory: %v", free)
	}
}

// The scale-down order reads Proxmox itself: `mem` of GET /nodes must reach the figure, with a VM list that lacks the
// VMs of the pools the token may not audit.
func TestKamajiFreeMemReadsNodeUse(t *testing.T) {
	var fail bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case fail:
			http.Error(w, "down", http.StatusInternalServerError)
		case r.URL.Path == "/api2/json/nodes":
			// pve1 carries the hidden VMs: 28 of 32 GiB in use.
			fmt.Fprintf(w, `{"data":[{"node":"pve1","status":"online","maxcpu":16,"maxmem":%d,"mem":%d},{"node":"pve2","status":"online","maxcpu":16,"maxmem":%d,"mem":%d}]}`,
				32*placeGiB, 28*placeGiB, 32*placeGiB, 2*placeGiB)
		case r.URL.Path == "/api2/json/cluster/resources":
			fmt.Fprintf(w, `{"data":[{"type":"qemu","node":"pve2","vmid":101,"status":"running","maxcpu":2,"maxmem":%d}]}`, 8*placeGiB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ps, err := pve.NewService(pve.Config{APIURL: srv.URL + "/api2/json", TokenID: "t", Secret: "s"}, "svc", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{pveFor: func(*externalservice.ExternalService) (*pve.Service, error) { return ps, nil }}
	p := h.kamajiPlacer(context.Background(), nil, nil, &Project{}, &cloud.CloudResource{ExternalID: "c1"})
	if free := p.freeMem(); free["pve1"] != 4*placeGiB || free["pve2"] != 24*placeGiB {
		t.Errorf("free memory: %v; want 4 GiB on pve1 (node use) and 24 GiB on pve2 (the VM's size)", free)
	}
	fail = true
	if free := p.freeMem(); free != nil {
		t.Errorf("Proxmox down: %v, want nil so the scale-down goes on without it", free)
	}
}

// Back-to-back creates: the first cluster's workers are decided and not cloned yet, so Proxmox shows the node free.
func TestKamajiPendingWorkers(t *testing.T) {
	disk := 40
	group := func(name string, count, cores, mem int, image string, placement map[string]any) map[string]any {
		g := map[string]any{"name": name, "machineCount": float64(count), "machineCores": float64(cores), "machineMemoryMiB": float64(mem),
			"machineImageId": image, "machineRootVolume": map[string]any{"diskSize": float64(disk)}}
		if placement != nil {
			g["machinePlacement"] = placement
		}
		return g
	}
	values := func(region string, groups ...any) map[string]any {
		return map[string]any{"proxmox": map[string]any{"region": region, "storage": "local-zfs"}, "nodeGroups": groups}
	}
	clusters := []kamaji.ClusterValues{
		// Placed 3 on pve1, 1 on pve2; one worker of pve1 exists.
		{ID: "pc-c-a", Values: values("az1", group("workers", 4, 2, 4096, "pve1=9201,pve2=9202", map[string]any{"pve1": float64(3), "pve2": float64(1)}),
			group("big", 0, 8, 32768, "pve1=9201", nil))},
		// No stored placement: the even split, 1 and 1; both exist.
		{ID: "pc-c-b", Values: values("az1", group("workers", 2, 2, 4096, "pve1=9201,pve2=9202", nil))},
		// Another region's cluster is another Proxmox.
		{ID: "pc-c-c", Values: values("az2", group("workers", 5, 2, 4096, "pve1=9201", nil))},
	}
	vms := []pve.ClusterResource{
		{Type: "qemu", Node: "pve1", Tags: "proxcloud;pc-k8s-pc-c-a"},
		{Type: "qemu", Node: "pve1", Tags: "proxcloud;pc-k8s-pc-c-b"},
		{Type: "qemu", Node: "pve2", Tags: "proxcloud;pc-k8s-pc-c-b"},
		{Type: "qemu", Node: "pve2", Tags: "proxcloud"}, // a plain server
	}
	got, gotDisk := kamajiPendingWorkers(clusters, vms, "az1", "local-zfs")
	// Their root disks, per node: Proxmox shows that space free until the clone runs.
	if len(gotDisk) != 2 || gotDisk["pve1"] != 80*placeGiB || gotDisk["pve2"] != 40*placeGiB {
		t.Errorf("pending disk = %v, want 80 GiB on pve1 and 40 GiB on pve2", gotDisk)
	}
	if _, other := kamajiPendingWorkers(clusters, vms, "az1", "ceph"); len(other) != 0 {
		t.Errorf("pending disk on a storage no cluster uses: %v", other)
	}
	per := map[string]int{}
	for _, r := range got {
		per[r.Node]++
		if r.Type != "qemu" || r.MaxCPU != 2 || r.MaxMem != 4096<<20 {
			t.Errorf("pending worker %+v, want 2 vCPU and 4 GiB", r)
		}
	}
	if len(got) != 3 || per["pve1"] != 2 || per["pve2"] != 1 {
		t.Errorf("pending = %v, want 2 on pve1 and 1 on pve2", per)
	}
	// Each group's own size: a VM is its group's by its name, of two names that start it by the longer, and one whose
	// name Proxmox does not know is taken for the smallest.
	mixed := []kamaji.ClusterValues{{ID: "pc-c-m", Values: values("az1", group("a", 3, 2, 4096, "pve1=9201", nil), group("a-big", 2, 8, 32768, "pve1=9201", nil))}}
	worker := func(name string) pve.ClusterResource {
		return pve.ClusterResource{Type: "qemu", Node: "pve1", Name: name, Tags: "pc-k8s-pc-c-m"}
	}
	left, _ := kamajiPendingWorkers(mixed, []pve.ClusterResource{worker("pc-c-m-a-pve1-x1"), worker("pc-c-m-a-big-pve1-x2"), worker("")}, "az1", "local-zfs")
	if len(left) != 2 || left[0].MaxMem != 4096<<20 || left[1].MaxMem != 32768<<20 {
		t.Errorf("1 of 3 small, 1 of 2 large and one unknown exist, missing %+v; want one of each", left)
	}
	// They count: a node Proxmox shows empty is full for the next cluster.
	disk = 40
	got, _ = kamajiPendingWorkers([]kamaji.ClusterValues{{ID: "pc-c-w", Values: values("az1", group("big", 2, 8, 32768, "pve1=9201", nil))}}, nil, "az1", "local-zfs")
	site := placeSite(64, 64)
	site.vms = append(append(site.vms, vms...), got...)
	out, herr := kamajiPlaceGroups(nil, []kamaji.GroupPlacement{{Name: "workers", Flavor: "small", Count: 1, Image: "pve1=9201", Cores: 2, MemoryMiB: 8192, DiskGiB: 40}},
		func() (*kamajiCapacity, *httpx.HTTPError) { return site, nil }, nil, nil)
	if herr == nil || !strings.Contains(herr.Msg, "only 0 of 1 new workers fit") {
		t.Errorf("placed %v on a node whose memory two pending 32 GiB workers hold: %v", out, herr)
	}

	// Disk, on a site without shared storage: cluster A placed 3 workers of 300 GiB on pve1 and none is cloned. The
	// pool of pve1 is 1000 GiB with 900 free and 10 % headroom, so nothing more of that size fits there.
	disk = 300
	big := []kamaji.ClusterValues{{ID: "pc-c-a", Values: values("az1", group("workers", 3, 2, 4096, "pve1=9201", map[string]any{"pve1": float64(3)}))}}
	snapshot := func(shared bool) func() (*kamajiCapacity, *httpx.HTTPError) {
		return func() (*kamajiCapacity, *httpx.HTTPError) {
			site := placeSite(512, 512)
			pending, d := kamajiPendingWorkers(big, site.vms, "az1", "local-zfs")
			site.shared = shared
			kamajiDebitPendingDisk(site.storage, d, shared)
			site.vms = append(site.vms, pending...)
			return site, nil
		}
	}
	next := func(image string) []kamaji.GroupPlacement {
		return []kamaji.GroupPlacement{{Name: "workers", Flavor: "wide", Count: 2, Image: image, Cores: 2, MemoryMiB: 4096, DiskGiB: 300}}
	}
	if out, herr := kamajiPlaceGroups(nil, next("pve1=9201"), snapshot(false), nil, nil); herr == nil || !strings.Contains(herr.Msg, "only 0 of 2 new workers fit") {
		t.Errorf("1500 GiB decided on a 1000 GiB pool: %v %v", out, herr)
	}
	// The other node's pool is untouched.
	if out, herr := kamajiPlaceGroups(nil, next("pve1=9201,pve2=9202"), snapshot(false), nil, nil); herr != nil || out[0]["pve1"] != 0 || out[0]["pve2"] != 2 {
		t.Errorf("node-local pending disk: %v %v, want both on pve2", out, herr)
	}
	// A shared storage is one pool: the pending disks are gone from every node's view of it.
	if out, herr := kamajiPlaceGroups(nil, next("pve1=9201,pve2=9202"), snapshot(true), nil, nil); herr == nil {
		t.Errorf("shared pool with 900 GiB pending: %v", out)
	}
}

// A request names neither the image nor the placement of a node group.
func TestKamajiNodeGroupsDropsImageAndPlacement(t *testing.T) {
	groups, err := kamajiNodeGroups([]any{map[string]any{
		"name": "workers", "flavorId": "small", "count": float64(2), "imageVariant": "nvidia",
		"imageId": "pve9=100", "placement": map[string]any{"pve9": float64(2)}, "machinePlacement": map[string]any{"pve9": float64(2)},
	}})
	if err != nil || len(groups) != 1 {
		t.Fatalf("%v %v", groups, err)
	}
	if g := groups[0]; g.ImageID != "" || g.Placement != nil || g.ImageVariant != "nvidia" || g.Count != 2 {
		t.Errorf("group = %+v: imageId and placement must be dropped, the rest kept", g)
	}
	d := kamaji.ClusterDefaults{Versions: map[string]string{"1.35.10": "pve1=9201,pve2=9202"}, RootVolumeGiB: 30,
		ImageVariants: map[string]map[string]string{"nvidia": {"1.35.10": "pve1=9301"}}}
	rendered := kamaji.NodeGroupValues(d, "1.35.10", groups)[0].(map[string]any)
	if rendered["machineImageId"] != "pve1=9301" || rendered["machinePlacement"] != nil {
		t.Errorf("rendered %v: the image is the provider's, and no placement comes from a request", rendered)
	}
}

// The values patches of SET_NODE_GROUPS and UPGRADE, on a stubbed site. The gate is the chart the cluster itself is
// pinned to: on 0.1.12 nothing is written and nothing is read; from 0.1.13 the stored placement is carried and only
// the difference is placed.
func TestKamajiValuePatches(t *testing.T) {
	const v135, v136 = "1.35.10", "1.36.1"
	d := kamaji.ClusterDefaults{RootVolumeGiB: 40, Versions: map[string]string{
		v135: "pve1=9201,pve2=9202,pve3=9203", v136: "pve1=9301,pve2=9302",
	}}
	live := func(placement map[string]any) map[string]any {
		g := map[string]any{"name": "workers", "machineFlavor": "small", "machineCount": float64(3), "machineCores": float64(2),
			"machineMemoryMiB": float64(8192), "machineImageId": d.Versions[v135], "machineRootVolume": map[string]any{"diskSize": float64(40)}}
		if placement != nil {
			g["machinePlacement"] = placement
		}
		return map[string]any{"kubernetesVersion": v135, "proxmox": map[string]any{"region": "az1", "storage": "local-zfs"}, "nodeGroups": []any{g}}
	}
	want := func(count int) []kamaji.NodeGroup {
		return []kamaji.NodeGroup{{Name: "workers", FlavorID: "small", Count: count, Cores: 2, MemoryMiB: 8192}}
	}
	var reads []string
	placer := func() kamajiPlacer {
		reads = nil
		return kamajiPlacer{
			unready: func() map[string]map[string]int { reads = append(reads, "unready"); return nil },
			snapshot: func(storage string) (*kamajiCapacity, *httpx.HTTPError) {
				reads = append(reads, "snapshot "+storage)
				return placeSite(64, 64, 64), nil
			},
			freeMem: func() map[string]int64 { reads = append(reads, "freeMem"); return nil },
		}
	}
	group := func(values map[string]any) kamaji.GroupPlacement { return kamaji.GroupPlacements(values)[0] }
	stored := map[string]any{"pve1": float64(3)}

	// A cluster on the older chart: a scale-up writes the count and no placement, and asks nobody.
	values := live(nil)
	if err := kamajiSetGroupsValues(values, "0.1.12", want(5), d, placer()); err != nil {
		t.Fatal(err)
	}
	if g := group(values); g.Count != 5 || g.Placement != nil || len(reads) != 0 {
		t.Errorf("0.1.12 scale-up: %+v, reads %v; want no machinePlacement and no read", g, reads)
	}
	// F59: want() names no rootVolumeGiB. With a provider default the shape check passes and the default is stored;
	// without one it is refused, as at create.
	if err := validateNodeGroupShapes(want(5), d); err != nil {
		t.Errorf("group without rootVolumeGiB, provider default %d: %v", d.RootVolumeGiB, err)
	}
	// A group that already runs keeps its size when the edit names none: another size would replace its workers.
	runs := []kamaji.NodeGroup{{Name: "workers", RootVolumeGiB: 80}, {Name: "old", RootVolumeGiB: 0}}
	for name, wantGiB := range map[string]int{"workers": 80, "old": 40, "new": 40} {
		if got := kamajiRootGiB(name, runs, d.RootVolumeGiB); got != wantGiB {
			t.Errorf("root disk of group %q without rootVolumeGiB: %d GiB, want %d", name, got, wantGiB)
		}
	}
	if err := validateNodeGroupShapes(want(5), kamaji.ClusterDefaults{}); err == nil || !strings.Contains(err.Error(), "rootVolumeGiB is required") {
		t.Errorf("group without rootVolumeGiB, no provider default: %v", err)
	}
	values = live(nil)
	if err := kamajiUpgradeValues(values, "0.1.12", v136, d, placer()); err != nil {
		t.Fatal(err)
	}
	if g := group(values); values["kubernetesVersion"] != v136 || g.Image != d.Versions[v136] || g.Placement != nil || len(reads) != 0 {
		t.Errorf("0.1.12 upgrade: %+v, reads %v", g, reads)
	}

	// From 0.1.13: the three workers on pve1 stay, the two new ones are placed on the storage the cluster uses.
	values = live(stored)
	if err := kamajiSetGroupsValues(values, "0.1.13", want(5), d, placer()); err != nil {
		t.Fatal(err)
	}
	if g := group(values); g.Count != 5 || g.Placement["pve1"] != 3 || g.Placement["pve2"] != 1 || g.Placement["pve3"] != 1 {
		t.Errorf("0.1.13 scale-up: %+v, want pve1 3, pve2 1, pve3 1", g)
	}
	if !slices.Contains(reads, "snapshot local-zfs") {
		t.Errorf("0.1.13 scale-up reads %v, want a snapshot of local-zfs", reads)
	}
	// An edit that changes no count keeps the stored map and reads no capacity.
	values = live(stored)
	if err := kamajiSetGroupsValues(values, "0.1.13", want(3), d, placer()); err != nil {
		t.Fatal(err)
	}
	if g := group(values); len(g.Placement) != 1 || g.Placement["pve1"] != 3 || slices.Contains(reads, "snapshot local-zfs") {
		t.Errorf("0.1.13 same count: %+v, reads %v", g, reads)
	}
	// The same write takes a group off MetalLB's announcers that may not be one any more: here nothing autoscales (#1206).
	values = live(stored)
	values["proxmox"].(map[string]any)["metallb"] = map[string]any{"fixedNodesAnnounce": true,
		"nodeSelectors": []any{map[string]any{"matchLabels": map[string]any{"proxcloud.io/node-group": "workers"}}}}
	if named := kamaji.Announcing(values); !slices.Equal(named, []string{"workers"}) {
		t.Fatalf("announcers before the edit: %v", named)
	}
	if err := kamajiSetGroupsValues(values, "0.1.13", want(3), d, placer()); err != nil || kamaji.Announcing(values) != nil {
		t.Errorf("announcers after the edit: %v %v, want none", kamaji.Announcing(values), err)
	}
	// The first edit of a cluster that has no stored placement writes the even split it runs, less the one removed.
	values = live(nil)
	if err := kamajiSetGroupsValues(values, "0.1.13", want(2), d, placer()); err != nil {
		t.Fatal(err)
	}
	if g := group(values); g.Placement["pve1"]+g.Placement["pve2"]+g.Placement["pve3"] != 2 || !slices.Contains(reads, "freeMem") || slices.Contains(reads, "snapshot local-zfs") {
		t.Errorf("0.1.13 scale-down: %+v, reads %v", g, reads)
	}

	// UPGRADE carries the placement onto the new image: 1.36 has no image on pve3, so only its worker is placed again.
	values = live(map[string]any{"pve1": float64(1), "pve2": float64(1), "pve3": float64(1)})
	if err := kamajiUpgradeValues(values, "0.1.13", v136, d, placer()); err != nil {
		t.Fatal(err)
	}
	if g := group(values); g.Image != d.Versions[v136] || g.Count != 3 || g.Placement["pve3"] != 0 || g.Placement["pve1"]+g.Placement["pve2"] != 3 || g.Placement["pve1"] < 1 || g.Placement["pve2"] < 1 {
		t.Errorf("0.1.13 upgrade: %+v, want pve3's worker moved to pve1 or pve2 and the others kept", g)
	}
	// With every image node kept, an upgrade places nothing and reads no capacity.
	d.Versions[v136] = "pve1=9301,pve2=9302,pve3=9303"
	values = live(stored)
	if err := kamajiUpgradeValues(values, "0.1.13", v136, d, placer()); err != nil {
		t.Fatal(err)
	}
	if g := group(values); len(g.Placement) != 1 || g.Placement["pve1"] != 3 || slices.Contains(reads, "snapshot local-zfs") {
		t.Errorf("0.1.13 upgrade, same nodes: %+v, reads %v", g, reads)
	}
	// A refused request leaves the live values as they were.
	values = live(stored)
	tight := placer()
	tight.snapshot = func(string) (*kamajiCapacity, *httpx.HTTPError) { return placeSite(4, 4, 4), nil }
	if err := kamajiSetGroupsValues(values, "0.1.13", want(5), d, tight); err == nil || group(values).Count != 3 {
		t.Errorf("no room: err %v, values %+v", err, group(values))
	}
}

// The operator gives a Kubernetes version another node image. An edit replaces no machine for that: the chart names a
// machine template by its image, so every group that stays keeps the image it runs. A new group, another variant and an
// upgrade take the provider's image of today.
func TestKamajiEditKeepsTheNodeImage(t *testing.T) {
	const v135, v136, ran, today = "1.35.10", "1.36.1", "pve1=9201,pve2=9202", "pve1=9301,pve2=9302"
	d := kamaji.ClusterDefaults{RootVolumeGiB: 40, Versions: map[string]string{v135: ran, v136: "pve1=9401,pve2=9402"},
		ImageVariants: map[string]map[string]string{"nvidia": {v135: "pve1=9301"}}}
	want := func(name string, count int) kamaji.NodeGroup {
		return kamaji.NodeGroup{Name: name, FlavorID: "small", Count: count, Cores: 2, MemoryMiB: 8192}
	}
	// A cluster made while the version had the image ran, one worker of each group on each node.
	live := func() map[string]any {
		groups := []kamaji.NodeGroup{want("workers", 2), want("batch", 2)}
		for i := range groups {
			groups[i].Placement = map[string]int{"pve1": 1, "pve2": 1}
		}
		return map[string]any{"kubernetesVersion": v135, "proxmox": map[string]any{"storage": "local-zfs"},
			"nodeGroups": kamaji.NodeGroupValues(kamaji.ClusterDefaults{RootVolumeGiB: 40, Versions: map[string]string{v135: ran}}, v135, groups)}
	}
	p := kamajiPlacer{unready: func() map[string]map[string]int { return nil },
		snapshot: func(string) (*kamajiCapacity, *httpx.HTTPError) { return placeSite(64, 64, 64), nil }}
	edit := func(chart, line string, to ...kamaji.NodeGroup) (map[string]any, []kamaji.GroupPlacement) {
		t.Helper()
		d.Versions[v135] = line
		values := live()
		if err := kamajiSetGroupsValues(values, chart, to, d, p); err != nil {
			t.Fatal(err)
		}
		return values, kamaji.GroupPlacements(values)
	}

	// One group is resized and one is added.
	for _, chart := range []string{"0.1.12", "0.1.13"} {
		values, g := edit(chart, today, want("workers", 3), want("batch", 2), want("extra", 1))
		if g[0].Image != ran || g[1].Image != ran || g[2].Image != today {
			t.Errorf("chart %s: images %q, %q and %q of the new group, want %q twice and %q", chart, g[0].Image, g[1].Image, g[2].Image, ran, today)
		}
		if chart == "0.1.13" && (g[0].Placement["pve1"] < 1 || g[0].Placement["pve2"] < 1 || !maps.Equal(g[1].Placement, map[string]int{"pve1": 1, "pve2": 1})) {
			t.Errorf("a worker moved: workers %v, batch %v", g[0].Placement, g[1].Placement)
		}
		// The upgrade is what brings them all to another image.
		if err := kamajiUpgradeValues(values, chart, v136, d, p); err != nil {
			t.Fatal(err)
		}
		for _, g := range kamaji.GroupPlacements(values) {
			if g.Image != d.Versions[v136] {
				t.Errorf("chart %s, upgrade: group %s has image %q", chart, g.Name, g.Image)
			}
		}
	}
	// Another variant is asked for by name.
	gpu := want("workers", 2)
	gpu.ImageVariant = "nvidia"
	if _, g := edit("0.1.13", today, gpu, want("batch", 2)); g[0].Image != "pve1=9301" || g[1].Image != ran {
		t.Errorf("another variant: images %q and %q", g[0].Image, g[1].Image)
	}
	// A node that is added to the same image replaces nothing, so a group may grow onto it. A chart that splits the count
	// over the image's nodes itself would move a worker there.
	const wider = ran + ",pve3=9203"
	if _, g := edit("0.1.13", wider, want("workers", 3), want("batch", 2)); g[0].Image != wider || !maps.Equal(g[0].Placement, map[string]int{"pve1": 1, "pve2": 1, "pve3": 1}) ||
		!maps.Equal(g[1].Placement, map[string]int{"pve1": 1, "pve2": 1}) {
		t.Errorf("a node more: %+v", g)
	}
	if _, g := edit("0.1.12", wider, want("workers", 2), want("batch", 2)); g[0].Image != ran || g[1].Image != ran {
		t.Errorf("a node more on a chart without placement: images %q and %q", g[0].Image, g[1].Image)
	}
}

// An upgrade, or a create, onto a wrong image: no machine comes up. The operator corrects the version line, and the next
// edit takes the group there. No machine that ever came up is replaced for it, and one that did not is no loss.
func TestKamajiEditRepairsAnImageThatNeverRan(t *testing.T) {
	const v136, line = "1.36.1", "pve1=9301,pve2=9302"
	for _, tc := range []struct {
		name, chart, runs, line string
		built                   map[string]bool
		count                   int
		want                    string
	}{
		{"no machine came up", "0.1.13", "pve1=9998,pve2=9999", line, map[string]bool{"pve1=9201": true, "pve1=9998": false, "pve2=9999": false}, 2, line},
		{"one worker more", "0.1.13", "pve1=9998,pve2=9999", line, map[string]bool{"pve1=9998": false}, 3, line},
		{"an older chart", "0.1.12", "pve1=9998,pve2=9999", line, map[string]bool{"pve1=9998": false}, 2, line},
		{"wrong on one node", "0.1.13", "pve1=9301,pve2=9999", line, map[string]bool{"pve1=9301": true, "pve2=9999": false}, 2, line},
		{"wrong on one node, an older chart", "0.1.12", "pve1=9301,pve2=9999", line, map[string]bool{"pve1=9301": true, "pve2=9999": false}, 2, "pve1=9301,pve2=9999"},
		{"wrong on one node, the other renewed", "0.1.13", "pve1=9201,pve2=9999", line, map[string]bool{"pve1=9201": true, "pve2=9999": false}, 2, "pve1=9201,pve2=9999"},
		{"a new worker is not up yet", "0.1.13", "pve1=9201,pve2=9202", line, map[string]bool{"pve1=9201": true, "pve2=9202": false}, 2, "pve1=9201,pve2=9202"},
		{"all came up", "0.1.13", "pve1=9201,pve2=9202", line, map[string]bool{"pve1=9201": true, "pve2=9202": true}, 2, "pve1=9201,pve2=9202"},
		{"no machine yet", "0.1.13", "pve1=9201,pve2=9202", line, map[string]bool{}, 2, "pve1=9201,pve2=9202"},
		{"the machines cannot be read", "0.1.13", "pve1=9201,pve2=9202", line, nil, 2, "pve1=9201,pve2=9202"},
		{"the version has no line any more", "0.1.13", "pve1=9998,pve2=9999", "", map[string]bool{"pve1=9998": false}, 2, "pve1=9998,pve2=9999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := kamaji.NodeGroup{Name: "workers", FlavorID: "small", Count: 2, Cores: 2, MemoryMiB: 8192, Placement: map[string]int{"pve1": 1, "pve2": 1}}
			values := map[string]any{"kubernetesVersion": v136, "proxmox": map[string]any{"storage": "local-zfs"},
				"nodeGroups": kamaji.NodeGroupValues(kamaji.ClusterDefaults{RootVolumeGiB: 40, Versions: map[string]string{v136: tc.runs}}, v136, []kamaji.NodeGroup{group})}
			group.Count, group.Placement = tc.count, nil
			err := kamajiSetGroupsValues(values, tc.chart, []kamaji.NodeGroup{group}, kamaji.ClusterDefaults{RootVolumeGiB: 40, Versions: map[string]string{v136: tc.line}}, kamajiPlacer{
				unready:  func() map[string]map[string]int { return nil },
				built:    func() map[string]bool { return tc.built },
				snapshot: func(string) (*kamajiCapacity, *httpx.HTTPError) { return placeSite(64, 64, 64), nil }})
			if err != nil {
				t.Fatal(err)
			}
			if g := kamaji.GroupPlacements(values)[0]; g.Image != tc.want || g.Count != tc.count {
				t.Errorf("image %q with %d workers, want %q with %d", g.Image, g.Count, tc.want, tc.count)
			}
		})
	}
}

// Create: the decision lands in the spec, per group, and a cluster that does not fit leaves the spec as it was.
func TestKamajiPlaceCreate(t *testing.T) {
	d := kamaji.ClusterDefaults{RootVolumeGiB: 40, Versions: map[string]string{"1.35.10": "pve1=9201,pve2=9202"}}
	spec := func(counts ...int) *kamaji.ClusterSpec {
		s := &kamaji.ClusterSpec{Version: "1.35.10"}
		for i, n := range counts {
			s.NodeGroups = append(s.NodeGroups, kamaji.NodeGroup{Name: []string{"workers", "batch"}[i], FlavorID: "small", Count: n, Cores: 2, MemoryMiB: 8192})
		}
		return s
	}
	site := func(mem ...int64) func() (*kamajiCapacity, *httpx.HTTPError) {
		return func() (*kamajiCapacity, *httpx.HTTPError) { return placeSite(mem...), nil }
	}
	s := spec(3, 1)
	if err := kamajiPlaceCreate(d, s, site(64, 20), nil); err != nil {
		t.Fatal(err)
	}
	// pve2 has room for two 8 GiB workers: one of each group; the rest of "workers" goes to pve1.
	if w, b := s.NodeGroups[0].Placement, s.NodeGroups[1].Placement; w["pve1"] != 2 || w["pve2"] != 1 || b["pve1"]+b["pve2"] != 1 {
		t.Errorf("placement in the spec: workers %v, batch %v", w, b)
	}
	// What BuildValues renders from the spec is what was decided.
	rendered := kamaji.NodeGroupValues(d, s.Version, s.NodeGroups)
	if g := kamaji.GroupPlacements(map[string]any{"nodeGroups": rendered})[0]; g.Placement["pve1"] != 2 || g.Placement["pve2"] != 1 {
		t.Errorf("rendered placement %v", g.Placement)
	}
	s = spec(9)
	if err := kamajiPlaceCreate(d, s, site(20, 20), nil); err == nil || s.NodeGroups[0].Placement != nil {
		t.Errorf("nine workers on room for four: err %v, placement %v", err, s.NodeGroups[0].Placement)
	}
}

// scaleValues are live Application values with one group "workers" that autoscales between least and most (most 0: a
// fixed group of least), on chart 0.2.0. What the shares of the minimum leave of the maximum is on the image's first node.
func scaleValues(image string, least, most int, share map[string]int) map[string]any {
	g := map[string]any{"name": "workers", "machineFlavor": "small", "machineCount": float64(least), "machineCores": float64(2),
		"machineMemoryMiB": float64(8192), "machineImageId": image, "machineRootVolume": map[string]any{"diskSize": float64(40)}}
	placement := map[string]any{}
	for node, n := range share {
		placement[node] = float64(n)
	}
	g["machinePlacement"] = placement
	if most > 0 {
		g["autoscale"], g["machineCountMin"], g["machineCountMax"] = true, float64(least), float64(most)
		g["machinePlacementMax"] = map[string]any{}
		first, left := kamaji.ImageNodes(image)[0], most
		for _, n := range share {
			left -= n
		}
		for node, n := range share {
			g["machinePlacementMax"].(map[string]any)[node] = float64(n)
		}
		g["machinePlacementMax"].(map[string]any)[first] = float64(share[first] + max(0, left))
	}
	return map[string]any{"kubernetesVersion": "1.35.10", "proxmox": map[string]any{"region": "az1", "storage": "local-zfs"}, "nodeGroups": []any{g}}
}

// The values patches of a cluster with a group that autoscales: what is placed starts from the machines that run, and
// not from the stored shares, which are bounds.
func TestKamajiAutoscaleEdits(t *testing.T) {
	const three = "pve1=9201,pve2=9202,pve3=9203"
	d := kamaji.ClusterDefaults{RootVolumeGiB: 40, Versions: map[string]string{"1.35.10": three, "1.36.1": "pve2=9302,pve3=9303"}}
	auto := func(least, most int) kamaji.NodeGroup {
		return kamaji.NodeGroup{Name: "workers", FlavorID: "small", Autoscale: true, Min: least, Max: most, Cores: 2, MemoryMiB: 8192}
	}
	fixed := func(n int) kamaji.NodeGroup {
		return kamaji.NodeGroup{Name: "workers", FlavorID: "small", Count: n, Cores: 2, MemoryMiB: 8192}
	}
	large := func(g kamaji.NodeGroup) kamaji.NodeGroup { g.Cores, g.MemoryMiB = 4, 16384; return g }
	big, full := []int64{128, 128, 128}, []int64{4, 4, 4}
	sum := func(m map[string]int) (n int) {
		for _, v := range m {
			n += v
		}
		return n
	}
	type result struct {
		g     kamaji.GroupPlacement
		reads int // snapshots of Proxmox
		asked int // the workers the quota was asked for once they were placed, 0 when it was not
		err   error
	}
	var allowed map[string]int // what the MachineDeployments let the autoscaler make, where it is more than what runs
	var unready map[string]int // the machines of those that run that are not Ready
	run := func(values map[string]any, live map[string]int, mem []int64, change func(p kamajiPlacer) error) result {
		var r result
		r.err = change(kamajiPlacer{
			chartPin: kamaji.AutoscaleChartVersion,
			// The read of its own, a moment earlier: every machine was Ready, and none was added yet.
			unready: func() map[string]map[string]int { return map[string]map[string]int{"workers": {}} },
			freeMem: func() map[string]int64 { return nil },
			live: func() (now, most, notReady map[string]map[string]int, err error) {
				return map[string]map[string]int{"workers": live}, map[string]map[string]int{"workers": allowed}, map[string]map[string]int{"workers": unready}, nil
			},
			quota: func(groups []kamaji.NodeGroup) error {
				for _, g := range groups {
					r.asked += g.Most()
				}
				return nil
			},
			snapshot: func(string) (*kamajiCapacity, *httpx.HTTPError) {
				r.reads++
				if mem == nil {
					return nil, errPVEUnavailable
				}
				return placeSite(mem...), nil
			},
		})
		r.g = kamaji.GroupPlacements(values)[0]
		return r
	}
	edit := func(values map[string]any, live map[string]int, mem []int64, to kamaji.NodeGroup) result {
		return run(values, live, mem, func(p kamajiPlacer) error {
			return kamajiSetGroupsValues(values, kamaji.AutoscaleChartVersion, []kamaji.NodeGroup{to}, d, p)
		})
	}
	upgrade := func(values map[string]any, live map[string]int, mem []int64) result {
		return run(values, live, mem, func(p kamajiPlacer) error {
			return kamajiUpgradeValues(values, kamaji.AutoscaleChartVersion, "1.36.1", d, p)
		})
	}

	// Fixed to autoscale: the minimum comes out of what runs, and every node may keep what it runs.
	values := scaleValues(three, 5, 0, map[string]int{"pve1": 2, "pve2": 2, "pve3": 1})
	r := edit(values, map[string]int{"pve1": 2, "pve2": 2, "pve3": 1}, big, auto(1, 8))
	if r.err != nil || r.g.Count != 1 || sum(r.g.Placement) != 1 || r.g.Max != 8 || sum(r.g.PlacementMax) != 8 || r.g.PlacementMax["pve1"] < 2 || r.g.PlacementMax["pve2"] < 2 || r.g.PlacementMax["pve3"] < 1 {
		t.Errorf("fixed 5 to 1-8: %+v, %v", r.g, r.err)
	}
	if digAny := values["autoscaler"].(map[string]any); digAny["enabled"] != true {
		t.Errorf("autoscaler = %v", digAny)
	}

	// Autoscale to a fixed size at what runs: no capacity is read and no machine moves, whatever the stored shares say.
	live := map[string]int{"pve1": 1, "pve2": 0, "pve3": 3}
	r = edit(scaleValues(three, 1, 8, map[string]int{"pve2": 1}), live, nil, fixed(4))
	if r.err != nil || r.reads != 0 || r.g.Autoscale || r.g.Placement["pve1"] != 1 || r.g.Placement["pve2"] != 0 || r.g.Placement["pve3"] != 3 {
		t.Errorf("autoscale to fixed at 4: %+v, %d reads, %v", r.g, r.reads, r.err)
	}

	// A minimum raised up to what runs is never refused, on a site that is full or does not answer.
	for name, mem := range map[string][]int64{"full": full, "unreadable": nil} {
		r = edit(scaleValues(three, 1, 5, map[string]int{"pve1": 1}), map[string]int{"pve1": 2, "pve2": 0, "pve3": 2}, mem, auto(4, 5))
		if r.err != nil || r.g.Placement["pve1"] != 2 || r.g.Placement["pve3"] != 2 || sum(r.g.PlacementMax) != 5 {
			t.Errorf("%s: raise the minimum to what runs: %+v, %v", name, r.g, r.err)
		}
	}
	// So is one within the maximum: that room is held. Above it the rest is placed as new and must fit.
	if r = edit(scaleValues(three, 1, 5, map[string]int{"pve1": 1}), map[string]int{"pve1": 2}, nil, auto(4, 5)); r.err != nil || r.reads != 0 || r.g.Placement["pve1"] != 4 {
		t.Errorf("a minimum within the maximum: %+v, %d reads, %v", r.g, r.reads, r.err)
	}
	if r = edit(scaleValues(three, 1, 5, map[string]int{"pve1": 1}), map[string]int{"pve1": 2}, full, auto(7, 7)); r.err == nil || !strings.Contains(r.err.Error(), "only 0 of 2 new workers fit (flavor") {
		t.Errorf("a minimum with no room: %v", r.err)
	}

	// The maximum: what is held stays where it is and is asked of nobody again; what is added must fit, and its host must
	// be known.
	if r = edit(scaleValues(three, 1, 5, map[string]int{"pve1": 1}), map[string]int{"pve1": 2}, nil, auto(1, 5)); r.err != nil || r.reads != 0 || r.g.PlacementMax["pve1"] != 5 {
		t.Errorf("an edit that adds nothing: %+v, %d reads, %v", r.g, r.reads, r.err)
	}
	if r = edit(scaleValues(three, 1, 5, map[string]int{"pve1": 1}), map[string]int{"pve1": 2}, []int64{4, 8, 4}, auto(1, 6)); r.err != nil || r.g.PlacementMax["pve1"] != 5 || r.g.PlacementMax["pve2"] != 1 {
		t.Errorf("one more where one fits: %+v, %v", r.g, r.err)
	}
	values = scaleValues(three, 1, 5, map[string]int{"pve1": 1})
	if r = edit(values, map[string]int{"pve1": 2}, []int64{4, 8, 4}, auto(1, 7)); r.err == nil || r.err.(*httpx.HTTPError).Status != http.StatusConflict ||
		!strings.Contains(r.err.Error(), `Node group "workers": only 1 of 2 new workers fit for its maximum of 7`) || r.g.Max != 5 {
		t.Errorf("two more where one fits: %+v, %v", r.g, r.err)
	}
	if r = edit(values, map[string]int{"pve1": 2}, nil, auto(1, 6)); r.err != errPVEUnavailable || r.g.Max != 5 {
		t.Errorf("a higher maximum while Proxmox does not answer: %+v, %v", r.g, r.err)
	}
	// A larger flavor: the held room was counted at the smaller size, so what does not run yet is placed again.
	if r = edit(scaleValues(three, 1, 5, map[string]int{"pve1": 1}), map[string]int{"pve1": 2}, []int64{4, 20, 4}, large(auto(1, 5))); r.err == nil || !strings.Contains(r.err.Error(), "only 1 of 3 new workers fit for its maximum of 5") {
		t.Errorf("a larger flavor with room for one: %+v, %v", r.g, r.err)
	}
	// Nor does the minimum keep a slot that was counted at the smaller size: one of the two runs, the other is placed.
	if r = edit(scaleValues(three, 2, 2, map[string]int{"pve1": 2}), map[string]int{"pve1": 1}, []int64{4, 12, 4}, large(auto(2, 2))); r.err == nil || !strings.Contains(r.err.Error(), "only 0 of 1 new workers fit (flavor") {
		t.Errorf("a larger flavor at a minimum still being reached: %+v, %v", r.g, r.err)
	}
	// Before ArgoCD has made a MachineDeployment nothing runs, and the old two slots are no room for two larger machines.
	if r = edit(scaleValues("pve1=9201", 2, 2, map[string]int{"pve1": 2}), nil, []int64{4}, large(auto(2, 2))); r.err == nil || !strings.Contains(r.err.Error(), "only 0 of 2 new workers fit (flavor") {
		t.Errorf("a larger flavor before the first machine: %+v, %v", r.g, r.err)
	}
	// Nor is a machine that is asked for and not made yet: it comes on its node at the new size.
	unready = map[string]int{"pve1": 1}
	if r = edit(scaleValues(three, 2, 2, map[string]int{"pve1": 2}), map[string]int{"pve1": 2}, []int64{4, 64, 4}, large(auto(2, 2))); r.err == nil || !strings.Contains(r.err.Error(), "only 0 of 1 new workers fit (flavor") {
		t.Errorf("a larger flavor while one of two is not made: %+v, %v", r.g, r.err)
	}
	if r = edit(scaleValues(three, 2, 2, map[string]int{"pve1": 2}), map[string]int{"pve1": 2}, []int64{24, 4, 4}, large(auto(2, 2))); r.err != nil || r.g.Placement["pve1"] != 2 {
		t.Errorf("a larger flavor with room for the one that is not made: %+v, %v", r.g, r.err)
	}
	// The same for a group that leaves autoscaling with it.
	if r = edit(scaleValues(three, 2, 2, map[string]int{"pve1": 2}), map[string]int{"pve1": 2}, []int64{4, 64, 4}, large(fixed(2))); r.err == nil || !strings.Contains(r.err.Error(), "only 0 of 1 new workers fit (flavor") {
		t.Errorf("a fixed size of a larger flavor while one of two is not made: %+v, %v", r.g, r.err)
	}
	unready = nil
	// A raise soon after a lower maximum takes the room the objects still hold, which the snapshot counts as taken.
	allowed = map[string]int{"pve1": 3}
	if r = edit(scaleValues(three, 1, 1, map[string]int{"pve1": 1}), map[string]int{"pve1": 1}, full, auto(1, 3)); r.err != nil || r.g.PlacementMax["pve1"] != 3 {
		t.Errorf("back to the maximum that is still deployed: %+v, %v", r.g, r.err)
	}
	allowed = nil
	// One that was accepted and has no machines yet is not placed again by an edit that leaves it alone.
	if r = edit(scaleValues(three, 4, 5, map[string]int{"pve1": 2, "pve2": 2}), map[string]int{"pve1": 2, "pve2": 0}, full, auto(4, 5)); r.err != nil || r.g.Placement["pve2"] != 2 {
		t.Errorf("an edit beside a minimum still being reached: %+v, %v", r.g, r.err)
	}

	// The maximum lowered below what runs: no share drops below it, and the quota is asked for what is kept.
	r = edit(scaleValues(three, 1, 5, map[string]int{"pve1": 1}), map[string]int{"pve1": 1, "pve2": 1, "pve3": 1}, nil, auto(1, 2))
	if r.err != nil || r.asked != 3 || r.g.Max != 2 || r.g.PlacementMax["pve1"] != 1 || r.g.PlacementMax["pve2"] != 1 || r.g.PlacementMax["pve3"] != 1 {
		t.Errorf("max 5 to 2 at 1/1/1: %+v, %v", r.g, r.err)
	}

	// So is it after a fixed size that ArgoCD has not applied yet, and on an upgrade; not where the request is all there is.
	if r = edit(scaleValues(three, 1, 0, map[string]int{"pve1": 1}), map[string]int{"pve1": 9}, nil, auto(1, 1)); r.err != nil || r.g.PlacementMax["pve1"] != 9 || r.asked != 9 {
		t.Errorf("fixed at 1 while 9 still run, to 1-1: %+v, asked for %d, %v", r.g, r.asked, r.err)
	}
	d.Versions["1.36.1"] = "pve1=9301,pve2=9302,pve3=9303"
	if r = upgrade(scaleValues(three, 1, 2, map[string]int{"pve1": 1}), map[string]int{"pve1": 4}, nil); r.err != nil || r.asked != 4 {
		t.Errorf("an upgrade while 4 run of a maximum of 2: asked for %d, %v", r.asked, r.err)
	}
	if r = edit(scaleValues(three, 1, 5, map[string]int{"pve1": 1}), map[string]int{"pve1": 3}, big, auto(1, 5)); r.err != nil || r.asked != 0 {
		t.Errorf("an edit within the maximum: asked again for %d, %v", r.asked, r.err)
	}
	d.Versions["1.36.1"] = "pve2=9302,pve3=9303"

	// An upgrade whose image is not on the node that holds the group places what runs, not the minimum; the settings
	// stay, and no share names the old node.
	r = upgrade(scaleValues(three, 1, 8, map[string]int{"pve1": 1}), map[string]int{"pve1": 8, "pve2": 0, "pve3": 0}, big)
	if r.err != nil || r.g.Count != 1 || sum(r.g.Placement) != 8 || r.g.Placement["pve1"] != 0 || r.g.PlacementMax["pve1"] != 0 || sum(r.g.PlacementMax) != 8 {
		t.Errorf("upgrade off pve1 at 8: %+v, %v", r.g, r.err)
	}
	// 10 old machines leave 6 of the cluster's 16 addresses: refused, with nothing written. So is one whose other machines
	// take the addresses, and one with more than the addresses at any minimum.
	for _, c := range []struct {
		least, most int
		live        map[string]int
		want        string
	}{
		{1, 10, map[string]int{"pve1": 10}, "10 of its workers. Moving them needs 10 free worker addresses and the cluster has 6."},
		{1, 14, map[string]int{"pve1": 8, "pve2": 4}, "8 of its workers. Moving them needs 10 free worker addresses and the cluster has 4."},
		{3, 15, map[string]int{"pve1": 15}, "15 of its workers. Moving them needs 15 free worker addresses and the cluster has 1."},
	} {
		r = upgrade(scaleValues(three, c.least, c.most, map[string]int{"pve1": c.least}), c.live, big)
		if herr, ok := r.err.(*httpx.HTTPError); !ok || herr.Status != http.StatusConflict || !strings.Contains(herr.Msg, "Node group \"workers\": this version's image is not on the Proxmox nodes of "+c.want) {
			t.Errorf("upgrade off pve1 at %v: %v", c.live, r.err)
		}
	}
	// The node that is left counts with what its autoscaler may still make there: 8 run, one more would take the address
	// the eighth new machine waits for.
	allowed = map[string]int{"pve1": 9}
	if r = upgrade(scaleValues(three, 1, 9, map[string]int{"pve1": 1}), map[string]int{"pve1": 8}, big); r.err == nil || !strings.Contains(r.err.Error(), "needs 9 free worker addresses and the cluster has 7.") {
		t.Errorf("upgrade off pve1 at 8 of 9: %+v, %v", r.g, r.err)
	}
	allowed = nil
	// Machines on the nodes that stay count, and need no new address. The group's own growth there needs one: with a maximum
	// of 12 one node could grow into the address the other waits for.
	if r = upgrade(scaleValues(three, 1, 11, map[string]int{"pve1": 1}), map[string]int{"pve1": 5, "pve2": 4}, big); r.err != nil || sum(r.g.Placement) != 9 || r.g.Placement["pve2"] < 4 {
		t.Errorf("upgrade off pve1 at 5 beside 4: %+v, %v", r.g, r.err)
	}
	if r = upgrade(scaleValues(three, 1, 12, map[string]int{"pve1": 1}), map[string]int{"pve1": 5, "pve2": 4}, big); r.err == nil || !strings.Contains(r.err.Error(), "needs 8 free worker addresses and the cluster has 7.") {
		t.Errorf("the same with a maximum of 12: %+v, %v", r.g, r.err)
	}
	// 8 to 8 takes every address. A second group may not be added before the old machines are gone, and one that is there
	// counts at its maximum when the move starts.
	pair := func(first, second kamaji.NodeGroup) []kamaji.NodeGroup {
		second.Name = "other"
		return []kamaji.NodeGroup{first, second}
	}
	values = scaleValues(three, 1, 8, map[string]int{"pve1": 1})
	if r = upgrade(values, map[string]int{"pve1": 8}, big); r.err != nil || sum(r.g.Placement) != 8 {
		t.Fatalf("a move of 8: %+v, %v", r.g, r.err)
	}
	for _, c := range []struct {
		name string
		to   []kamaji.NodeGroup
		need int
	}{{"seven more", pair(auto(1, 8), fixed(7)), 23}, {"one that may grow", pair(auto(1, 8), auto(1, 2)), 18}} {
		r = run(values, map[string]int{"pve1": 8}, big, func(p kamajiPlacer) error {
			return kamajiSetGroupsValues(values, kamaji.AutoscaleChartVersion, c.to, d, p)
		})
		if herr, ok := r.err.(*httpx.HTTPError); !ok || herr.Status != http.StatusConflict || !strings.Contains(herr.Msg, "Node group \"workers\" is moving to other Proxmox nodes") ||
			!strings.Contains(herr.Msg, fmt.Sprintf("the cluster may need %d worker addresses, and it has 16.", c.need)) {
			t.Errorf("%s in the middle of a move of 8: %v", c.name, r.err)
		}
	}
	values = scaleValues(three, 1, 7, map[string]int{"pve1": 1})
	other := maps.Clone(values["nodeGroups"].([]any)[0].(map[string]any))
	other["name"], other["machineImageId"], other["machinePlacement"], other["machinePlacementMax"] = "other", "pve2=9202", map[string]any{"pve2": 1.0}, map[string]any{"pve2": 7.0}
	values["nodeGroups"] = append(values["nodeGroups"].([]any), other)
	if r = upgrade(values, map[string]int{"pve1": 7}, big); r.err == nil || !strings.Contains(r.err.Error(), "Moving them needs 7 free worker addresses and the cluster has 2.") {
		t.Errorf("a move of 7 beside a group of up to 7: %v", r.err)
	}
	// An edit in the middle of a move is not refused for addresses, whatever the old machines grew to since: it asks for
	// none.
	values = scaleValues("pve2=9302,pve3=9303", 1, 10, map[string]int{"pve2": 4, "pve3": 4})
	values["kubernetesVersion"] = "1.36.1"
	if r = edit(values, map[string]int{"pve1": 10, "pve2": 4, "pve3": 0}, full, auto(1, 9)); r.err != nil || sum(r.g.Placement) != 8 {
		t.Errorf("a lower maximum in the middle of a move: %+v, %v", r.g, r.err)
	}
	// Edits in the middle of a move place what the group ran before it, however often: the old machines and their
	// replacements together are not the size of the group. Nothing is placed again, so a full site refuses none of them.
	values = scaleValues(three, 1, 3, map[string]int{"pve1": 1})
	if r = upgrade(values, map[string]int{"pve1": 3}, big); r.err != nil || sum(r.g.Placement) != 3 || sum(r.g.PlacementMax) != 3 {
		t.Fatalf("upgrade off pve1 at 3 of 3: %+v, %v", r.g, r.err)
	}
	moved := r.g
	for i, live := range []map[string]int{
		{"pve1": 3}, // ArgoCD has not made the new MachineDeployments yet
		{"pve1": 3, "pve2": moved.Placement["pve2"], "pve3": moved.Placement["pve3"]},
		{"pve1": 3, "pve2": moved.Placement["pve2"], "pve3": 0},
		{"pve1": 3, "pve2": moved.Placement["pve2"], "pve3": moved.Placement["pve3"]},
	} {
		if r = edit(values, live, full, auto(1, 3)); r.err != nil || !maps.Equal(r.g.Placement, moved.Placement) || !maps.Equal(r.g.PlacementMax, moved.PlacementMax) {
			t.Errorf("edit %d in the middle of the move, %v run: %+v, %v, want %v and %v", i, live, r.g, r.err, moved.Placement, moved.PlacementMax)
		}
	}
	// Nor does a second move add the two sizes up.
	d.Versions["1.36.1"] = "pve3=9303"
	if r = upgrade(scaleValues("pve2=9202,pve3=9203", 1, 3, map[string]int{"pve2": 2, "pve3": 1}), map[string]int{"pve1": 3, "pve2": 2, "pve3": 1}, big); r.err != nil || sum(r.g.Placement) != 3 || sum(r.g.PlacementMax) != 3 {
		t.Errorf("a second move at 3: %+v, %v", r.g, r.err)
	}
	// A move off one of two nodes keeps the size of both, and more than the maximum only where that many ran.
	d.Versions["1.36.1"] = "pve2=9302,pve3=9303"
	if r = upgrade(scaleValues("pve1=9201,pve2=9202", 1, 6, map[string]int{"pve1": 1}), map[string]int{"pve1": 3, "pve2": 3}, big); r.err != nil || sum(r.g.Placement) != 6 {
		t.Errorf("a move off one node of two at 6: %+v, %v", r.g, r.err)
	}
	values = scaleValues("pve2=9302,pve3=9303", 5, 5, map[string]int{"pve2": 3, "pve3": 2})
	values["kubernetesVersion"] = "1.36.1"
	if r = edit(values, map[string]int{"pve1": 2}, big, auto(1, 3)); r.err != nil || sum(r.g.Placement) != 3 || sum(r.g.PlacementMax) != 3 {
		t.Errorf("a minimum of 5 taken back to 1-3 while 2 old machines run: %+v, %v", r.g, r.err)
	}
	// On the same nodes nothing moves and the minimum stays what is placed.
	d.Versions["1.36.1"] = "pve1=9301,pve2=9302,pve3=9303"
	if r = upgrade(scaleValues(three, 1, 10, map[string]int{"pve1": 1}), map[string]int{"pve1": 4, "pve2": 4}, big); r.err != nil || sum(r.g.Placement) != 1 || r.g.PlacementMax["pve1"] < 4 || r.g.PlacementMax["pve2"] < 4 {
		t.Errorf("upgrade on the same nodes: %+v, %v", r.g, r.err)
	}

	// The machines cannot be read: refused, since the stored shares would stand in for them.
	values = scaleValues(three, 1, 5, map[string]int{"pve1": 1})
	err := kamajiSetGroupsValues(values, kamaji.AutoscaleChartVersion, []kamaji.NodeGroup{fixed(3)}, d, kamajiPlacer{
		unready: func() map[string]map[string]int { return nil },
		live:    func() (_, _, _ map[string]map[string]int, err error) { return nil, nil, nil, fmt.Errorf("down") }})
	if herr, ok := err.(*httpx.HTTPError); !ok || herr.Status != http.StatusServiceUnavailable || !kamaji.GroupPlacements(values)[0].Autoscale {
		t.Errorf("unreadable machines: %v, values %+v", err, kamaji.GroupPlacements(values)[0])
	}

	// A chart without the autoscaler, and who can change that.
	for _, c := range []struct{ chart, pin, want string }{
		{"0.1.21", "0.2.0", "Autoscaling needs a newer platform version of this cluster. Apply the platform update on the cluster page, then turn it on."},
		{"0.1.21", "0.1.21", "Autoscaling needs a newer platform version than this provider offers. Contact the operator."},
	} {
		err := kamajiSetGroupsValues(scaleValues(three, 1, 0, nil), c.chart, []kamaji.NodeGroup{auto(1, 3)}, d, kamajiPlacer{chartPin: c.pin})
		if herr, ok := err.(*httpx.HTTPError); !ok || herr.Status != http.StatusConflict || herr.Msg != c.want {
			t.Errorf("chart %s, provider %s: %v", c.chart, c.pin, err)
		}
	}
}

// A new cluster's autoscaled group is placed for its minimum; its maximum follows what is free, also over two groups.
func TestKamajiPlaceCreateAutoscale(t *testing.T) {
	d := kamaji.ClusterDefaults{RootVolumeGiB: 40, Versions: map[string]string{"1.35.10": "pve1=9201,pve2=9202"}}
	s := &kamaji.ClusterSpec{Version: "1.35.10", NodeGroups: []kamaji.NodeGroup{
		{Name: "workers", FlavorID: "small", Autoscale: true, Min: 1, Max: 4, Cores: 2, MemoryMiB: 8192},
		{Name: "batch", FlavorID: "small", Count: 1, Cores: 2, MemoryMiB: 8192}}}
	if err := kamajiPlaceCreate(d, s, func() (*kamajiCapacity, *httpx.HTTPError) { return placeSite(64, 4), nil }, nil); err != nil {
		t.Fatal(err)
	}
	if g := s.NodeGroups[0]; g.Placement["pve1"] != 1 || g.PlacementMax["pve1"] != 4 || g.PlacementMax["pve2"] != 0 {
		t.Errorf("pve2 has no room: minimum %v, maximum %v", g.Placement, g.PlacementMax)
	}
	if g := s.NodeGroups[1]; g.Placement["pve1"] != 1 || g.PlacementMax != nil {
		t.Errorf("the fixed group: %v, %v", g.Placement, g.PlacementMax)
	}
}

// The bounds of a request are read with autoscale alone, and its count without.
func TestKamajiNodeGroupsAutoscale(t *testing.T) {
	groups, err := kamajiNodeGroups([]any{
		map[string]any{"name": "a", "flavorId": "f", "autoscale": true, "min": 2.0, "max": 5.0, "count": 9.0},
		map[string]any{"name": "b", "flavorId": "f", "count": 3.0, "min": 1.0, "max": 7.0},
	})
	if err != nil || groups[0].Count != 2 || groups[0].Most() != 5 || groups[1].Count != 3 || groups[1].Most() != 3 || groups[1].Min != 0 {
		t.Errorf("%+v, %v", groups, err)
	}
}

// A group that autoscales holds its share of the maximum on each node, less the machines it has there, and what runs
// where that is more.
func TestKamajiPendingWorkersAutoscale(t *testing.T) {
	c := kamaji.ClusterValues{ID: "pc-c-1", Values: scaleValues("pve1=9201,pve2=9202", 1, 5, map[string]int{"pve1": 1})}
	vms := []pve.ClusterResource{{Type: "qemu", Node: "pve1", Tags: "pc-k8s-pc-c-1"}, {Type: "qemu", Node: "pve2", Tags: "pc-k8s-pc-c-1"}}
	on := func(live map[string]int) map[string]int {
		c.Live = map[string]map[string]int{"workers": live}
		out := map[string]int{}
		pending, _ := kamajiPendingWorkers([]kamaji.ClusterValues{c}, vms, "az1", "local-zfs")
		for _, vm := range pending {
			out[vm.Node]++
		}
		return out
	}
	if got := on(map[string]int{"pve1": 1, "pve2": 3}); got["pve1"] != 4 || got["pve2"] != 2 {
		t.Errorf("pending %v, want the 4 left of the maximum on pve1 and 2 asked for on pve2", got)
	}
	// A maximum of 5 lowered to 1, a group set back to a fixed size, and a node the group leaves: what the objects still
	// allow is held, at the size of the machines they still make, until ArgoCD has applied the values.
	for name, values := range map[string]map[string]any{"lower": scaleValues("pve1=9201", 1, 1, map[string]int{"pve1": 1}), "fixed": scaleValues("pve1=9201", 1, 0, map[string]int{"pve1": 1})} {
		c.Values, c.LiveSize = values, map[string]kamaji.MachineSize{"workers": {Cores: 4, MemoryMiB: 16384, DiskGiB: 80}}
		if got := on(map[string]int{"pve1": 3, "pve2": 2}); got["pve1"] != 2 || got["pve2"] != 1 {
			t.Errorf("%s: pending %v, want 2 on pve1 and 1 on pve2", name, got)
		}
		if pending, disk := kamajiPendingWorkers([]kamaji.ClusterValues{c}, vms, "az1", "local-zfs"); pending[0].MaxMem != 16384<<20 || pending[0].MaxCPU != 4 || disk["pve1"] != 2*80<<30 {
			t.Errorf("%s: held at %+v and %v of disk, the objects still make larger ones", name, pending[0], disk)
		}
	}
}

// A group that left the values holds what its MachineDeployment still allows until that is gone, at the size it makes.
func TestKamajiPendingWorkersOfARemovedGroup(t *testing.T) {
	c := kamaji.ClusterValues{ID: "pc-c-1", Values: scaleValues("pve1=9201", 1, 0, map[string]int{"pve1": 1}),
		Live: map[string]map[string]int{"burst": {"pve1": 5}}, LiveSize: map[string]kamaji.MachineSize{"burst": {Cores: 4, MemoryMiB: 4096, DiskGiB: 20}}}
	vms := []pve.ClusterResource{{Type: "qemu", Node: "pve1", Name: "pc-c-1-workers-pve1-x", Tags: "pc-k8s-pc-c-1"}, {Type: "qemu", Node: "pve1", Name: "pc-c-1-burst-pve1-x", Tags: "pc-k8s-pc-c-1"}}
	pending, disk := kamajiPendingWorkers([]kamaji.ClusterValues{c}, vms, "az1", "local-zfs")
	if len(pending) != 4 || pending[0].MaxMem != 4096<<20 || pending[0].MaxCPU != 4 || disk["pve1"] != 80<<30 {
		t.Errorf("pending %v, disk %v: want the four of burst that have no VM", pending, disk)
	}
}

// A machine stands for its own group and node alone. One that is drained with a removed group, whose MachineDeployment is
// being deleted and is not listed, leaves the room of the others owed: 20 GiB, 4 of them used by it, two workers of 8 to come.
func TestKamajiPendingWorkersBesideADrainedOne(t *testing.T) {
	c := kamaji.ClusterValues{ID: "pc-c-1", Values: scaleValues("pve1=9201", 1, 2, map[string]int{"pve1": 1}), Live: map[string]map[string]int{"workers": {"pve1": 2}}}
	worker := func(name string) pve.ClusterResource {
		return pve.ClusterResource{Type: "qemu", Node: "pve1", VMID: 100, Status: "running", Name: name, MaxCPU: 2, MaxMem: 4 * placeGiB, Tags: "pc-k8s-pc-c-1"}
	}
	for _, name := range []string{"pc-c-1-burst-pve1-x-y", "pc-c-1-workers-big-pve1-x-y", "pc-c-1-workers-pve2-x-y"} {
		vms := []pve.ClusterResource{worker(name)}
		pending, _ := kamajiPendingWorkers([]kamaji.ClusterValues{c}, vms, "az1", "local-zfs")
		if len(pending) != 2 {
			t.Errorf("beside %s: %d workers are still to come, want 2", name, len(pending))
		}
		nodes := []pve.Node{{Node: "pve1", Status: "online", MaxCPU: 64, MaxMem: 20 * placeGiB}}
		if node, err := pve.PickNode(nodes, append(vms, pending...), pve.SchedReq{VCPUs: 1, RAMMb: 8192}); err == nil {
			t.Errorf("beside %s: 8 GiB more on %s", name, node)
		}
	}
	// Cluster API cuts a long name before it adds its characters: the machine is still its group's.
	long := strings.Repeat("n", 60)
	c.Values, c.Live = scaleValues(long+"=9201", 1, 2, map[string]int{long: 1}), nil
	vm := worker(("pc-c-1-workers-" + long)[:58] + "abcde")
	vm.Node = long
	if pending, _ := kamajiPendingWorkers([]kamaji.ClusterValues{c}, []pve.ClusterResource{vm}, "az1", "local-zfs"); len(pending) != 1 {
		t.Errorf("on a node with a long name: %d are still to come, want 1", len(pending))
	}
}

// The machines of a group that left the values keep their addresses while a group moves.
func TestKamajiAddressesOfARemovedGroup(t *testing.T) {
	g := kamaji.GroupPlacement{Name: "workers", Autoscale: true, Count: 1, Max: 6, Image: "pve2=9302", Placement: map[string]int{"pve2": 6}, PlacementMax: map[string]int{"pve2": 6}}
	running := map[string]map[string]int{"workers": {"pve1": 6}, "gone": {"pve1": 5}}
	if n := kamajiAddresses([]kamaji.GroupPlacement{g}, running, nil); n != 17 {
		t.Errorf("a move of 6 beside 5 machines of a removed group needs %d addresses, want 17", n)
	}
}

// The maximum is held on the nodes against other clusters: of two that ask for the last slot one gets it. The memory
// kept for a failover is no room for it.
func TestKamajiMaximumIsHeld(t *testing.T) {
	d := kamaji.ClusterDefaults{RootVolumeGiB: 40, Versions: map[string]string{"1.35.10": "pve1=9201"}}
	first := kamaji.ClusterValues{ID: "pc-c-1", Values: scaleValues("pve1=9201", 1, 3, map[string]int{"pve1": 1})}
	create := func(most int, c *kamajiCapacity) error {
		s := &kamaji.ClusterSpec{Version: "1.35.10", NodeGroups: []kamaji.NodeGroup{{Name: "workers", FlavorID: "small", Autoscale: true, Min: 1, Max: most, Cores: 2, MemoryMiB: 8192}}}
		return kamajiPlaceCreate(d, s, func() (*kamajiCapacity, *httpx.HTTPError) {
			pending, _ := kamajiPendingWorkers([]kamaji.ClusterValues{first}, c.vms, "az1", "local-zfs")
			c.vms = append(c.vms, pending...)
			return c, nil
		}, nil)
	}
	// 33 GiB: three workers of the first cluster, of which none exists, and one more.
	if err := create(1, placeSite(33)); err != nil {
		t.Errorf("the one slot that is left: %v", err)
	}
	if err := create(2, placeSite(33)); err == nil || !strings.Contains(err.Error(), "only 0 of 1 new workers fit for its maximum of 2") {
		t.Errorf("a slot the first cluster holds: %v", err)
	}
	site := placeSite(33)
	site.reserve = map[string]int64{"pve1": 8 * placeGiB}
	if err := create(1, site); err == nil {
		t.Error("a worker took the memory kept for a failover")
	}
	site = placeSite(41)
	site.reserve = map[string]int64{"pve1": 8 * placeGiB}
	if err := create(2, site); err == nil || !strings.Contains(err.Error(), "only 0 of 1 new workers fit for its maximum of 2") {
		t.Errorf("a maximum took the memory kept for a failover: %v", err)
	}
}
