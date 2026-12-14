package platformlife

import (
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

var storeInstallationID = regexp.MustCompile(`^pi-[0-9a-f]{8}$`)

// pendingStorePair comes from a single, separately recorded operation. Neither
// acknowledgement can be reconstructed from the inventory being compared.
type pendingStorePair struct {
	InstallationID, Operation, ClassUID string
	Tenant, Internal                    kamajik8s.StoreClaimCreated
}

// matches compares two original creation responses with a projected inventory.
// It is not an ownership or placement decision. It cannot establish cluster or
// namespace identity, exclude consumers or authorize a retry, mount or delete.
func (p pendingStorePair) matches(b *BOM, in *Installation, inv *kamajik8s.VolumeInventory) bool {
	if in == nil || !storeInstallationID.MatchString(p.InstallationID) || p.InstallationID != in.ID ||
		inv == nil || len(inv.Claims) != 2 || inv.PVs == nil || in.Validate() != nil {
		return false
	}
	if inventory := in.Status.storeInventory(); len(inventory.components) != 0 || len(inventory.volumes) != 0 {
		return false
	}
	s := in.Spec.ObjectStore
	if _, ok := s.storePairBytes(); !ok {
		return false
	}
	route, err := b.storeGateway()
	if err != nil || !p.validIDs() || !p.matchesClass(inv.Class, in.Spec.Storage.Boot) {
		return false
	}
	for _, existing := range in.Status.Volumes {
		ns, _, _ := strings.Cut(existing.PVC, "/")
		if ns == route.Tenant || ns == route.Internal || strings.Contains(existing.Handle, p.Tenant.UID) || strings.Contains(existing.Handle, p.Internal.UID) {
			return false
		}
	}
	// Match by the validated role namespaces, never by list order. Requiring
	// the second namespace explicitly prevents a duplicate from filling both.
	tenant, internal := inv.Claims[0], inv.Claims[1]
	if str(tenant, "metadata", "namespace") == route.Internal {
		tenant, internal = internal, tenant
	}
	if !p.matchesClaim(tenant, p.Tenant, route.Tenant, objectStoreTenant, s.TenantSizeGiB) ||
		!p.matchesClaim(internal, p.Internal, route.Internal, objectStoreInternal, s.InternalCapacityGiB) {
		return false
	}
	// A pre-existing or partially bound volume is not the expected pending
	// state. Only unrelated, already bound volumes are unambiguous here.
	for _, pv := range inv.PVs {
		ns := str(pv, "spec", "claimRef", "namespace")
		uid := str(pv, "spec", "claimRef", "uid")
		name := str(pv, "metadata", "name")
		handle := str(pv, "spec", "csi", "volumeHandle")
		if str(pv, "status", "phase") != "Bound" || ns == "" || ns == route.Tenant || ns == route.Internal ||
			uid == "" || name == "" || handle == "" || str(pv, "spec", "claimRef", "name") == "" || str(pv, "spec", "csi", "driver") == "" {
			return false
		}
		for _, claim := range []string{p.Tenant.UID, p.Internal.UID} {
			if uid == claim || str(pv, "metadata", "uid") == claim || name == "pvc-"+claim || strings.Contains(handle, claim) {
				return false
			}
		}
	}
	return true
}

func (p pendingStorePair) validIDs() bool {
	seen := map[string]bool{}
	for _, value := range []string{p.Operation, p.ClassUID, p.Tenant.UID, p.Internal.UID} {
		id, err := uuid.Parse(value)
		if err != nil || id == uuid.Nil || id.String() != value || seen[value] {
			return false
		}
		seen[value] = true
	}
	for _, rv := range []string{p.Tenant.ResourceVersion, p.Internal.ResourceVersion} {
		if rv == "" || len(rv) > 1024 || !utf8.ValidString(rv) || strings.TrimSpace(rv) != rv ||
			strings.ContainsRune(rv, utf8.RuneError) || strings.IndexFunc(rv, unicode.IsControl) >= 0 {
			return false
		}
	}
	return true
}

func (p pendingStorePair) matchesClass(class map[string]any, storage string) bool {
	meta, _ := class["metadata"].(map[string]any)
	if _, set := class["allowedTopologies"]; set {
		if terms, ok := class["allowedTopologies"].([]any); !ok || len(terms) != 0 {
			return false
		}
	}
	return class["apiVersion"] == "storage.k8s.io/v1" && class["kind"] == "StorageClass" && meta["name"] == "std" &&
		meta["uid"] == p.ClassUID && !storeFieldPresent(meta, "deletionTimestamp", "ownerReferences") &&
		class["provisioner"] == csiDriver && class["volumeBindingMode"] == "WaitForFirstConsumer" &&
		class["reclaimPolicy"] == "Delete" && class["allowVolumeExpansion"] == true && !storeFieldPresent(class, "mountOptions") &&
		str(class, "parameters", "storage") == storage && str(class, "parameters", "csi.storage.k8s.io/fstype") == "ext4"
}

func (p pendingStorePair) matchesClaim(claim map[string]any, ack kamajik8s.StoreClaimCreated, ns, role string, size int) bool {
	meta, _ := claim["metadata"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	spec, _ := claim["spec"].(map[string]any)
	status, _ := claim["status"].(map[string]any)
	if meta["uid"] != ack.UID || meta["resourceVersion"] != ack.ResourceVersion || meta["namespace"] != ns || meta["name"] != role+"-data" ||
		storeFieldPresent(meta, "ownerReferences", "deletionTimestamp") || storeFieldPresent(ann, "volume.kubernetes.io/selected-node") ||
		ann["proxcloud.io/platform-installation"] != p.InstallationID || ann["proxcloud.io/component"] != role ||
		ann["proxcloud.io/store-operation"] != p.Operation || ann["helm.sh/resource-policy"] != "keep" ||
		spec["storageClassName"] != "std" || spec["volumeMode"] != "Filesystem" || !reflect.DeepEqual(spec["accessModes"], []any{"ReadWriteOnce"}) ||
		storeFieldPresent(spec, "volumeName", "dataSource", "dataSourceRef", "selector", "volumeAttributesClassName", "mountOptions") ||
		status["phase"] != "Pending" || storeFieldPresent(status, "allocatedResources", "allocatedResourceStatuses", "conditions") {
		return false
	}
	// The reader projects absent capacity, claim reference and CSI source
	// as empty maps. None can contain evidence of an allocation here.
	for _, key := range []string{"capacity", "claimRef", "csi"} {
		if raw, exists := spec[key]; exists {
			if values, ok := raw.(map[string]any); !ok || len(values) != 0 {
				return false
			}
		}
	}
	if capacity, exists := status["capacity"]; exists {
		if values, ok := capacity.(map[string]any); !ok || len(values) != 0 {
			return false
		}
	}
	quantity := str(spec, "resources", "requests", "storage")
	return quantity == strconv.Itoa(size)+"Gi" || (size%1024 == 0 && quantity == strconv.Itoa(size/1024)+"Ti")
}

// A malformed, explicitly null option is not evidence of absence.
func storeFieldPresent(m map[string]any, fields ...string) bool {
	for _, field := range fields {
		if _, ok := m[field]; ok {
			return true
		}
	}
	return false
}
