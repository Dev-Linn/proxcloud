package platformlife

import (
	"errors"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

var (
	errStoreCapacityUnknown = errors.New("platform: incomplete or inconsistent object storage capacity data")
	errStoreCapacityShort   = errors.New("platform: insufficient space for both stores and storage headroom")
)

// storePairBytes is the full size of both data claims. Check the bounds before
// adding or shifting, even on builds where int is smaller than int64.
func (s *ObjectStoreSpec) storePairBytes() (int64, bool) {
	if s == nil || !s.Enabled || s.StorageProfile != "std" || s.TenantSizeGiB < 1 || s.TenantSizeGiB > 65536 ||
		s.InternalCapacityGiB < 1 || s.InternalCapacityGiB > 65536 {
		return 0, false
	}
	return (int64(s.TenantSizeGiB) + int64(s.InternalCapacityGiB)) << 30, true
}

// checkStoreCapacity checks supplied PVE observations for a new store pair
// after machine placement. Recorded stores need a separate growth calculation.
// Both store pods could land on the same system node, so each candidate must
// fit the entire pair. Never pool free space or sum views of shared storage.
// This calculation neither credits existing volumes nor verifies a binding,
// reserves storage, or establishes that the std CSI class uses the boot store.
// Those checks require separate live evidence before provisioning.
func checkStoreCapacity(in *Installation, defs []pve.StorageDef, byNode map[string][]pve.NodeStorage, headroomPct float64) (int64, error) {
	if in == nil || len(in.Spec.Clusters) != 1 || in.Validate() != nil || math.IsNaN(headroomPct) || headroomPct < 0 || headroomPct >= 100 {
		return 0, errStoreCapacityUnknown
	}
	if inventory := in.Status.storeInventory(); inventory.claims != nil || len(inventory.components) != 0 || len(inventory.volumes) != 0 {
		return 0, errStoreCapacityUnknown
	}
	need, ok := in.Spec.ObjectStore.storePairBytes()
	if !ok {
		return 0, errStoreCapacityUnknown
	}
	var def *pve.StorageDef
	for i := range defs {
		if defs[i].Storage == in.Spec.Storage.Boot {
			if def != nil {
				return 0, errStoreCapacityUnknown
			}
			def = &defs[i]
		}
	}
	if def == nil || def.Disable != 0 || def.Type == "" || (def.Shared != 0 && def.Shared != 1) || !storeListContains(def.Content, "images") {
		return 0, errStoreCapacityUnknown
	}
	// Compare the requested decimal percentage with an exact fraction of
	// bytes: float64 loses single-byte differences above 2^53.
	reserve, ok := new(big.Rat).SetString(strconv.FormatFloat(headroomPct, 'g', -1, 64))
	if !ok {
		return 0, errStoreCapacityUnknown
	}
	reserve.Quo(reserve, big.NewRat(100, 1))
	seen, short := false, false
	for _, unit := range rollUnits(in.Spec.platformCluster()) {
		if unit.Group != GroupSystem || unit.Machines == 0 {
			continue
		}
		seen = true
		if def.Nodes != "" && !storeListContains(def.Nodes, unit.Node) {
			return 0, errStoreCapacityUnknown
		}
		st, ok := storeNodeObservation(*def, byNode[unit.Node])
		if !ok {
			return 0, errStoreCapacityUnknown
		}
		if st.Avail < need || big.NewRat(st.Avail-need, st.Total).Cmp(reserve) < 0 {
			// Still check the other nodes. Unknown evidence takes precedence
			// over a shortage, independent of node order.
			short = true
		}
	}
	if !seen {
		return 0, errStoreCapacityUnknown
	}
	if short {
		return 0, errStoreCapacityShort
	}
	return need, nil
}

// Match PVE's comma-separated list convention without treating an invalid
// non-empty restriction as an unrestricted store.
func storeListContains(list, want string) bool {
	return slices.ContainsFunc(strings.Split(list, ","), func(item string) bool { return strings.TrimSpace(item) == want })
}

func storeNodeObservation(def pve.StorageDef, rows []pve.NodeStorage) (pve.NodeStorage, bool) {
	var st pve.NodeStorage
	for _, row := range rows {
		if row.Storage != def.Storage {
			continue
		}
		if st.Storage != "" {
			return pve.NodeStorage{}, false
		}
		st = row
	}
	// Some filesystems reserve space outside Used and Avail. The two may
	// total less than Total, never more. Subtract to avoid an overflowing sum.
	ok := st.Storage != "" && st.Type == def.Type && st.Shared == def.Shared && st.Active == 1 && st.Enabled == 1 &&
		storeListContains(st.Content, "images") && st.Total > 0 && st.Avail >= 0 && st.Avail <= st.Total &&
		st.Used >= 0 && st.Used <= st.Total-st.Avail
	return st, ok
}
