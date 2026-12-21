package platformlife

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type boundFixture struct {
	pendingFixture
	proof  boundStorePair
	region string
	shared bool
}

func storeAffinity(zone string) map[string]any {
	return map[string]any{"required": map[string]any{"nodeSelectorTerms": []any{map[string]any{"matchExpressions": []any{
		map[string]any{"key": "topology.kubernetes.io/region", "operator": "In", "values": []any{"az1"}},
		map[string]any{"key": "topology.kubernetes.io/zone", "operator": "In", "values": []any{zone}},
	}}}}}
}

func boundStorePV(meta map[string]any, name, uid, handle, size string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "uid": uid, "resourceVersion": "pv-version"},
		"status":   map[string]any{"phase": "Bound"},
		"spec": map[string]any{
			"claimRef":   map[string]any{"uid": meta["uid"], "name": meta["name"], "namespace": meta["namespace"]},
			"volumeMode": "Filesystem", "storageClassName": "std", "accessModes": []any{"ReadWriteOnce"},
			"capacity": map[string]any{"storage": size}, "persistentVolumeReclaimPolicy": "Delete",
			"csi":          map[string]any{"driver": csiDriver, "volumeHandle": handle, "fsType": "ext4"},
			"nodeAffinity": storeAffinity("pve1"),
		},
	}
}

func newBoundFixture(t *testing.T) boundFixture {
	t.Helper()
	f := boundFixture{pendingFixture: newPendingFixture(t), region: "az1"}
	f.proof.Created = f.pair
	// Synthetic allocation acknowledgements, independent of the live maps.
	f.proof.Tenant = storeAllocation{
		ClaimUID: f.pair.Tenant.UID, ClaimRefUID: f.pair.Tenant.UID, Driver: csiDriver, Bytes: 100 << 30,
		PVName: "pvc-" + f.pair.Tenant.UID, PVUID: "55555555-5555-4555-8555-555555555555",
		Handle:   "az1/pve1/local-lvm/vm-9999-pvc-" + f.pair.Tenant.UID,
		PVHandle: "az1/pve1/local-lvm/vm-9999-pvc-" + f.pair.Tenant.UID,
	}
	f.proof.Internal = storeAllocation{
		ClaimUID: f.pair.Internal.UID, ClaimRefUID: f.pair.Internal.UID, Driver: csiDriver, Bytes: 1024 << 30,
		PVName: "pvc-" + f.pair.Internal.UID, PVUID: "66666666-6666-4666-8666-666666666666",
		Handle:   "az1/pve1/local-lvm/vm-9999-pvc-" + f.pair.Internal.UID,
		PVHandle: "az1/pve1/local-lvm/vm-9999-pvc-" + f.pair.Internal.UID,
	}
	for i, allocation := range []storeAllocation{f.proof.Tenant, f.proof.Internal} {
		claim := f.inv.Claims[i]
		meta := claim["metadata"].(map[string]any)
		meta["resourceVersion"] = "bound-version"
		meta["annotations"].(map[string]any)["volume.kubernetes.io/selected-node"] = true
		claim["spec"].(map[string]any)["volumeName"] = allocation.PVName
		size := []string{"100Gi", "1024Gi"}[i]
		claim["status"] = map[string]any{"phase": "Bound", "capacity": map[string]any{"storage": size}}
		f.inv.PVs = append(f.inv.PVs, boundStorePV(meta, allocation.PVName, allocation.PVUID, allocation.Handle, size))
	}
	return f
}

func (f boundFixture) bound() bool { return f.proof.matches(f.bom, f.in, f.inv, f.region, f.shared) }

func TestBoundStorePair(t *testing.T) {
	for order := range 8 {
		f := newBoundFixture(t)
		if order&1 != 0 {
			n := len(f.bom.Components)
			f.bom.Components[n-3], f.bom.Components[n-2] = f.bom.Components[n-2], f.bom.Components[n-3]
		}
		if order&2 != 0 {
			slices.Reverse(f.inv.Claims)
		}
		if order&4 != 0 {
			slices.Reverse(f.inv.PVs)
		}
		before, err := json.Marshal([]any{f.bom, f.in, f.inv, f.proof})
		if err != nil || !f.bound() || !f.bound() || f.matches() {
			t.Fatalf("expected a bound pair only, order %d", order)
		}
		after, err := json.Marshal([]any{f.bom, f.in, f.inv, f.proof})
		if err != nil || !reflect.DeepEqual(before, after) || !f.in.ObjectStoreBlocked() {
			t.Fatal("comparison changed the inputs or lifecycle gate")
		}
	}
	before := newPendingFixture(t)
	if !before.matches() || newBoundFixture(t).proof.matches(before.bom, before.in, before.inv, "az1", false) {
		t.Fatal("pending is not a binding")
	}
}

