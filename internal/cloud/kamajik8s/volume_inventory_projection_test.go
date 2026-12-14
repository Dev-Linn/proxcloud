package kamajik8s

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestReadVolumeInventoryStoreSignals(t *testing.T) {
	const op = "44444444-4444-4444-8444-444444444444"
	class := strings.Replace(inventoryClass, `"metadata":`, `"mountOptions":["private-marker"],"metadata":`, 1)
	claim := strings.Replace(inventoryClaim, `"namespace":`, `"ownerReferences":[{"name":"private-marker"}],
		"annotations":{"proxcloud.io/store-operation":"`+op+`","volume.kubernetes.io/selected-node":"private-marker"},"namespace":`, 1)
	claim = strings.Replace(claim, `"metadata":`, `"spec":{"selector":{"matchLabels":{"key":"private-marker"}},
		"dataSource":{"name":"private-marker"},"dataSourceRef":{"namespace":"private-marker"},
		"volumeAttributesClassName":"private-marker"},"metadata":`, 1)
	pv := strings.Replace(inventoryPV, `"csi":`, `"mountOptions":["private-marker"],"volumeAttributesClassName":"private-marker",
		"persistentVolumeReclaimPolicy":"Delete","csi":`, 1)
	pv = strings.Replace(pv, `"volumeHandle":`, `"readOnly":true,"fsType":"ext4","volumeHandle":`, 1)
	c := inventoryServer(t, inventoryReply{inventoryClassPath, "", 200, class},
		inventoryPage(inventoryFirstPath, "", "", "11", claim), inventoryPage(inventoryOtherPath, "", "", "22"),
		inventoryPage(inventoryPVPath, "", "", "33", pv))
	got, err := c.ReadVolumeInventory(t.Context(), inventoryNamespaces)
	if err != nil || got == nil || len(got.Claims) != 1 || len(got.PVs) != 1 {
		t.Fatal("expected a complete inventory", err)
	}
	if raw, err := json.Marshal(got); err != nil || strings.Contains(string(raw), "private-marker") {
		t.Fatal("the inventory retained details instead of presence flags")
	}
	meta := got.Claims[0]["metadata"].(map[string]any)
	annotations := meta["annotations"].(map[string]any)
	if annotations["proxcloud.io/store-operation"] != op {
		t.Error("lost the canonical claim operation")
	}
	if meta["ownerReferences"] != true || annotations["volume.kubernetes.io/selected-node"] != true {
		t.Error("lost claim owner or scheduler selection")
	}
	spec := got.Claims[0]["spec"].(map[string]any)
	for _, key := range []string{"selector", "dataSource", "dataSourceRef", "volumeAttributesClassName"} {
		if spec[key] != true {
			t.Errorf("lost claim field %s", key)
		}
	}
	volume := got.PVs[0]["spec"].(map[string]any)
	if got.Class["mountOptions"] != true || volume["mountOptions"] != true || volume["volumeAttributesClassName"] != true {
		t.Error("lost class or volume options")
	}
	source := volume["csi"].(map[string]any)
	if source["readOnly"] != true || source["fsType"] != "ext4" || volume["persistentVolumeReclaimPolicy"] != "Delete" {
		t.Error("lost CSI mode, filesystem or reclaim policy")
	}
}

func TestVolumeFieldsStoreSignals(t *testing.T) {
	for _, value := range []any{nil, "private-marker", []any{}, []any{"private-marker"}, map[string]any{"name": "private-marker"}} {
		meta := map[string]any{"namespace": "tenant-z", "ownerReferences": value,
			"annotations": map[string]any{"volume.kubernetes.io/selected-node": value}}
		spec := map[string]any{"dataSource": value, "dataSourceRef": value, "selector": value, "persistentVolumeReclaimPolicy": value,
			"mountOptions": value, "volumeAttributesClassName": value, "csi": map[string]any{"readOnly": value, "fsType": value}}
		got := volumeFields(map[string]any{"metadata": meta, "spec": spec, "mountOptions": value})
		m := got["metadata"].(map[string]any)
		s := got["spec"].(map[string]any)
		if m["ownerReferences"] != true || m["annotations"].(map[string]any)["volume.kubernetes.io/selected-node"] != true ||
			got["mountOptions"] != true || s["csi"].(map[string]any)["readOnly"] != true {
			t.Error("malformed value was treated as absent")
		}
		if s["persistentVolumeReclaimPolicy"] != nil || s["csi"].(map[string]any)["fsType"] != nil {
			t.Error("unsupported policy or filesystem survived projection")
		}
		for _, key := range []string{"dataSource", "dataSourceRef", "selector", "volumeAttributesClassName", "mountOptions"} {
			if s[key] != true {
				t.Errorf("missing marker for %s", key)
			}
		}
		if raw, err := json.Marshal(got); err != nil || strings.Contains(string(raw), "private-marker") {
			t.Error("retained a malformed detail")
		}
	}
	plain := volumeFields(map[string]any{"spec": map[string]any{
		"csi": map[string]any{"readOnly": false},
	}})
	spec := plain["spec"].(map[string]any)
	if plain["mountOptions"] != nil || spec["mountOptions"] != nil || spec["csi"].(map[string]any)["readOnly"] != nil {
		t.Error("a default option was marked as incompatible")
	}
}

