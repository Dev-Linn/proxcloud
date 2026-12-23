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

// kamajiCompute resolves the proxmox provider hosting a project's workers.
func (h *Handler) kamajiCompute(ctx context.Context, p *Project, d kamaji.ClusterDefaults) (*externalservice.ExternalService, error) {
	for _, id := range p.ServiceIDs() {
		if d.ProxmoxServiceID != "" && id != d.ProxmoxServiceID {
			continue
		}
		es, err := h.esSvc.Get(ctx, id)
		if err == nil && es != nil && es.IsProxmox() {
			return es, nil
		}
	}
	return nil, httpx.BadRequest("This project has no Proxmox service for the worker nodes")
}

// kamajiComputeOf is the Proxmox provider that hosts an existing cluster's workers: the one recorded when it was made
// (kamaji.ClusterCSI). A project may have two, and kamajiCompute names the first. A cluster without a record (made
// before there was one) falls back to that.
func (h *Handler) kamajiComputeOf(ctx context.Context, p *Project, recorded string, d kamaji.ClusterDefaults) (*externalservice.ExternalService, error) {
	if recorded == "" {
		return h.kamajiCompute(ctx, p, d)
	}
	es, err := h.esSvc.Get(ctx, recorded)
	if err != nil {
		return nil, err
	}
	if !es.IsProxmox() {
		return nil, httpx.NewError(http.StatusConflict, http.StatusConflict, "The cluster's workers are recorded on "+es.Name+", which is not a Proxmox provider")
	}
	return es, nil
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
		total += ng.Count
	}
	if total > kamajiMaxWorkers {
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
func (h *Handler) kamajiEnforceQuota(ctx context.Context, proj *Project, compute *externalservice.ExternalService, d kamaji.ClusterDefaults, ks *kamaji.Service, clusterID string, groups, prev, kept []kamaji.NodeGroup) error {
	if d.Shared != nil {
		return nil
	}
	// The catalog as it is: a group on a flavor retired since still holds that size, and hydrating has already vetted groups.
	flavor := func(id string) (*pveflavor.Flavor, error) { return h.pveFlavors.Get(ctx, id) }
	want, err := kamajiWorkerDemand(groups, prev, d.RootVolumeGiB, flavor)
	if err != nil {
		return err
	}
	limits := pveQuotaLimits(proj, compute)
	if clusterID == "" {
		if !kamajiWorkersLimited(limits) {
			if herr := h.enforcePVEQuota(ctx, proj, compute, want); herr != nil {
				return herr
			}
			return nil
		}
		rows, err := h.cloud.FindAllByProjectID(ctx, proj.ID)
		if err != nil {
			return errQuotaUsageUnavailable()
		}
		gap, err := h.kamajiSiblingGap(ctx, proj, compute, ks, rows, "")
		if err != nil {
			return err
		}
		if herr := checkPVEQuota(limits, want, func() (pveQuotaDemand, error) {
			u, err := h.pveQuotaUsageOf(ctx, proj.ID, compute.ID, rows)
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
	var gap pveQuotaDemand
	if kamajiWorkersLimited(limits) {
		if gap, err = h.kamajiSiblingGap(ctx, proj, compute, ks, rows, clusterID); err != nil {
			return err
		}
	}
	mds, err := ks.MachineDeployments(ctx, proj.ID, clusterID)
	if err != nil {
		return errQuotaUsageUnavailable()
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
	own := pveUsageOf(kamajiWorkerRows(rows, compute.ID, clusterID, kamajiStaying(mds, named)), compute.ID)
	fromRows := pveQuotaDemand{Servers: total.Servers - own.Servers, VCPUs: total.VCPUs - own.VCPUs, RAMMb: total.RAMMb - own.RAMMb, DiskGb: total.DiskGb - own.DiskGb}
	want.Servers = max(want.Servers, fromRows.Servers)
	want.VCPUs = max(want.VCPUs, fromRows.VCPUs)
	want.RAMMb = max(want.RAMMb, fromRows.RAMMb)
	want.DiskGb = max(want.DiskGb, fromRows.DiskGb)
	// One read of the usage for both checks.
	var used *pveQuotaDemand
	usage := func() (pveQuotaDemand, error) {
		if used == nil {
			u, err := h.pveQuotaUsageOf(ctx, proj.ID, compute.ID, rows)
			if err != nil {
				return u, err
			}
			u = pveUsageWithGap(u, gap)
			used = &u
		}
		return *used, nil
	}
	noFloating := func() (int, error) { return 0, nil }
	if herr := checkPVEQuota(limits, want, usage, noFloating); herr != nil {
		return herr
	}
	// Per key that asked for nothing. fromRows is the new groups less the worker rows, grow the new groups less kept:
	// their difference is the worker rows over kept.
	var more, leaving pveQuotaDemand
	ask := func(more, leaving *int, want, fromRows, grow int) {
		if want <= 0 && grow > 0 {
			*more, *leaving = grow, grow-fromRows
		}
	}
	ask(&more.Servers, &leaving.Servers, want.Servers, fromRows.Servers, grow.Servers)
	ask(&more.VCPUs, &leaving.VCPUs, want.VCPUs, fromRows.VCPUs, grow.VCPUs)
	ask(&more.RAMMb, &leaving.RAMMb, want.RAMMb, fromRows.RAMMb, grow.RAMMb)
	ask(&more.DiskGb, &leaving.DiskGb, want.DiskGb, fromRows.DiskGb, grow.DiskGb)
	if herr := checkPVEQuota(limits, more,
		func() (pveQuotaDemand, error) {
			u, err := usage()
			u.Servers, u.VCPUs, u.RAMMb, u.DiskGb = u.Servers-leaving.Servers, u.VCPUs-leaving.VCPUs, u.RAMMb-leaving.RAMMb, u.DiskGb-leaving.DiskGb
			return u, err
		}, noFloating); herr != nil {
		return herr
	}
	return nil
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
// yet: per key, max(0, what a cluster's live values ask for less its worker rows). self is the cluster being changed
// ("" at a create), and is not a sibling: its own request is what the caller checks. A cluster of another project, or
// on another Proxmox provider of the project, runs in another pool and is no sibling.
func (h *Handler) kamajiSiblingGap(ctx context.Context, proj *Project, compute *externalservice.ExternalService, ks *kamaji.Service, rows []cloud.CloudResource, self string) (pveQuotaDemand, error) {
	clusters, err := ks.ListClusterValues(ctx)
	if err != nil {
		return pveQuotaDemand{}, errQuotaUsageUnavailable()
	}
	var gap pveQuotaDemand
	pool := compute.PoolFor(proj.ID)
	for _, c := range clusters {
		if c.ID == self || digAnyStr(c.Values, "proxmox", "pool") != pool {
			continue
		}
		desired := kamajiWorkerValuesDemand(c.Values)
		recorded := pveUsageOf(kamajiWorkerRows(rows, compute.ID, c.ID, func(string) bool { return false }), compute.ID)
		gap.Servers += max(0, desired.Servers-recorded.Servers)
		gap.VCPUs += max(0, desired.VCPUs-recorded.VCPUs)
		gap.RAMMb += max(0, desired.RAMMb-recorded.RAMMb)
		gap.DiskGb += max(0, desired.DiskGb-recorded.DiskGb)
	}
	return gap, nil
}

// kamajiWorkerValuesDemand is what a cluster's live chart values ask Proxmox for: its node groups at the size the
// values carry (what the chart renders machines from).
func kamajiWorkerValuesDemand(values map[string]any) pveQuotaDemand {
	var out pveQuotaDemand
	raw, _ := values["nodeGroups"].([]any)
	for _, r := range raw {
		g, ok := r.(map[string]any)
		if !ok {
			continue
		}
		n := intAny(g["machineCount"])
		rv, _ := g["machineRootVolume"].(map[string]any)
		out.Servers += n
		out.VCPUs += n * intAny(g["machineCores"])
		out.RAMMb += n * intAny(g["machineMemoryMiB"])
		out.DiskGb += n * intAny(rv["diskSize"])
	}
	return out
}

// kamajiWorkerRows are the rows the usage counts for a cluster's workers: the SERVER rows named after the cluster's id
// (<cluster id>-<group>-<node>-<hash>) that the portal did not create, and each one's root disk, which is a VOLUME row
// of its own tied to the server by vmid. A SERVER row adds no disk to the usage; a worker's other disks are not what a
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
// quota against its worker rows and its MachineDeployments too (kamajiEnforceQuota).
func (h *Handler) KamajiCheckNodeGroups(ctx context.Context, proj *Project, compute *externalservice.ExternalService, d kamaji.ClusterDefaults, ks *kamaji.Service, cr *cloud.CloudResource, groups []kamaji.NodeGroup) error {
	prev := nodeGroupsFromCache(cr)
	if err := h.kamajiHydrateGroups(ctx, compute, d, cr.ExternalID, groups, prev); err != nil {
		return err
	}
	return h.kamajiEnforceQuota(ctx, proj, compute, d, ks, cr.ExternalID, groups, prev, nodeGroupsWanted(cr))
}

// kamajiWorkerDemand is what groups add on top of prev. A flavor deleted from the catalog (nil) has no known size, so its
// workers count as nothing: moving off one asks for the whole new size while the old workers still hold theirs.
func kamajiWorkerDemand(groups, prev []kamaji.NodeGroup, rootGiB int, flavor func(string) (*pveflavor.Flavor, error)) (pveQuotaDemand, error) {
	var want pveQuotaDemand
	add := func(gs []kamaji.NodeGroup, sign int) error {
		for _, ng := range gs {
			fl, err := flavor(ng.FlavorID)
			if err != nil {
				return err
			}
			if fl == nil {
				continue
			}
			disk := ng.RootVolumeGiB
			if disk == 0 {
				disk = max(rootGiB, fl.DiskGb)
			}
			n := sign * ng.Count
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
	n, _ := cr.Data["network"].(map[string]any)
	return strAny(n["vnet"]), strAny(n["zone"]), nil
}

// kamajiProvisionCluster resolves the cluster's infrastructure and the secrets it runs under. What it took
// (addresses, tokens, dataset) is released again when it fails, and by KamajiReleaseCluster after a delete.
func (h *Handler) kamajiProvisionCluster(ctx context.Context, proj *Project, ks *kamaji.Service, spec *kamaji.ClusterSpec) (sec kamaji.ClusterSecrets, err error) {
	d := ks.Config().Defaults
	compute, err := h.kamajiCompute(ctx, proj, d)
	if err != nil {
		return sec, err
	}
	sec.ComputeServiceID = compute.ID
	ps, err := h.pveFor(compute)
	if err != nil {
		return sec, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox client not ready")
	}
	if err := h.kamajiHydrateGroups(ctx, compute, d, spec.ID, spec.NodeGroups, nil); err != nil {
		return sec, err
	}
	if err := h.kamajiEnforceQuota(ctx, proj, compute, d, ks, "", spec.NodeGroups, nil, nil); err != nil {
		return sec, err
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
// appLock is the lock of one cluster's Application (kamaji.Service.AppLock).
func KamajiFactory(esSvc *externalservice.Service, shares shareRowFinder, pveFor func(*externalservice.ExternalService) (*pve.Service, error), ips *PublicIPRepo, csi *CSIGateway, lb func(ctx context.Context, computeID, projectID, clusterID string) error, lbImage string, appLock func(ctx context.Context, name string, lease, wait time.Duration) (func(), bool, error)) func(*externalservice.ExternalService) (*kamaji.Service, error) {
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
