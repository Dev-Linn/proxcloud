package project

// cloud_kamaji_create.go — the Proxmox side of a Managed Kubernetes cluster: what its workers are made
// of, where they sit, what they run under. The chart turns the result into CAPMOX objects.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/csigw"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/lbgw"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/truenas"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// kamajiWorkerAddrs + kamajiLBAddrs are the addresses a cluster reserves on its vnet. The workers' range
// caps a cluster: a rolling replacement needs one spare, hence kamajiMaxWorkers.
const (
	kamajiWorkerAddrs = 16
	kamajiLBAddrs     = 8
	kamajiMaxWorkers  = kamajiWorkerAddrs - 1
)

// kamajiReservation names a cluster's addresses in the allocation store.
func kamajiReservation(clusterID string) string { return kamajiReservationPrefix + clusterID }

const kamajiReservationPrefix = "k8s:"

// errKamajiComputeOpen: several Proxmox providers could hold the workers and nothing says which. A guess would mint
// tokens on one and hand out the API address of the other.
var errKamajiComputeOpen = httpx.NewError(http.StatusConflict, http.StatusConflict,
	"This project has several Proxmox locations, and the Kubernetes service does not say which one holds its worker nodes. Ask the platform operator to choose one for the Kubernetes service.")

// errKamajiComputeMoved: the operator named another Proxmox provider while a request waited for the place lock of the one
// before, or the project lost one.
var errKamajiComputeMoved = httpx.NewError(http.StatusConflict, http.StatusConflict,
	"The Proxmox location of the Kubernetes service has just been changed. Try again.")

// errKamajiNoCompute: the project has no Proxmox provider that may hold the workers.
var errKamajiNoCompute = httpx.BadRequest("This project has no Proxmox service for the worker nodes of the Kubernetes service. Ask the platform operator to give the project one, or to correct the Kubernetes service.")

// kamajiCompute resolves the proxmox provider hosting a project's workers, the first of kamajiComputes. The tokens of a
// cluster and the Proxmox API address it gets must be of one Proxmox: where the Kubernetes provider holds an address
// (pveApiUrl) that nobody lists and several could be meant, or one that only a provider outside the project lists, nothing
// is made. A Kubernetes provider without an address takes the one of the provider chosen, so the first attached is as good
// as any.
func (h *Handler) kamajiCompute(ctx context.Context, p *Project, d kamaji.ClusterDefaults) (*externalservice.ExternalService, error) {
	all, err := h.kamajiComputes(ctx, p, d)
	if err != nil {
		return nil, err
	}
	if len(all) > 1 && d.PVEAPIURL != "" && !all[0].PVEAnswersAt(d.PVEAPIURL) {
		return nil, errKamajiComputeOpen
	}
	if other, err := h.esSvc.KamajiAddressElsewhere(ctx, d, all[0]); err != nil {
		return nil, err
	} else if other != nil {
		return nil, errKamajiNoCompute
	}
	return all[0], nil
}

// kamajiHoldCompute takes the place lock of the Proxmox provider that resolve answers, and resolves it once more under the
// lock: for what a platform run holds on it by now. When that is another provider the lock is of no use, and the request is
// refused. The caller works on the compute answered here and does not choose again.
func (h *Handler) kamajiHoldCompute(ctx context.Context, resolve func() (*externalservice.ExternalService, error)) (*externalservice.ExternalService, func(), error) {
	first, err := resolve()
	if err != nil {
		return nil, nil, err
	}
	release, err := h.kamajiPlaceLock(ctx, first.ID)
	if err != nil {
		return nil, nil, err
	}
	compute, err := resolve()
	if err == nil && compute.ID != first.ID {
		err = errKamajiComputeMoved
	}
	if err != nil {
		release()
		return nil, nil, err
	}
	return compute, release, nil
}

// kamajiComputes are the project's Proxmox providers that may host the workers, in the order it was attached to them, at
// least one. The one that the Kubernetes provider names (config.cluster.proxmoxServiceId) is alone, unless another provider
// lists the Proxmox API address (pveApiUrl) and it does not. Else those that list the address, whatever is named: the same
// Proxmox cluster may be registered twice, and a project may have only the other registration. Else all, when none is named.
func (h *Handler) kamajiComputes(ctx context.Context, p *Project, d kamaji.ClusterDefaults) ([]*externalservice.ExternalService, error) {
	proxmox := func(id string) (*externalservice.ExternalService, error) { // nil when it is none, or gone
		es, err := h.esSvc.Get(ctx, id)
		if errors.Is(err, externalservice.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err // one that cannot be read is not one that is not there
		}
		if !es.IsProxmox() {
			return nil, nil
		}
		return es, nil
	}
	var named, all, at []*externalservice.ExternalService
	if d.ProxmoxServiceID != "" && slices.Contains(p.ServiceIDs(), d.ProxmoxServiceID) {
		es, err := proxmox(d.ProxmoxServiceID)
		if err != nil {
			return nil, err
		}
		if es != nil {
			named = append(named, es)
			if other, err := h.esSvc.KamajiAddressElsewhere(ctx, d, es); err != nil || other == nil {
				return named, err
			}
		}
	}
	for _, id := range p.ServiceIDs() {
		if slices.ContainsFunc(all, func(es *externalservice.ExternalService) bool { return es.ID == id }) {
			continue
		}
		es, err := proxmox(id)
		if err != nil {
			return nil, err
		}
		if es == nil {
			continue
		}
		all = append(all, es)
		if es.PVEAnswersAt(d.PVEAPIURL) {
			at = append(at, es)
		}
	}
	switch {
	case len(at) > 0:
		return at, nil
	case d.ProxmoxServiceID != "":
		all = named
	}
	if len(all) == 0 {
		return nil, errKamajiNoCompute
	}
	return all, nil
}

// kamajiComputeOf is the Proxmox provider that hosts an existing cluster's workers: the one recorded when it was made
// (kamaji.ClusterCSI). A cluster without a record (made before there was one) falls back to kamajiCompute.
func (h *Handler) kamajiComputeOf(ctx context.Context, p *Project, recorded string, d kamaji.ClusterDefaults) (*externalservice.ExternalService, error) {
	if recorded == "" {
		return h.kamajiCompute(ctx, p, d)
	}
	es, err := h.esSvc.Get(ctx, recorded)
	if errors.Is(err, externalservice.ErrNotFound) {
		return nil, httpx.NewError(http.StatusConflict, http.StatusConflict, "The cluster's workers are recorded on Proxmox provider "+recorded+", which is not registered any more")
	}
	if err != nil {
		return nil, err
	}
	if !es.IsProxmox() {
		return nil, httpx.NewError(http.StatusConflict, http.StatusConflict, "The cluster's workers are recorded on "+es.Name+", which is not a Proxmox provider")
	}
	return es, nil
}

// kamajiRecorded reads the Proxmox provider recorded at the create of a cluster, "" when there is no record. A record that
// cannot be read is an error: taken for none, the change would go to whatever provider the project has.
func kamajiRecorded(ctx context.Context, ks *kamaji.Service, clusterID string) (string, error) {
	info, err := ks.ClusterCSI(ctx, clusterID)
	if err != nil {
		return "", clusterErr(err)
	}
	return info.ComputeServiceID, nil
}

// kamajiGroupFlavor is the flavor a group may use: an active one, or the retired one it already runs, so that retiring a
// flavor does not freeze the clusters on it. Like the allowlist in SET_NODE_GROUPS, this holds only for that group.
func (h *Handler) kamajiGroupFlavor(ctx context.Context, ng *kamaji.NodeGroup, prev []kamaji.NodeGroup) (*pveflavor.Flavor, error) {
	running := slices.ContainsFunc(prev, func(p kamaji.NodeGroup) bool { return p.Name == ng.Name && p.FlavorID == ng.FlavorID })
	if running && h.pveFlavors != nil {
		if fl, err := h.pveFlavors.Get(ctx, ng.FlavorID); err != nil {
			return nil, err
		} else if fl != nil {
			return fl, nil
		}
	}
	fl, herr := h.pveFlavorOf(ctx, ng.FlavorID)
	if herr != nil {
		return nil, herr
	}
	return fl, nil
}

// kamajiRootGiB is the root disk of a group that names none: the size the group of that name already runs, else def.
// A node group edit that leaves the field out must not change the machine spec, or every worker of the group is
// replaced.
func kamajiRootGiB(name string, prev []kamaji.NodeGroup, def int) int {
	for _, p := range prev {
		if p.Name == name && p.RootVolumeGiB > 0 {
			return p.RootVolumeGiB
		}
	}
	return def
}

