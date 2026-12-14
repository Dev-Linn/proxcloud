package platformlife

import (
	"regexp"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

// StoreClaimJournal records one installation's first pair, independently of
// the lifetime of a run. Even an incomplete journal blocks ordinary lifecycle
// operations. This build preserves the record but never dispatches a create.
type StoreClaimJournal struct {
	InstallationID string            `json:"installationId"`
	RunID          string            `json:"runId"`
	Operation      string            `json:"operation"`
	ClassUID       string            `json:"classUid"`
	Storage        string            `json:"storage"`
	Tenant         StoreClaimReceipt `json:"tenant"`
	Internal       StoreClaimReceipt `json:"internal"`
}

// StoreClaimReceipt belongs to one role, not an index in a list of claims.
// Sent is a write-ahead marker: the POST may have reached the server. Missing
// UID or resourceVersion is not permission to repeat it or infer the reply.
type StoreClaimReceipt struct {
	Namespace       string `json:"namespace"`
	SizeGiB         int    `json:"sizeGiB"`
	Sent            bool   `json:"sent"`
	UID             string `json:"uid,omitempty"`
	ResourceVersion string `json:"resourceVersion,omitempty"`
}

func (j *StoreClaimJournal) clone() *StoreClaimJournal {
	if j == nil {
		return nil
	}
	snapshot := *j
	return &snapshot
}

var storeClaimRunID = regexp.MustCompile(`^pr-[0-9a-f]{16}$`)

// Called only after firstStorePair validates the original creation receipts,
// requested capacities and BOM route. The versions here are those returned
// by create, not the versions observed later on the bound claims.
func (j *StoreClaimJournal) matches(in *Installation, route storeGatewayRoute, p pendingStorePair) bool {
	s := in.Spec.ObjectStore
	return storeClaimRunID.MatchString(j.RunID) && j.RunID == in.LastRunID && j.InstallationID == p.InstallationID &&
		j.Operation == p.Operation && j.ClassUID == p.ClassUID && j.Storage == in.Spec.Storage.Boot &&
		j.Tenant.matches(route.Tenant, s.TenantSizeGiB, p.Tenant) &&
		j.Internal.matches(route.Internal, s.InternalCapacityGiB, p.Internal)
}

func (r StoreClaimReceipt) matches(ns string, size int, ack kamajik8s.StoreClaimCreated) bool {
	return r.Sent && r.Namespace == ns && r.SizeGiB == size && r.UID == ack.UID && r.ResourceVersion == ack.ResourceVersion
}
