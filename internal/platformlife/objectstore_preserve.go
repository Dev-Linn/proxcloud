package platformlife

import (
	"errors"
	"fmt"
	"net/netip"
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
	// AdminSources are the CIDRs allowed to reach the admin ports (the LB source ranges and the HAProxy src ACL).
	// Empty = spec.seed.apiSources.
	AdminSources []string `json:"adminSources,omitempty"`
	// CACert is an optional PEM bundle the portal verifies the gateway certificate against when it is not from a
	// public CA (written to the rustfs provider row as config.caCert).
	CACert string `json:"caCert,omitempty"`
	// TLS is the certificate source of the services gateway (s3.<site>). Absent or empty mode = internal.
	TLS *StoreTLS `json:"tls,omitempty"`
}

// adminSources returns the CIDRs allowed to reach the store admin ports: AdminSources, or the seed's API sources
// when none are given.
func (s *ObjectStoreSpec) adminSources(seedSources []string) []string {
	if s != nil && len(s.AdminSources) > 0 {
		return s.AdminSources
	}
	return seedSources
}

func (s *ObjectStoreSpec) enabled() bool { return s != nil && s.Enabled }

var ErrObjectStorePreserved = errors.New("managed object storage was left as it is: existing stores must be preserved")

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

// storeComponentsInBOM reports that this build's BOM declares the object store components (FeatureObjectStore). Until
// a release carries them (BOM1), an enabled store block has nothing to install and stays blocked.
func storeComponentsInBOM() bool {
	b, err := Current()
	if err != nil || b.BOM == nil {
		return false
	}
	for _, c := range b.BOM.Components {
		if c.Feature == FeatureObjectStore {
			return true
		}
	}
	return false
}

// storeJournalComplete reports that both receipts of a claim journal were confirmed: each sent and carrying its UID
// and resourceVersion. A partial journal (a send without a recorded reply) blocks later lifecycle operations.
func storeJournalComplete(j *StoreClaimJournal) bool {
	return j != nil && j.Tenant.Sent && j.Internal.Sent && j.Tenant.UID != "" && j.Internal.UID != "" &&
		j.Tenant.ResourceVersion != "" && j.Internal.ResourceVersion != ""
}

// ObjectStoreBlocked is independent of Installed: a partial first apply can
// leave just a create intent and no volume, component or installed BOM.
// With the store's BOM components shipped, an enabled pair is provisioned by a run (objectstore_run.go); a partial
// claim journal still blocks, and records without the enabled pair keep their refusals.
func (in *Installation) ObjectStoreBlocked() bool {
	if in.Spec.ObjectStore.enabled() {
		return !storeComponentsInBOM() || (in.Status.StoreClaims != nil && !storeJournalComplete(in.Status.StoreClaims))
	}
	return !in.Status.storeInventory().empty()
}

// errStoreRemove is ErrObjectStorePreserved for a Remove, with what the operator can do.
var errStoreRemove = fmt.Errorf("%w. A Remove deletes the disks of both stores: every bucket, object and database backup in them. "+
	"Copy what you need first, then start the Remove again with the approval (deleteData) %q", ErrObjectStorePreserved, DeleteDataApproval)

// storeRefusal is why a run of kind may not start or go on without the operator's deleteData approval, or nil. StartRun
// and every acquisition of the runner ask it. A Remove deletes every recorded volume, so any store record at all
// refuses it, also those of an enabled pair a run completed (which an ordinary apply or upgrade goes on with).
func (in *Installation) storeRefusal(kind string, approved bool) error {
	st := &in.Status
	if kind == RunRemove && !approved && (in.ObjectStoreBlocked() || !st.storeInventory().empty() || st.StoreBootstrapDone || st.ObjectStore != nil) {
		return errStoreRemove
	}
	if in.ObjectStoreBlocked() && !in.storeDeletionApproved(kind, approved) {
		return ErrObjectStorePreserved
	}
	return nil
}