// kamajiHydrateGroups fills what the client does not choose: VM size and tags from the flavor. Run on
// create and on every node group change, because the values carry them. prev is what the cluster runs now.
func (h *Handler) kamajiHydrateGroups(ctx context.Context, compute *externalservice.ExternalService, d kamaji.ClusterDefaults, clusterID string, groups, prev []kamaji.NodeGroup) error {
	total := 0
	profile := compute.PVEDefaultStorageProfile()
	for i := range groups {
		ng := &groups[i]
		fl, err := h.kamajiGroupFlavor(ctx, ng, prev)
		if err != nil {
			return err
		}
		// ponytail: GPU workers need hostpci in the machine template, which CAPMOX has no field for.
		if fl.GPUCount > 0 {
			return httpx.BadRequest(fmt.Sprintf("node group %q: GPU flavors are not available for node groups yet", ng.Name))
		}
		ng.Cores, ng.MemoryMiB = fl.VCPUs, fl.RAMMb
		if ng.RootVolumeGiB == 0 {
			ng.RootVolumeGiB = kamajiRootGiB(ng.Name, prev, max(d.RootVolumeGiB, fl.DiskGb))
		}
		tags := []string{pve.TagManaged, pve.FlavorTag(fl.Slug), "pc-k8s-" + clusterID}
		p := fl.StorageProfile
		if p == "" {
			p = profile
		}
		if p != "" {
			tags = append(tags, pve.ProfileTag(p))
		}
		ng.Tags = tags
		// No more of one group than refuses the request: a sum of what the client sent could wrap to a number that passes,
		// here and in the quota.
		total += min(ng.Most(), kamajiMaxWorkers+1)
	}
	if total > kamajiMaxWorkers {
		if slices.ContainsFunc(groups, autoscales) {
			return httpx.BadRequest(fmt.Sprintf("A cluster holds at most %d workers, with each autoscaled group counted at its maximum", kamajiMaxWorkers))
		}
		return httpx.BadRequest(fmt.Sprintf("A cluster holds at most %d workers", kamajiMaxWorkers))
	}
	return nil
}

// kamajiEnforceQuota gates workers like servers: they land in the project's pool and count once synced. Workers on a
// shared pool are not the project's. clusterID is "" at a create, which asks for all of groups.
//
// An edit asks for the new groups less the workers the cluster holds, and those are the ones the usage counts: its
// worker rows, from the same read as the usage. prev (the row's `replicas`, the Machines that exist) is more than the
// rows after a scale-down (the row is up to 15 minutes old) and after a scale-up (the Machines exist, their VMs not
// yet), and subtracting it alone let the next edit pass the limit. So while a scale-up is cloning, the workers with no
// row yet are asked for again, and only an edit to no more workers than have a row, and no more than prev holds, asks
// for nothing by these two.
//
// prev stays as the least an edit asks for: a row older than a scale-up holds fewer replicas than the cluster has
// worker rows, and an edit then asks for the new groups less prev, as it did before. A worker row is known by its name
// and by what it lacks, the portal's creation stamp (kamajiWorkerRows); a tenant can give the name to a server of its
// own. One the portal created is told by its stamp and makes no room. One with no stamp on its row is taken for a
// worker, and makes the room the old difference alone gave: with a fresh row none, with a stale row that of the
// workers that are gone.
//
// The workers of a node group that neither the row nor the edit names are told by their MachineDeployment (ks, read
// now). While it stands they stay after the edit: a group removed before, whose object the portal could not delete,
// keeps them. They are no worker rows of the cluster here and make no room. Once it is being deleted or gone they
// leave and count like the cluster's own: after one group took the place of another, an edit that changes nothing
// passes while the old workers go and the new ones are no servers yet. A group the edit removes is named by the row,
// and its workers leave with the edit's delete of its object, which runs after this check. Where that delete fails (a
// 403 from an older ClusterRole) they stay, and a swap of them for workers of another group can leave the project
// over its limit: the swap stays allowed.
//
// The rows and prev both hold workers that are leaving: the one more of a rolling replacement, the old workers of a
// group next to the new ones while it moves to another Proxmox node, the workers of a scale-down that are not gone
// yet. They made room: during a replacement an edit to one more worker asked for nothing, and the project ended one
// worker over its limit. kept is the groups at the count their values hold (the row's `count`). An edit that asks for
// nothing by the rows and prev, and still holds more than kept, asks for that difference, and the worker rows over
// kept are taken out of the usage, since they leave: the edit is counted as what the project holds once it has
// settled (the usage less the cluster's worker rows, plus the new groups), each of the cluster's workers once. The
// workers another cluster of the project is replacing stay in the usage, as for any create. An edit to no more than
// kept, than the rows and than prev asks for nothing, over a limit too.
//
// The check by the rows and prev runs first, as it was, so what it refuses keeps its answer. The keys it asked nothing
// for are checked after it.
//
// The workers another cluster of the project on this provider has asked for and no worker row holds yet count in the
// usage for every create and edit: a worker the values ask for is a request before Cluster API clones it and the sync
// writes its row. What a sibling asks for is its live values' node groups at the sizes they carry; what it has
// recorded is its worker rows (kamajiWorkerRows), and the gap is max(0, desired less recorded) per key. A cluster of
// another project, or in another pool of the project, is no sibling (kamajiSiblingGap). A create and an edit hold
// kamajiPlaceLock from this check to the Application that records the request, so the next check reads what the one
// before it asked for. When the values cannot be read, the request fails closed like a failed usage read; with no
// worker key limited the values are not read.
//
// A group that autoscales counts at the most it may have, here, on the row (nodeGroupsWanted) and in a sibling's values:
// its maximum, or what runs while that is more, since a lowered maximum removes nothing (kamaji.GroupPlacement.Most).
// Once the cluster holds such a group, a key the edit does not raise over kept asks for nothing: the room up to the
// maximum was granted when it was set, and is held against everything else of the project since (kamajiReserve). Without
// that an edit that changes nothing would ask again for every worker the autoscaler has not made. A key it does raise
// asks for the new maximum less the worker rows, and at least for the raise (prev is kept there). With the new groups goes
// what the MachineDeployments still allow by limits that an earlier edit has lowered (kamajiUnapplied). That needs kept to be
// what the cluster holds now, so for such a cluster it is read from the live values, under the place lock: the row was
// read before the lock, and a sync that began before the last edit may write older bounds back to it. Those groups count
// at the size the values carry (kamajiValueGroups): a flavor the operator changed since is written with this edit, and the
// edit asks for the difference.
//
// What runs above the maximum of a request is only known once its shares are placed. Where they come out larger than
// asked for, this check runs a second time with them (kamajiPlacer.edit).
//
// clusters are the provider's, as kamajiQuotaClusters read them under the place lock.
func (h *Handler) kamajiEnforceQuota(ctx context.Context, proj *Project, compute *externalservice.ExternalService, d kamaji.ClusterDefaults, ks *kamaji.Service, clusters []kamaji.ClusterValues, clusterID string, groups, prev, kept []kamaji.NodeGroup) error {
	if d.Shared != nil {
		return nil
	}
	limits := pveQuotaLimits(proj, compute)
	var cluster kamaji.ClusterValues // the one that is edited
	if i := slices.IndexFunc(clusters, func(c kamaji.ClusterValues) bool { return c.ID == clusterID }); i >= 0 {
		cluster = clusters[i]
		if now := kamajiValueGroups(cluster.Values); cluster.Live != nil || slices.ContainsFunc(slices.Concat(now, kept), autoscales) {
			kept = now
		}
	}
	if slices.ContainsFunc(kept, autoscales) {
		prev = kept // the row's replicas are what the autoscaler had made at the last sync, and say nothing of the room held
	}
	// The catalog as it is: a group on a flavor retired since still holds that size, and hydrating has already vetted groups.
	flavor := func(id string) (*pveflavor.Flavor, error) { return h.pveFlavors.Get(ctx, id) }
	// siblings is what the project's other clusters have asked for and no worker row holds yet: those of this Kubernetes
	// provider by the values read above, and what those of its other Kubernetes providers on the same Proxmox may grow into.
	siblings := func(rows []cloud.CloudResource) (pveQuotaDemand, error) {
		if !kamajiWorkersLimited(limits) {
			return pveQuotaDemand{}, nil
		}
		elsewhere := slices.DeleteFunc(slices.Clone(rows), func(r cloud.CloudResource) bool {
			return r.Type == cloud.TypeKubernetesCluster && r.ServiceID == ks.ServiceID()
		})
		reserve, err := h.kamajiReserve(ctx, proj.ID, compute.ID, elsewhere)
		if err != nil {
			return reserve, errQuotaUsageUnavailable().WithCause(err)
		}
		return pveUsageWithGap(kamajiSiblingGap(proj, compute, clusters, rows, clusterID), reserve), nil
	}
	if clusterID == "" {
		want, err := kamajiWorkerDemand(groups, nil, d.RootVolumeGiB, flavor)
		if err != nil {
			return err
		}
		if !kamajiWorkersLimited(limits) {
			if herr := h.enforcePVEQuota(ctx, proj, compute, want); herr != nil {
				return herr
			}
			return nil
		}
		held, rows, err := h.pveHeldAndRows(ctx, proj.ID, compute.ID)
		if err != nil {
			return errQuotaUsageUnavailable()
		}
		gap, err := siblings(rows)
		if err != nil {
			return err
		}
		if herr := checkPVEQuota(limits, want, func() (pveQuotaDemand, error) {
			u, err := h.pveQuotaUsageOf(ctx, proj.ID, compute.ID, held, rows)
			return pveUsageWithGap(u, gap), err
		}, func() (int, error) { return 0, nil }); herr != nil {
			return herr
		}
		return nil
	}
	if len(limits) == 0 {
		return nil
	}
	rows, err := h.cloud.FindAllByProjectID(ctx, proj.ID)
	if err != nil {
		return errQuotaUsageUnavailable()
	}
	mds, err := ks.MachineDeployments(ctx, proj.ID, clusterID)
	if err != nil {
		return errQuotaUsageUnavailable()
	}
	byGroups, err := kamajiWorkerDemand(groups, prev, d.RootVolumeGiB, flavor)
	if err != nil {
		return err
	}
	named := map[string]bool{}
	for _, g := range slices.Concat(groups, prev) {
		named[g.Name] = true
	}
	total, err := kamajiWorkerDemand(groups, nil, d.RootVolumeGiB, flavor)
	if err != nil {
		return err
	}
	grow, err := kamajiWorkerDemand(groups, kept, d.RootVolumeGiB, flavor)
	if err != nil {
		return err
	}
	// What the edit asks for beside rows: want, and more where it asked for nothing by want. leaving are the worker rows
	// that more takes out of the usage, waiting is what the usage takes in for ArgoCD.
	asks := func(rows []cloud.CloudResource) (want, more, leaving, waiting pveQuotaDemand) {
		unapplied, left := kamajiUnapplied(cluster, groups, func(group, node string) pveQuotaDemand {
			return pveUsageOf(kamajiWorkerRows(rows, compute.ID, clusterID+"-"+group+"-"+node, func(string) bool { return false }), compute.ID)
		})
		for _, name := range left {
			delete(named, name) // its workers stay, whatever an older row says
		}
		own := pveUsageOf(kamajiWorkerRows(rows, compute.ID, clusterID, kamajiStaying(mds, named)), compute.ID)
		// Asked for with a key the edit raises alone: one that raises nothing passes, also over a limit.
		for _, key := range []struct{ grow, unapplied *int }{{&grow.Servers, &unapplied.Servers}, {&grow.VCPUs, &unapplied.VCPUs}, {&grow.RAMMb, &unapplied.RAMMb}, {&grow.DiskGb, &unapplied.DiskGb}} {
			if *key.grow <= 0 {
				*key.unapplied = 0
			}
		}
		all := pveUsageWithGap(total, unapplied)
		fromRows := pveQuotaDemand{Servers: all.Servers - own.Servers, VCPUs: all.VCPUs - own.VCPUs, RAMMb: all.RAMMb - own.RAMMb, DiskGb: all.DiskGb - own.DiskGb}
		want.Servers = max(byGroups.Servers, fromRows.Servers)
		want.VCPUs = max(byGroups.VCPUs, fromRows.VCPUs)
		want.RAMMb = max(byGroups.RAMMb, fromRows.RAMMb)
		want.DiskGb = max(byGroups.DiskGb, fromRows.DiskGb)
		if slices.ContainsFunc(kept, autoscales) {
			if grow.Servers <= 0 {
				want.Servers = 0
			}
			if grow.VCPUs <= 0 {
				want.VCPUs = 0
			}
			if grow.RAMMb <= 0 {
				want.RAMMb = 0
			}
			if grow.DiskGb <= 0 {
				want.DiskGb = 0
			}
		}
		// What ArgoCD has not applied yet is said to be in use, not to be requested by this edit.
		inUse := func(want *int, grow, unapplied int) int {
			n := max(0, min(*want-grow, unapplied))
			*want -= n
			return n
		}
		waiting = pveQuotaDemand{Servers: inUse(&want.Servers, grow.Servers, unapplied.Servers), VCPUs: inUse(&want.VCPUs, grow.VCPUs, unapplied.VCPUs),
			RAMMb: inUse(&want.RAMMb, grow.RAMMb, unapplied.RAMMb), DiskGb: inUse(&want.DiskGb, grow.DiskGb, unapplied.DiskGb)}
		// Per key that asked for nothing. fromRows is the new groups less the worker rows, grow the new groups less kept:
		// their difference is the worker rows over kept.
		ask := func(more, leaving *int, want, fromRows, grow int) {
			if want <= 0 && grow > 0 {
				*more, *leaving = grow, grow-fromRows
			}
		}
		ask(&more.Servers, &leaving.Servers, want.Servers, fromRows.Servers, grow.Servers)
		ask(&more.VCPUs, &leaving.VCPUs, want.VCPUs, fromRows.VCPUs, grow.VCPUs)
		ask(&more.RAMMb, &leaving.RAMMb, want.RAMMb, fromRows.RAMMb, grow.RAMMb)
		ask(&more.DiskGb, &leaving.DiskGb, want.DiskGb, fromRows.DiskGb, grow.DiskGb)
		return want, more, leaving, waiting
	}
	// An edit that asks for nothing under a limit passes without the usage, so also while that cannot be read. For any
	// other the rows are read again, after the reservations (pveHeldAndRows).
	if want, more, _, _ := asks(rows); !pveQuotaAsks(limits, want) && !pveQuotaAsks(limits, more) {
		return nil
	}
	held, rows, err := h.pveHeldAndRows(ctx, proj.ID, compute.ID)
	if err != nil {
		return errQuotaUsageUnavailable()
	}
	gap, err := siblings(rows)
	if err != nil {
		return err
	}
	want, more, leaving, waiting := asks(rows)
	u, err := h.pveQuotaUsageOf(ctx, proj.ID, compute.ID, held, rows)
	if err != nil {
		return errQuotaUsageUnavailable()
	}
	u = pveUsageWithGap(pveUsageWithGap(u, gap), waiting)
	noFloating := func() (int, error) { return 0, nil }
	if herr := checkPVEQuota(limits, want, func() (pveQuotaDemand, error) { return u, nil }, noFloating); herr != nil {
		return herr
	}
	u.Servers, u.VCPUs, u.RAMMb, u.DiskGb = u.Servers-leaving.Servers, u.VCPUs-leaving.VCPUs, u.RAMMb-leaving.RAMMb, u.DiskGb-leaving.DiskGb
	if herr := checkPVEQuota(limits, more, func() (pveQuotaDemand, error) { return u, nil }, noFloating); herr != nil {
		return herr
	}
	return nil
}

