package platformlife

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

type pendingFixture struct {
	bom  *BOM
	in   *Installation
	pair pendingStorePair
	inv  *kamajik8s.VolumeInventory
}

func newPendingFixture(t *testing.T) pendingFixture {
	t.Helper()
	// The receipt comparison proves it leaves the pairing blocked: a BOM that declines the store feature is that gate.
	overrideCurrent(t, Embedded{SHA256: "no-store", BOM: withoutStores(t, embedded(t))})
	b, in, _ := gatewayPreviewFixture(t)
	in.Spec.ObjectStore.InternalCapacityGiB = 1024
	p := pendingStorePair{
		InstallationID: in.ID, Operation: "44444444-4444-4444-8444-444444444444", ClassUID: "33333333-3333-4333-8333-333333333333",
		Tenant:   kamajik8s.StoreClaimCreated{UID: "11111111-1111-4111-8111-000000000001", ResourceVersion: "opaque-A"},
		Internal: kamajik8s.StoreClaimCreated{UID: "22222222-2222-4222-8222-000000000002", ResourceVersion: "opaque-B"},
	}
	claim := func(role, ns, quantity string, ack kamajik8s.StoreClaimCreated) map[string]any {
		return map[string]any{
			"metadata": map[string]any{"name": role + "-data", "namespace": ns, "uid": ack.UID, "resourceVersion": ack.ResourceVersion,
				"annotations": map[string]any{"helm.sh/resource-policy": "keep", "proxcloud.io/platform-installation": in.ID,
					"proxcloud.io/component": role, "proxcloud.io/store-operation": p.Operation}},
			"spec": map[string]any{"storageClassName": "std", "volumeMode": "Filesystem", "accessModes": []any{"ReadWriteOnce"},
				"resources": map[string]any{"requests": map[string]any{"storage": quantity}}},
			"status": map[string]any{"phase": "Pending", "capacity": map[string]any{}},
		}
	}
	inv := &kamajik8s.VolumeInventory{
		Class: map[string]any{"kind": "StorageClass", "apiVersion": "storage.k8s.io/v1", "provisioner": csiDriver,
			"metadata":          map[string]any{"name": "std", "uid": p.ClassUID, "resourceVersion": "opaque-class"},
			"parameters":        map[string]any{"storage": in.Spec.Storage.Boot, "csi.storage.k8s.io/fstype": "ext4"},
			"volumeBindingMode": "WaitForFirstConsumer", "reclaimPolicy": "Delete", "allowVolumeExpansion": true},
		Claims: []map[string]any{claim(objectStoreTenant, "store-green", "100Gi", p.Tenant), claim(objectStoreInternal, "store-blue", "1Ti", p.Internal)},
		PVs:    []map[string]any{},
	}
	return pendingFixture{bom: b, in: in, pair: p, inv: inv}
}

func (f pendingFixture) matches() bool { return f.pair.matches(f.bom, f.in, f.inv) }

func TestPendingStorePairOrder(t *testing.T) {
	for _, reverseBOM := range []bool{false, true} {
		for _, reverseClaims := range []bool{false, true} {
			f := newPendingFixture(t)
			if reverseBOM {
				c := f.bom.Components
				n := len(c)
				c[n-3], c[n-2] = c[n-2], c[n-3]
			}
			if reverseClaims {
				slices.Reverse(f.inv.Claims)
			}
			before, err := json.Marshal([]any{f.bom, f.in, f.pair, f.inv})
			if err != nil || !f.matches() || !f.matches() {
				t.Fatalf("receipt comparison failed: reverse BOM %v, reverse claims %v", reverseBOM, reverseClaims)
			}
			after, err := json.Marshal([]any{f.bom, f.in, f.pair, f.inv})
			if err != nil || !reflect.DeepEqual(before, after) || !f.in.ObjectStoreBlocked() {
				t.Fatal("receipt comparison changed the inputs or enabled the pair")
			}
		}
	}
}

