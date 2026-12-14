package platformlife

import (
	"errors"
	"reflect"
	"slices"
)

// ObjectStoreSpec holds both stores, never credentials. This build understands
// the settings so whole-document writes can preserve them. It cannot activate,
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

var ErrObjectStorePreserved = errors.New("this build cannot enable, manage or remove managed object storage; existing stores must be preserved")

func isStoreComponent(name string) bool {
	return name == "objectstore" || name == "objectstore-internal"
}

// ObjectStoreBlocked is independent of Installed: a partial first apply can
// leave just a create intent and no volume, component or installed BOM.
func (in *Installation) ObjectStoreBlocked() bool {
	return in.Status.StoreClaims != nil || (in.Spec.ObjectStore != nil && in.Spec.ObjectStore.Enabled) ||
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

func (s *ObjectStoreSpec) equal(other *ObjectStoreSpec) bool {
	return s == other || (s != nil && other != nil && *s == *other)
}

// PreserveObjectStore is called on every draft and installed replacement.
// Missing and null are legacy PUTs. A disabled form's defaults must not
// overwrite retained settings; a new disabled block accepts no extra data.
func (s *Spec) PreserveObjectStore(stored *Spec) error {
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
	case old == nil || old.Enabled != request.Enabled || (old.Enabled && *old != *request):
		return ErrObjectStorePreserved
	default:
		s.ObjectStore = old.clone()
	}
	return nil
}
