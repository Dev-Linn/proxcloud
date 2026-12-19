package platformlife

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

const storeGiBBytes = int64(1 << 30)

type capacityFixture struct {
	in   *Installation
	defs []pve.StorageDef
	rows map[string][]pve.NodeStorage
}

func storeCapacityFixture(t *testing.T, shared int) capacityFixture {
	t.Helper()
	overrideCurrent(t, Embedded{SHA256: "no-store", BOM: withoutStores(t, embedded(t))})
	_, in, _ := gatewayPreviewFixture(t)
	g := &in.Spec.Clusters[0].NodeGroups[0]
	g.Nodes, g.Count = []string{"pve2", "pve1"}, 3
	if g.Name != GroupSystem || in.Validate() != nil {
		t.Fatal("invalid system group fixture")
	}
	kind := "lvmthin"
	if shared == 1 {
		kind = "rbd"
	}
	boot := in.Spec.Storage.Boot
	defs := []pve.StorageDef{{Storage: boot, Type: kind, Shared: shared, Content: "images,rootdir"}, {Storage: "other"}}
	rows := map[string][]pve.NodeStorage{}
	for _, node := range g.Nodes {
		rows[node] = []pve.NodeStorage{{Storage: "other", Avail: math.MaxInt64}, {
			Storage: boot, Type: kind, Shared: shared, Content: "images", Active: 1, Enabled: 1,
			Total: 200 * storeGiBBytes, Used: 30 * storeGiBBytes, Avail: 170 * storeGiBBytes,
		}}
	}
	return capacityFixture{in: in, defs: defs, rows: rows}
}

func (f capacityFixture) check(t *testing.T, pct float64, wantBytes int64, wantErr error) {
	t.Helper()
	got, err := checkStoreCapacity(f.in, f.defs, f.rows, pct)
	if got != wantBytes || !errors.Is(err, wantErr) {
		t.Fatalf("got %d, %v; want %d, %v", got, err, wantBytes, wantErr)
	}
}

func TestStoreCapacityEverySystemNode(t *testing.T) {
	const need = 150 * storeGiBBytes
	for _, shared := range []int{0, 1} {
		for _, sb := range []*SandboxSpec{nil, sharedSandbox(), separateSandbox()} {
			f := storeCapacityFixture(t, shared)
			f.in.Spec.Sandbox = sb
			f.defs[0].Nodes = "pve1, pve2"
			f.rows["pve2"][1].Content = "rootdir, images"
			// A node with other groups but no system machines is irrelevant.
			f.rows["pve3"] = nil
			before, _ := json.Marshal([]any{f.in, f.defs, f.rows})
			f.check(t, 10, need, nil)
			after, _ := json.Marshal([]any{f.in, f.defs, f.rows})
			if len(before) == 0 || !reflect.DeepEqual(before, after) || !f.in.ObjectStoreBlocked() {
				t.Fatal("the calculation changed storage or lifecycle state")
			}
			for _, node := range []string{"pve1", "pve2"} {
				f.rows[node][1].Avail--
				f.check(t, 10, 0, errStoreCapacityShort)
				f.rows[node][1].Avail++
			}
			// The two observations total 220 GiB, but neither can fit 150.
			for _, node := range []string{"pve1", "pve2"} {
				f.rows[node][1].Avail = 110 * storeGiBBytes
			}
			f.check(t, 0, 0, errStoreCapacityShort)
			// A shortage does not excuse missing data elsewhere. Both
			// possible orders must report unknown rather than short.
			for _, node := range []string{"pve1", "pve2"} {
				rows := f.rows[node]
				delete(f.rows, node)
				f.check(t, 0, 0, errStoreCapacityUnknown)
				f.rows[node] = rows
			}
		}
	}
}

func TestStoreCapacityRetainedState(t *testing.T) {
	for _, name := range []string{objectStoreTenant, objectStoreInternal} {
		t.Run(name+"/component", func(t *testing.T) {
			f := storeCapacityFixture(t, 0)
			f.in.Status.Components = []ComponentStatus{{Name: name}}
			f.check(t, 0, 0, errStoreCapacityUnknown)
		})
		t.Run(name+"/volume", func(t *testing.T) {
			f := storeCapacityFixture(t, 1)
			f.in.Status.Volumes = []Volume{{Component: name}}
			f.check(t, 0, 0, errStoreCapacityUnknown)
		})
	}
	// The platform itself may already be installed. Other components do not
	// constitute evidence of either store, nor do they earn capacity credit.
	f := storeCapacityFixture(t, 0)
	f.in.Status.BOM = &BOMRef{Release: "0.15.0", SHA256: previousSHA256["0.15.0"]}
	f.in.Status.Volumes = []Volume{{Component: "other"}}
	f.in.Status.Components = []ComponentStatus{{Name: "other"}}
	f.check(t, 10, 150*storeGiBBytes, nil)
	f.in.Status.Volumes = []Volume{{Component: objectStoreTenant}, {Component: objectStoreInternal}}
	f.check(t, 0, 0, errStoreCapacityUnknown)
}