func TestPendingStorePairRefusals(t *testing.T) {
	for name, edit := range map[string]func(*pendingFixture){
		"no BOM":               func(f *pendingFixture) { f.bom = nil },
		"filtered":             func(f *pendingFixture) { f.bom = f.bom.For(Spec{}) },
		"namespace changed":    func(f *pendingFixture) { comp(t, f.bom, ClusterWorkload, objectStoreInternal).Namespace = "other" },
		"no installation":      func(f *pendingFixture) { f.in = nil },
		"installation drift":   func(f *pendingFixture) { f.in.ID = "pi-deadbeef" },
		"off":                  func(f *pendingFixture) { f.in.Spec.ObjectStore.Enabled = false },
		"other boot storage":   func(f *pendingFixture) { f.in.Spec.Storage.Boot = "other" },
		"other capacity":       func(f *pendingFixture) { f.in.Spec.ObjectStore.InternalCapacityGiB++ },
		"invalid installation": func(f *pendingFixture) { f.in.Spec.Clusters = nil },
		"retained store":       func(f *pendingFixture) { f.in.Status.Components = []ComponentStatus{{Name: objectStoreInternal}} },
		"retained claim":       func(f *pendingFixture) { f.in.Status.Volumes = []Volume{{Component: objectStoreTenant}} },
		"another owner":        func(f *pendingFixture) { f.in.Status.Volumes = []Volume{{Component: "other", PVC: "store-green/data"}} },
		"recorded handle": func(f *pendingFixture) {
			f.in.Status.Volumes = []Volume{{Component: "other", Handle: "disk-" + f.pair.Internal.UID}}
		},
		"no inventory":   func(f *pendingFixture) { f.inv = nil },
		"no volume list": func(f *pendingFixture) { f.inv.PVs = nil },
		"no class":       func(f *pendingFixture) { f.inv.Class = nil },
		"changed class":  func(f *pendingFixture) { f.pair.ClassUID = "33333333-3333-4333-8333-333333333332" },
		"other driver":   func(f *pendingFixture) { f.inv.Class["provisioner"] = "other" },
		"unsupported filesystem": func(f *pendingFixture) {
			f.inv.Class["parameters"].(map[string]any)["csi.storage.k8s.io/fstype"] = "xfs"
		},
		"immediate binding":    func(f *pendingFixture) { f.inv.Class["volumeBindingMode"] = "Immediate" },
		"reclaim policy":       func(f *pendingFixture) { f.inv.Class["reclaimPolicy"] = "Retain" },
		"class drift":          func(f *pendingFixture) { f.inv.Class["allowVolumeExpansion"] = false },
		"mount options":        func(f *pendingFixture) { f.inv.Class["mountOptions"] = true },
		"topology restriction": func(f *pendingFixture) { f.inv.Class["allowedTopologies"] = []any{true} },
		"malformed topology":   func(f *pendingFixture) { f.inv.Class["allowedTopologies"] = nil },
		"missing ack":          func(f *pendingFixture) { f.pair.Internal = kamajik8s.StoreClaimCreated{} },
		"swapped acks":         func(f *pendingFixture) { f.pair.Tenant, f.pair.Internal = f.pair.Internal, f.pair.Tenant },
		"duplicate claims":     func(f *pendingFixture) { f.inv.Claims[1] = f.inv.Claims[0] },
		"one claim":            func(f *pendingFixture) { f.inv.Claims = f.inv.Claims[:1] },
		"extra claim":          func(f *pendingFixture) { f.inv.Claims = append(f.inv.Claims, f.inv.Claims[0]) },
		"missing claim data":   func(f *pendingFixture) { f.inv.Claims[1] = nil },
		"duplicate UID": func(f *pendingFixture) {
			f.pair.Internal.UID = f.pair.Tenant.UID
			f.inv.Claims[1]["metadata"].(map[string]any)["uid"] = f.pair.Tenant.UID
		},
		"operation reused as UID": func(f *pendingFixture) {
			f.pair.Tenant.UID = f.pair.Operation
			f.inv.Claims[0]["metadata"].(map[string]any)["uid"] = f.pair.Operation
		},
		"malformed resource version": func(f *pendingFixture) {
			f.pair.Internal.ResourceVersion = "opaque\x00version"
			f.inv.Claims[1]["metadata"].(map[string]any)["resourceVersion"] = f.pair.Internal.ResourceVersion
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPendingFixture(t)
			edit(&f)
			if f.matches() {
				t.Fatal("unexpected pair match")
			}
		})
	}
}