func TestBoundStoreEvidenceRefusals(t *testing.T) {
	for name, change := range map[string]func(*boundFixture){
		"no inventory":      func(f *boundFixture) { f.inv = nil },
		"no volumes":        func(f *boundFixture) { f.inv.PVs = nil },
		"empty volume list": func(f *boundFixture) { f.inv.PVs = []map[string]any{} },
		"partial":           func(f *boundFixture) { f.inv.PVs = f.inv.PVs[1:] },
		"missing claim":     func(f *boundFixture) { f.inv.Claims = f.inv.Claims[:1] },
		"duplicate PV":      func(f *boundFixture) { f.inv.PVs = append(f.inv.PVs, f.inv.PVs[0]) },
		"swapped results":   func(f *boundFixture) { f.proof.Tenant, f.proof.Internal = f.proof.Internal, f.proof.Tenant },
		"wrong operation":   func(f *boundFixture) { f.proof.Created.Operation = "dddddddd-dddd-4ddd-8ddd-dddddddddddd" },
		"wrong class":       func(f *boundFixture) { f.inv.Class["reclaimPolicy"] = "Retain" },
		"wrong region":      func(f *boundFixture) { f.region = "az2" },
		"duplicate proof":   func(f *boundFixture) { f.proof.Internal = f.proof.Tenant },
		"PV UID reused": func(f *boundFixture) {
			f.proof.Tenant.PVUID = f.pair.Operation
			f.inv.PVs[0]["metadata"].(map[string]any)["uid"] = f.pair.Operation
		},
		"claim UID reused as PV": func(f *boundFixture) {
			f.proof.Internal.PVUID = f.pair.Tenant.UID
			f.inv.PVs[1]["metadata"].(map[string]any)["uid"] = f.pair.Tenant.UID
		},
		"swapped PV identities": func(f *boundFixture) {
			first := f.inv.PVs[0]["metadata"].(map[string]any)
			second := f.inv.PVs[1]["metadata"].(map[string]any)
			first["uid"], second["uid"] = second["uid"], first["uid"]
		},
		"swapped PV references": func(f *boundFixture) {
			first := f.inv.PVs[0]["spec"].(map[string]any)
			second := f.inv.PVs[1]["spec"].(map[string]any)
			first["claimRef"], second["claimRef"] = second["claimRef"], first["claimRef"]
		},
		"missing selection marker": func(f *boundFixture) {
			delete(dig(f.inv.Claims[0], "metadata", "annotations").(map[string]any), "volume.kubernetes.io/selected-node")
		},
		"malformed selection marker": func(f *boundFixture) {
			dig(f.inv.Claims[1], "metadata", "annotations").(map[string]any)["volume.kubernetes.io/selected-node"] = false
		},
		"different PV ack": func(f *boundFixture) { f.proof.Internal.PVHandle += ".raw" },
		"different driver": func(f *boundFixture) { f.proof.Tenant.Driver = "other" },
		"missing ack":      func(f *boundFixture) { f.proof.Internal = storeAllocation{} },
		"wrong size":       func(f *boundFixture) { f.proof.Internal.Bytes-- },
		"wrong claim":      func(f *boundFixture) { f.proof.Tenant.ClaimRefUID = f.pair.Internal.UID },
		"wrong CSI claim":  func(f *boundFixture) { f.proof.Internal.ClaimUID = f.pair.Tenant.UID },
		"retained alias": func(f *boundFixture) {
			f.in.Status.Volumes = []Volume{{Component: "other", Handle: f.proof.Internal.Handle + ".qcow2"}}
		},
		"pending RV": func(f *boundFixture) {
			f.inv.Claims[0]["metadata"].(map[string]any)["resourceVersion"] = f.pair.Tenant.ResourceVersion
		},
		"new capacity": func(f *boundFixture) { f.in.Spec.ObjectStore.InternalCapacityGiB++ },
		"conflicting external volume": func(f *boundFixture) {
			f.inv.PVs = append(f.inv.PVs, map[string]any{"metadata": map[string]any{"uid": "other", "name": "other"},
				"status": map[string]any{"phase": "Bound"}, "spec": map[string]any{
					"claimRef": map[string]any{"namespace": "other", "name": "other", "uid": "unrelated"},
					"csi":      map[string]any{"driver": csiDriver, "volumeHandle": f.proof.Tenant.Handle + ".raw"},
				}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newBoundFixture(t)
			change(&f)
			if f.bound() {
				t.Fatal("ambiguous first binding accepted")
			}
		})
	}
}

func TestBoundStoreInventoryDrift(t *testing.T) {
	for path, value := range map[string]any{
		"claim/status/phase": "Pending", "claim/status/conditions": []any{true}, "claim/status/allocatedResourceStatuses": map[string]any{"storage": true},
		"claim/status/allocatedResources": map[string]any{"storage": "2Ti"}, "claim/status/capacity/storage": "5Gi",
		"claim/metadata/resourceVersion": "", "claim/metadata/uid": "other", "claim/metadata/ownerReferences": true,
		"claim/spec/volumeName": "other", "claim/spec/selector": true, "claim/spec/dataSource": true, "claim/spec/resources/requests/storage": "2Gi",
		"pv/metadata/uid": "other", "pv/metadata/name": "other", "pv/metadata/resourceVersion": " ", "pv/metadata/deletionTimestamp": nil,
		"pv/status/phase": "Pending", "pv/spec/claimRef/name": "other", "pv/spec/claimRef/uid": "other", "pv/spec/claimRef/namespace": "other",
		"pv/spec/volumeMode": "Block", "pv/spec/storageClassName": "fast", "pv/spec/persistentVolumeReclaimPolicy": "Retain",
		"pv/spec/accessModes": []any{"ReadWriteMany"}, "pv/spec/capacity/storage": "10Gi", "pv/spec/csi/readOnly": true,
		"pv/spec/csi/driver": "other", "pv/spec/csi/volumeHandle": "other", "pv/spec/csi/fsType": "xfs", "pv/spec/mountOptions": true,
		"pv/spec/volumeAttributesClassName": true, "pv/spec/nodeAffinity": storeAffinity("pve2"),
	} {
		t.Run(path, func(t *testing.T) {
			for i := range 2 {
				f := newBoundFixture(t)
				keys := strings.Split(path, "/")
				obj := f.inv.Claims[i]
				if keys[0] == "pv" {
					obj = f.inv.PVs[i]
				}
				dig(obj, keys[1:len(keys)-1]...).(map[string]any)[keys[len(keys)-1]] = value
				if f.bound() {
					t.Fatal("changed observation accepted")
				}
			}
		})
	}
}

func TestBoundStorePlacement(t *testing.T) {
	for _, tc := range []struct {
		prefix, suffix, zone string
		shared, want         bool
	}{
		{"az1/pve1/local-lvm/", "", "pve1", false, true},
		{"az1/pve1/local-lvm/", "", "pve1", true, true},
		{"az1/pve1/local-lvm/9999/", ".raw", "pve1", false, true},
		{"az1/pve1/local-lvm/", ".qcow2", "pve1", false, true},
		{"az1//local-lvm/9999/", ".raw", "", true, true},
		{"az1//local-lvm/", "", "", false, false},
		{"az1/pve1/local-lvm/", "", "", false, false},
		{"az1/pve2/local-lvm/", "", "pve2", false, false},
		{"az1/pve1/other/", "", "pve1", false, false},
		{"az1/pve1/local-lvm/9999/9999/", "", "pve1", false, false},
		{"az1/pve1/local-lvm/", ".bak", "pve1", false, false},
	} {
		f := newBoundFixture(t)
		f.shared = tc.shared
		a := &f.proof.Tenant
		a.Handle = tc.prefix + "vm-9999-" + a.PVName + tc.suffix
		a.PVHandle = a.Handle
		spec := f.inv.PVs[0]["spec"].(map[string]any)
		spec["csi"].(map[string]any)["volumeHandle"] = a.Handle
		if tc.zone == "" {
			delete(spec, "nodeAffinity")
		} else {
			spec["nodeAffinity"] = storeAffinity(tc.zone)
		}
		if f.bound() != tc.want {
			t.Errorf("wrong placement result for %+v", tc)
		}
	}
}

func TestBoundStoreAffinity(t *testing.T) {
	t.Run("zone only and matching allocation", func(t *testing.T) {
		f := newBoundFixture(t)
		terms := dig(f.inv.PVs[0], "spec", "nodeAffinity", "required", "nodeSelectorTerms").([]any)
		term := terms[0].(map[string]any)
		term["matchExpressions"] = term["matchExpressions"].([]any)[1:]
		f.inv.Claims[1]["status"].(map[string]any)["allocatedResources"] = map[string]any{"storage": "1Ti"}
		if !f.bound() {
			t.Fatal("matching zone and allocation rejected")
		}
	})
	for _, fault := range []string{"not In", "missing zone", "duplicate zone", "extra term", "match fields", "multiple zones", "region drift", "invalid extra constraint"} {
		t.Run(fault, func(t *testing.T) {
			f := newBoundFixture(t)
			affinity := dig(f.inv.PVs[0], "spec", "nodeAffinity").(map[string]any)
			required := affinity["required"].(map[string]any)
			term := required["nodeSelectorTerms"].([]any)[0].(map[string]any)
			exprs := term["matchExpressions"].([]any)
			zone := exprs[1].(map[string]any)
			switch fault {
			case "not In":
				zone["operator"] = "NotIn"
			case "missing zone":
				term["matchExpressions"] = exprs[:1]
			case "duplicate zone":
				term["matchExpressions"] = append(exprs, zone)
			case "extra term":
				required["nodeSelectorTerms"] = []any{term, term}
			case "match fields":
				term["matchFields"] = []any{true}
			case "multiple zones":
				zone["values"] = []any{"pve1", "pve2"}
			case "region drift":
				exprs[0].(map[string]any)["values"] = []any{"az2"}
			case "invalid extra constraint":
				required["other"] = true
			}
			if f.bound() {
				t.Fatal("unsupported affinity matched")
			}
		})
	}
}