func TestStoreCapacityUnknown(t *testing.T) {
	for name, edit := range map[string]func(*capacityFixture){
		"no installation":      func(f *capacityFixture) { f.in = nil },
		"no group":             func(f *capacityFixture) { f.in.Spec.Clusters[0].NodeGroups = nil },
		"no system machines":   func(f *capacityFixture) { f.in.Spec.Clusters[0].NodeGroups[0].Count = 0 },
		"no nodes":             func(f *capacityFixture) { f.in.Spec.Clusters[0].NodeGroups[0].Nodes = nil },
		"duplicate node":       func(f *capacityFixture) { f.in.Spec.Clusters[0].NodeGroups[0].Nodes[0] = "pve1" },
		"no storage":           func(f *capacityFixture) { f.in.Spec.ObjectStore = nil },
		"prior create intent":  func(f *capacityFixture) { f.in.Status.StoreClaims = &StoreClaimJournal{} },
		"disabled pair":        func(f *capacityFixture) { f.in.Spec.ObjectStore.Enabled = false },
		"wrong profile":        func(f *capacityFixture) { f.in.Spec.ObjectStore.StorageProfile = "other" },
		"tenant omitted":       func(f *capacityFixture) { f.in.Spec.ObjectStore.TenantSizeGiB = 0 },
		"internal negative":    func(f *capacityFixture) { f.in.Spec.ObjectStore.InternalCapacityGiB = -1 },
		"size overflow":        func(f *capacityFixture) { f.in.Spec.ObjectStore.TenantSizeGiB = math.MaxInt },
		"missing definition":   func(f *capacityFixture) { f.defs = f.defs[1:] },
		"duplicate definition": func(f *capacityFixture) { f.defs = append(f.defs, f.defs[0]) },
		"disabled storage":     func(f *capacityFixture) { f.defs[0].Disable = 1 },
		"node excluded":        func(f *capacityFixture) { f.defs[0].Nodes = "pve1,pve21" },
		"no allowed nodes":     func(f *capacityFixture) { f.defs[0].Nodes = " , " },
		"unknown sharing":      func(f *capacityFixture) { f.defs[0].Shared = 2 },
		"no type":              func(f *capacityFixture) { f.defs[0].Type = "" },
		"no images":            func(f *capacityFixture) { f.defs[0].Content = "iso,rootdir" },
		"no measurements":      func(f *capacityFixture) { f.rows = nil },
		"node missing":         func(f *capacityFixture) { delete(f.rows, "pve1") },
		"storage missing":      func(f *capacityFixture) { f.rows["pve2"] = f.rows["pve2"][:1] },
		"duplicate row":        func(f *capacityFixture) { f.rows["pve1"] = append(f.rows["pve1"], f.rows["pve1"][1]) },
		"inactive":             func(f *capacityFixture) { f.rows["pve2"][1].Active = 0 },
		"disabled on node":     func(f *capacityFixture) { f.rows["pve1"][1].Enabled = 0 },
		"storage type drift":   func(f *capacityFixture) { f.rows["pve1"][1].Type = "dir" },
		"sharing drift":        func(f *capacityFixture) { f.rows["pve2"][1].Shared = 1 },
		"content drift":        func(f *capacityFixture) { f.rows["pve1"][1].Content = "images-old" },
		"zero total":           func(f *capacityFixture) { f.rows["pve1"][1].Total = 0 },
		"negative available":   func(f *capacityFixture) { f.rows["pve2"][1].Avail = math.MinInt64 },
		"negative used":        func(f *capacityFixture) { f.rows["pve1"][1].Used = -1 },
		"too much available":   func(f *capacityFixture) { f.rows["pve1"][1].Avail = math.MaxInt64 },
		"too much used":        func(f *capacityFixture) { f.rows["pve1"][1].Used = math.MaxInt64 },
		"inconsistent total":   func(f *capacityFixture) { f.rows["pve1"][1].Used++ },
	} {
		t.Run(name, func(t *testing.T) {
			f := storeCapacityFixture(t, 0)
			edit(&f)
			f.check(t, 10, 0, errStoreCapacityUnknown)
		})
	}
	f := storeCapacityFixture(t, 1)
	for _, pct := range []float64{-1, 100, math.NaN(), math.Inf(1), math.Inf(-1)} {
		f.check(t, pct, 0, errStoreCapacityUnknown)
	}
}

func TestStoreCapacityExactHeadroom(t *testing.T) {
	f := storeCapacityFixture(t, 0)
	const need = 150 * storeGiBBytes
	for _, tc := range []struct {
		pct            float64
		total, reserve int64
	}{
		{0, need, 0},
		{0.1, 200_000_000_001, 200_000_001},
		{12.5, 200 * storeGiBBytes, 25 * storeGiBBytes},
		{50, 1<<53 + 1, 1<<52 + 1},
		{50, math.MaxInt64, 1 << 62},
	} {
		for _, rows := range f.rows {
			rows[1].Total, rows[1].Avail, rows[1].Used = tc.total, need+tc.reserve, 0
		}
		f.check(t, tc.pct, need, nil)
		f.rows["pve2"][1].Avail--
		f.check(t, tc.pct, 0, errStoreCapacityShort)
	}
	f.in.Spec.ObjectStore.TenantSizeGiB, f.in.Spec.ObjectStore.InternalCapacityGiB = 65536, 65536
	for _, rows := range f.rows {
		rows[1].Total, rows[1].Avail = 131072*storeGiBBytes, 131072*storeGiBBytes
	}
	f.check(t, 0, 131072*storeGiBBytes, nil)
	f.in.Spec.ObjectStore.TenantSizeGiB = 1
	f.check(t, 0, 65537*storeGiBBytes, nil)
}