// kamajiQuotaClusters are the clusters of the whole provider with their live values and sizes, for kamajiEnforceQuota. They
// are read only when a worker key is limited, and once per check of an edit, under the place lock.
func kamajiQuotaClusters(ctx context.Context, ks *kamaji.Service, limits map[string]any) ([]kamaji.ClusterValues, error) {
	if !kamajiWorkersLimited(limits) {
		return nil, nil
	}
	clusters, err := ks.ListClusterValues(ctx)
	if err == nil {
		err = ks.ReadLive(ctx, clusters)
	}
	if err != nil {
		return nil, errQuotaUsageUnavailable().WithCause(err)
	}
	return clusters, nil
}

// kamajiWorkersLimited reports whether limits holds a key the workers count against (servers, vcpus, ramMb, diskGb).
func kamajiWorkersLimited(limits map[string]any) bool {
	for _, key := range []string{"servers", "vcpus", "ramMb", "diskGb"} {
		if _, ok := limits[key]; ok {
			return true
		}
	}
	return false
}

// pveUsageWithGap adds the workers sibling clusters have asked for and no worker row holds yet to the usage.
func pveUsageWithGap(u, gap pveQuotaDemand) pveQuotaDemand {
	u.VCPUs, u.RAMMb, u.Servers, u.DiskGb = u.VCPUs+gap.VCPUs, u.RAMMb+gap.RAMMb, u.Servers+gap.Servers, u.DiskGb+gap.DiskGb
	return u
}

// kamajiSiblingGap is what the project's other clusters on this provider have asked for and no worker row holds
// yet: per key, max(0, what a cluster may have (kamajiClusterDemand) less its worker rows). self is the cluster being
// changed ("" at a create), and is not a sibling: its own request is what the caller checks. A cluster of another project, or
// on another Proxmox provider of the project, is no sibling. The pool tells the first alone: a project's pool has one name
// on every Proxmox. The second has its worker rows there and none here; while it has none at all it counts here too.
// clusters are the live values of every cluster of the Kubernetes provider (ListClusterValues, ReadLive).
func kamajiSiblingGap(proj *Project, compute *externalservice.ExternalService, clusters []kamaji.ClusterValues, rows []cloud.CloudResource, self string) pveQuotaDemand {
	var gap pveQuotaDemand
	pool := compute.PoolFor(proj.ID)
	for _, c := range clusters {
		if c.ID == self || digAnyStr(c.Values, "proxmox", "pool") != pool {
			continue
		}
		desired := kamajiClusterDemand(c)
		workers := kamajiWorkerRows(rows, compute.ID, c.ID, func(string) bool { return false })
		if len(workers) == 0 && slices.ContainsFunc(rows, func(r cloud.CloudResource) bool {
			return r.ServiceID != compute.ID && len(kamajiWorkerRows([]cloud.CloudResource{r}, r.ServiceID, c.ID, func(string) bool { return false })) > 0
		}) {
			continue
		}
		recorded := pveUsageOf(workers, compute.ID)
		gap = pveUsageWithGap(gap, pveMissing(desired, recorded))
	}
	return gap
}

// pveMissing is what desired holds more than recorded, per worker key and never below 0.
func pveMissing(desired, recorded pveQuotaDemand) pveQuotaDemand {
	return pveQuotaDemand{Servers: max(0, desired.Servers-recorded.Servers), VCPUs: max(0, desired.VCPUs-recorded.VCPUs),
		RAMMb: max(0, desired.RAMMb-recorded.RAMMb), DiskGb: max(0, desired.DiskGb-recorded.DiskGb)}
}