func TestVolumeFieldsAllocationSignals(t *testing.T) {
	for _, tc := range []struct {
		conditions, statuses any
		marked               bool
	}{
		{[]any{}, map[string]any{}, false},
		{[]any{map[string]any{"message": "private-marker"}}, map[string]any{"storage": "private-marker"}, true},
		{map[string]any{"message": "private-marker"}, "private-marker", true},
		{nil, nil, true},
	} {
		raw := map[string]any{"metadata": map[string]any{"namespace": "store"},
			"status": map[string]any{"conditions": tc.conditions, "allocatedResourceStatuses": tc.statuses}}
		status := volumeFields(raw)["status"].(map[string]any)
		if !tc.marked {
			if status["conditions"] != nil || status["allocatedResourceStatuses"] != nil {
				t.Fatal("an empty status should not indicate a pending operation")
			}
		} else if !reflect.DeepEqual(status["conditions"], []any{true}) || !reflect.DeepEqual(status["allocatedResourceStatuses"], map[string]any{"storage": true}) {
			t.Fatal("expected only flags for non-empty or malformed status")
		}
	}
}

func TestVolumeFieldsStoreOperation(t *testing.T) {
	const op = "abcdefff-0000-4111-8222-aaaaaaaaaaaa"
	for _, tc := range []struct {
		ns   string
		op   any
		want any
	}{
		{"store", op, op}, {"", op, nil}, {"store", strings.ToUpper(op), nil}, {"store", strings.Repeat("x", 36), nil},
		{"store", "00000000-0000-0000-0000-000000000000", nil}, {"store", "", nil}, {"store", nil, nil},
		{"store", map[string]any{"id": op}, nil},
	} {
		meta := map[string]any{"namespace": tc.ns, "annotations": map[string]any{"proxcloud.io/store-operation": tc.op}}
		got := volumeFields(map[string]any{"metadata": meta})
		ann := got["metadata"].(map[string]any)["annotations"].(map[string]any)
		if ann["proxcloud.io/store-operation"] != tc.want {
			t.Error("operation must be a canonical, nonzero UUID on a claim")
		}
	}
}

func TestReadVolumeInventoryPendingReceipt(t *testing.T) {
	for _, role := range []string{"objectstore", "objectstore-internal"} {
		t.Run(role, func(t *testing.T) {
			request := storeClaimTestRequest()
			request.Component, request.Namespace = role, inventoryNamespaces[0]
			body := storeClaimTestJSON(request, "100Gi", true)
			receipt, err := request.confirm([]byte(body))
			if err != nil {
				t.Fatal("bad claim response fixture", err)
			}
			c := inventoryServer(t, inventoryReply{inventoryClassPath, "", 200, inventoryClass},
				inventoryPage(inventoryFirstPath, "", "", "11", body), inventoryPage(inventoryOtherPath, "", "", "22"),
				inventoryPage(inventoryPVPath, "", "", "33"))
			inv, err := c.ReadVolumeInventory(t.Context(), inventoryNamespaces)
			if err != nil || inv == nil || len(inv.Claims) != 1 {
				t.Fatal("pending claim missing", err)
			}
			claim := inv.Claims[0]
			meta := claim["metadata"].(map[string]any)
			if meta["uid"] != receipt.UID || meta["resourceVersion"] != receipt.ResourceVersion ||
				!reflect.DeepEqual(meta["annotations"], request.annotations()) || claim["status"].(map[string]any)["phase"] != "Pending" {
				t.Fatal("inventory no longer agrees with the original receipt")
			}
			if raw, err := json.Marshal(claim); err != nil || strings.Contains(string(raw), "private-details") {
				t.Fatal("unexpected manager details")
			}
		})
	}
}
