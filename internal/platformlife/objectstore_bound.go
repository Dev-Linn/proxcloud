package platformlife

import (
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

// storeAllocation describes two separately witnessed responses, not a live PV
// or a record derived from it. No provisioner supplies these inputs yet.
type storeAllocation struct {
	// CSI CreateVolume result for this claim.
	ClaimUID, Driver, Handle string
	Bytes                    int64
	// Kubernetes PV creation acknowledgement.
	PVName, PVUID, ClaimRefUID, PVHandle string
}

type boundStorePair struct {
	Created          pendingStorePair
	Tenant, Internal storeAllocation
}

// matches checks consistency at first binding, before recording either volume.
// The caller must independently establish the operation, cluster, namespaces,
// consumers, region and whether storage is shared. This cannot prove ownership
// or authorize an attachment, adoption, resize, deletion or status write.
func (pair boundStorePair) matches(b *BOM, in *Installation, inv *kamajik8s.VolumeInventory, region string, shared bool) bool {
	p := pair.Created
	route, ok := p.firstStorePair(b, in, inv)
	if !ok || !p.validIDs(pair.Tenant.PVUID, pair.Internal.PVUID) || !nodeRE.MatchString(region) {
		return false
	}
	claims := in.Spec.ObjectStore
	tenant, internal := storeClaimsByRole(inv.Claims, route)
	var tenantPV, internalPV map[string]any
	for _, pv := range inv.PVs {
		switch str(pv, "metadata", "uid") {
		case pair.Tenant.PVUID:
			if tenantPV != nil {
				return false
			}
			tenantPV = pv
		case pair.Internal.PVUID:
			if internalPV != nil {
				return false
			}
			internalPV = pv
		default:
			if !p.unrelatedVolume(route, pv) {
				return false
			}
		}
	}
	if tenantPV == nil || internalPV == nil {
		return false
	}
	var nodes []string
	for _, unit := range rollUnits(in.Spec.platformCluster()) {
		if unit.Group == GroupSystem && unit.Machines > 0 {
			nodes = append(nodes, unit.Node)
		}
	}
	if !pair.Tenant.placed(tenantPV, region, in.Spec.Storage.Boot, nodes, shared) ||
		!pair.Internal.placed(internalPV, region, in.Spec.Storage.Boot, nodes, shared) {
		return false
	}
	return p.matchesBound(tenant, tenantPV, p.Tenant, pair.Tenant, route.Tenant, objectStoreTenant, claims.TenantSizeGiB) &&
		p.matchesBound(internal, internalPV, p.Internal, pair.Internal, route.Internal, objectStoreInternal, claims.InternalCapacityGiB)
}

func (p pendingStorePair) matchesBound(claim, pv map[string]any, ack kamajik8s.StoreClaimCreated, allocated storeAllocation, ns, role string, size int) bool {
	if !p.sameClaim(claim, ack, ns, role, size) || allocated.ClaimUID != ack.UID || allocated.ClaimRefUID != ack.UID ||
		allocated.Driver != csiDriver || allocated.Bytes != int64(size)<<30 || allocated.Handle != allocated.PVHandle || allocated.PVName != "pvc-"+ack.UID {
		return false
	}
	// Pending to Bound must have changed the claim. Versions are opaque:
	// equality is meaningful, numeric ordering is not.
	rv := str(claim, "metadata", "resourceVersion")
	status, _ := claim["status"].(map[string]any)
	// The inventory retains only presence of the scheduler annotation. Its
	// value is not a substitute for the separate, trusted consumer identity.
	if !storeVersion(rv) || rv == ack.ResourceVersion || status["phase"] != "Bound" || str(claim, "spec", "volumeName") != allocated.PVName ||
		dig(claim, "metadata", "annotations", "volume.kubernetes.io/selected-node") != true ||
		storeFieldPresent(status, "conditions", "allocatedResourceStatuses") || !storeQuantity(str(status, "capacity", "storage"), size) {
		return false
	}
	if _, exists := status["allocatedResources"]; exists && !storeQuantity(str(status, "allocatedResources", "storage"), size) {
		return false
	}
	meta, _ := pv["metadata"].(map[string]any)
	spec, _ := pv["spec"].(map[string]any)
	csi, _ := spec["csi"].(map[string]any)
	return meta["name"] == allocated.PVName && meta["uid"] == allocated.PVUID && storeVersion(str(meta, "resourceVersion")) &&
		!storeFieldPresent(meta, "ownerReferences", "deletionTimestamp") && str(pv, "status", "phase") == "Bound" &&
		str(spec, "claimRef", "uid") == ack.UID && str(spec, "claimRef", "namespace") == ns && str(spec, "claimRef", "name") == role+"-data" &&
		spec["persistentVolumeReclaimPolicy"] == "Delete" && spec["storageClassName"] == "std" && spec["volumeMode"] == "Filesystem" &&
		reflect.DeepEqual(spec["accessModes"], []any{"ReadWriteOnce"}) && storeQuantity(str(spec, "capacity", "storage"), size) &&
		!storeFieldPresent(spec, "volumeAttributesClassName", "mountOptions") && csi["driver"] == csiDriver && csi["fsType"] == "ext4" &&
		csi["volumeHandle"] == allocated.Handle && !storeFieldPresent(csi, "readOnly")
}

// Require the exact handle, not just a matching directory or extension. A
// local volume needs a positive zone pin. A zone-less handle is only possible
// when the caller has independently confirmed a shared storage definition.
func (a storeAllocation) placed(pv map[string]any, region, storage string, nodes []string, shared bool) bool {
	parts := strings.SplitN(a.Handle, "/", 4)
	if len(parts) != 4 || parts[0] != region || parts[2] != storage || len(nodes) == 0 {
		return false
	}
	zone := parts[1]
	if (zone == "" && !shared) || (zone != "" && !slices.Contains(nodes, zone)) {
		return false
	}
	controller := strconv.Itoa(pve.CSIControllerVMID)
	disk := strings.TrimPrefix(parts[3], controller+"/")
	want := "vm-" + controller + "-" + a.PVName
	if disk != want && disk != want+".raw" && disk != want+".qcow2" {
		return false
	}
	spec, _ := pv["spec"].(map[string]any)
	affinity, exists := spec["nodeAffinity"]
	if !exists {
		return zone == ""
	}
	constraints, _ := affinity.(map[string]any)
	required, _ := constraints["required"].(map[string]any)
	terms, _ := required["nodeSelectorTerms"].([]any)
	if len(constraints) != 1 || len(required) != 1 || len(terms) != 1 {
		return false
	}
	term, _ := terms[0].(map[string]any)
	exprs, _ := term["matchExpressions"].([]any)
	if len(term) != 1 || len(exprs) == 0 {
		return false
	}
	const zoneKey = "topology.kubernetes.io/zone"
	wants := map[string]string{"topology.kubernetes.io/region": region, zoneKey: zone}
	for _, raw := range exprs {
		expr, _ := raw.(map[string]any)
		key := str(expr, "key")
		values, _ := expr["values"].([]any)
		if len(expr) != 3 || wants[key] == "" || expr["operator"] != "In" || len(values) != 1 || values[0] != wants[key] {
			return false
		}
		delete(wants, key)
	}
	// Region is pinned in the handle; if repeated in affinity it must agree.
	return wants[zoneKey] == ""
}