// kamajiReserve is the room the project's clusters with a node group that autoscales may still grow into on the Proxmox
// provider svcID: per cluster, its groups at the most they may have less its worker rows. Everything of the project that
// is not a cluster counts it as used, or it could take the room the autoscaler was promised when the maximum was set; a
// cluster's own check reads its siblings' values instead (kamajiSiblingGap). A cluster without such a group reserves
// nothing, unless its MachineDeployments still allow more than its values: a lower maximum, a fixed size and a removed
// group give their room back once ArgoCD has applied them. It is read off the clusters' live values, at the sizes they
// carry: a row can be older than the last edit, and a flavor can be gone from the catalog while machines of it are made.
// The management cluster of a provider where no group was ever set to autoscale is not asked (kamajiMarkScaled).
// A management cluster that does not answer leaves the rows, so that a volume can be made or a server resized while it is
// away.
func (h *Handler) kamajiReserve(ctx context.Context, projectID, svcID string, rows []cloud.CloudResource) (pveQuotaDemand, error) {
	var out pveQuotaDemand
	growing, err := h.kamajiMayGrow(ctx, rows)
	if err != nil {
		return out, err
	}
	live := map[string]map[string]kamaji.ClusterValues{} // Kubernetes provider → cluster; nil when not read
	for i := range growing {
		groups := nodeGroupsWanted(&growing[i])
		es, err := h.esSvc.Get(ctx, growing[i].ServiceID)
		if errors.Is(err, externalservice.ErrNotFound) {
			continue // the provider is gone, and its autoscalers with it
		}
		if err != nil {
			return out, err
		}
		d := es.KamajiConfig().Defaults
		if d.ProxmoxServiceID != svcID {
			proj, err := h.svc.GetProjectByID(ctx, projectID)
			if err != nil {
				return out, err
			}
			// Not the cluster's record: that is a read of its management cluster for each one. Where nothing names the
			// provider the first one counts, so that a server can be made while the operator has not chosen.
			computes, err := h.kamajiComputes(ctx, proj, d)
			if err != nil && !errors.Is(err, errKamajiNoCompute) {
				return out, err
			}
			if err != nil || computes[0].ID != svcID {
				continue
			}
		}
		if _, read := live[es.ID]; !read {
			live[es.ID] = h.kamajiValuesByID(ctx, es)
		}
		cluster := live[es.ID][growing[i].ExternalID]
		most := kamajiClusterDemand(cluster)
		if live[es.ID] == nil && !slices.ContainsFunc(groups, autoscales) ||
			live[es.ID] != nil && !kamaji.Autoscales(cluster.Values) && pveMissing(most, kamajiWorkerValuesDemand(cluster.Values)) == (pveQuotaDemand{}) {
			continue
		}
		if live[es.ID] == nil {
			if most, err = kamajiWorkerDemand(groups, nil, d.RootVolumeGiB, func(id string) (*pveflavor.Flavor, error) { return h.pveFlavors.Get(ctx, id) }); err != nil {
				return out, err
			}
		}
		workers := kamajiWorkerRows(rows, svcID, growing[i].ExternalID, func(string) bool { return false })
		out = pveUsageWithGap(out, pveMissing(most, pveUsageOf(workers, svcID)))
	}
	return out, nil
}

// kamajiMayGrow are the clusters of rows whose room to grow a quota check looks at: those on a Kubernetes provider where a
// group was ever set to autoscale, or whose own row says so.
func (h *Handler) kamajiMayGrow(ctx context.Context, rows []cloud.CloudResource) ([]cloud.CloudResource, error) {
	rows = slices.DeleteFunc(slices.Clone(rows), func(r cloud.CloudResource) bool { return r.Type != cloud.TypeKubernetesCluster })
	if len(rows) == 0 {
		return nil, nil
	}
	scaled, err := h.kamajiEverScaled(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(r cloud.CloudResource) bool {
		return !scaled[r.ServiceID] && !slices.ContainsFunc(nodeGroupsWanted(&r), autoscales)
	}), nil
}

// kamajiQuotaReads reports whether a quota check of a server of the project on es reads a management cluster (kamajiReserve).
func (h *Handler) kamajiQuotaReads(ctx context.Context, proj *Project, es *externalservice.ExternalService) (bool, error) {
	if !kamajiWorkersLimited(pveQuotaLimits(proj, es)) {
		return false, nil
	}
	rows, err := h.cloud.FindByProjectAndType(ctx, proj.ID, cloud.TypeKubernetesCluster)
	if err != nil {
		return false, err
	}
	growing, err := h.kamajiMayGrow(ctx, rows)
	return len(growing) > 0, err
}

// kamajiValuesByID is a Kubernetes provider's clusters by id with their live values and sizes, nil when they cannot be
// read. A cluster that is being deleted is not in it.
func (h *Handler) kamajiValuesByID(ctx context.Context, es *externalservice.ExternalService) map[string]kamaji.ClusterValues {
	if h.kamajiFor == nil {
		return nil
	}
	clusters, err := h.kamajiLiveClusters(ctx, es)
	if err != nil {
		slog.Warn("kamaji: clusters not read, the room they may grow into is taken from their rows", "service", es.ID, "err", err)
		return nil
	}
	out := map[string]kamaji.ClusterValues{}
	for _, c := range clusters {
		out[c.ID] = c
	}
	return out
}

// kamajiValueGroups are the node groups of live chart values at the size the values carry, which is what the machines are
// made from. The catalog may say another size for the same flavor by now.
func kamajiValueGroups(values map[string]any) []kamaji.NodeGroup {
	out := nodeGroupsOf(kamaji.NodeGroupsFromValues(values), false)
	for i, g := range kamaji.GroupPlacements(values) {
		out[i].Cores, out[i].MemoryMiB, out[i].RootVolumeGiB = g.Cores, g.MemoryMiB, g.DiskGiB
	}
	return out
}

// kamajiWorkerValuesDemand is what a cluster's live chart values ask Proxmox for: its node groups at the size the
// values carry (what the chart renders machines from), one that autoscales at the most it may have.
func kamajiWorkerValuesDemand(values map[string]any) pveQuotaDemand {
	var out pveQuotaDemand
	for _, g := range kamaji.GroupPlacements(values) {
		n := g.Most()
		out.Servers += n
		out.VCPUs += n * g.Cores
		out.RAMMb += n * g.MemoryMiB
		out.DiskGb += n * g.DiskGiB
	}
	return out
}

// kamajiDeployedMost is how many machines the MachineDeployments of a cluster's group allow now, 0 for a cluster that
// never had an autoscaler. The nodes the group's image names and the ones it leaves are not added up: while a group moves,
// its new machines stand for the old ones.
func kamajiDeployedMost(c kamaji.ClusterValues, g kamaji.GroupPlacement) int {
	named, left := 0, 0
	for node, n := range c.Live[g.Name] {
		if slices.Contains(g.Nodes(), node) {
			named += n
		} else {
			left += n
		}
	}
	return max(named, left)
}

// kamajiClusterDemand is the most a cluster may have: per group and key what its values ask for (kamajiWorkerValuesDemand),
// or what its MachineDeployments still allow where that is more (ReadLive). The autoscaler goes by those until ArgoCD has
// applied the values.
func kamajiClusterDemand(c kamaji.ClusterValues) pveQuotaDemand {
	var out pveQuotaDemand
	for _, g := range c.Groups() {
		asked, live, size := g.Most(), kamajiDeployedMost(c, g), kamajiLiveSize(c, g)
		out.Servers += max(asked, live)
		out.VCPUs += max(asked*g.Cores, live*size.Cores)
		out.RAMMb += max(asked*g.MemoryMiB, live*size.MemoryMiB)
		out.DiskGb += max(asked*g.DiskGiB, live*size.DiskGiB)
	}
	return out
}

// kamajiLiveSize is the size of the machines a group's MachineDeployments make now, the one of the values where they do
// not say.
func kamajiLiveSize(c kamaji.ClusterValues, g kamaji.GroupPlacement) kamaji.MachineSize {
	s := c.LiveSize[g.Name]
	return kamaji.MachineSize{Cores: cmp.Or(s.Cores, g.Cores), MemoryMiB: cmp.Or(s.MemoryMiB, g.MemoryMiB), DiskGiB: cmp.Or(s.DiskGiB, g.DiskGiB)}
}

// kamajiUnapplied is, per key, what the MachineDeployments of a cluster still allow beyond next, the groups an edit asks
// for: what this edit or an earlier one takes back, in number or in size, until ArgoCD has applied it. An edit asks for it
// with its groups, or it would hand the same room to another one. Machines that run are no exception: the edit takes the
// cluster's worker rows off the sum, and a machine without a row is counted nowhere else. A group this edit removes gives
// its own room back, since its objects are deleted right after. left are the groups that left the values before: their
// workers stay in the usage, so theirs is what they may have beyond those (workers).
func kamajiUnapplied(c kamaji.ClusterValues, next []kamaji.NodeGroup, workers func(group, node string) pveQuotaDemand) (out pveQuotaDemand, left []string) {
	times := func(n int, s kamaji.MachineSize) pveQuotaDemand {
		return pveQuotaDemand{Servers: n, VCPUs: n * s.Cores, RAMMb: n * s.MemoryMiB, DiskGb: n * s.DiskGiB}
	}
	inValues := len(kamaji.GroupPlacements(c.Values)) // Groups has them first
	for i, g := range c.Groups() {
		counted, stays := times(g.Most(), kamaji.MachineSize{Cores: g.Cores, MemoryMiB: g.MemoryMiB, DiskGiB: g.DiskGiB}), i < inValues
		for _, n := range next {
			if n.Name == g.Name {
				counted, stays = times(n.Most(), kamaji.MachineSize{Cores: n.Cores, MemoryMiB: n.MemoryMiB, DiskGiB: n.RootVolumeGiB}), true
			}
		}
		if !stays {
			left = append(left, g.Name)
			for node := range c.Live[g.Name] {
				counted = pveUsageWithGap(counted, workers(g.Name, node))
			}
		}
		out = pveUsageWithGap(out, pveMissing(times(kamajiDeployedMost(c, g), kamajiLiveSize(c, g)), counted))
	}
	return out, left
}