func TestPendingStoreClaimDrift(t *testing.T) {
	for path, value := range map[string]any{
		"metadata/name": "other", "metadata/namespace": "other", "metadata/uid": "other", "metadata/resourceVersion": "changed",
		"metadata/ownerReferences": true, "metadata/deletionTimestamp": nil,
		"spec/accessModes": []any{"ReadWriteOnce", "ReadWriteMany"}, "spec/storageClassName": "other", "spec/volumeMode": "Block",
		"spec/volumeName": "", "spec/dataSource": true, "spec/dataSourceRef": true, "spec/selector": true,
		"spec/csi": map[string]any{"readOnly": true}, "spec/claimRef": map[string]any{"uid": "other"}, "spec/capacity": nil,
		"spec/volumeAttributesClassName": true, "spec/mountOptions": true, "spec/resources/requests/storage": "0.5Ti",
		"status/phase": "Bound", "status/allocatedResources": map[string]any{}, "status/allocatedResourceStatuses": map[string]any{"storage": true},
		"status/conditions": []any{true}, "status/capacity": map[string]any{"storage": "1Ti"},
	} {
		t.Run(path, func(t *testing.T) {
			for i := range 2 {
				f := newPendingFixture(t)
				keys := strings.Split(path, "/")
				m := dig(f.inv.Claims[i], keys[:len(keys)-1]...).(map[string]any)
				m[keys[len(keys)-1]] = value
				if f.matches() {
					t.Fatalf("accepted claim drift for role %d", i)
				}
			}
		})
	}
	for _, key := range []string{"helm.sh/resource-policy", "proxcloud.io/platform-installation", "proxcloud.io/component", "proxcloud.io/store-operation", "volume.kubernetes.io/selected-node"} {
		t.Run(key, func(t *testing.T) {
			for i := range 2 {
				f := newPendingFixture(t)
				dig(f.inv.Claims[i], "metadata", "annotations").(map[string]any)[key] = "changed"
				if f.matches() {
					t.Fatal("claim annotation drift")
				}
			}
		})
	}
}

func TestPendingStoreOtherVolumes(t *testing.T) {
	for _, field := range []string{"phase", "released", "namespace", "claim UID", "volume UID", "volume name", "handle", "missing driver"} {
		t.Run(field, func(t *testing.T) {
			f := newPendingFixture(t)
			ref := map[string]any{"namespace": "elsewhere", "name": "other", "uid": "other-claim"}
			csi := map[string]any{"driver": csiDriver, "volumeHandle": "other-disk"}
			meta := map[string]any{"name": "other-pv", "uid": "other-volume"}
			status := map[string]any{"phase": "Bound"}
			f.inv.PVs = []map[string]any{{"metadata": meta, "spec": map[string]any{"claimRef": ref, "csi": csi}, "status": status}}
			if !f.matches() {
				t.Fatal("unrelated bound volume rejected")
			}
			switch field {
			case "phase":
				status["phase"] = "Available"
			case "released":
				status["phase"] = "Released"
			case "volume UID":
				meta["uid"] = f.pair.Internal.UID
			case "missing driver":
				delete(csi, "driver")
			case "namespace":
				ref["namespace"] = "store-blue"
			case "claim UID":
				ref["uid"] = f.pair.Tenant.UID
			case "volume name":
				meta["name"] = "pvc-" + f.pair.Internal.UID
			case "handle":
				csi["volumeHandle"] = "disk-" + f.pair.Tenant.UID + ".raw"
			}
			if f.matches() {
				t.Fatal("accepted ambiguous volume")
			}
		})
	}
}