func (s *ObjectStoreSpec) clone() *ObjectStoreSpec {
	if s == nil {
		return nil
	}
	value := *s
	value.AdminSources = slices.Clone(s.AdminSources)
	if s.TLS != nil {
		t := *s.TLS
		value.TLS = &t
	}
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

// empty reports no store records at all: no claim journal, no store component and no store volume.
func (i storeInventory) empty() bool {
	return i.claims == nil && len(i.components) == 0 && len(i.volumes) == 0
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
	st.StoreBootstrapDone = false
	st.ObjectStore = nil
}

func (s *ObjectStoreSpec) equal(other *ObjectStoreSpec) bool {
	if s == other {
		return true
	}
	if s == nil || other == nil {
		return false
	}
	return reflect.DeepEqual(s, other)
}

// equalWithoutTLS compares two enabled store blocks with the TLS sub-object blanked: the one field a save of an
// enabled store may change (the certificate source).
func (s *ObjectStoreSpec) equalWithoutTLS(other *ObjectStoreSpec) bool {
	if s == nil || other == nil {
		return false
	}
	a, b := s.clone(), other.clone()
	a.TLS, b.TLS = nil, nil
	return a.equal(b)
}

// empty reports a bare disabled block (no extra fields), the only form a deleteData approval lets a save write.
func (s *ObjectStoreSpec) empty() bool { return s.equal(&ObjectStoreSpec{}) }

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
	case old == nil && request.Enabled && storeComponentsInBOM():
		// A release whose BOM declares the store components may turn an absent block on: the run provisions it.
		s.ObjectStore = request.clone()
	case old == nil || old.Enabled != request.Enabled:
		if old.enabled() && !request.Enabled && approveDelete && request.empty() {
			s.ObjectStore = &ObjectStoreSpec{}
			return nil
		}
		return ErrObjectStorePreserved
	case old.Enabled && !old.equal(request):
		// The certificate source (the tls sub-object) is the one field an enabled store block may change; every other
		// field diff stays refused.
		if !old.equalWithoutTLS(request) {
			return ErrObjectStorePreserved
		}
		s.ObjectStore = request.clone()
	default:
		s.ObjectStore = old.clone()
	}
	return nil
}

// validateObjectStoreAddresses checks the store's load balancer addresses in Validate: GatewayIP is IPv4 in the
// MetalLB pool and distinct from the platform network's addresses
// (gateway, seed address, API VIP). The rest of the network rules are in storeGatewayValues and ObjectStoreSourceProblems.
func (s Spec) validateObjectStoreAddresses(bad func(string, ...any), f string, gw, seedAddr, vip netip.Addr, lbs addrRange, lbsOK bool) {
	st := s.ObjectStore
	if !st.enabled() {
		return
	}
	// The certificate source is checked here because Validate is pure (no stored certificate or token is read).
	if why := objectStoreTLSProblem(st); why != "" {
		bad("%s", why)
	}
	fields := []struct{ name, v string }{
		{"spec.objectStore.gatewayIP", st.GatewayIP},
	}
	seen := map[netip.Addr]string{}
	for _, fd := range fields {
		a, err := netip.ParseAddr(fd.v)
		if err != nil || !a.Is4() {
			bad("%s %q is not an IPv4 address in the load balancer range", fd.name, fd.v)
			continue
		}
		if lbsOK && !lbs.contains(a) {
			bad("%s %s is outside %s.metallbRange %s: MetalLB announces only addresses of that range", fd.name, a, f, s.Clusters[0].MetalLBRange)
		}
		if prev, dup := seen[a]; dup {
			bad("%s and %s are the same address", prev, fd.name)
		} else {
			seen[a] = fd.name
		}
		for _, p := range []struct {
			field string
			addr  netip.Addr
		}{{"spec.network.gateway", gw}, {"spec.seed.address", seedAddr}, {f + ".endpoint", vip}} {
			if p.addr.IsValid() && p.addr == a {
				bad("%s %s is already %s", fd.name, a, p.field)
			}
		}
	}
}