// kamajiWorkerRows are the rows the usage counts for a cluster's workers: the SERVER rows named after the cluster's id
// (<cluster id>-<group>-<node>-<hash>) that the portal did not create, and each one's root disk, which is a VOLUME row
// of its own tied to the server by vmid. A SERVER row adds its disk to the usage only while no disk of the server has a
// row (pveUsageOf); a worker's other disks are not what a
// node group asks for. The row keeps no tag of the VM, so the cluster's own tag cannot be asked here: Cluster API
// clones a worker off the node template, which carries no creation stamp, while every server the portal creates does.
// A server for which staying is true is left out.
func kamajiWorkerRows(rows []cloud.CloudResource, svcID, clusterID string, staying func(name string) bool) []cloud.CloudResource {
	var out []cloud.CloudResource
	vmids := map[string]bool{}
	for _, r := range rows {
		srv, _ := r.Data["server"].(map[string]any)
		name := strAny(srv["name"])
		if r.Type == cloud.TypeServer && r.ServiceID == svcID && strings.HasPrefix(name, clusterID+"-") && !pve.PortalCreated(r.Data) && !staying(name) {
			vmids[r.ExternalID] = true
			out = append(out, r)
		}
	}
	for _, r := range rows {
		vol, _ := r.Data["volume"].(map[string]any)
		if r.Type == cloud.TypeVolume && r.ServiceID == svcID && vol["bootable"] == true && vmids[strconv.Itoa(intAny(vol["vmid"]))] {
			out = append(out, r)
		}
	}
	return out
}

// kamajiStaying reports the workers whose MachineDeployment stands for a node group that named does not hold: they
// stay after the edit (kamajiEnforceQuota). A worker is named after its object, <object>-…; of two objects whose
// names start the worker's, the longer is its own.
func kamajiStaying(mds []kamaji.MachineDeployment, named map[string]bool) func(name string) bool {
	return func(name string) bool {
		var of *kamaji.MachineDeployment
		for i := range mds {
			if strings.HasPrefix(name, mds[i].Name+"-") && (of == nil || len(mds[i].Name) > len(of.Name)) {
				of = &mds[i]
			}
		}
		return of != nil && !of.Deleting && !named[of.NodeGroup]
	}
}

// KamajiCheckNodeGroups vets a node group edit: flavors and sizes against what the cluster's row says it runs, the
// quota against its worker rows and its MachineDeployments too (kamajiEnforceQuota). What the edit adds is held until
// release, never nil, is called: once the values are written, or the edit is refused.
func (h *Handler) KamajiCheckNodeGroups(ctx context.Context, proj *Project, compute *externalservice.ExternalService, d kamaji.ClusterDefaults, ks *kamaji.Service, cr *cloud.CloudResource, groups []kamaji.NodeGroup) (release func(), err error) {
	if err := h.kamajiHydrateGroups(ctx, compute, d, cr.ExternalID, groups, nodeGroupsFromCache(cr)); err != nil {
		return func() {}, err
	}
	return h.kamajiHoldQuota(ctx, proj, compute, d, ks, cr, groups)
}

// kamajiHoldQuota is kamajiEnforceQuota for an edit, or for a new cluster (a cr without an id), with what it adds to the
// cluster's live values held against the rest of the project from the check on, as a server create holds its own
// (reservePVEServer): a server created between the check and the write of the values would take the same room. From the
// write on the values hold it (kamajiReserve), which finds a new cluster by its row.
func (h *Handler) kamajiHoldQuota(ctx context.Context, proj *Project, compute *externalservice.ExternalService, d kamaji.ClusterDefaults, ks *kamaji.Service, cr *cloud.CloudResource, groups []kamaji.NodeGroup) (release func(), err error) {
	release = func() {}
	if d.Shared != nil {
		return release, nil
	}
	limits := pveQuotaLimits(proj, compute)
	clusters, err := kamajiQuotaClusters(ctx, ks, limits)
	if err != nil {
		return release, err
	}
	check := func(ctx context.Context) error {
		return h.kamajiEnforceQuota(ctx, proj, compute, d, ks, clusters, cr.ExternalID, groups, nodeGroupsFromCache(cr), nodeGroupsWanted(cr))
	}
	if !kamajiWorkersLimited(limits) {
		return release, check(ctx)
	}
	flavor := func(id string) (*pveflavor.Flavor, error) { return h.pveFlavors.Get(ctx, id) }
	asked, err := kamajiWorkerDemand(groups, nil, d.RootVolumeGiB, flavor)
	if err != nil {
		return release, err
	}
	now, err := kamajiWorkerDemand(nodeGroupsWanted(cr), nil, d.RootVolumeGiB, flavor)
	if err != nil {
		return release, err
	}
	if i := slices.IndexFunc(clusters, func(c kamaji.ClusterValues) bool { return c.ID == cr.ExternalID }); i >= 0 {
		now = kamajiWorkerValuesDemand(clusters[i].Values)
	}
	more := pveMissing(asked, now)
	if !pveQuotaAsks(limits, more) {
		return release, check(ctx)
	}
	var checked error
	_, held, herr := h.holdPVEQuota(ctx, proj, compute, more, "", 0, "", func(ctx context.Context) *httpx.HTTPError {
		if checked = check(ctx); checked == nil {
			return nil
		}
		return errQuotaUsageUnavailable()
	})
	switch {
	case checked != nil:
		return release, checked
	case herr != nil:
		return release, herr
	}
	return held, nil
}

// kamajiWorkerDemand is what groups add on top of prev, one that autoscales at its maximum. A group that carries its size
// counts at that, any other at its flavor's. A flavor deleted from the
// catalog (nil) has no known size, so its workers count as nothing: moving off one asks for the whole new size while the
// old workers still hold theirs.
func kamajiWorkerDemand(groups, prev []kamaji.NodeGroup, rootGiB int, flavor func(string) (*pveflavor.Flavor, error)) (pveQuotaDemand, error) {
	var want pveQuotaDemand
	add := func(gs []kamaji.NodeGroup, sign int) error {
		for _, ng := range gs {
			fl := &pveflavor.Flavor{VCPUs: ng.Cores, RAMMb: ng.MemoryMiB}
			if ng.Cores == 0 || ng.MemoryMiB == 0 || ng.RootVolumeGiB == 0 {
				var err error
				if fl, err = flavor(ng.FlavorID); err != nil {
					return err
				}
				if fl == nil {
					continue
				}
			}
			disk := ng.RootVolumeGiB
			if disk == 0 {
				disk = max(rootGiB, fl.DiskGb)
			}
			n := sign * ng.Most()
			want.Servers += n
			want.VCPUs += n * fl.VCPUs
			want.RAMMb += n * fl.RAMMb
			want.DiskGb += n * disk
		}
		return nil
	}
	if err := add(groups, 1); err != nil {
		return want, err
	}
	return want, add(prev, -1)
}

// kamajiNetwork resolves the customer's pick to the vnet row of this project.
func (h *Handler) kamajiNetwork(ctx context.Context, proj *Project, compute *externalservice.ExternalService, netID string) (vnet, zone string, err error) {
	if netID == "" {
		return "", "", httpx.BadRequest("Select one of this project's networks for the worker nodes")
	}
	cr, err := h.cloud.FindByServiceIDAndExternalID(ctx, compute.ID, netID)
	if err != nil || cr == nil {
		cr, err = h.cloud.FindByID(ctx, netID)
	}
	if err != nil || cr == nil || cr.ProjectID != proj.ID || cr.Type != cloud.TypeNetwork {
		return "", "", httpx.BadRequest("Select one of this project's networks for the worker nodes")
	}
	if herr := h.otherLocationErr(ctx, proj, compute, cr); herr != nil {
		return "", "", herr
	}
	n, _ := cr.Data["network"].(map[string]any)
	return strAny(n["vnet"]), strAny(n["zone"]), nil
}

// kamajiAdmitCluster fills in the node groups of a cluster about to be made and checks the project's quota for them. What
// they ask for is held until release, never nil, is called.
func (h *Handler) kamajiAdmitCluster(ctx context.Context, proj *Project, compute *externalservice.ExternalService, ks *kamaji.Service, spec *kamaji.ClusterSpec) (release func(), err error) {
	d := ks.Config().Defaults
	if err := h.kamajiHydrateGroups(ctx, compute, d, spec.ID, spec.NodeGroups, nil); err != nil {
		return func() {}, err
	}
	return h.kamajiHoldQuota(ctx, proj, compute, d, ks, &cloud.CloudResource{}, spec.NodeGroups)
}

