package platformlife

import (
	"errors"
	"reflect"
	"slices"
)

// ObjectStoreSpec holds both stores, never credentials. This build understands
// the settings so whole-document writes can preserve them. It cannot provision,
// resize or retire either store. A declaration in a BOM is not sufficient.
type ObjectStoreSpec struct {
	Enabled             bool   `json:"enabled"`
	TenantSizeGiB       int    `json:"tenantSizeGiB,omitempty"`
	InternalCapacityGiB int    `json:"internalCapacityGiB,omitempty"`
	StorageProfile      string `json:"storageProfile,omitempty"`
	GatewayIP           string `json:"gatewayIP,omitempty"`
	TLSSecretRef        string `json:"tlsSecretRef,omitempty"`
	Host                string `json:"host,omitempty"`
	PathStyle           bool   `json:"pathStyle,omitempty"`
}

func (s *ObjectStoreSpec) enabled() bool { return s != nil && s.Enabled }

var ErrObjectStorePreserved = errors.New("this build cannot enable, manage or remove managed object storage; existing stores must be preserved")

// DeleteDataApproval is the phrase the operator types to confirm that a stateful service's data may be deleted: setting
// the feature off, an apply or a Remove that would drop it. The operator gives it after a backup of their own
// (docs/adr/0009-managed-services-platform-lifecycle.md, A11). It never enables or resizes a store.
const DeleteDataApproval = "delete the data"

// ErrBadDeleteData: deleteData is neither empty nor DeleteDataApproval.
var ErrBadDeleteData = errors.New(`deleteData must be "delete the data": the operator's confirmation that the data of a removed or switched-off stateful feature may be deleted, after a backup of their own`)

// ConfirmDeleteData reads the operator's deleteData field: "" is no approval; DeleteDataApproval is the approval; any
// other value is ErrBadDeleteData.
func ConfirmDeleteData(deleteData string) (bool, error) {
	switch deleteData {
	case "":
		return false, nil
	case DeleteDataApproval:
		return true, nil
	}
	return false, ErrBadDeleteData
}

func isStoreComponent(name string) bool {
	return name == "objectstore" || name == "objectstore-internal"
}

// ObjectStoreBlocked is independent of Installed: a partial first apply can
// leave just a create intent and no volume, component or installed BOM.
func (in *Installation) ObjectStoreBlocked() bool {
	return in.Status.StoreClaims != nil || in.Spec.ObjectStore.enabled() ||
		slices.ContainsFunc(in.Status.Components, func(c ComponentStatus) bool { return isStoreComponent(c.Name) }) ||
		slices.ContainsFunc(in.Status.Volumes, func(v Volume) bool { return isStoreComponent(v.Component) })
}

func (s *ObjectStoreSpec) clone() *ObjectStoreSpec {
	if s == nil {
		return nil
	}
	value := *s
	return &value
}

// A partial journal may not identify its installation, run or storage correctly.
// Freeze the actual context read under lock, not what the journal claims it was.
type storeClaimContext struct {
	installation, service, run, boot string
}

func (in *Installation) storeClaimContext() storeClaimContext {
	if in.Status.StoreClaims == nil {
		return storeClaimContext{}
	}
	return storeClaimContext{in.ID, in.ServiceID, in.LastRunID, in.Spec.Storage.Boot}
}

// A boolean is insufficient: a callback could drop just one of the two stores.
// Copy the matching rows before calling it, including the nested timestamp.
type storeInventory struct {
	components []ComponentStatus
	volumes    []Volume
	claims     *StoreClaimJournal
}

func (st *Status) storeInventory() storeInventory {
	out := storeInventory{claims: st.StoreClaims.clone()}
	for _, c := range st.Components {
		if !isStoreComponent(c.Name) {
			continue
		}
		if c.AppliedAt != nil {
			applied := *c.AppliedAt
			c.AppliedAt = &applied
		}
		out.components = append(out.components, c)
	}
	for _, v := range st.Volumes {
		if isStoreComponent(v.Component) {
			out.volumes = append(out.volumes, v)
		}
	}
	return out
}

func (saved storeInventory) matches(st *Status) bool {
	current := st.storeInventory()
	return reflect.DeepEqual(saved.claims, current.claims) && slices.Equal(saved.volumes, current.volumes) && reflect.DeepEqual(saved.components, current.components)
}

// dropStoreRecords removes the recorded ownership of the store components: their component rows, volumes and the
// claim journal. Only an approved deletion of the data (DeleteDataApproval) calls it, after deleteRecordedVolumes has
// deleted the volumes; it drops records only.
func (st *Status) dropStoreRecords() {
	st.Components = slices.DeleteFunc(st.Components, func(c ComponentStatus) bool { return isStoreComponent(c.Name) })
	st.Volumes = slices.DeleteFunc(st.Volumes, func(v Volume) bool { return isStoreComponent(v.Component) })
	st.StoreClaims = nil
}

func (s *ObjectStoreSpec) equal(other *ObjectStoreSpec) bool {
	return s == other || (s != nil && other != nil && *s == *other)
}

// storeDeletionApproved reports that a run's confirmed "delete the data" (DeleteDataApproval) lets it go past the
// store block: a Remove, or an apply whose settings no longer enable the store pair. An enabled pair is still
// refused: the approval lets data be lost, never enables or manages the stores.
func (in *Installation) storeDeletionApproved(kind string, approved bool) bool {
	return approved && (kind == RunRemove || !in.Spec.ObjectStore.enabled())
}

// deleteDataAllowed reports that the run holds the operator's "delete the data" approval and it applies to the
// installation's current settings: the approval lets it go past ObjectStoreBlocked.
func (r *Run) deleteDataAllowed(in *Installation) bool {
	return in != nil && in.storeDeletionApproved(r.Kind, r.DeleteData)
}

// PreserveObjectStore is called on every draft and installed replacement.
// Missing and null are legacy PUTs. A disabled form's defaults must not
// overwrite retained settings; a new disabled block accepts no extra data.
// approveDelete (the operator confirmed DeleteDataApproval) lets a save turn an
// enabled store pair off, to a disabled block without extra data. It never
// enables a pair or changes one that is enabled.
func (s *Spec) PreserveObjectStore(stored *Spec, approveDelete bool) error {
	var old *ObjectStoreSpec
	if stored != nil {
		old = stored.ObjectStore
	}
	request := s.ObjectStore
	switch {
	case request == nil:
		s.ObjectStore = old.clone()
	case old == nil && !request.Enabled:
		s.ObjectStore = &ObjectStoreSpec{}
	case old == nil || old.Enabled != request.Enabled:
		if old.enabled() && !request.Enabled && approveDelete && *request == (ObjectStoreSpec{}) {
			s.ObjectStore = &ObjectStoreSpec{}
			return nil
		}
		return ErrObjectStorePreserved
	case old.Enabled && *old != *request:
		return ErrObjectStorePreserved
	default:
		s.ObjectStore = old.clone()
	}
	return nil
}