// kamajiProvisionCluster resolves the cluster's infrastructure on compute and the secrets it runs under. What it took
// (addresses, tokens, dataset) is released again when it fails, and by KamajiReleaseCluster after a delete.
func (h *Handler) kamajiProvisionCluster(ctx context.Context, proj *Project, compute *externalservice.ExternalService, ks *kamaji.Service, spec *kamaji.ClusterSpec) (sec kamaji.ClusterSecrets, err error) {
	d := ks.Config().Defaults
	sec.ComputeServiceID = compute.ID
	ps, err := h.pveFor(compute)
	if err != nil {
		return sec, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox client not ready")
	}
	if h.publicIPs == nil {
		return sec, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "IP allocation service not configured")
	}

	nas, err := h.kamajiNAS(ctx, proj, d)
	if err != nil {
		return sec, err
	}
	storage, classes := kamajiStorage(compute, d, spec, nas != nil)
	if storage == "" {
		return sec, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "The Proxmox provider has no storage profile for boot disks")
	}
	// Where each group's workers go, by what is free on the nodes that hold the image. Before anything is reserved
	// or minted: a cluster that does not fit leaves nothing behind.
	if kamaji.ChartHasPlacement(ks.Config().ChartVersion) {
		if perr := kamajiPlaceCreate(d, spec, func() (*kamajiCapacity, *httpx.HTTPError) {
			return h.kamajiSnapshot(ctx, ks, compute, storage)
		}, func() (bool, error) {
			bridge := ""
			if d.Shared != nil {
				bridge = d.Shared.Bridge
			} else if bridge, _, _ = h.kamajiNetwork(ctx, proj, compute, spec.NetworkID); bridge == "" {
				return false, nil // refused below
			}
			return h.kamajiOneNode(ctx, compute, bridge)
		}); perr != nil {
			return sec, perr
		}
	}
	gatewayCSI, err := h.kamajiGatewayCSI(ks.Config(), compute)
	if err != nil {
		return sec, err
	}
	gatewayCSI = gatewayCSI && len(classes) > 0 // no class: the chart would run no controller for the credential
	if !gatewayCSI && d.Shared == nil {
		slog.Info("kamaji: cluster made without block volumes", "cluster", spec.ID, "because",
			cmp.Or(h.blockVolumesOff(ks.Config().ChartVersion, false, compute).Message, "no storage profile can be a StorageClass of it"))
	}
	// The load balancer controller, in default mode, when every gate holds; otherwise the cluster is made as before
	// (MetalLB alone). Read before anything is reserved; minted after.
	lbGate := "the Kubernetes provider cannot be read"
	if k8s, kerr := h.esSvc.Get(ctx, ks.ServiceID()); kerr == nil && k8s != nil {
		lbGate = h.kamajiLBGate(ks.Config(), k8s, compute, proj)
	}
	classes = kamajiTenantClasses(gatewayCSI, d, classes)
	in := kamaji.ClusterInfra{Region: compute.PVERegion(), Storage: storage, StorageClasses: classes, CSIGateway: gatewayCSI}

	var pool externalservice.PVEPublicNetwork
	zone := ""
	if sw := d.Shared; sw != nil {
		in.Pool, in.Bridge, in.Gateway, in.Prefix = sw.Pool, sw.Bridge, sw.Gateway, sw.Prefix
		pool = externalservice.PVEPublicNetwork{ID: sw.Bridge, CIDR: fmt.Sprintf("%s/%d", sw.Gateway, sw.Prefix), Gateway: sw.Gateway, Ranges: []string{sw.First + "-" + sw.Last}}
	} else {
		in.Pool = compute.PoolFor(proj.ID)
		var vnet string
		if vnet, zone, err = h.kamajiNetwork(ctx, proj, compute, spec.NetworkID); err != nil {
			return sec, err
		}
		cidr, gateway, first, last, static, serr := ps.VnetStaticPool(ctx, vnet)
		if serr != nil {
			return sec, upstreamErr(computeBackend, serr)
		}
		if !static {
			return sec, httpx.BadRequest("Worker nodes need a network without DHCP (an EVPN or VLAN zone, or a simple zone without a DHCP server)")
		}
		_, ipnet, perr := net.ParseCIDR(cidr)
		if perr != nil {
			return sec, upstreamErr(computeBackend, perr)
		}
		ones, _ := ipnet.Mask.Size()
		in.Bridge, in.Gateway, in.Prefix = vnet, gateway, ones
		pool = externalservice.PVEPublicNetwork{ID: vnet, CIDR: cidr, Gateway: gateway, Ranges: []string{first + "-" + last}}
		if err = kamajiCheckBootISO(ctx, ps, compute.PVEBootISOStorage(), storage); err != nil {
			return sec, err
		}
	}

	// The marker goes first: nothing else records this cluster until CreateCluster, and a rollback can fail too.
	if err = ks.RecordCluster(ctx, proj.ID, spec.ID, compute.ID); err != nil {
		return sec, upstreamErr("Kubernetes backend", err)
	}
	defer func() {
		if err != nil {
			if rerr := ks.AbandonCluster(context.WithoutCancel(ctx), proj.ID, spec.ID, compute.ID); rerr != nil {
				slog.Warn("kamaji: release after a failed create, the sweep retries", "cluster", spec.ID, "err", rerr)
			}
		}
	}()
	addrs, err := h.publicIPs.Reserve(ctx, compute.ID, proj.ID, kamajiReservation(spec.ID), pool, kamajiWorkerAddrs+kamajiLBAddrs)
	if err != nil {
		return sec, err
	}
	in.Addresses = addrs[:kamajiWorkerAddrs]
	for _, ip := range addrs[kamajiWorkerAddrs:] {
		in.LBAddresses = append(in.LBAddresses, ip+"/32") // MetalLB takes no bare address
	}
	if lbGate == "" {
		// A failed create revokes it with the rest (KamajiReleaseCluster's lb part, Handler.LBReleaseCluster).
		cred := lbgw.Credential{ID: spec.ID, ProjectID: proj.ID, ComputeServiceID: compute.ID, KubernetesServiceID: ks.ServiceID(),
			NetworkID: spec.NetworkID, Vnet: in.Bridge}
		if sec.LBGateway, err = h.lbControllerSecret(ctx, cred); err != nil {
			return sec, err
		}
		in.LoadBalancer = &kamaji.LBController{Image: ks.Config().LBControllerImage, GatewayURL: h.csiGW.Endpoint.URL, Default: true}
	} else {
		slog.Info("kamaji: cluster made without the load balancer controller", "cluster", spec.ID, "because", lbGate)
	}
	spec.Infra = in
	// The workers' security group goes first: the provider sync puts each worker behind it once CAPMOX has started
	// it. A failed create deletes it with the rest (KamajiReleaseCluster).
	if d.WorkerFirewall && d.Shared == nil {
		wf := pve.WorkerFirewall{ProjectID: proj.ID, ClusterID: spec.ID, Workers: in.Addresses, CIDRPool: compute.PVENetworkConfig().CIDRPool}
		for _, lb := range in.LBAddresses {
			wf.LoadBalancers = append(wf.LoadBalancers, strings.TrimSuffix(lb, "/32"))
		}
		if _, werr := ps.EnsureWorkerGroup(ctx, wf); werr != nil {
			err = upstreamErr(computeBackend, werr)
			return sec, err
		}
	}

	apiURL := d.PVEAPIURL
	if apiURL == "" {
		apiURL = strAny(compute.Config["apiUrl"])
	}
	var capiID, capiSecret string
	if sw := d.Shared; sw != nil {
		capiID, capiSecret = sw.CAPITokenID, sw.CAPISecret
	} else {
		toks, terr := ps.C.MintClusterTokens(ctx, spec.ID, pve.ClusterTokenScope{
			Pool: in.Pool, TemplatePool: pve.TemplatePool, BootStorage: storage,
			ISOStorage: compute.PVEBootISOStorage(), Zone: zone, Vnet: in.Bridge,
		})
		if terr != nil {
			err = kamajiMintErr(terr)
			return sec, err
		}
		capiID, capiSecret = toks.CAPIID, toks.CAPISecret
	}
	sec.Cloud = map[string]string{"url": apiURL, "token": capiID, "secret": capiSecret}
	switch {
	case gatewayCSI:
		cred := csigw.Credential{ID: spec.ID, ProjectID: proj.ID, ComputeServiceID: compute.ID, Region: in.Region,
			Pool: in.Pool, Storages: classStorages(classes)}
		if sec.CSIGateway, err = h.csiGW.Tokens.ControllerSecret(ctx, cred); err != nil {
			err = kamajiGatewayErr(err)
			return sec, err
		}
		sec.CSIManifest = kamajiCSINamespace
	case len(classes) > 0: // sharedWorkers: the operator's token, on the API URL CAPMOX uses
		sec.CSIManifest = kamajiCSIManifest(apiURL, d.Shared.CSITokenID, d.Shared.CSISecret, in.Region)
	}
	if nas != nil {
		if err = h.kamajiRWX(ctx, proj, nas, spec.ID, d.RWXGiB, &in); err != nil {
			return sec, err
		}
		spec.Infra = in
	}
	return sec, nil
}

// kamajiNAS is the TrueNAS provider a new cluster of the project gets its NFS dataset and class on, nil when it gets
// none: the Kubernetes provider gives no dataset, or the project has no such provider.
func (h *Handler) kamajiNAS(ctx context.Context, proj *Project, d kamaji.ClusterDefaults) (*externalservice.ExternalService, error) {
	if d.RWXGiB <= 0 {
		return nil, nil
	}
	services, err := h.trueNASServices(ctx, proj)
	if err != nil || len(services) == 0 {
		return nil, err
	}
	return services[0], nil
}

// kamajiRWX gives a cluster its dataset on es: one ordinary share of the project, so it bills, counts against the
// share quota and follows the project's addresses like any other.
func (h *Handler) kamajiRWX(ctx context.Context, proj *Project, es *externalservice.ExternalService, clusterID string, sizeGiB int, in *kamaji.ClusterInfra) error {
	if err := h.shareQuotaCheck(ctx, proj, es, "", sizeGiB); err != nil {
		return err
	}
	unlock, err := h.lockShareAccess(ctx, proj.ID)
	if err != nil {
		return err
	}
	defer unlock()
	networks, err := h.shareNetworks(ctx, proj)
	if err != nil {
		return err
	}
	ts, err := es.TrueNASService()
	if err != nil {
		return err
	}
	defer ts.C.Close()
	sh, err := ts.Create(ctx, proj.ID, kamajiRWXShare(clusterID), truenas.ProtocolNFS, sizeGiB, networks)
	if err != nil {
		return shareErr(err)
	}
	now := time.Now().UTC()
	if _, err := h.cloud.Insert(ctx, &cloud.CloudResource{
		ServiceID: es.ID, ProjectID: proj.ID, Region: es.CephRegion(), Type: cloud.TypeShare,
		ExternalID: sh.Dataset, Data: ts.ShareData(proj.ID, sh), CreatedAt: &now, UpdatedAt: &now,
	}); err != nil {
		// The release finds a dataset by its row, and this one has none. Should the delete fail as well, the sync adds
		// the row and the tenant can delete it as a share.
		if derr := ts.Delete(context.WithoutCancel(ctx), proj.ID, sh.Dataset); derr != nil {
			slog.Warn("kamaji: dataset left after a failed create", "dataset", sh.Dataset, "err", derr)
		}
		return err
	}
	in.RWXServer, in.RWXShare = ts.Host, truenas.MountPath(sh.Dataset)
	return nil
}

func kamajiRWXShare(clusterID string) string { return "k8s-" + clusterID }

// KamajiReleaseCluster runs after a cluster's delete cascade has finished, and after a failed create
// (kamaji.OnClusterGone). An error keeps the marker, so the sweep retries: only a provider that is really gone
// counts as nothing to release on. The look at the pool goes first, and while it holds nothing is released. Then csi,
// when set: it revokes the cluster's gateway credential and deletes the disks of its volumes
// (csigw.Store.ReleaseCluster).
func KamajiReleaseCluster(services serviceGetter, shares shareRowFinder, pveFor func(*externalservice.ExternalService) (*pve.Service, error), ips *PublicIPRepo, shared bool, csi func(ctx context.Context, clusterID string) error) func(ctx context.Context, computeID, projectID, clusterID string) error {
	return func(ctx context.Context, computeID, projectID, clusterID string) error {
		es, err := services.Get(ctx, computeID)
		if err != nil && !errors.Is(err, externalservice.ErrNotFound) {
			return err
		}
		// sharedWorkers mints nothing, and its portal token may not touch tokens at all.
		var ps *pve.Service
		if err == nil && pveFor != nil && !shared {
			if ps, err = pveFor(es); err != nil {
				return err
			}
			// CAPMOX deletes the workers with the cluster's token. The caller saw the cluster's objects gone from the
			// management cluster; a worker still in the pool (a finalizer removed by hand, a ClusterRole too old to
			// list Machines) holds the release, and with it the addresses and disks that worker uses.
			if err := kamajiWorkersGone(ctx, ps, projectID, clusterID); err != nil {
				return err
			}
		}
		// A CSI step that fails (a disk in use, a provider that lost its gateway token) keeps the marker, but does not
		// hold back the tokens, addresses and dataset: each part is safe to run again.
		var csiErr error
		if csi != nil {
			csiErr = csi(ctx, clusterID)
		}
		// The workers are gone (kamajiWorkersGone), so they no longer reference their security group. Like the CSI
		// step, a group that cannot be deleted keeps the marker and holds nothing else back.
		var groupErr error
		if ps != nil {
			groupErr = ps.DeleteWorkerGroup(ctx, projectID, clusterID)
		}
		return errors.Join(csiErr, groupErr, func() error {
			if ps != nil {
				if err := ps.C.RevokeClusterTokens(ctx, clusterID); err != nil {
					return err
				}
			}
			if err := kamajiDeleteDataset(ctx, services, shares, projectID, clusterID); err != nil {
				return err
			}
			if ips != nil {
				return ips.ReleaseServer(ctx, computeID, kamajiReservation(clusterID))
			}
			return nil
		}())
	}
}

// kamajiWorkersGone refuses while a VM of the cluster is left in the project's pool. CAPMOX names a VM after its
// Machine, and the chart starts every Machine name with the cluster id. A VM on a node that is down has no name in
// Proxmox's list after about five minutes and does not hold the release: it may be any VM of the tenant, a worker on
// a dead node keeps its Machine, which holds the release before this is asked, and a failed create (AbandonCluster)
// must release what it took whatever the nodes do.
func kamajiWorkersGone(ctx context.Context, ps *pve.Service, projectID, clusterID string) error {
	rows, err := ps.C.ClusterResources(ctx, "vm")
	if err != nil {
		return err
	}
	pool := ps.PoolFor(projectID)
	for _, r := range rows {
		if r.Pool == pool && strings.HasPrefix(r.Name, clusterID+"-") {
			return fmt.Errorf("kamaji: cluster %s: VM %d in pool %s may still be a worker, its token stays", clusterID, r.VMID, pool)
		}
	}
	return nil
}

type serviceGetter interface {
	Get(ctx context.Context, id string) (*externalservice.ExternalService, error)
}

type shareRowFinder interface {
	FindByProjectAndType(ctx context.Context, projectID, resourceType string) ([]cloud.CloudResource, error)
}

// kamajiDeleteDataset removes a cluster's dataset, like its proxmox-csi disks, from the NAS its share row names: a
// broken NAS holding nothing of this cluster must not block its release. No row: no dataset, or the sync drops it.
func kamajiDeleteDataset(ctx context.Context, services serviceGetter, shares shareRowFinder, projectID, clusterID string) error {
	rows, err := shares.FindByProjectAndType(ctx, projectID, cloud.TypeShare)
	if err != nil {
		return err
	}
	for i := range rows {
		if !strings.HasSuffix(rows[i].ExternalID, "/"+projectID+"-"+kamajiRWXShare(clusterID)) {
			continue
		}
		nas, err := services.Get(ctx, rows[i].ServiceID)
		if errors.Is(err, externalservice.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if guard, ok := services.(interface {
			ValidateTrueNASProjectOwner(context.Context, string, *externalservice.ExternalService) error
		}); ok {
			if err := guard.ValidateTrueNASProjectOwner(ctx, projectID, nas); err != nil {
				return err
			}
		}
		ts, err := nas.TrueNASService()
		if err != nil {
			return err
		}
		err = ts.Delete(ctx, projectID, rows[i].ExternalID)
		ts.C.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// KamajiFactory builds the kamaji service with its infrastructure release wired in; the API and the sync
// job's orphan sweep use the same one.
// lb, when set, releases the cluster's load balancer (Handler.LBReleaseCluster) alongside the rest: its parts are its
// own, so a step of one never holds back the other, and both run again until each succeeds. lbImage is the portal's
// image, which carries the load balancer controller (PROXCLOUD_LB_CONTROLLER_IMAGE, kamaji.Config.LBControllerImage).
// appLock is the lock of one cluster's Application and of a provider's chart turns (kamaji.Service.AppLock).
func KamajiFactory(esSvc *externalservice.Service, shares shareRowFinder, pveFor func(*externalservice.ExternalService) (*pve.Service, error), ips *PublicIPRepo, csi *CSIGateway, lb func(ctx context.Context, computeID, projectID, clusterID string) error, lbImage string, appLock func(ctx context.Context, name string, lease, wait time.Duration) (context.Context, func(), bool, error)) func(*externalservice.ExternalService) (*kamaji.Service, error) {
	var release func(ctx context.Context, clusterID string) error
	if csi != nil {
		release = func(ctx context.Context, clusterID string) error {
			return csi.Reg.ReleaseCluster(ctx, clusterID, csi.GW)
		}
	}
	return func(es *externalservice.ExternalService) (*kamaji.Service, error) {
		cfg := es.KamajiConfig()
		cfg.LBControllerImage = lbImage
		ks, err := kamaji.New(cfg, es.ID)
		if err != nil {
			return nil, err
		}
		ks.AppLock = appLock
		gone := KamajiReleaseCluster(esSvc, shares, pveFor, ips, cfg.Defaults.Shared != nil, release)
		if lb != nil {
			infra := gone
			gone = func(ctx context.Context, computeID, projectID, clusterID string) error {
				return errors.Join(lb(ctx, computeID, projectID, clusterID), infra(ctx, computeID, projectID, clusterID))
			}
		}
		ks.OnClusterGone(gone)
		if cfg.Defaults.Shared == nil && pveFor != nil {
			ks.OnClusterLive(KamajiPinBootISO(esSvc, pveFor))
		}
		return ks, nil
	}
}

// KamajiPinBootISO moves a cluster minted before bootstrap ISOs left shared storage onto the provider's ISO store, on
// the sweep's pass after the portal upgrade (docs/managed-k8s.md, "Bootstrap ISOs").
func KamajiPinBootISO(services serviceGetter, pveFor func(*externalservice.ExternalService) (*pve.Service, error)) func(ctx context.Context, computeID, projectID, clusterID string) error {
	return func(ctx context.Context, computeID, _, clusterID string) error {
		es, err := services.Get(ctx, computeID)
		if err != nil {
			return err
		}
		ps, err := pveFor(es)
		if err != nil {
			return err
		}
		waiting, err := ps.C.PinClusterISO(ctx, clusterID, es.PVEBootISOStorage())
		if waiting != "" {
			slog.Info("kamaji: bootstrap ISO move waits for a node to join", "cluster", clusterID, "iso", waiting)
		}
		return err
	}
}

// kamajiTenantClasses is what a new cluster is offered through proxmox-csi: every class through the CSI gateway, none
// without it, since no PVE token goes to a tenant cluster. sharedWorkers keeps its classes on the operator's token:
// its tenants already share a pool and a token by the operator's choice.
func kamajiTenantClasses(gateway bool, d kamaji.ClusterDefaults, classes []kamaji.StorageClass) []kamaji.StorageClass {
	if gateway || d.Shared != nil {
		return classes
	}
	return nil
}

// kamajiStorage picks the boot store, the first profile's that can hold a boot disk (the default one's when it can),
// and the StorageClasses. rwx: the cluster gets the NFS class too.
func kamajiStorage(compute *externalservice.ExternalService, d kamaji.ClusterDefaults, spec *kamaji.ClusterSpec, rwx bool) (string, []kamaji.StorageClass) {
	node := kamajiFirstNode(d, spec)
	for _, p := range compute.PVEBlockProfiles() {
		if st := p.StorageFor(node); st != "" {
			return st, kamajiClasses(compute, node, rwx)
		}
	}
	return "", nil
}

// kamajiClasses are the StorageClasses of a cluster whose first node is node: one per profile that can hold a boot
// disk and has a store there, the default profile first, which the chart makes the default class.
func kamajiClasses(compute *externalservice.ExternalService, node string, rwx bool) []kamaji.StorageClass {
	var classes []kamaji.StorageClass
	for _, p := range compute.PVEBlockProfiles() {
		if st := p.StorageFor(node); st != "" && kamajiClassName(p.Slug, rwx) {
			classes = append(classes, kamaji.StorageClass{Name: p.Slug, Storage: st})
		}
	}
	return classes
}

// kamajiClassName reports whether a profile's slug can be the name of a cluster's StorageClass. Not one Kubernetes does
// not take, nor with rwx the NFS class's: either stops the add-on.
func kamajiClassName(slug string, rwx bool) bool {
	return kamaji.ValidClassName(slug) && !(rwx && slug == kamaji.RWXClassName)
}

// kamajiFirstNode is the first PVE node pinned by the version's image.
func kamajiFirstNode(d kamaji.ClusterDefaults, spec *kamaji.ClusterSpec) string {
	first, _, _ := strings.Cut(d.ImageFor(spec.Version, ""), "=")
	return first
}

func classStorages(classes []kamaji.StorageClass) []string {
	out := make([]string, 0, len(classes))
	for _, c := range classes {
		out = append(out, c.Storage)
	}
	return out
}

// kamajiMintRefused is what a tenant reads when Proxmox refuses the portal token the cluster token's rows
// (docs/managed-k8s.md §5 names it). Proxmox's own words name the path and go to the operator alone.
const kamajiMintRefused = "Could not mint the cluster's Proxmox tokens: the operator must fix a permission of the portal on Proxmox first. Nothing was created, and trying again does not help until then."

// kamajiMintErr answers a failed pve.MintClusterTokens. A 403 is a grant the portal token lacks on one of the paths the
// mint writes, most often a store or zone whose own ACL row hides the mint role its parent passes down: no retry
// helps, so it is a 409 and not the 502 of a backend that is down. The managed-services Check reads the same paths
// (pve.KubeMintPrivileges).
func kamajiMintErr(err error) *httpx.HTTPError {
	if pve.IsForbidden(err) {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, kamajiMintRefused).WithCause(fmt.Errorf("mint cluster tokens: %w", err))
	}
	return upstreamErr(computeBackend, err)
}

// kamajiGatewayErr answers a failed grant or mint of the CSI gateway (csigw.Tokens). What Proxmox refuses, a dead
// gateway token included, is the operator's to fix, as in kamajiMintErr.
func kamajiGatewayErr(err error) *httpx.HTTPError {
	if csigw.Refused(err) || errors.Is(err, csigw.ErrNoGatewayToken) {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, kamajiMintRefused).WithCause(fmt.Errorf("csi gateway token: %w", err))
	}
	return upstreamErr(computeBackend, err)
}

// kamajiCheckBootISO refuses a create whose workers' join tokens would sit on a shared store, or on a store the
// token could not use: CAPMOX would then wait on the first upload for ever.
func kamajiCheckBootISO(ctx context.Context, ps *pve.Service, iso, boot string) error {
	caps, err := ps.C.DetectStorage(ctx)
	if err != nil {
		return upstreamErr(computeBackend, err)
	}
	if p := pve.BootISOProblem(caps, iso, boot); p != "" {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, "Bootstrap ISO storage: "+p+" (Proxmox provider setting isoStorage)")
	}
	if err := ps.C.CheckBootISOGrant(ctx, iso); err != nil {
		if errors.Is(err, pve.ErrBootISOGrant) {
			return httpx.NewError(http.StatusConflict, http.StatusConflict, err.Error())
		}
		return upstreamErr(computeBackend, err)
	}
	return nil
}

// kamajiCSINamespace is what the resource set gives a cluster whose proxmox-csi controller runs on the services cluster:
// the node plugin's namespace, privileged, and no config. The node plugin reads none and never calls PVE.
const kamajiCSINamespace = `apiVersion: v1
kind: Namespace
metadata:
  name: csi-proxmox
  labels:
    pod-security.kubernetes.io/enforce: privileged
`

// kamajiGatewayCSI reports whether a new cluster's block volumes go through the CSI gateway: the portal serves one,
// the workers sit in the project's pool (sharedWorkers keeps its operator-run token), and the compute provider holds
// the gateway's PVE token. Every storage profile is then offered. A pinned chart older than
// kamaji.GatewayChartVersion is refused: it has no services-side controller, so the cluster's PVCs would never bind.
func (h *Handler) kamajiGatewayCSI(cfg kamaji.Config, compute *externalservice.ExternalService) (bool, error) {
	switch off := h.blockVolumesOff(cfg.ChartVersion, cfg.Defaults.Shared != nil, compute); off.Code {
	case csigw.CodeOK:
		return true, nil
	case csigw.CodeChartTooOld:
		return false, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, fmt.Sprintf(
			"The Kubernetes provider pins cluster chart %s; the CSI gateway needs %s or later", cfg.ChartVersion, kamaji.GatewayChartVersion))
	}
	return false, nil
}

// blockVolumesOff is csigw.Endpoint.Off on this portal's gateway: what in the settings keeps a cluster from block
// volumes, with no call to Proxmox.
func (h *Handler) blockVolumesOff(chart string, shared bool, compute *externalservice.ExternalService) csigw.State {
	var ep csigw.Endpoint
	if h.csiGW != nil {
		ep = h.csiGW.Endpoint
	}
	return ep.Off(chart, shared, compute)
}

// CSIGateway is what a cluster's block volumes need from the portal: the gateway's registry, and where the controllers
// on the services cluster reach the gateway. With no Endpoint.URL new clusters get no block volumes, and the release
// still removes the disks of clusters made while it was set.
type CSIGateway struct {
	Reg      *csigw.Store
	Endpoint csigw.Endpoint
	// GW builds the gateway's PVE client of a compute provider (csigw.ProviderClients), for the release.
	GW func(ctx context.Context, serviceID string) (*pve.Client, error)
	// Tokens grants the gateway's Proxmox token a cluster's pool and stores and mints the cluster's credential.
	Tokens *csigw.Tokens
	// CallWait is how long a migration waits for the new controller's first call (0: a minute).
	CallWait time.Duration
}

// SetCSIGateway turns on gateway CSI for new clusters (nil = no block volumes, except on sharedWorkers).
func (h *Handler) SetCSIGateway(g *CSIGateway) { h.csiGW = g }

// kamajiCSIManifest is the tenant-side config of proxmox-csi, for sharedWorkers alone: a tenant with cluster-admin can
// read the operator's token, and its ACLs do not stop it attaching other tenants' disks.
func kamajiCSIManifest(url, tokenID, tokenSecret, region string) string {
	cfg, _ := json.Marshal(map[string]any{
		"features": map[string]any{"provider": "capmox"},
		"clusters": []any{map[string]any{
			"url": strings.TrimRight(url, "/") + "/api2/json",
			// ponytail: PVE's self-signed certificate. Needs a real or pinned CA in this config.
			"insecure":     true,
			"token_id":     tokenID,
			"token_secret": tokenSecret,
			"region":       region,
		}},
	})
	// JSON is YAML; quoted, it survives both manifest layers untouched.
	body, _ := json.Marshal(string(cfg))
	return kamajiCSINamespace + `---
apiVersion: v1
kind: Secret
metadata:
  name: proxmox-csi-plugin
  namespace: csi-proxmox
stringData:
  config.yaml: ` + string(body) + "\n"
}
