package project

// cloud_writes_pve.go — the Proxmox VE write surface: create/delete/action/bulk
// forks off the generic cloud handlers (the kamaji/dbaas precedent — a proxmox
// provider never reaches the bucket WriteService). Everything cloud-touching
// lives in internal/cloud/pve; this file is the HTTP face + the cache bookkeeping.
//
// Tenancy: every op re-verifies pool membership live (pve.Service.ResolveVM)
// against the project's derived pool — the platform is the PDP; the cached row
// alone is never trusted for a mutation.

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// SetPVEFlavors wires the Proxmox flavor catalog (enables the SERVER create path
// + LIST_FLAVORS for proxmox providers).
func (h *Handler) SetPVEFlavors(r *pveflavor.Repo) { h.pveFlavors = r }

// pveService builds the pve.Service for a provider, failing the request when the
// seam is unwired.
func (h *Handler) pveService(w http.ResponseWriter, es *externalservice.ExternalService) (*pve.Service, bool) {
	if h.pveFor == nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox service not configured")
		return nil, false
	}
	ps, err := h.pveFor(es)
	if err != nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox client not ready")
		return nil, false
	}
	return ps, true
}

// pveRegion resolves the region stamped on created resources.
func (h *Handler) pveRegion(p *Project, es *externalservice.ExternalService) string {
	if r := p.ServiceRegion(es.ID); r != "" {
		return r
	}
	if r := es.PVERegion(); r != "" {
		return r
	}
	return h.defaultRegion
}

// --- create ---

// pveCreate handles POST /project/{id}/cloud for a proxmox provider.
// Types: SERVER (clone-from-template) and KEYPAIR (platform-only — no cloud call;
// the public key is injected into VMs via cloud-init at create time).
func (h *Handler) pveCreate(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, reqType string, data map[string]any) {
	// A client that goes away must not cancel a change half way: it would leave a half-built VM.
	r = r.WithContext(context.WithoutCancel(r.Context()))
	switch reqType {
	case cloud.TypeServer:
		h.pveCreateServer(w, r, u, proj, es, data)
	case cloud.TypeKeypair:
		h.pveCreateKeypair(w, r, u, proj, es, data)
	case cloud.TypeNetwork:
		h.pveCreateNetwork(w, r, u, proj, es, data)
	case cloud.TypeVolume:
		h.pveCreateVolume(w, r, u, proj, es, data)
	case cloud.TypeSecurityGroup:
		h.pveCreateSecurityGroup(w, r, u, proj, es, data)
	case cloud.TypeImage:
		h.pveCreateImage(w, r, u, proj, es, data)
	case cloud.TypeLoadBalancer:
		h.pveCreateLoadBalancer(w, r, u, proj, es, data)
	default:
		h.fail(w, httpx.BadRequest(fmt.Sprintf("resource type %q is not supported on a Proxmox provider: name the service that offers it with serviceId", reqType)))
	}
}

// pveCreateServer answers once the create is checked, placed and held, with the server's row in BUILD (202): a job
// builds it (cloud_server_job_pve.go). Without the job store (tools, tests) the build runs in the request (200).
func (h *Handler) pveCreateServer(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, data map[string]any) {
	var saved *cloud.CloudResource
	var err error
	status := http.StatusOK
	if h.serverJobs != nil {
		status = http.StatusAccepted
		saved, err = h.pveQueueServer(r.Context(), u, proj, es, data)
	} else {
		saved, err = h.pveBuildServer(r.Context(), u, proj, es, data, nil)
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	if status == http.StatusOK { // a job writes its create's event once it ends, under the server's vmid
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_CREATE", "", saved)
	}
	httpx.Raw(w, status, httpx.Response[cloud.CloudResource]{Data: saved})
}

// pveAppliance is what a platform-owned VM asks of pveBuildServer beyond a tenant's server: its tag,
// no security group (its firewall rules are its listeners), and a step before first boot.
type pveAppliance struct {
	loadBalancerID string
	// node pins the VM to one node ("" = the scheduler's pick): a pair on a simple zone.
	node       string
	beforeBoot func(ctx context.Context, ps *pve.Service, node string, vmid int) error
	// left is set when the build failed and its VM may still exist: the answer to the tenant cannot say so.
	left *pve.VMLeftError
	// releaseLeft, when set with left, gives back the quota that is held for that VM: for whoever removes it after all.
	releaseLeft func()
}

// pveBuildServer creates a server and its row. An appliance only reaches it with a data map the
// platform wrote; a tenant's request never sets ap.
func (h *Handler) pveBuildServer(ctx context.Context, u *user.User, proj *Project, es *externalservice.ExternalService, data map[string]any, ap *pveAppliance) (*cloud.CloudResource, error) {
	plan, ps, release, err := h.pvePlanServer(ctx, u, proj, es, data, ap)
	if err != nil {
		return nil, err
	}
	// Held until this returns: by then the server's row is written, which counts for its disk too until the disk has
	// a row of its own (pveUsageOf), or it does not exist.
	defer func() { release() }()
	started := time.Now().UTC()
	cr, err := h.pveRunPlan(ctx, ps, es, proj, plan, ap)
	if err != nil {
		return nil, err
	}
	h.pveArchiveStaleRow(ctx, cr, started)
	if !plan.Req.EgressDeny { // a deny create already replaced any older record with its own
		h.forgetStaleEgress(ctx, es.ID, cr.ExternalID, started)
	}
	saved, ierr := h.cloud.Insert(ctx, cr)
	if ierr != nil && ap != nil {
		// The quota counts an appliance by its row: without one the VM goes. While it cannot, the hold stands for it,
		// until the VM is removed after all (releaseLeft, lbDropHold) or it runs out.
		slog.Error("pve create: record an appliance; its VM is removed", "project", proj.ID, "vmid", cr.ExternalID, "err", ierr)
		if derr := h.lbDestroyVM(context.WithoutCancel(ctx), es, proj, cr.ExternalID); derr != nil {
			slog.Error("pve create: remove an appliance without a row", "project", proj.ID, "vmid", cr.ExternalID, "err", derr)
			vmid, _ := strconv.Atoi(cr.ExternalID)
			ap.left, ap.releaseLeft, release = &pve.VMLeftError{VMID: vmid, Err: ierr}, release, func() {}
		}
		return nil, ierr
	}
	if ierr != nil {
		// The VM exists cloud-side; a 500 would invite a duplicate-create retry.
		// Accept and let the sync reconcile (the WriteService server precedent).
		saved = cr
	}
	// The new root disk is a VOLUME row: show (and bill) it now, not after the next sync.
	h.pveSyncVolumes(ctx, es, proj)
	return saved, nil
}

// pveServerPlan is a server create checked, placed and held: what CreateServer needs, in a form a job can store. The
// password is only there as its hash.
type pveServerPlan struct {
	Req pve.CreateServerReq `json:"req"`
	// Pool is net0's address pool on a vnet without DHCP (nil: the zone's DHCP serves the server).
	Pool *externalservice.PVEPublicNetwork `json:"pool,omitempty"`
	// Seed is the server's NoCloud seed (nil: PVE's own drive). StaticSeed: only a CD can bring its address.
	Seed       *pveSeedInput `json:"seed,omitempty"`
	StaticSeed bool          `json:"staticSeed,omitempty"`
	// ReservationID is the create's hold on its project's quota ("" without a reservation store).
	ReservationID string `json:"reservationId,omitempty"`
	// By and ByName are who asked: the egress record (Req.EgressDeny) and a job's audit event name them.
	By     string `json:"by,omitempty"`
	ByName string `json:"byName,omitempty"`
}

// pvePlanServer checks a server create, places it and holds its quota: everything before the clone, a few reads of
// the cluster. release gives the hold back (once the rows are written, or the create failed); it is held only when err
// is nil.
//
// u is who asked, nil for a server the platform builds by itself (an appliance of a cluster's load balancer). The plan
// needs the user for the names on the audit event and the egress record, and to find a key pair; the platform goes by
// the names its audit events have (audit.SystemEvent). The server's row, its tags and its bill know the project only.
func (h *Handler) pvePlanServer(ctx context.Context, u *user.User, proj *Project, es *externalservice.ExternalService, data map[string]any, ap *pveAppliance) (_ *pveServerPlan, _ *pve.Service, release func(), err error) {
	if u == nil {
		u = &user.User{Sub: "system", FirstName: "System"}
	}
	// The outbound policy: a tenant's server only (an appliance's rules are its listeners'). deny is refused where the
	// site's firewall applies nothing (rule A14), before anything is read or made.
	egress := egressAllow
	if ap == nil {
		var herr *httpx.HTTPError
		if egress, herr = egressPolicyOf(data, false); herr != nil {
			return nil, nil, nil, herr
		}
		if egress == egressDeny && egressRefused(es) {
			return nil, nil, nil, errEgressNotEnforcing()
		}
	}
	if h.pveFlavors == nil {
		return nil, nil, nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "flavor catalog not configured")
	}
	name := strAny(data["name"])
	if herr := vmNameErr(name); herr != nil {
		return nil, nil, nil, herr
	}
	fl, ferr := h.pveFlavors.Get(ctx, strAny(data["flavorId"]))
	if ferr != nil || fl == nil || !fl.Active {
		return nil, nil, nil, httpx.BadRequest("Unknown flavor")
	}
	if h.pveFor == nil {
		return nil, nil, nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox service not configured")
	}
	ps, perr := h.pveFor(es)
	if perr != nil || ps == nil {
		return nil, nil, nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox client not ready")
	}
	tpl, herr := h.pveResolveTemplate(ctx, es, proj, strAny(data["imageId"]))
	if herr != nil && ap != nil { // the provider's setting names this image, not the tenant
		herr = lbImageErr(ctx, ps, es)
	}
	if herr != nil {
		return nil, nil, nil, herr
	}
	// A server must sit on one of the project's vnets: the template's own NIC is an
	// admin bridge with no anti-spoof set, so ipfilter would leave it dead (and
	// without ipfilter it would be an open L2 foothold).
	bridge, herr := h.pveResolveBridge(ctx, es, proj, data)
	if herr != nil {
		return nil, nil, nil, herr
	}
	if bridge == "" {
		return nil, nil, nil, httpx.BadRequest("Select one of this project's networks for the server")
	}
	rootGiB, rootType := 0, ""
	if rv, ok := data["rootVolume"].(map[string]any); ok {
		rootGiB, rootType = intAny(rv["sizeGiB"]), strAny(rv["type"])
	}
	if rootGiB > 0 && rootGiB < tpl.MinDiskGb {
		return nil, nil, nil, httpx.BadRequest(fmt.Sprintf("Root disk must be at least %d GB for this image", tpl.MinDiskGb))
	}
	// Quota gate (platform-side; PVE has no quota concept at all): GPUs and vcpus/ram/servers/disk, checked and
	// held in one step per project, so creates sent together cannot all pass on the same usage
	// (cloud_quota_reserve_pve.go). The disk is the root size the VM really gets: a user-picked rootVolume overrides
	// the flavor, and a clone never gets smaller than its image.
	diskGb := fl.DiskGb
	if rootGiB > 0 {
		diskGb = rootGiB
	}
	diskGb = max(diskGb, tpl.MinDiskGb)
	lbID := ""
	if ap != nil {
		lbID = ap.loadBalancerID
	}
	reservation, releaseQuota := "", func() {}
	planned := false
	defer func() {
		if !planned { // an error, or a panic on its way to whoever recovers it
			releaseQuota()
		}
	}()
	hold := func(ctx context.Context) *httpx.HTTPError {
		id, release, herr := h.reservePVEServer(ctx, proj, es, pveQuotaDemand{
			VCPUs: fl.VCPUs, RAMMb: fl.RAMMb, Servers: 1, DiskGb: diskGb,
		}, fl.GPUModel, fl.GPUCount, lbID)
		if herr == nil {
			reservation, releaseQuota = id, release
		}
		return herr
	}
	// A project whose clusters may grow is checked under the place lock below, with the one read of the management
	// clusters that the placement needs too: the quota's lock would be held for as long as one of them does not answer, and
	// the placement would wait for it again.
	reads, rderr := h.kamajiQuotaReads(ctx, proj, es)
	if rderr != nil {
		return nil, nil, nil, errQuotaUsageUnavailable()
	}
	if !reads {
		if qerr := hold(ctx); qerr != nil {
			return nil, nil, nil, qerr
		}
	}
	// An unmapped GPU flavor fails honestly.
	gpuAlias, sameSocket := cloud.NormalizeGPUAlias(fl.GPUModel), false
	gpuMappings := es.PVEGPUMappingsFor(gpuAlias)
	if v, asked := data["gpuSameSocket"]; asked {
		var isBool bool
		if sameSocket, isBool = v.(bool); !isBool {
			return nil, nil, nil, httpx.BadRequest("gpuSameSocket must be true or false")
		}
	}
	if fl.GPUCount > 0 && len(gpuMappings) == 0 {
		return nil, nil, nil, httpx.BadRequest(fmt.Sprintf("GPU model %q has no PCI mapping on this provider", fl.GPUModel))
	}
	// Placement inputs: live storage capabilities give the profile's storage per node (node
	// restriction + free space) and tell whether the template can be cloned off its node.
	caps, derr := ps.C.DetectStorage(ctx)
	if derr != nil {
		return nil, nil, nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox cluster unavailable").WithCause(derr)
	}
	tplCfg, terr := ps.C.GetVMConfig(ctx, tpl.Node, tpl.VMID)
	if terr != nil {
		return nil, nil, nil, imageUnavailableErr(tpl.Name, terr)
	}
	// The boot volume type the user picked, else the flavor's profile, else the provider default.
	profiles := es.PVEStorageProfiles()
	profileSlug := rootType
	if profileSlug == "" {
		profileSlug = fl.StorageProfile
	}
	if profileSlug == "" {
		profileSlug = es.PVEDefaultStorageProfile()
	}
	if _, known := profiles[profileSlug]; !known && rootType != "" {
		return nil, nil, nil, httpx.BadRequest("Unknown volume type")
	}
	pl, herr := pvePlacement(tpl, pve.TemplateShared(tplCfg, caps), profileSlug, profiles, caps)
	if herr != nil {
		return nil, nil, nil, herr
	}
	if ap != nil && ap.node != "" {
		if pl.allowed == nil || pl.allowed[ap.node] {
			pl.allowed = map[string]bool{ap.node: true}
		} else {
			return nil, nil, nil, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("Image %q cannot be created on node %s, where this appliance must run: its network is a simple zone, whose traffic stays on one node", tpl.Name, ap.node))
		}
	}
	// Scheduler: capacity-ranked node pick over the live cluster snapshot, one decision at a time on the provider: from
	// this read to the node on the reservation, which the next one counts.
	work, unlock, lerr := h.placeLockFresh(ctx, es, ps)
	if lerr != nil {
		return nil, nil, nil, lerr
	}
	unlock = sync.OnceFunc(unlock)
	defer unlock()
	// What is decided and may have no VM yet, before the VMs: the servers being made, and the workers of clusters, those the
	// maximum of an autoscaled node group holds the room for among them.
	// ponytail: their memory and vCPUs; their disks are not taken off a storage's free space here.
	locked := kamajiReadOnce(work)
	pending, cerr := h.PendingVMs(locked, es)
	if cerr != nil {
		return nil, nil, nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "Free capacity cannot be checked right now. Try again in a moment.").WithCause(cerr)
	}
	if reads {
		if qerr := hold(locked); qerr != nil {
			return nil, nil, nil, qerr
		}
	}
	// GPUs: the best set of free cards on each node. The node and its cards are one decision, under the one lock.
	var gpuSets map[string]pve.GPUSet
	if fl.GPUCount > 0 {
		cards, gerr := h.gpuCards(locked, ps, es, gpuAlias)
		if gerr != nil {
			return nil, nil, nil, upstreamErr(computeBackend, gerr)
		}
		if total, _ := cards.Count(gpuAlias); total == 0 { // not "no capacity": waiting or another size does not help
			return nil, nil, nil, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf(
				"GPU model %q is not set up correctly on this site, so no server can use it. Ask your operator to check it, or choose a flavor without this GPU.", fl.GPUModel)).
				WithCause(errors.New(pve.PCIMappingsHidden(gpuMappings)))
		}
		gpuSets = cards.Sets(gpuAlias, fl.GPUCount, sameSocket)
		if sameSocket && len(gpuSets) == 0 && len(cards.Sets(gpuAlias, fl.GPUCount, false)) > 0 {
			return nil, nil, nil, httpx.NewError(http.StatusConflict, http.StatusConflict,
				fmt.Sprintf("No host has %d free %s GPUs that are known to share one CPU socket. Create the server without gpuSameSocket to use GPUs on two sockets", fl.GPUCount, gpuAlias))
		}
	}
	nodes, nerr := ps.C.Nodes(locked)
	vms, verr := ps.C.ClusterResources(locked, "vm")
	if nerr != nil || verr != nil {
		return nil, nil, nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox cluster unavailable").WithCause(errors.Join(nerr, verr))
	}
	reserve, rerr := ps.ReserveMem(locked, vms)
	if rerr != nil {
		return nil, nil, nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox cluster unavailable").WithCause(rerr)
	}
	vms = append(vms, pending(vms)...)
	spreadGroup, strictSpread := pve.SpreadGroupSlug(strAny(data["spreadGroup"])), false
	if strAny(data["spreadGroup"]) != "" && spreadGroup == "" {
		return nil, nil, nil, httpx.BadRequest("Spread group names use letters, digits and dashes")
	}
	if v, ok := data["spreadStrict"].(bool); ok {
		strictSpread = v && spreadGroup != ""
	}
	target, serr := pve.PickNode(nodes, vms, pve.SchedReq{
		VCPUs: fl.VCPUs, RAMMb: int64(fl.RAMMb), OvercommitCPU: es.PVEOvercommitCPU(),
		AllowedNodes: pl.allowed, GPUSets: gpuSets,
		Storage: pl.storage, DiskBytes: int64(diskGb) << 30, HeadroomPct: es.PVEStorageHeadroomPct(),
		ReserveMem: reserve,
		SpreadPool: ps.PoolFor(proj.ID), SpreadGroup: spreadGroup, SpreadStrict: strictSpread,
	})
	if serr != nil {
		if strictSpread {
			return nil, nil, nil, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("Every node that can host this server already runs a member of spread group %q", spreadGroup))
		}
		msg := "No capacity available for this flavor (CPU, RAM, GPU or free disk space)"
		if ap != nil && ap.node != "" {
			msg += fmt.Sprintf(" on node %s, where this appliance must run: its network is a simple zone, whose traffic stays on one node", ap.node)
		} else if len(pl.allowed) == 1 && pl.allowed[tpl.Node] {
			msg += fmt.Sprintf(" on node %s, the only node image %q can be created on", tpl.Node, tpl.Name)
		}
		return nil, nil, nil, httpx.NewError(http.StatusConflict, http.StatusConflict, msg)
	}
	gpus := gpuSets[target]
	if perr := h.pvePlaced(locked, reservation, target, gpus.MappingIDs()); perr != nil {
		slog.Error("pve create: record the place of a server", "project", proj.ID, "serviceId", es.ID, "err", perr)
		return nil, nil, nil, errQuotaUsageUnavailable()
	}
	unlock()
	// A per-node copy on the target clones locally; otherwise the primary clones across (shared).
	tplVMID, tplNode := tpl.VMID, tpl.Node
	if id := tpl.OnNode(target); id != 0 {
		tplVMID, tplNode = id, target
	}
	// "" (no profile) = full clone onto the template's storage on the target.
	cloneStorage := profiles[profileSlug].StorageFor(target)
	// SSH key (cloud-init): resolve the user's stored KEYPAIR by name.
	sshKeys := ""
	if kn := strAny(data["keyName"]); kn != "" {
		if pub := h.pveKeypairPublicKey(ctx, es.ID, u, kn); pub != "" {
			sshKeys = pub
		} else {
			return nil, nil, nil, httpx.BadRequest("Keypair not found")
		}
	}
	// Security groups: the user's pick (names or ids), else the project default.
	var groups []string
	var gerr error
	if ap == nil {
		groups, gerr = ps.ServerSecurityGroups(ctx, proj.ID, strSlice(data["securityGroupNames"]), es.PVENetworkConfig().CIDRPool)
	}
	var notFound *pve.SecurityGroupNotFoundError
	if errors.As(gerr, &notFound) {
		return nil, nil, nil, httpx.BadRequest("Security group not found: " + notFound.Ref)
	}
	if gerr != nil {
		return nil, nil, nil, upstreamErr(computeBackend, gerr)
	}
	// A vnet whose zone has no DHCP (EVPN, VLAN): the platform allocates net0's address.
	plan := &pveServerPlan{ReservationID: reservation, By: u.Sub, ByName: u.FullName()}
	cidr, gateway, first, last, static, serr := ps.VnetStaticPoolFor(ctx, bridge, pveWantedSubnet(data))
	if serr != nil {
		return nil, nil, nil, upstreamErr(computeBackend, serr)
	}
	if ap != nil && !static {
		return nil, nil, nil, httpx.BadRequest("A load balancer needs a network whose addresses the platform assigns (a network without DHCP)")
	}
	if static {
		if h.publicIPs == nil {
			return nil, nil, nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "IP allocation service not configured")
		}
		plan.Pool = &externalservice.PVEPublicNetwork{ID: bridge, CIDR: cidr, Gateway: gateway, Ranges: []string{first + "-" + last}}
	}
	// User-data, vendor-data or instance metadata need the platform's own seed.
	userData := strAny(data["userData"])
	if len(userData) > maxUserData {
		return nil, nil, nil, httpx.BadRequest(fmt.Sprintf("User data must be at most %d bytes", maxUserData))
	}
	metadata, herr := h.pveSeedMetadata(ctx, es.ID, h.pveRegion(proj, es), data)
	if herr != nil {
		return nil, nil, nil, herr
	}
	loginUser := strAny(data["adminUser"])
	if loginUser != "" && (strAny(data["adminPass"]) == "" || !seedLoginUserRe.MatchString(loginUser)) {
		return nil, nil, nil, httpx.BadRequest("A login user needs a password and a name of lowercase letters, digits, - and _")
	}
	if herr := pvePasswordErr(strAny(data["adminPass"])); herr != nil {
		return nil, nil, nil, herr
	}
	// The password is kept as its hash only, which is all the seed and PVE's cipassword need.
	passwordHash := ""
	if pass := strAny(data["adminPass"]); pass != "" {
		b, berr := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
		if berr != nil {
			return nil, nil, nil, berr
		}
		passwordHash = string(b)
	}
	seedIn := pveSeedInput{Name: name, UserData: userData, PasswordHash: passwordHash, LoginUser: loginUser, SSHKeys: sshKeys, Metadata: metadata}
	if pveNeedsSeed(es, seedIn) {
		if h.seeds == nil {
			return nil, nil, nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "Server seed store not configured")
		}
		plan.Seed, plan.StaticSeed = &seedIn, static
	}
	plan.Req = pve.CreateServerReq{
		SpreadGroup:    spreadGroup,
		LoadBalancerID: lbID,
		ProjectID:      proj.ID,
		Region:         h.pveRegion(proj, es),
		Name:           name,
		Spec: pve.ServerSpec{
			// The disk the quota holds: the server's row counts it until the disk has a row of its own (pveUsageOf).
			Slug: fl.Slug, VCPUs: fl.VCPUs, RAMMb: fl.RAMMb, DiskGb: diskGb,
			StorageProfile: profileSlug, GPUModel: fl.GPUModel, GPUCount: fl.GPUCount,
		},
		TemplateVMID:   tplVMID,
		TemplateNode:   tplNode,
		ImageSlug:      tpl.Slug,
		TargetNode:     target,
		Storage:        cloneStorage,
		Bridge:         bridge,
		GPUMappingIDs:  gpus.MappingIDs(),
		GPU:            pve.GPURow(gpus.Slots),
		SSHKeys:        sshKeys,
		Password:       passwordHash,
		RootDiskGiB:    rootGiB,
		SecurityGroups: groups,
		EgressDeny:     egress == egressDeny,
	}
	planned = true
	return plan, ps, releaseQuota, nil
}

// pveRunPlan builds the planned server: the clone and all that follows, minutes. What it allocated for a server that
// is not made (its address, its seed, its egress record) is given back, even once ctx ended (a stop of its process): the
// next run allocates again. A VM that may still be there keeps them (VMLeftError), and so does one whose job lost its
// lease: the next run gives them back. They are found by vmid, and the VM is gone by then: only what is from before its
// destroy is this create's (releaseBuild).
func (h *Handler) pveRunPlan(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService, proj *Project, plan *pveServerPlan, ap *pveAppliance) (*cloud.CloudResource, error) {
	req := plan.Req
	req.StillWanted = h.stillWanted(proj.ID)
	if req.SourceOK == nil {
		req.SourceOK = h.cloneSourceOK(ps, es, proj, plan.Req)
	}
	holder, last := 0, time.Time{} // the vmid something was allocated under, and when the last of it was
	// The database compares times by the microsecond: a millisecond on top puts what was just made before last.
	held := func() { last = time.Now().UTC().Add(time.Millisecond) }
	if req.EgressDeny {
		record := h.egressCreateStep(es, proj, &user.User{Sub: plan.By})
		req.RecordEgress = func(ctx context.Context, vmid int, uuid string) error {
			holder = vmid
			defer held()
			return record(ctx, vmid, uuid)
		}
	}
	if plan.Pool != nil {
		pool := *plan.Pool
		req.AssignIP = func(ctx context.Context, vmid int) (string, int, string, error) {
			holder = vmid
			defer held()
			a, err := h.publicIPs.Allocate(ctx, es.ID, proj.ID, strconv.Itoa(vmid), "net0", pool)
			if err != nil {
				return "", 0, "", err
			}
			return a.IP, a.Prefix, pool.Gateway, nil
		}
	}
	if plan.Seed != nil {
		write := h.pveSeedStep(ps, es, proj, *plan.Seed, plan.StaticSeed, held)
		req.Seed = func(ctx context.Context, node string, vmid int, uuid string) error {
			holder = vmid
			if ap != nil {
				err := ap.beforeBoot(ctx, ps, node, vmid)
				held()
				if err != nil {
					return err
				}
			}
			if ctx.Err() != nil { // write waits past the end of ctx, to start nothing then
				return context.Cause(ctx)
			}
			return write(ctx, node, vmid, uuid)
		}
	} else if ap != nil {
		req.Seed = func(ctx context.Context, node string, vmid int, _ string) error {
			defer held()
			return ap.beforeBoot(ctx, ps, node, vmid)
		}
	}
	cr, cerr := ps.CreateServer(ctx, req)
	if cerr != nil {
		var left *pve.VMLeftError
		if errors.As(cerr, &left) {
			slog.Error("pve create: vm left behind, keeping its addresses", "project", proj.ID, "vmid", left.VMID, "err", cerr)
			if ap != nil {
				ap.left = left
			}
		} else if holder != 0 {
			h.releaseBuild(context.WithoutCancel(ctx), ps, es, proj.ID, plan, holder, last)
		}
		var he *httpx.HTTPError
		if errors.As(cerr, &he) { // the pool ran out
			return nil, he
		}
		return nil, pveVolumeErr(cerr)
	}
	cr.ServiceID = es.ID
	return cr, nil
}

// stillWanted asks the gate of a create once more, on the project as it is now: a create runs for minutes, and the
// project's deletion or suspension may have started since the request passed the gate. A project that cannot be read
// refuses too: a server left in a project on its way out runs with nothing to remove it.
func (h *Handler) stillWanted(projectID string) func(context.Context) error {
	if !h.hasRepo() {
		return nil
	}
	return func(ctx context.Context) error {
		cur, err := h.svc.GetProjectByID(ctx, projectID)
		if err != nil {
			return err
		}
		return refuseNewUsage(cur)
	}
}

// pveImageCatalog is the provider's public images: tagged templates read live from the cluster plus
// config.templates. A cluster that cannot be read leaves only the configured pins.
func (h *Handler) pveImageCatalog(ctx context.Context, es *externalservice.ExternalService) []externalservice.PVETemplate {
	var rows []pve.ClusterResource
	if ps, err := h.pveFor(es); err == nil {
		if rows, err = ps.C.ClusterResources(ctx, "vm"); err != nil {
			slog.Warn("template discovery failed", "service", es.ID, "err", err)
		}
	}
	return es.PVEImages(rows)
}

// pveArchiveStaleRow archives a row still sitting on a vmid PVE just handed out to a new object (the
// old one went away less than a sample ago): the upsert would otherwise give the new object the old
// row and bill item, possibly another project's. The vmid was free when the create started, so only
// a row older than that is stale; a younger one is the sampler having seen this very VM.
func (h *Handler) pveArchiveStaleRow(ctx context.Context, cr *cloud.CloudResource, started time.Time) {
	old, err := h.cloud.FindByServiceIDAndExternalID(ctx, cr.ServiceID, cr.ExternalID)
	if err != nil || old == nil || (old.CreatedAt != nil && !old.CreatedAt.Before(started)) {
		return
	}
	if err := h.cloud.DeleteAndArchive(ctx, old, time.Now().UTC()); err != nil {
		slog.Error("pve create: archive stale row", "externalId", cr.ExternalID, "err", err)
	}
}

// pveResolveTemplate maps imageId → a clone source: an admin catalog slug, or a
// project-owned template (numeric vmid whose cached IMAGE row proves ownership).
func (h *Handler) pveResolveTemplate(ctx context.Context, es *externalservice.ExternalService, proj *Project, imageID string) (*externalservice.PVETemplate, *httpx.HTTPError) {
	return h.pveResolveTemplateIn(ctx, es, proj, imageID, h.pveImageCatalog(ctx, es))
}

// pveResolveTemplateIn is pveResolveTemplate over a catalog the caller read.
func (h *Handler) pveResolveTemplateIn(ctx context.Context, es *externalservice.ExternalService, proj *Project, imageID string, catalog []externalservice.PVETemplate) (*externalservice.PVETemplate, *httpx.HTTPError) {
	if imageID == "" {
		return nil, httpx.BadRequest("imageId is required")
	}
	for _, t := range catalog {
		if t.Slug == imageID {
			tpl := t
			if tpl.Copies == nil {
				// The catalog knows a pin's own disk only while the cluster lists the template. The quota counts it, so
				// here its config has to say.
				ps, err := h.pveFor(es)
				if err != nil {
					return nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox client not ready").WithCause(err)
				}
				cfg, err := ps.C.GetVMConfig(ctx, tpl.Node, tpl.VMID)
				if err != nil {
					return nil, imageUnavailableErr(tpl.Name, err)
				}
				tpl.MinDiskGb = max(tpl.MinDiskGb, pve.BootDiskGiB(cfg))
			}
			return &tpl, nil
		}
	}
	// Project template: the cached IMAGE row is the ownership proof.
	if vmid, err := strconv.Atoi(imageID); err == nil {
		cr, err := h.cloud.FindByServiceIDAndExternalID(ctx, es.ID, imageID)
		if err == nil && cr != nil && cr.Type == cloud.TypeImage && cr.ProjectID == proj.ID {
			img, _ := cr.Data["image"].(map[string]any)
			node, minDisk := strAny(img["node"]), intAny(img["min_disk"])
			if node == "" {
				// The sync stamps availabilityZone-less images; fall back to a live pool scan.
				if ps, err := h.pveFor(es); err == nil {
					if vm, rerr := ps.ResolveVM(ctx, proj.ID, imageID); rerr == nil && vm != nil {
						node = vm.Node
						minDisk = max(minDisk, int(vm.MaxDisk>>30))
					}
				}
			}
			if node != "" {
				return &externalservice.PVETemplate{Slug: imageID, Name: strAny(img["name"]), VMID: vmid, Node: node, MinDiskGb: minDisk}, nil
			}
		}
	}
	return nil, httpx.BadRequest("Unknown image")
}

// imageUnavailableErr is the answer when the template behind an image cannot be read.
func imageUnavailableErr(name string, cause error) *httpx.HTTPError {
	return httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("Image %q is not available right now", name)).WithCause(cause)
}

// pvePlan is a create's placement input for pve.PickNode.
type pvePlan struct {
	allowed map[string]bool                 // nil = any node
	storage map[string]pve.StorageNodeState // nil = no profile, no free-space filter
}

// pvePlacement derives where a server may be created. The profile (when configured) restricts
// placement to the nodes where its storage is active and feeds the free-space filter. PVE clones
// to another node (target=<node>) only when every template volume is on shared storage AND the
// clone's target storage is shared too ("can't clone to non-shared storage"; with no profile the
// clone lands on the template's own, shared, storages). Any other node gets nothing, so a local
// template or a local profile pins the clone to the template's node, and a profile not active
// there fails with 409 instead of a clone-time 502.
func pvePlacement(tpl *externalservice.PVETemplate, tplShared bool, profileSlug string, profiles map[string]externalservice.PVEStorageProfile, caps map[string]pve.StorageCapability) (pvePlan, *httpx.HTTPError) {
	var pl pvePlan
	profile, hasProfile := profiles[profileSlug]
	if hasProfile {
		if !profile.BootDisk() {
			return pl, httpx.NewError(http.StatusConflict, http.StatusConflict, pveNoBootDiskMsg(profile)+"; choose a flavor on another storage profile")
		}
		pl.storage = profile.Placement(caps)
		if len(pl.storage) == 0 {
			return pl, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("Storage profile %q has no active storage on any node", profileSlug))
		}
	}
	if !hasProfile {
		if !tplShared {
			pl.allowed = map[string]bool{tpl.Node: true}
			for node := range tpl.Copies {
				pl.allowed[node] = true
			}
		}
		return pl, nil
	}
	pl.allowed = map[string]bool{}
	for node := range pl.storage {
		if tpl.OnNode(node) != 0 || (tplShared && caps[profile.StorageFor(node)].Shared) {
			pl.allowed[node] = true
		}
	}
	if len(pl.allowed) == 0 {
		return pl, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf(
			"Image %q can only be cloned on node %s (Proxmox clones to another node only from shared to shared storage), where storage profile %q is not available; the operator must enable the profile on %s or use shared storage",
			tpl.Name, tpl.Node, profileSlug, tpl.Node))
	}
	return pl, nil
}

// pveNoBootDiskMsg explains why a profile refuses boot disks (plan S18).
func pveNoBootDiskMsg(p externalservice.PVEStorageProfile) string {
	if p.Capacity() {
		return fmt.Sprintf("Storage profile %q (%s) is HDD capacity storage and cannot hold a boot disk", p.Slug, p.DisplayName())
	}
	return fmt.Sprintf("Storage profile %q (%s) does not allow boot disks", p.Slug, p.DisplayName())
}

// pveCapacityDisk returns the first attached disk (not unusedN, not a CD-ROM) of a VM config whose
// storage is capacity class, or nil. Such a VM cannot be snapshotted into an image (plan S18:
// no snapshots on capacity; protection there is vzdump/PBS).
func pveCapacityDisk(cfg pve.VMConfig, classOf func(storage string) string) *pve.VMDisk {
	disks := pve.ParseDisks(cfg)
	sort.Slice(disks, func(i, j int) bool { return disks[i].Slot < disks[j].Slot })
	for i, d := range disks {
		if d.CDROM || strings.HasPrefix(d.Slot, "unused") || d.Storage == "" {
			continue
		}
		if classOf(d.Storage) == pve.ClassCapacity {
			return &disks[i]
		}
	}
	return nil
}

// pveResolveBridge maps the wizard's first network interface (the row's external id, the vnet;
// the API also takes the cache id) to the project's vnet ("" = not one of its networks). The row of a network on
// another provider is refused (otherLocationErr).
func (h *Handler) pveResolveBridge(ctx context.Context, es *externalservice.ExternalService, proj *Project, data map[string]any) (string, *httpx.HTTPError) {
	var netID string
	if ifs, ok := data["networkInterfaces"].([]any); ok && len(ifs) > 0 {
		if m, ok := ifs[0].(map[string]any); ok {
			netID = strAny(m["uuid"])
		}
	}
	if netID == "" {
		if ids, ok := data["networkIds"].([]any); ok && len(ids) > 0 {
			netID = strAny(ids[0])
		}
	}
	if netID == "" {
		return "", nil
	}
	cr, err := h.cloud.FindByServiceIDAndExternalID(ctx, es.ID, netID)
	if err != nil || cr == nil {
		cr, err = h.cloud.FindByID(ctx, netID)
	}
	if err != nil || cr == nil || cr.ProjectID != proj.ID || cr.Type != cloud.TypeNetwork {
		return "", nil
	}
	if herr := h.otherLocationErr(ctx, proj, es, cr); herr != nil {
		return "", herr
	}
	if net, ok := cr.Data["network"].(map[string]any); ok {
		return strAny(net["vnet"]), nil
	}
	return "", nil
}

// pveWantedSubnet is the subnet the wizard picked for the first NIC ("" = the network's first one).
func pveWantedSubnet(data map[string]any) string {
	if ifs, ok := data["networkInterfaces"].([]any); ok && len(ifs) > 0 {
		if m, ok := ifs[0].(map[string]any); ok {
			return strAny(m["subnet"])
		}
	}
	return ""
}

// pveKeypairPublicKey resolves a user's stored keypair public key by name.
func (h *Handler) pveKeypairPublicKey(ctx context.Context, svcID string, u *user.User, name string) string {
	uid := u.ID
	if uid == "" {
		uid = u.Sub
	}
	cr, err := h.cloud.FindByServiceIDAndExternalID(ctx, svcID, name+"_"+uid)
	if err != nil || cr == nil || cr.Type != cloud.TypeKeypair {
		return ""
	}
	if kp, ok := cr.Data["keypair"].(map[string]any); ok {
		return strAny(kp["public_key"])
	}
	return ""
}

// pveCreateKeypair is platform-only: store (or generate) an SSH keypair as a
// user-scoped cache row. A generated private key is returned ONCE via
// ephemeralData (never persisted).
func (h *Handler) pveCreateKeypair(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, data map[string]any) {
	name := strAny(data["name"])
	if name == "" {
		h.fail(w, httpx.BadRequest("name is required"))
		return
	}
	uid := u.ID
	if uid == "" {
		uid = u.Sub
	}
	pubKey := strings.TrimSpace(strAny(data["publicKey"]))
	var privPEM string
	if pubKey == "" {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			h.fail(w, err)
			return
		}
		sshPub, err := ssh.NewPublicKey(pub)
		if err != nil {
			h.fail(w, err)
			return
		}
		pubKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
		block, err := ssh.MarshalPrivateKey(priv, "")
		if err != nil {
			h.fail(w, err)
			return
		}
		privPEM = string(pem.EncodeToMemory(block))
	} else if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pubKey)); err != nil {
		msg := "publicKey is not a valid SSH public key"
		if strings.HasPrefix(pubKey, "ssh-dss ") {
			msg = "ssh-dss (DSA) keys are no longer accepted: use an ed25519, ecdsa or rsa key"
		}
		h.fail(w, httpx.BadRequest(msg))
		return
	}
	now := time.Now().UTC()
	cr := &cloud.CloudResource{
		ServiceID: es.ID, Region: h.pveRegion(proj, es), Type: cloud.TypeKeypair,
		UserID: uid, ExternalID: name + "_" + uid,
		Data: map[string]any{"keypair": map[string]any{
			"name": name, "public_key": pubKey, "fingerprint": sshFingerprint(pubKey),
		}},
		CreatedAt: &now, UpdatedAt: &now,
	}
	saved, err := h.cloud.Insert(r.Context(), cr)
	if err != nil {
		h.fail(w, err)
		return
	}
	if privPEM != "" {
		saved.EphemeralData = map[string]any{"privateKey": privPEM}
	}
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_CREATE", "", saved)
	httpx.OK(w, *saved)
}

// --- delete ---

// pveDeleteResource deletes one cached resource on a proxmox provider.
func (h *Handler) pveDeleteResource(ctx context.Context, es *externalservice.ExternalService, proj *Project, cr *cloud.CloudResource, deleteVolumes bool) error {
	ctx = context.WithoutCancel(ctx) // see pveCreate
	switch cr.Type {
	case cloud.TypeServer:
		if cr.PendingCreate() {
			if herr := pendingServerErr(cr, true); herr != nil {
				return herr
			}
			return nil // a failed create: there is no VM, only its row goes
		}
		if h.pveFor == nil {
			return fmt.Errorf("proxmox service not configured")
		}
		ps, err := h.pveFor(es)
		if err != nil {
			return err
		}
		marked := map[string]*keptMark{}
		defer h.pveUnmarkKept(ctx, proj, marked) // on every way out, a panic included
		var kept []pve.KeptVolume
		// The number is free once the VM is gone, and what is made under it from began on can be the next server's.
		var began time.Time
		retire := func(ctx context.Context) error {
			began = time.Now().UTC()
			// Marked here, with the seed lock held: a mark set before would hold the project's sync back for that wait too.
			if !deleteVolumes {
				h.pveMarkKept(ctx, ps, es, proj, cr.ExternalID, marked)
			}
			var err error
			if kept, err = ps.RetireServer(ctx, proj.ID, cr.ExternalID, es.PVEBackupStorage(), !deleteVolumes); err != nil {
				return err
			}
			h.pveReleaseSeed(ctx, ps, es.ID, cr.ExternalID, began)
			h.forgetStaleEgress(ctx, es.ID, cr.ExternalID, began)
			if h.pveReservations != nil {
				// What a failed restore held. A server that has the number by now is not built yet, so it restores nothing.
				if _, err := h.pveReservations.col.DeleteMany(context.WithoutCancel(ctx), gpuHolds(es.ID, cr.ExternalID)); err != nil {
					slog.Warn("release the GPUs of a deleted server", "server", cr.ExternalID, "err", err)
				}
			}
			return nil
		}
		if h.seeds != nil {
			err = h.seeds.artifacts.Locked(ctx, es.ID, retire)
		} else {
			err = retire(ctx)
		}
		h.pveFollowKept(ctx, ps, es, proj, cr.ExternalID, kept, marked) // also after a failure: what was moved is on the holder
		h.pveUnmarkKept(ctx, proj, marked)                              // a mark protects nothing past the follow
		if err != nil {
			return err
		}
		// The VM and its public NIC are gone: its addresses go back to the pool. A
		// failure only leaks the address (teardown frees it), so it never fails the
		// delete of a VM that is already destroyed.
		if h.publicIPs != nil {
			if err := h.publicIPs.ReleaseServerBefore(ctx, es.ID, proj.ID, cr.ExternalID, began); err != nil {
				slog.Error("pve delete: release public IPs", "project", proj.ID, "server", cr.ExternalID, "err", err)
			}
		}
		h.pveArchiveServerVolumes(ctx, es, proj, cr.ExternalID)
		h.pveSyncVolumes(ctx, es, proj) // a kept volume whose row could not follow it gets a new one
		return nil
	case cloud.TypeImage:
		// A project template is a qemu template VM in the pool — same destroy path.
		if h.pveFor == nil {
			return fmt.Errorf("proxmox service not configured")
		}
		ps, err := h.pveFor(es)
		if err != nil {
			return err
		}
		return ps.DeleteServer(ctx, proj.ID, cr.ExternalID)
	case cloud.TypeFloatingIP:
		// The row is derived from the allocation: deleting it detaches the NIC behind it. A VM
		// already gone just gives the address back.
		ps, err := h.pveFor(es)
		if err != nil {
			return err
		}
		if h.publicIPs == nil {
			return fmt.Errorf("public IP service not configured")
		}
		fip, _ := cr.Data["floatingIp"].(map[string]any)
		serverID := strAny(fip["server_id"])
		vm, err := ps.ResolveVM(ctx, proj.ID, serverID)
		if err != nil {
			return err
		}
		if vm == nil {
			return h.publicIPs.ReleaseServer(ctx, es.ID, serverID)
		}
		if err := h.pveDetachPublicNIC(ctx, ps, es, proj, vm, serverID); err != nil {
			return err
		}
		h.pveReseed(ctx, ps, es, proj.ID, serverID, vm.Node)
		return nil
	case cloud.TypeLoadBalancer:
		return h.pveDeleteLoadBalancer(ctx, es, proj, cr)
	case cloud.TypeKeypair:
		return nil // platform-only row; the archive below is the whole delete
	case cloud.TypeNetwork:
		return errPVENetworkDelete // routed through pveDeleteNetwork (needs the lock + guard)
	case cloud.TypeSecurityGroup:
		ps, err := h.pveFor(es)
		if err != nil {
			return err
		}
		if sg, _ := cr.Data["securityGroup"].(map[string]any); strAny(sg["name"]) == pve.DefaultSecurityGroupName {
			return httpx.NewError(http.StatusConflict, http.StatusConflict, "The default security group cannot be deleted")
		}
		// Only the group of a cluster the project has: a group of that form from before the names were reserved is
		// the tenant's own.
		sg, _ := cr.Data["securityGroup"].(map[string]any)
		if held, err := h.isClusterGroup(ctx, proj.ID, strAny(sg["name"])); err != nil {
			return err
		} else if held {
			return httpx.NewError(http.StatusConflict, http.StatusConflict, "This security group belongs to a Kubernetes cluster and is deleted with it")
		}
		// The service refuses (409) while a VM references the group, naming every one, or a rule of another group
		// allows its members, under the lock an attach takes (pve.DeleteSecurityGroup).
		return ps.DeleteSecurityGroup(ctx, proj.ID, cr.ExternalID)
	case cloud.TypeVolume:
		if herr := csiVolumeGuard(cr); herr != nil {
			return herr
		}
		// Only a detached disk (unusedN) is deleted on its own; an attached one is 409.
		ps, err := h.pveFor(es)
		if err != nil {
			return err
		}
		vol, _ := cr.Data["volume"].(map[string]any)
		if err := ps.DeleteVolume(ctx, proj.ID, intAny(vol["vmid"]), cr.ExternalID); err != nil {
			return pveVolumeErr(err)
		}
		return nil
	default:
		return fmt.Errorf("resource type %q is not supported on a Proxmox provider", cr.Type)
	}
}

// pendingServerErr refuses a write on the row of a server whose create has not made it (cloud_server_job_pve.go): no
// VM is there yet. The row of a failed create may be deleted, which removes only the row (nil).
func pendingServerErr(cr *cloud.CloudResource, deleting bool) *httpx.HTTPError {
	switch {
	case !serverCreateFailedRow(cr):
		return errServerBuilding // the answer of a VM still under its build name, with its Retry-After
	case deleting:
		return nil
	}
	return httpx.NewError(http.StatusConflict, http.StatusConflict, "The create of this server failed. Delete it and create it again")
}

// keptMark is a volume row a server's delete wrote its mark on: row.MovingSince is that mark. set says the write is
// known to be applied, and only then may the row follow its disk; a write that answered an error is only cleared.
type keptMark struct {
	row *cloud.CloudResource
	set bool
}

// pveMarkKept marks the rows of a server's data volumes as moving, for a delete that keeps them, and puts the rows it
// wrote a mark on into marked, by volid. The delete's own tasks have the task poller sync the project, and a sync
// between a disk's move and pveFollowKept archived the unmarked row, whose volid was gone (see AttachVolumeRow).
// A retype or an attach of the same volume holds no lock this delete holds: each marks in its handler, as here, and
// takes the project's holder lease later, in the service. So the delete marks only a row that still has the mark it
// read (MarkMovingIfUnchanged): none, or one past MoveKeepFor, which is a dead move's to a retype and an attach too.
// A row a running move has marked is left out, and its volume gets a new row, as before. pveUnmarkKept clears only
// the mark set here. Two things are not this delete's to prevent: a successful follow ends whatever mark the row has
// then (ChangeExternalID), and a retype or an attach that read the row before this mark writes its own over it, without
// a condition, and clears it when it ends. A sync can then archive the row before the follow, and the volume gets a
// new row, as before; no mark is left.
// ponytail: a process that dies between here and pveUnmarkKept leaves the marks, as a retype or an attach that dies
// leaves its own. So does a clear that fails after the follow and again when the delete returns, with the process
// alive: each failure is logged as "pve delete: clear the move mark". Nothing ends such a mark by itself, at any
// age. While one VOLUME row of a project is marked the project is unproved at every sync (pve.vmInventory.verify):
// its volume reconcile is refused, and with it what docs/vm-inventory-safety.md lists under "What an unproved
// inventory holds back", the provider's seed sweep included. A retried delete ends the mark when it succeeds (the
// row is archived with the server's), and past MoveKeepFor also when it fails after this marking (it took the mark
// over). With no retry the mark stays until the repair in that document. Have the reconcile take a mark past
// MoveKeepFor for none, as providers.Reconcile does, when that happens on a site.
func (h *Handler) pveMarkKept(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService, proj *Project, serverExtID string, marked map[string]*keptMark) {
	rows, err := h.cloud.FindByServiceProjectAndType(ctx, es.ID, proj.ID, cloud.TypeVolume)
	if err != nil {
		slog.Warn("pve delete: mark the kept volumes' rows", "project", proj.ID, "server", serverExtID, "err", err)
		return
	}
	// The boot disk as KeepServerVolumes will read it, not the row's bootable: that is as old as the last sync, and says
	// something else after the VM's boot order was changed. With no answer every row is marked: a mark too many is cleared.
	boot := ""
	if vm, err := ps.ResolveVM(ctx, proj.ID, serverExtID); err == nil && vm != nil {
		if cfg, err := ps.C.GetVMConfig(ctx, vm.Node, vm.VMID); err == nil {
			for _, d := range pve.ParseDisks(cfg) {
				if d.Boot {
					boot = d.VolID
				}
			}
		}
	}
	now := time.Now().UTC()
	for i := range rows {
		vol, _ := rows[i].Data["volume"].(map[string]any)
		if strconv.Itoa(intAny(vol["vmid"])) != serverExtID || rows[i].ExternalID == boot || rows[i].Moving(now) {
			continue
		}
		ok, err := h.cloud.MarkMovingIfUnchanged(ctx, &rows[i], &now)
		switch {
		case err != nil:
			// The write may be applied all the same. The clear is tried with this stamp, which only this delete wrote.
			slog.Warn("pve delete: mark the kept volume's row", "project", proj.ID, "server", serverExtID, "volume", rows[i].ExternalID, "err", err)
			rows[i].MovingSince = &now
		case !ok:
			slog.Warn("pve delete: another move marked the kept volume's row first", "project", proj.ID, "server", serverExtID, "volume", rows[i].ExternalID)
			continue
		}
		marked[rows[i].ExternalID] = &keptMark{row: &rows[i], set: err == nil}
	}
}

// pveUnmarkKept ends the marks in marked that are still on their rows, and takes out what it has dealt with: a
// clear that failed is tried again by the next call. A mark another move has set over one since is that move's, and
// stays.
func (h *Handler) pveUnmarkKept(ctx context.Context, proj *Project, marked map[string]*keptMark) {
	for volID, m := range marked {
		if _, err := h.cloud.MarkMovingIfUnchanged(ctx, m.row, nil); err != nil {
			slog.Error("pve delete: clear the move mark", "project", proj.ID, "volume", volID, "err", err)
			continue
		}
		delete(marked, volID)
	}
}

// pveFollowKept has the row of each volume a server's delete kept follow its disk onto the holder, and takes it out
// of marked: the move ends its mark. A kept volume is still the tenant's volume: archiving its row and letting the
// sync insert one for the new volid showed a new volume after the delete, under a new id, without the name it had
// been given, with a new creation date and bill item (see AttachVolumeRow). Only a row this delete marked follows:
// the mark kept a sync from archiving it once the disk had moved.
// A volume that is not followed keeps its row where it was, and gets a new one as before.
func (h *Handler) pveFollowKept(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService, proj *Project, serverExtID string, kept []pve.KeptVolume, marked map[string]*keptMark) {
	// How often a volume is not followed is read off this line.
	skip := func(k pve.KeptVolume, reason string, err error) {
		slog.Warn("pve delete: the kept volume's row does not follow it", "project", proj.ID, "server", serverExtID, "volume", k.VolID, "reason", reason, "err", err)
	}
	var follow []pve.KeptVolume
	for _, k := range kept {
		if m := marked[k.VolID]; m == nil || !m.set {
			skip(k, "this delete has no mark on its row: it has none, another move's mark is on it, or the mark could not be written", nil)
			continue
		}
		follow = append(follow, k)
	}
	if len(follow) == 0 {
		return
	}
	prov := ps.VolumeSyncProvider(h.pveRegion(proj, es), proj.ID, es.PVEVolumeProfileFunc())
	var rows []cloud.CloudResource
	at := func(k pve.KeptVolume) int {
		return slices.IndexFunc(rows, func(r cloud.CloudResource) bool {
			vol, _ := r.Data["volume"].(map[string]any)
			return intAny(vol["vmid"]) == k.Holder && strAny(vol["slot"]) == k.Slot
		})
	}
	// The holder can be seconds old, and until /cluster/resources lists it the project's disks cannot be listed, or
	// are listed without its own: asked again as often as for a volume just created (pveCreatedVolume). A mark does
	// not have the holder listed sooner, so the wait stays, for the volumes that can follow only. The marks are held
	// through it: up to 10 s more of the project unproved, after the whole retire.
	var err error
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			time.Sleep(2 * time.Second)
		}
		if rows, err = prov.ListReadable(ctx); err == nil && !slices.ContainsFunc(follow, func(k pve.KeptVolume) bool { return at(k) < 0 }) {
			break
		}
	}
	for _, k := range follow {
		if err != nil {
			skip(k, "the project's disks cannot be listed", err)
			continue
		}
		i := at(k)
		if i < 0 {
			skip(k, "no disk in its slot on the holder", nil)
			continue
		}
		// The slot alone does not say the disk there is the one this delete moved: a reassign keeps storage and size.
		cr := marked[k.VolID].row
		was, _ := cr.Data["volume"].(map[string]any)
		is, _ := rows[i].Data["volume"].(map[string]any)
		if strAny(was["storage"]) != strAny(is["storage"]) || intAny(was["size"]) != intAny(is["size"]) {
			skip(k, "the disk on the holder has another storage or size", nil)
			continue
		}
		// ChangeExternalID removes any row of this project under the new volid, with no history entry (a row of another
		// project it leaves: ExternalIDHeldError). Only the one a sync made of this disk while the delete ran may go: a
		// VOLUME row of this project, not older than the mark. Any other (a stale row, another project's on a reused
		// vmid) is not this delete's to remove.
		taken, ferr := h.cloud.FindByServiceIDAndExternalID(ctx, es.ID, rows[i].ExternalID)
		if ferr != nil || taken != nil && (taken.ProjectID != proj.ID || taken.Type != cloud.TypeVolume || taken.CreatedAt == nil || taken.CreatedAt.Before(*cr.MovingSince)) {
			skip(k, "the new volid has a row that is not this project's volume row made since the delete marked", ferr)
			continue
		}
		if cerr := h.cloud.ChangeExternalID(ctx, cr, rows[i].ExternalID); cerr != nil {
			skip(k, "the row could not be moved", cerr)
			continue
		}
		delete(marked, k.VolID)
		// What the row says of the disk follows at once: a reconcile that found the server's identity on it would
		// take the disk for a new one and replace the row (see pveFollowVolume).
		h.pveUpsertRows(ctx, es, rows[i:i+1])
	}
}

// pveArchiveServerVolumes drops the VOLUME rows of a destroyed server: its disks went with it, and billing of their
// rows must stop now rather than at the next sync. The row of a kept volume has followed it to the holder by now.
func (h *Handler) pveArchiveServerVolumes(ctx context.Context, es *externalservice.ExternalService, proj *Project, serverExtID string) {
	rows, err := h.cloud.FindByServiceProjectAndType(ctx, es.ID, proj.ID, cloud.TypeVolume)
	if err != nil {
		slog.Error("pve delete: list volumes", "project", proj.ID, "server", serverExtID, "err", err)
		return
	}
	now := time.Now().UTC()
	for i := range rows {
		vol, _ := rows[i].Data["volume"].(map[string]any)
		if strconv.Itoa(intAny(vol["vmid"])) != serverExtID {
			continue
		}
		if err := h.cloud.DeleteAndArchive(ctx, &rows[i], now); err != nil {
			slog.Error("pve delete: archive volume", "project", proj.ID, "volume", rows[i].ExternalID, "err", err)
		}
	}
}

// --- actions ---

// pveAction handles POST /cloud/{id}/action for proxmox resources. Returns true
// when the action was handled (the caller falls through to 400 otherwise).
func (h *Handler) pveAction(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource, action string, data map[string]any) bool {
	r = r.WithContext(context.WithoutCancel(r.Context())) // see pveCreate
	ctx := r.Context()
	if cr.PendingCreate() {
		h.fail(w, pendingServerErr(cr, false))
		return true
	}
	if cr.Type == cloud.TypeLoadBalancer {
		return h.pveLoadBalancerAction(w, r, u, proj, es, cr, action, data)
	}
	if !lbStopWhileDisabled(proj, cr, action, data) {
		if herr := h.pveApplianceGuard(ctx, es, proj, cr); herr != nil {
			h.fail(w, herr)
			return true
		}
	}
	if cr.Type == cloud.TypeServer && h.pveProtectionAction(w, r, u, proj, es, cr, action) {
		return true
	}
	if action == "INVOKEACTION" {
		action = strings.ToUpper(strAny(data["action"]))
	}
	ps, err := h.pveFor(es)
	if err != nil || ps == nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox client not ready")
		return true
	}
	if h.pvePublicNetworkAction(w, r, u, proj, es, cr, action, data) {
		return true
	}
	if h.pveVolumeAction(w, r, u, proj, es, cr, action, data) {
		return true
	}
	if h.pveSecurityGroupAction(w, r, u, proj, es, cr, action, data) {
		return true
	}
	if h.pveNetworkServers(w, r, proj, es, cr, action) {
		return true
	}
	if h.pveSubnetAction(w, r, u, proj, es, cr, action, data) {
		return true
	}
	if h.pveSnapshotAction(w, r, u, proj, es, cr, action, data) {
		return true
	}
	if h.pveBackupAction(w, r, u, proj, es, cr, action, data) {
		return true
	}
	switch action {
	case "START", "STOP", "SHUTOFF", "SHUTDOWN", "REBOOT", "SOFTREBOOT", "REBOOT_SOFT", "HARDREBOOT", "REBOOT_HARD":
		up, err := ps.PowerAction(ctx, proj.ID, cr.ExternalID, action)
		if err != nil {
			h.fail(w, pveVolumeErr(err))
			return true
		}
		// A new action that Proxmox takes replaces what the last power task left: the row takes this task's digest
		// (pve.UPID.Digest: a UPID names the node and the PVE user, never shown to the tenant) as its last accepted
		// task and the old fault goes before the row is refreshed (KeepRowIdentity would otherwise carry the old
		// fault over). A job of an earlier task writes its fault only while the row still carries that task's
		// digest (cloud.Repo.SetServerFault), so its late failure cannot land on the row after this action.
		task := up.Digest()
		recordErr := h.cloud.SetPowerTask(ctx, cr.ID, task)
		if recordErr != nil {
			slog.Warn("pve power: record the accepted task", "server", cr.ExternalID, "err", recordErr)
		} else {
			cr.PowerTask = task
		}
		pve.ClearServerFault(cr.Data)
		h.pveRefreshServerRow(ctx, ps, proj, cr)
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
		// The task was accepted: follow it in the background. Without the job store (tools, tests), or when the row
		// could not take the task (a job would then have its fault dropped as stale), this request waits for the
		// task, and a timeout keeps its 409.
		if up != "" && (recordErr != nil || !h.serverPowerQueue(ctx, es, proj, cr.ID, cr.ExternalID, string(up), action)) {
			fault, ferr := ps.FollowPowerTask(ctx, proj.ID, cr.ExternalID, up, action)
			if ferr != nil {
				slog.Warn("pve power: task not followed", "server", cr.ExternalID, "err", ferr)
			}
			if fault != "" {
				h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, fault))
				return true
			}
			h.pveRefreshServerRow(ctx, ps, proj, cr)
		}
		httpx.OK(w, map[string]any{"result": *cr})
		return true

	case "RESIZE":
		fl, ferr := h.pveFlavorOf(ctx, strAny(data["flavorId"]))
		if ferr != nil {
			h.fail(w, ferr)
			return true
		}
		if fl.GPUCount > 0 {
			if err := h.enforcePVEGPUQuota(ctx, proj, es, fl, cr); err != nil {
				h.fail(w, err)
				return true
			}
		}
		if err := h.enforcePVEQuota(ctx, proj, es, pveResizeDemand(cr, fl)); err != nil {
			h.fail(w, err)
			return true
		}
		if err := ps.ResizeServer(ctx, proj.ID, cr.ExternalID, pve.ServerSpec{
			Slug: fl.Slug, VCPUs: fl.VCPUs, RAMMb: fl.RAMMb, DiskGb: fl.DiskGb,
			StorageProfile: fl.StorageProfile, GPUModel: fl.GPUModel, GPUCount: fl.GPUCount,
		}, es.PVEStorageHeadroomPct(), es.PVEGPUAliasOf); err != nil {
			h.fail(w, pveVolumeErr(err))
			return true
		}
		h.pveRefreshServerRow(ctx, ps, proj, cr)
		h.pveSyncVolumes(ctx, es, proj) // a larger flavor grew the boot disk: its row holds the size the quota counts
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
		httpx.OK(w, map[string]any{"result": *cr})
		return true

	case "SET_PASSWORD":
		password := strAny(data["password"])
		if password == "" {
			h.fail(w, httpx.BadRequest("password is required"))
			return true
		}
		if herr := pvePasswordErr(password); herr != nil {
			h.fail(w, herr)
			return true
		}
		// The seed's login user is who the tenant logs in as: rotating a password must reach that account.
		var seed *ServerSeed
		if h.seeds != nil {
			var err error
			if seed, err = h.seeds.ForServer(ctx, es.ID, proj.ID, cr.ExternalID); err != nil {
				h.fail(w, err)
				return true
			}
		}
		loginUser := pve.DefaultUserOf(pve.ServerImageSlug(cr.Data))
		if seed != nil {
			loginUser = cmp.Or(seed.LoginUser, loginUser)
		}
		username := cmp.Or(strAny(data["username"]), loginUser)
		if err := ps.SetPassword(ctx, proj.ID, cr.ExternalID, username, password); err != nil {
			h.fail(w, pveVolumeErr(err))
			return true
		}
		// A later rebuild of a seeded server sets the password from its seed: only the user the seed holds it for.
		if seed != nil && seed.PasswordHash != "" && username == loginUser {
			if b, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost); err == nil {
				seed.PasswordHash = string(b)
				if err := h.seeds.put(ctx, seed); err != nil {
					slog.Error("seed password", "server", cr.ExternalID, "err", err)
				}
			}
		}
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
		httpx.OK(w, map[string]any{"result": map[string]any{"username": username}})
		return true

	case "REBUILD":
		vm, verr := ps.ResolveVM(ctx, proj.ID, cr.ExternalID)
		if verr != nil || vm == nil {
			h.fail(w, serverLookupErr(verr))
			return true
		}
		tpl, herr := h.pveResolveTemplate(ctx, es, proj, strAny(data["imageId"]))
		if herr != nil {
			h.fail(w, herr)
			return true
		}
		if tpl.MinDiskGb > gibUp(vm.MaxDisk) { // both rounded up: a server fits the image it was made from
			h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("Image %q needs a disk of at least %d GB", tpl.Name, tpl.MinDiskGb)))
			return true
		}
		srcNode, srcID := tpl.Node, tpl.VMID
		if id := tpl.OnNode(vm.Node); id != 0 {
			srcNode, srcID = vm.Node, id
		}
		req := pve.RebuildReq{ProjectID: proj.ID, ServerID: cr.ExternalID, TemplateVMID: srcID, TemplateNode: srcNode, ImageSlug: tpl.Slug}
		req.SourceOK = h.cloneSourceOK(ps, es, proj, pve.CreateServerReq{ImageSlug: tpl.Slug, TemplateVMID: srcID, TemplateNode: srcNode, TargetNode: vm.Node})
		// Delivered again with a new instance-id: the new disk's cloud-init runs everything once.
		if h.seeds != nil {
			if seed, err := h.seeds.ForServer(ctx, es.ID, proj.ID, cr.ExternalID); err == nil && seed != nil {
				req.Reseed = func(ctx context.Context, node string, _ int) error {
					iid, err := randomHex(8)
					if err != nil {
						return err
					}
					seed.InstanceID, seed.Node = "iid-"+iid, node
					return h.pveWriteSeed(ctx, ps, es, seed, "")
				}
			}
		}
		destroyed, err := ps.RebuildServer(ctx, req)
		// The boot disk is a new one with a new volid, and the old one is destroyed: its row must go, or the quota and
		// the bill count the disk twice and the next disk PVE names like the old one takes the row over. Also after
		// a failure: one past the swap (seed, start) has replaced the disk all the same.
		h.pveRefreshServerRow(ctx, ps, proj, cr)
		if !h.ReconcileVolumeRows(ctx, ps, es, proj) && destroyed != "" {
			// The reconcile needs every VM of the project readable, and another server under a backup is not. This
			// row needs no proof: the rebuild destroyed its disk itself. The new disk's row waits for the next sync.
			if old, ferr := h.cloud.FindByServiceIDAndExternalID(ctx, es.ID, destroyed); ferr != nil || old == nil || old.Type != cloud.TypeVolume || old.ProjectID != proj.ID {
				slog.Warn("rebuild: the destroyed boot disk's row", "project", proj.ID, "volume", destroyed, "err", ferr)
			} else if aerr := h.cloud.DeleteAndArchive(ctx, old, time.Now().UTC()); aerr != nil {
				slog.Error("rebuild: archive the destroyed boot disk's row", "project", proj.ID, "volume", destroyed, "err", aerr)
			}
		}
		if err != nil {
			var he *httpx.HTTPError
			if !errors.As(err, &he) { // the image went away while its clone waited
				he = pveVolumeErr(err)
			}
			h.fail(w, he)
			return true
		}
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
		httpx.OK(w, map[string]any{"result": *cr})
		return true

	case "SET_EGRESS_POLICY":
		h.pveSetEgressPolicy(ctx, w, u, proj, es, ps, cr, data)
		return true

	case "RENAME":
		name := strAny(data["name"])
		if herr := vmNameErr(name); herr != nil {
			h.fail(w, herr)
			return true
		}
		if err := ps.RenameServer(ctx, proj.ID, cr.ExternalID, name); err != nil {
			h.fail(w, pveVolumeErr(err))
			return true
		}
		if srv, ok := cr.Data["server"].(map[string]any); ok {
			srv["name"] = name
		}
		if saved, err := h.saveServerRow(ctx, cr, cr.Data); err == nil {
			cr = saved
		}
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
		httpx.OK(w, map[string]any{"result": *cr})
		return true

	case "REMOTECONTROL", "SERIAL_CONSOLE":
		backendURL, ticketUser, ticket, cerr := ps.Console(ctx, proj.ID, cr.ExternalID, action == "SERIAL_CONSOLE")
		if cerr != nil {
			h.fail(w, pveVolumeErr(cerr))
			return true
		}
		kind := "novnc"
		if action == "SERIAL_CONSOLE" {
			kind = "serial"
		}
		// The PVE VNC ticket doubles as the RFB password — the FE passes it as the
		// noVNC credential (`password` in the result).
		h.emitPVEConsole(w, r, u, proj, cr, es.ID, cr.ExternalID, action, backendURL, kind, ticketUser, ticket)
		return true

	case "GET_CONSOLE_STATE":
		// What the console page cannot learn from its socket. serialDisplay: the VM's display is its serial port (vga
		// serial0, as templates made before v0.10.0 have it), so the graphical console shows one line and the serial one
		// is the console. Read from the values in effect: the portal writes vga only on a stopped VM, but an operator's qm
		// set on a running one is pending until its next stop and start, and until then its display is the serial port.
		// status and uptime: a session opened before the VM was stopped or started again is dead, and on production the
		// socket of such a session stayed open (D13 of the acceptance).
		vm, verr := ps.ResolveVM(ctx, proj.ID, cr.ExternalID)
		if errors.Is(verr, pve.ErrBuilding) {
			h.fail(w, errServerBuilding)
			return true
		}
		if verr != nil || vm == nil || vm.NodeDown || vm.StatusErr != nil {
			h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, "The server cannot be read right now"))
			return true
		}
		st, serr := ps.C.GetVMStatus(ctx, vm.Node, vm.VMID)
		cfg, cerr := ps.C.GetVMConfigCurrent(ctx, vm.Node, vm.VMID)
		if serr != nil || cerr != nil {
			h.fail(w, pveVolumeErr(errors.Join(serr, cerr)))
			return true
		}
		httpx.OK(w, map[string]any{"result": map[string]any{
			"status": vm.Status, "uptime": st.Uptime, "serialDisplay": pve.SerialDisplay(cfg),
		}})
		return true

	case "SHOW_CONSOLE_OUTPUT":
		// PVE has no console-log API; empty output is the honest graceful answer.
		httpx.OK(w, map[string]any{"result": ""})
		return true

	case "LIST_EVENTS":
		httpx.OK(w, map[string]any{"result": h.pveServerEvents(ctx, es, proj.ID, cr)})
		return true
	}
	return false
}

// pveServerEvents renders a server's recorded Proxmox tasks in the events-tab shape. Only tasks since
// the row was created: vmids get reused, and the older tasks are another VM's, maybe another tenant's.
// A task's UPID and PVE user name the platform's token or an operator's account, so the tenant sees neither:
// the id is a digest of the UPID, the user a role.
func (h *Handler) pveServerEvents(ctx context.Context, es *externalservice.ExternalService, projectID string, cr *cloud.CloudResource) []map[string]any {
	out := []map[string]any{}
	var since time.Time
	if cr.CreatedAt != nil {
		since = *cr.CreatedAt
	}
	events, err := h.cloud.TaskEventsForVM(ctx, es.ID, projectID, cr.ExternalID, since, 200)
	if err != nil {
		slog.Error("pve list events", "server", cr.ExternalID, "err", err)
		return out
	}
	platformUser, _, _ := strings.Cut(es.PVEConfig().TokenID, "!")
	for _, e := range events {
		by := "operator"
		if e.User == platformUser {
			by = "platform"
		}
		sum := sha256.Sum256([]byte(e.ID))
		out = append(out, map[string]any{
			"date": e.StartedAt, "action": e.Type, "message": e.Status, "requestId": hex.EncodeToString(sum[:8]), "userId": by,
		})
	}
	return out
}

// pveRefreshServerRow re-reads live VM state into the cached row (best-effort). What the row holds of the VM's
// identity stays (pve.KeepRowIdentity): this read does not ask for it.
func (h *Handler) pveRefreshServerRow(ctx context.Context, ps *pve.Service, proj *Project, cr *cloud.CloudResource) {
	vm, err := ps.ResolveVM(ctx, proj.ID, cr.ExternalID)
	if err != nil || vm == nil || vm.NodeDown { // a down node's row has nothing to refresh from
		return
	}
	stored := cr.Data
	cr.Data = pve.ServerData(*vm, ps.ServerAddresses(ctx, *vm), nil)
	pve.KeepRowIdentity(stored, cr.Data)
	cloud.CopyServerAddons(stored, cr.Data)
	ps.StampProtection(ctx, *vm, cr.Data)
	ps.StampSnapshots(ctx, *vm, cr.Data)
	if saved, err := h.saveServerRow(ctx, cr, stored); err == nil {
		*cr = *saved
	}
}

// saveServerRow writes a server's row that this request loaded as before: a snapshot or protection another request put on
// the row or ended since stays as that one left it.
func (h *Handler) saveServerRow(ctx context.Context, cr *cloud.CloudResource, before map[string]any) (*cloud.CloudResource, error) {
	return h.cloud.Upsert(ctx, cr, func(cur, fresh map[string]any) { cloud.MergeServerAddons(before, cur, fresh) })
}

// pvePasswordErr refuses what bcrypt cannot hash, up front: a seed holds the password as bcrypt, which takes 72 bytes.
func pvePasswordErr(password string) *httpx.HTTPError {
	if len(password) > 72 {
		return httpx.BadRequest("Password must be at most 72 bytes")
	}
	return nil
}

func (h *Handler) pveFlavorOf(ctx context.Context, flavorID string) (*pveflavor.Flavor, *httpx.HTTPError) {
	if h.pveFlavors == nil {
		return nil, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "flavor catalog not configured")
	}
	fl, err := h.pveFlavors.Get(ctx, flavorID)
	if err != nil || fl == nil || !fl.Active {
		return nil, httpx.BadRequest("Unknown flavor")
	}
	return fl, nil
}

// pveResizeDemand is what a resize to fl adds: the vcpus/ram flavor delta, plus
// the boot-disk growth (ResizeServer grows the boot disk to fl.DiskGb; the cached
// flavor.disk is the live boot-disk size). Shrinks count as 0 — the gate skips them.
func pveResizeDemand(cr *cloud.CloudResource, fl *pveflavor.Flavor) pveQuotaDemand {
	var oldVCPUs, oldRAM, oldDisk int
	if srv, ok := cr.Data["server"].(map[string]any); ok {
		if flv, ok := srv["flavor"].(map[string]any); ok {
			oldVCPUs, oldRAM, oldDisk = intAny(flv["vcpus"]), intAny(flv["ram"]), intAny(flv["disk"])
		}
	}
	return pveQuotaDemand{VCPUs: fl.VCPUs - oldVCPUs, RAMMb: fl.RAMMb - oldRAM, DiskGb: fl.DiskGb - oldDisk}
}

// enforcePVEGPUQuota gates GPU flavors against the project's quota.gpu (pveQuotaLimits:
// project quota, else the provider default; catalog flavors carry the GPU demand
// directly). replaced (resize) frees its own devices first. No limit for the model =
// unlimited; a usage read error fails closed.
func (h *Handler) enforcePVEGPUQuota(ctx context.Context, proj *Project, es *externalservice.ExternalService, fl *pveflavor.Flavor, replaced *cloud.CloudResource) *httpx.HTTPError {
	return h.checkPVEGPUQuota(ctx, proj, es, fl.GPUModel, fl.GPUCount, replaced)
}

// --- bulk (catalog) actions ---

// pveBulkAction serves the wizard catalog feeds for a proxmox provider. Returns
// true when handled.
func (h *Handler) pveBulkAction(w http.ResponseWriter, r *http.Request, proj *Project, es *externalservice.ExternalService, action string) bool {
	ctx := r.Context()
	region := h.pveRegion(proj, es)
	switch action {
	case "LIST_FLAVORS":
		var result []map[string]any = []map[string]any{}
		if h.pveFlavors != nil {
			if fls, err := h.pveFlavors.List(ctx, true); err == nil {
				for i := range fls {
					result = append(result, fls[i].LiveShape(es.ID, region))
				}
			}
		}
		httpx.OK(w, map[string]any{"result": result})
		return true

	case "PUBLIC_IMAGES", "PUBLIC_IMAGES_AS_CLOUD_RESOURCE":
		asResource := action == "PUBLIC_IMAGES_AS_CLOUD_RESOURCE"
		out := []any{}
		for _, t := range h.pveImageCatalog(ctx, es) {
			img := map[string]any{
				"id": t.Slug, "name": t.Name, "status": "active", "visibility": "public",
				"os_distro": t.OSDistro, "min_disk": t.MinDiskGb, "size": int64(t.MinDiskGb) << 30,
			}
			if asResource {
				out = append(out, cloud.CloudResource{
					Type: cloud.TypeImage, ExternalID: t.Slug, Region: region,
					ServiceID: es.ID, ProjectID: proj.ID, Data: map[string]any{"image": img},
				})
			} else {
				out = append(out, img)
			}
		}
		httpx.OK(w, map[string]any{"result": out})
		return true

	case "LIST_VOLUME_TYPES":
		out := []map[string]any{}
		def := es.PVEDefaultStorageProfile()
		for slug, prof := range es.PVEStorageProfiles() {
			out = append(out, map[string]any{
				"name":        slug,
				"displayName": prof.DisplayName(),
				// The provider's default profile: the server wizard preselects it.
				"default": slug == def,
				"extra_specs": map[string]any{
					"shared": prof.Shared, "snapshots": prof.Snapshots, "thin": prof.Thin,
					"liveMigrate": prof.LiveMigrate, "replication": prof.Replication,
					"tier": prof.Tier, "class": prof.Class, "bootDisk": prof.BootDisk(), "dbaas": prof.DBaaS(),
				},
			})
		}
		httpx.OK(w, map[string]any{"result": out})
		return true

	case "LIST_LOAD_BALANCER_WARNINGS":
		httpx.OK(w, map[string]any{"result": h.lbSiteWarnings(ctx, proj, es)})
		return true
	}
	return false
}

// sshFingerprint renders the SHA256 fingerprint of an authorized_keys line
// (display-only; blank on a parse failure).
func sshFingerprint(pubKey string) string {
	pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pubKey))
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(pk)
}

// consoleTermUser is the console token's metadata key for the user a serial session opens with.
const consoleTermUser = "termUser"

// emitPVEConsole mints the console token for a PVE vncwebsocket/termproxy backend.
// The proxy dials it with the provider's API-token header + pinned TLS; a VNC response carries the VNC ticket as
// `password` — noVNC must present it as the RFB credential. A serial response carries neither: the proxy opens it.
func (h *Handler) emitPVEConsole(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, cr *cloud.CloudResource, svcID, externalID, action, backendURL, kind, ticketUser, password string) {
	if h.downloads == nil {
		h.fail(w, httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "console not configured"))
		return
	}
	meta := map[string]string{"consoleUrl": backendURL}
	if kind == "serial" {
		// termproxy opens with "<user>:<ticket>". The user is the platform's PVE token, so the proxy sends that line
		// and the tenant never sees it (cloudConsoleProxy).
		meta[consoleTermUser] = ticketUser
	}
	tok, err := h.downloads.CreateWithTTL(r.Context(), &cloud.CloudDownload{
		Type: cloud.DownloadTypeConsole, ServiceID: svcID, ProjectID: proj.ID, ExternalID: externalID,
		Metadata: meta,
	}, cloud.ConsoleTokenTTL)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
	res := map[string]any{"protocol": "serial", "type": kind, "url": h.consoleWebsocketURL(tok.ID)}
	if kind != "serial" {
		res["protocol"], res["password"] = "vnc", password
	}
	httpx.OK(w, map[string]any{"result": res})
}

// errPVENetworkDelete signals cloudDelete to route through pveDeleteNetwork.
var errPVENetworkDelete = fmt.Errorf("pve network delete needs the sdn lock")

// pveCreateVolume adds a data disk to a server, or with no serverId a standalone volume (on a holder VM, see
// pve/holder.go). Body: {sizeGiB, serverId?, name?, type?, availabilityZone?} — serverId is the SERVER cache id or
// vmid; availabilityZone the node for a standalone volume; type a storage-profile slug. The last four are strings: a
// value of another JSON type is refused, not read as not sent (stringOf).
func (h *Handler) pveCreateVolume(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, data map[string]any) {
	ctx := r.Context()
	sizeGiB := intAny(data["sizeGiB"])
	if sizeGiB <= 0 {
		sizeGiB = intAny(data["size"])
	}
	if sizeGiB <= 0 {
		h.fail(w, httpx.BadRequest("sizeGiB is required: a whole number of at least 1"))
		return
	}
	serverRef, serr := serverIDOf(data)
	if serr != nil {
		h.fail(w, serr)
		return
	}
	name, nerr := pveVolumeName(data)
	if nerr != nil {
		h.fail(w, nerr)
		return
	}
	slug, terr := stringOf(data, "type")
	if terr != nil {
		h.fail(w, terr)
		return
	}
	zone, zerr := stringOf(data, "availabilityZone")
	if zerr != nil {
		h.fail(w, zerr)
		return
	}
	serverExt, herr := h.pveServerRef(r, proj, es, serverRef)
	if herr != nil {
		h.fail(w, herr)
		return
	}
	if err := h.enforcePVEQuota(ctx, proj, es, pveQuotaDemand{DiskGb: sizeGiB}); err != nil {
		h.fail(w, err)
		return
	}
	profiles := es.PVEStorageProfiles()
	if slug == "" {
		slug = es.PVEDefaultStorageProfile()
	}
	profile, ok := profiles[slug]
	if !ok {
		h.fail(w, httpx.BadRequest("Unknown volume type"))
		return
	}
	ps, ok2 := h.pveService(w, es)
	if !ok2 {
		return
	}
	if serverRef == "" {
		node, storage, err := ps.PlaceVolume(ctx, profile.StorageFor, zone, int64(sizeGiB)<<30, es.PVEStorageHeadroomPct())
		volID := ""
		if err == nil {
			volID, err = ps.CreateDetachedVolume(ctx, proj.ID, node, storage, sizeGiB, es.PVEStorageHeadroomPct())
		}
		if err != nil {
			h.fail(w, pveVolumeErr(err))
			return
		}
		h.pveSyncVolumes(ctx, es, proj)
		created := h.pveCreatedVolume(ctx, es, proj, name, func(cr *cloud.CloudResource, _ map[string]any) bool { return volID != "" && cr.ExternalID == volID })
		if created == nil {
			created = h.pveVolumeFallback(es, proj, volID, map[string]any{
				"name": firstNonEmpty(name, detachedVolumeName(volID)), "size": sizeGiB, "status": "available",
				"volume_type": slug, "availability_zone": node, "storage": storage,
			})
		}
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_CREATE", "", created)
		httpx.OK(w, *created)
		return
	}
	vm, verr := ps.ResolveVM(ctx, proj.ID, serverExt)
	if verr != nil || vm == nil {
		h.fail(w, serverLookupErr(verr))
		return
	}
	storage := profile.StorageFor(vm.Node)
	if storage == "" {
		h.fail(w, httpx.BadRequest(fmt.Sprintf("Volume type %q is not available on the server's node", slug)))
		return
	}
	slot, err := ps.AddVolume(ctx, proj.ID, serverExt, sizeGiB, storage, es.PVEStorageHeadroomPct())
	if err != nil {
		if errors.Is(err, pve.ErrStorageFull) {
			h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("Not enough free space for a %d GB volume on the server's storage", sizeGiB)))
			return
		}
		h.fail(w, pveVolumeErr(err))
		return
	}
	// The volid is named server-side; the volume sync provider picks the new disk
	// up as its own VOLUME row. Reconcile it now so the FE sees it immediately.
	h.pveSyncVolumes(ctx, es, proj)
	created := h.pveCreatedVolume(ctx, es, proj, name, func(_ *cloud.CloudResource, vol map[string]any) bool {
		return intAny(vol["vmid"]) == vm.VMID && strAny(vol["slot"]) == slot
	})
	if created == nil {
		created = h.pveVolumeFallback(es, proj, "", map[string]any{
			"name": firstNonEmpty(name, vm.Name+"-"+slot), "size": sizeGiB, "status": "in-use",
			"volume_type": slug, "availability_zone": vm.Node, "storage": storage, "vmid": vm.VMID, "slot": slot,
			"attachments": []any{map[string]any{"server_id": strconv.Itoa(vm.VMID), "device": slot}},
		})
	}
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_CREATE", "", created)
	httpx.OK(w, *created)
}

// pveVolumeFallback is the answer to a volume create whose row could not be read back yet (/cluster/resources lags a
// new holder by seconds): what the create itself knows, in the row's shape. It has no id; the next list or sync has
// the row. externalID is "" when PVE named the disk and it was not read back.
func (h *Handler) pveVolumeFallback(es *externalservice.ExternalService, proj *Project, externalID string, vol map[string]any) *cloud.CloudResource {
	now := time.Now().UTC()
	return &cloud.CloudResource{
		ServiceID: es.ID, ProjectID: proj.ID, Region: h.pveRegion(proj, es), Type: cloud.TypeVolume, ExternalID: externalID,
		Data: map[string]any{"volume": vol}, CreatedAt: &now, UpdatedAt: &now,
	}
}

// detachedVolumeName is the name the volume sync derives for a disk on a holder: its file name, not its path on the store.
func detachedVolumeName(volID string) string {
	name := path.Base(volID[strings.IndexByte(volID, ':')+1:])
	return strings.TrimSuffix(name, path.Ext(name))
}

// pveVolumeName reads the name a tenant gives a new volume; "" leaves the derived one (server name and slot). A name
// that is not a string is refused (stringOf).
func pveVolumeName(data map[string]any) (string, *httpx.HTTPError) {
	name, err := stringOf(data, "name")
	if err != nil {
		return "", err
	}
	return displayName(name, "volume")
}

// displayName reads a name a tenant gives a resource for people (a volume, a database, a cluster): trimmed, at most 64
// characters, no control characters (#661, #667). "" = none sent; what names the resource in the refusal.
func displayName(v any, what string) (string, *httpx.HTTPError) {
	name := strings.TrimSpace(strAny(v))
	if utf8.RuneCountInString(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", httpx.BadRequest("The " + what + " name must be at most 64 characters, without control characters")
	}
	return name, nil
}

// pveServerRef is the vmid on es of the server a request names by its row's id (of this project) or by its vmid. Every
// Proxmox cluster numbers its VMs from 100, so the row of a server on another provider is refused (otherLocationErr),
// and so is a vmid whose provider is not known (ambiguousVMID). The row of a server still being created, or whose
// create failed, answers its 409 (pendingServerErr): it has no VM yet.
func (h *Handler) pveServerRef(r *http.Request, proj *Project, es *externalservice.ExternalService, ref string) (string, *httpx.HTTPError) {
	ctx := r.Context()
	cr := h.projectRow(ctx, proj, cloud.TypeServer, ref)
	if cr == nil {
		return ref, h.ambiguousVMID(r, proj, es, ref)
	}
	if cr.ServiceID == "" { // stored without a provider: it says no more than its number
		if herr := h.ambiguousVMID(r, proj, es, cr.ExternalID); herr != nil {
			return "", herr
		}
	}
	if herr := h.otherLocationErr(ctx, proj, es, cr); herr != nil {
		return "", herr
	}
	if cr.PendingCreate() {
		return "", pendingServerErr(cr, false)
	}
	return cr.ExternalID, nil
}

// projectRow is the row ref names by its id when it is one of this type and project, nil otherwise.
func (h *Handler) projectRow(ctx context.Context, proj *Project, typ, ref string) *cloud.CloudResource {
	cr, err := h.cloud.FindByID(ctx, ref)
	if err != nil || cr == nil || cr.Type != typ || cr.ProjectID != proj.ID {
		return nil
	}
	return cr
}

// serviceOfNamedServer is the provider of the server that a VOLUME or IMAGE create names by its row's id, "" when it
// names none that way (or the project is not attached to that provider: pveServerRef then refuses it).
func (h *Handler) serviceOfNamedServer(ctx context.Context, proj *Project, body []byte) string {
	var req providers.CreateRequest
	if json.Unmarshal(body, &req) != nil || (req.Type != cloud.TypeVolume && req.Type != cloud.TypeImage) || strAny(req.Data["url"]) != "" {
		return ""
	}
	ref := strAny(req.Data["serverId"])
	if ref == "" {
		return ""
	}
	if cr := h.projectRow(ctx, proj, cloud.TypeServer, ref); cr != nil && proj.HasService(cr.ServiceID) {
		return cr.ServiceID
	}
	return ""
}

// otherLocationErr refuses a row of another provider than es, whose external id means nothing on es, or another
// resource. A row stored without a provider passes.
func (h *Handler) otherLocationErr(ctx context.Context, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource) *httpx.HTTPError {
	if cr.ServiceID == "" || cr.ServiceID == es.ID {
		return nil
	}
	what, key := "Server", "server"
	switch cr.Type {
	case cloud.TypeNetwork:
		what, key = "Network", "network"
	case cloud.TypeSecurityGroup:
		what, key = "Security group", "securityGroup"
	}
	data, _ := cr.Data[key].(map[string]any)
	theirs := cr.Region
	if other, err := h.esSvc.Get(ctx, cr.ServiceID); err == nil && other != nil {
		theirs = h.pveLocationName(proj, other)
	}
	return httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf("%s %s is in another location (%s). Choose one in %s",
		what, cmp.Or(strAny(data["name"]), cr.ExternalID), theirs, h.pveLocationName(proj, es)))
}

// pveLocationName is the name customers see for a provider's location.
func (h *Handler) pveLocationName(proj *Project, es *externalservice.ExternalService) string {
	region := h.pveRegion(proj, es)
	regions, _ := es.Config["regions"].(map[string]any)
	cfg, _ := regions[region].(map[string]any)
	return cmp.Or(strAny(cfg["displayName"]), region)
}

// ambiguousVMID refuses a bare VM number in a project with several Proxmox providers, unless the request names es as
// its service: the same number is another server on the other one. With one provider every number is fine. A provider that
// cannot be read may be a Proxmox, so it is a 503; one that was removed is not (ErrNotFound).
func (h *Handler) ambiguousVMID(r *http.Request, proj *Project, es *externalservice.ExternalService, ref string) *httpx.HTTPError {
	if _, err := strconv.Atoi(ref); err != nil || cmp.Or(r.Header.Get("x-service-id"), r.URL.Query().Get("serviceId")) == es.ID {
		return nil
	}
	for _, id := range proj.ServiceIDs() {
		if kind := proj.ServiceProvider(id); id == es.ID || (kind != "" && kind != "proxmox") {
			continue
		}
		other, err := h.esSvc.Get(r.Context(), id)
		if errors.Is(err, externalservice.ErrNotFound) {
			continue
		}
		if err != nil {
			return httpx.NewError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "The locations of this project cannot be read right now. Try again in a moment")
		}
		if other.IsProxmox() {
			return httpx.BadRequest("This project is in more than one location, and serverId does not say which one the server is in. " +
				"Send the id of the server, or name the location with x-service-id: the server's, or for ATTACH and DETACH the volume's")
		}
	}
	return nil
}

// serverIDOf reads the server a request names: "" when it has no serverId.
func serverIDOf(data map[string]any) (string, *httpx.HTTPError) {
	return stringOf(data, "serverId")
}

// stringOf reads a field of a request that holds a string: "" when it is not sent. A value that is not a string is
// refused, null too: read as not sent, the request would go on with another target or a default nobody asked for.
func stringOf(data map[string]any, field string) (string, *httpx.HTTPError) {
	v, sent := data[field]
	if !sent {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", httpx.BadRequest(field + " must be a string")
	}
	return s, nil
}

// pveCreatedVolume reads back the new volume's row (is picks it), the answer to its create (#218: the create answered no
// volume, so a client had to list them to find its id), and puts name on it when the tenant gave one. PVE has no name for a
// disk, so it is the row's (pve.VolumeLabel), and syncs keep it. A holder made for the volume can be missing from
// /cluster/resources for a few seconds, and its disk's row with it, so the row is looked for again after a sync. nil = no
// row yet (or no read worked); a row whose name could not be written is returned without it.
func (h *Handler) pveCreatedVolume(ctx context.Context, es *externalservice.ExternalService, proj *Project, name string, is func(cr *cloud.CloudResource, vol map[string]any) bool) *cloud.CloudResource {
	var err error
	var found *cloud.CloudResource
	for attempt := 0; attempt < 6; attempt++ {
		if attempt > 0 {
			time.Sleep(2 * time.Second)
			h.pveSyncVolumes(ctx, es, proj)
		}
		var rows []cloud.CloudResource
		if rows, err = h.cloud.FindByServiceProjectAndType(ctx, es.ID, proj.ID, cloud.TypeVolume); err != nil {
			continue
		}
		err = errors.New("no row for the new disk")
		for i := range rows {
			vol, _ := rows[i].Data["volume"].(map[string]any)
			if vol == nil || !is(&rows[i], vol) {
				continue
			}
			if name == "" {
				return &rows[i]
			}
			// The named copy is written; rows[i] stays as stored, the answer should the write fail.
			named := rows[i]
			named.Data = maps.Clone(rows[i].Data)
			nv := maps.Clone(vol)
			nv[pve.VolumeLabel], nv["name"] = name, name
			named.Data["volume"] = nv
			now := time.Now().UTC()
			named.UpdatedAt = &now
			var saved *cloud.CloudResource
			if saved, err = h.cloud.Insert(ctx, &named); err == nil {
				return saved
			}
			found = &rows[i]
			break
		}
	}
	if found != nil {
		slog.Error("volume create: keep the name", "project", proj.ID, "name", name, "err", err)
		return found
	}
	slog.Error("volume create: read back the new volume", "project", proj.ID, "err", err)
	return nil
}

// pveSyncVolumes runs one inline VOLUME reconcile (best-effort, post-mutation).
func (h *Handler) pveSyncVolumes(ctx context.Context, es *externalservice.ExternalService, proj *Project) {
	ps, err := h.pveFor(es)
	if err != nil {
		return
	}
	prov := ps.VolumeSyncProvider(h.pveRegion(proj, es), proj.ID, es.PVEVolumeProfileFunc())
	if rows, err := prov.ListReadable(ctx); err == nil {
		h.pveUpsertRows(ctx, es, rows)
	}
}

// ReconcileVolumeRows makes the project's VOLUME rows equal its disks, after an action that replaced or removed one
// (rebuild, restore, rollback, a move to another server). pveSyncVolumes only adds and updates: the row of a disk
// that is gone would stay, counted in the quota and billed, until the next scheduled sync (never on a site that runs
// none), and the next disk PVE gives the same volid would take it over with its id and date.
// It reports whether the reconcile ran. It cannot while any VM of the project is locked, offline or unreadable: the
// list of disks fails as a whole (ListReadable too, it reads the same inventory), so no row is archived, added or
// updated in that request. The add-and-update below only helps when the list was read and the proof or a write
// failed after it.
func (h *Handler) ReconcileVolumeRows(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService, proj *Project) bool {
	prov := ps.VolumeSyncProvider(h.pveRegion(proj, es), proj.ID, es.PVEVolumeProfileFunc())
	_, err := providers.Reconcile(ctx, prov, h.cloud, es.ID, time.Now().UTC())
	if err != nil {
		slog.Warn("volume rows: reconcile", "project", proj.ID, "err", err)
		if rows, err := prov.ListReadable(ctx); err == nil {
			h.pveUpsertRows(ctx, es, rows)
		}
	}
	return err == nil
}

// AttachVolumeRow attaches the detached disk of cr (on server or holder vmid) to target, "" or vmid itself for the
// same server, and has the row follow the disk. A move to another server gives the disk a new volid. It is still the
// tenant's volume: the row keeps its id, and with it its name (pve.VolumeLabel), its creation date, its history and
// its bill item (billingresource keys a volume on the row's id), as a retype's does. Archiving it and letting the
// sync insert a row for the new volid lost the name and split the charge. The mark keeps a sync that sees the old
// volid gone from archiving the row before the follow. An attach that answers an error after the disk moved (a task
// wait that ran out while PVE finished) is followed too, and is a success, as a retype's is. A failed attach across
// nodes can leave the disk on a carrier under a new name: the row does not follow there, the caller's reconcile
// replaces it.
func (h *Handler) AttachVolumeRow(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService, proj *Project, cr *cloud.CloudResource, vmid int, target string) error {
	if target == "" || target == strconv.Itoa(vmid) {
		_, err := ps.AttachVolume(ctx, proj.ID, vmid, cr.ExternalID, target) // the volid stays
		return err
	}
	now := time.Now().UTC()
	if err := h.cloud.MarkMoving(ctx, cr, &now); err != nil {
		return err
	}
	storage, _, _ := strings.Cut(cr.ExternalID, ":") // a reassign keeps the storage
	slot, err := ps.AttachVolume(ctx, proj.ID, vmid, cr.ExternalID, target)
	if slot == "" { // refused before the move
		if cerr := h.cloud.MarkMoving(ctx, cr, nil); cerr != nil {
			slog.Error("attach: clear the move mark", "project", proj.ID, "volume", cr.ExternalID, "err", cerr)
		}
		return err
	}
	tvmid, _ := strconv.Atoi(target)
	if h.pveFollowVolume(ctx, ps, es, proj, cr, tvmid, slot, storage) && err != nil {
		slog.Warn("attach: the disk is on its new server, despite", "project", proj.ID, "volume", cr.ExternalID, "err", err)
		err = nil
	}
	return err
}

// RetypeVolumeRow moves the disk in slot of server vmid onto storage, then has cr (marked moving) follow it. It runs
// whatever ctx says: the ingress cuts a request after 60 s while the copy goes on, and a follow and mark clear on the
// cut request failed, so every sync kept the old row and added one for the new volid, both billed for up to
// MoveKeepFor. A disk found at its new place is a success, even when a status read failed on the way.
func (h *Handler) RetypeVolumeRow(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService, proj *Project, cr *cloud.CloudResource, vmid int, slot, storage string) error {
	ctx = context.WithoutCancel(ctx)
	wctx, cancel := context.WithTimeout(ctx, cloud.MoveKeepFor) // past it the mark keeps nothing anyway
	err := ps.RetypeVolume(wctx, proj.ID, vmid, cr.ExternalID, storage, es.PVEStorageHeadroomPct())
	cancel()
	if h.pveFollowVolume(ctx, ps, es, proj, cr, vmid, slot, storage) && err != nil {
		slog.Warn("retype: the disk is on its new storage, despite", "project", proj.ID, "volume", cr.ExternalID, "err", err)
		err = nil
	}
	return err
}

// pveFollowVolume points the row at the new volid of a disk the portal moved (a retype, an attach to another server),
// if the disk in slot of server vmid has one, and ends the move mark (cr.MovingSince). It reports whether the slot
// holds a new volid on storage. A failure only costs what the move cost before: the sync finds a new disk, and the
// bill shows two.
func (h *Handler) pveFollowVolume(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService, proj *Project, cr *cloud.CloudResource, vmid int, slot, storage string) (moved bool) {
	prov := ps.VolumeSyncProvider(h.pveRegion(proj, es), proj.ID, es.PVEVolumeProfileFunc())
	rows, err := prov.ListReadable(ctx)
	// The disks cannot be listed while /cluster/resources lags a VM's name, as it does for about 10 s after a
	// server's create. A disk that moved loses its row if the follow gives up, so it waits for the list, and for
	// nothing else: a lock or a node that is down can last.
	for attempt := 0; attempt < 6 && errors.Is(err, pve.ErrListNameLags); attempt++ {
		time.Sleep(2 * time.Second)
		rows, err = prov.ListReadable(ctx)
	}
	if err == nil {
		err = fmt.Errorf("no disk in slot %s of server %d", slot, vmid)
		for i := range rows {
			vol, _ := rows[i].Data["volume"].(map[string]any)
			if intAny(vol["vmid"]) != vmid || strAny(vol["slot"]) != slot {
				continue
			}
			if rows[i].ExternalID == cr.ExternalID { // not moved (a disk already on storage is refused, not moved)
				err = nil
				break
			}
			moved = strings.HasPrefix(rows[i].ExternalID, storage+":")
			if err = h.cloud.ChangeExternalID(ctx, cr, rows[i].ExternalID); err == nil {
				// What the row says of the disk follows at once. On another server the disk has that VM's identity,
				// and a reconcile that still found the old one on the row would take the disk for a new one on a
				// reused volid (VolumeSyncProvider.Superseded) and replace the row after all.
				h.pveUpsertRows(ctx, es, rows[i:i+1])
				return moved
			}
			break
		}
	}
	var held *cloud.ExternalIDHeldError
	if errors.As(err, &held) {
		// Expected on a reused VM number, and no failure of the move: the row stays on the old volid, the caller's
		// reconcile archives it (pveVolumeAction runs one after an attach to another server and after a retype), and
		// the volume gets a new row (no label, a new date) once the stale one is retired.
		slog.Warn("volume move: the id is held by a row of another project, the volume's row does not follow", "service", es.ID,
			"project", proj.ID, "volume", cr.ExternalID, "externalId", held.ExternalID, "heldBy", held.ProjectID, "row", held.RowID)
	} else if err != nil {
		slog.Error("volume move: keep the volume's row", "project", proj.ID, "volume", cr.ExternalID, "err", err)
	}
	if cerr := h.cloud.MarkMoving(ctx, cr, nil); cerr != nil {
		slog.Error("volume move: clear the move mark", "project", proj.ID, "volume", cr.ExternalID, "err", cerr)
	}
	return moved
}

// computeBackend is what a tenant reads when the compute backend fails.
const computeBackend = "compute backend"

// pveVolumeErr maps a pve server or volume error: a refusal the caller can fix (pve.ConflictError) is
// 409 with its message, a VM locked by a running task too, a snapshot or backup the server does not have
// (pve.NotFoundError) is 404, anything else is PVE failing (502, cause in the log: the raw
// text names the API's address, and a proxied call names the node's).
// vmNameErr refuses a name PVE would refuse, with what to fix: PVE's own 400 would reach the tenant as a backend failure.
func vmNameErr(name string) *httpx.HTTPError {
	if name == "" {
		return httpx.BadRequest("name is required")
	}
	if !pve.ValidVMName(name) {
		return httpx.BadRequest("The name must be a DNS name: letters, digits and hyphens, with dots between parts. Each part starts and ends with a letter or digit")
	}
	// A name the platform keeps for its own VMs: a server under one would be taken for a create that never finished or
	// for a rebuild's donor, and destroyed by the stale build sweep.
	if pve.ReservedName(name) {
		return httpx.BadRequest("This name is reserved. Choose another one")
	}
	return nil
}

func pveVolumeErr(err error) *httpx.HTTPError {
	// First: its message holds what the tenant sent (a server id that is not a number), which can read as a lock phrase.
	if errors.Is(err, pve.ErrNotInProject) {
		return upstreamErr(computeBackend, err)
	}
	var ce *pve.ConflictError
	if errors.As(err, &ce) {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, ce.Msg)
	}
	var nf *pve.NotFoundError
	if errors.As(err, &nf) {
		return httpx.NotFound(nf.Msg)
	}
	// Its reason names nodes and bridges: the operator reads it on the provider's page (syncjob.checkNetworkChanges).
	var paused *pve.ApplyRefused
	if errors.As(err, &paused) {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, "Network changes are paused on this site until its operator finishes a repair. Try again after that.")
	}
	if pve.IsNodeUnreachable(err) {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, "The host of this server does not answer. Try again when it is back")
	}
	if msg := err.Error(); strings.Contains(msg, "can't lock file") || strings.Contains(msg, "VM is locked") {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, "The server is busy with another operation. Try again in a moment")
	}
	if errors.Is(err, pve.ErrStorageFull) {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, "Not enough free space on this storage")
	}
	return upstreamErr(computeBackend, err)
}

// serverLookupErr answers a ResolveVM that gave no server: one still being built says so, any other is missing.
func serverLookupErr(err error) *httpx.HTTPError {
	if errors.Is(err, pve.ErrBuilding) {
		return errServerBuilding
	}
	return httpx.NotFound("Server not found")
}

// sgRuleErr: the rule's fields come from the tenant; sgRuleFromPayload checks them first, and what only PVE refuses
// comes back as its 400, which names what to fix and holds no address.
func sgRuleErr(err error) *httpx.HTTPError {
	// remoteGroupId names no group of this project: also the answer for a group of another project.
	var notFound *pve.SecurityGroupNotFoundError
	if errors.As(err, &notFound) {
		return httpx.NewError(http.StatusNotFound, http.StatusNotFound, "Security group not found: "+notFound.Ref)
	}
	var ae *pve.APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusBadRequest || len(ae.Errors) == 0 {
		return pveVolumeErr(err)
	}
	parts := make([]string, 0, len(ae.Errors))
	for k, v := range ae.Errors {
		parts = append(parts, k+": "+strings.TrimSpace(v))
	}
	sort.Strings(parts)
	return httpx.BadRequest("Invalid firewall rule. " + strings.Join(parts, "; "))
}

// pveVolumeAction handles EXTEND / ATTACH / DETACH / RETYPE / LIST_ATTACH_TARGETS on a
// VOLUME row. Returns handled.
func (h *Handler) pveVolumeAction(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource, action string, data map[string]any) bool {
	if cr.Type != cloud.TypeVolume {
		return false
	}
	if herr := csiVolumeGuard(cr); herr != nil {
		h.fail(w, herr)
		return true
	}
	ctx := r.Context()
	ps, err := h.pveFor(es)
	if err != nil {
		httpx.Err(w, http.StatusServiceUnavailable, http.StatusServiceUnavailable, "proxmox client not ready")
		return true
	}
	vol, _ := cr.Data["volume"].(map[string]any)
	vmid := intAny(vol["vmid"])
	if vmid == 0 {
		h.fail(w, httpx.BadRequest("volume row carries no server"))
		return true
	}
	var aerr error
	renamed := false
	switch action {
	case "EXTEND":
		size := intAny(data["size"])
		if size <= 0 {
			size = intAny(data["sizeGiB"])
		}
		if size <= intAny(vol["size"]) {
			h.fail(w, httpx.BadRequest("New size must be larger (Proxmox cannot shrink a disk)"))
			return true
		}
		if e := h.enforcePVEQuota(ctx, proj, es, pveQuotaDemand{DiskGb: size - intAny(vol["size"])}); e != nil {
			h.fail(w, e)
			return true
		}
		aerr = ps.ExtendVolume(ctx, proj.ID, vmid, cr.ExternalID, size, es.PVEStorageHeadroomPct())
	case "DETACH":
		// The volume's row says which server has it. A server the request names must be of the same cluster.
		if ref := strAny(data["serverId"]); ref != "" {
			herr := h.ambiguousVMID(r, proj, es, ref)
			if srv := h.projectRow(ctx, proj, cloud.TypeServer, ref); srv != nil {
				herr = h.otherLocationErr(ctx, proj, es, srv)
			}
			if herr != nil {
				h.fail(w, herr)
				return true
			}
		}
		aerr = ps.DetachVolume(ctx, proj.ID, vmid, cr.ExternalID)
	case "ATTACH":
		target, terr := serverIDOf(data)
		if terr != nil {
			h.fail(w, terr)
			return true
		}
		// Its failure path clears the move mark, which would be a running retype's.
		if cr.Moving(time.Now().UTC()) {
			h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, "This volume is still moving. Try again when it is done"))
			return true
		}
		if target != "" {
			var herr *httpx.HTTPError
			if target, herr = h.pveServerRef(r, proj, es, target); herr != nil {
				h.fail(w, herr)
				return true
			}
		}
		aerr = h.AttachVolumeRow(ctx, ps, es, proj, cr, vmid, target)
		// Moving a disk to another server renames it, and the row has followed: the reconcile below refreshes it.
		renamed = aerr == nil && target != "" && target != strconv.Itoa(vmid)
	case "LIST_ATTACH_TARGETS":
		vms, err := ps.AttachTargets(ctx, proj.ID, vmid, cr.ExternalID)
		if err != nil {
			h.fail(w, pveVolumeErr(err))
			return true
		}
		out := []map[string]any{}
		for _, vm := range vms {
			ext := strconv.Itoa(vm.VMID)
			id := ""
			// A row of another project is what is left of a server that had the number before: an attach by its id is a 404.
			if scr, _ := h.cloud.FindByServiceIDAndExternalID(ctx, es.ID, ext); scr != nil && scr.Type == cloud.TypeServer && scr.ProjectID == proj.ID {
				id = scr.ID
			}
			out = append(out, map[string]any{"id": id, "externalId": ext, "name": vm.Name, "node": vm.Node})
		}
		httpx.OK(w, map[string]any{"result": out})
		return true
	case "RETYPE":
		// A retry after a cut request finds PVE's lock, and its follow (old volid still in the slot) would clear the
		// running move's mark: the sync at its end then archives the row and inserts a new one.
		if cr.Moving(time.Now().UTC()) {
			h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, "This volume is still moving to its new type. Try again when it is done"))
			return true
		}
		slug := strAny(data["newType"])
		if slug == "" {
			slug = strAny(data["type"])
		}
		profile, ok := es.PVEStorageProfiles()[slug]
		if !ok {
			h.fail(w, httpx.BadRequest("Unknown volume type"))
			return true
		}
		if vol["bootable"] == true && !profile.BootDisk() {
			h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, pveNoBootDiskMsg(profile)))
			return true
		}
		vm, verr := ps.ResolveVM(ctx, proj.ID, strconv.Itoa(vmid))
		if verr != nil || vm == nil {
			h.fail(w, serverLookupErr(verr))
			return true
		}
		storage := profile.StorageFor(vm.Node)
		if storage == "" {
			h.fail(w, httpx.BadRequest(fmt.Sprintf("Volume type %q is not available on the volume's node", slug)))
			return true
		}
		// Refuse before persisting a move mark; the service repeats this read under
		// its holder session, before a durable move intent or backend POST.
		if err := ps.CheckRetypeVolumeSnapshots(ctx, proj.ID, vmid); err != nil {
			h.fail(w, pveVolumeErr(err))
			return true
		}
		// The move gives the disk a new volid. It is still this disk: the row follows it and keeps its id, which is what
		// the bill and its history are keyed on. A sync that sees the move end first (the task poller runs one as soon
		// as the task stops) must not archive the row meanwhile, hence the mark. The follow also runs when the wait
		// failed: what the slot holds says whether the disk moved. From here on the request may be cut, the move not.
		ctx = context.WithoutCancel(ctx)
		now := time.Now().UTC()
		if err := h.cloud.MarkMoving(ctx, cr, &now); err != nil {
			h.fail(w, err)
			return true
		}
		aerr = h.RetypeVolumeRow(ctx, ps, es, proj, cr, vmid, strAny(vol["slot"]), storage)
		// A retype renames the disk too. A row that could not follow (its new id is held by a row of another project)
		// stays on a volid the disk no longer has, which only the reconcile below archives.
		renamed = aerr == nil
	default:
		return false
	}
	if aerr != nil {
		// A failed cross-node attach can leave the disk on a holder under a new name, so the old row must go too.
		h.ReconcileVolumeRows(ctx, ps, es, proj)
		h.fail(w, pveVolumeErr(aerr))
		return true
	}
	// A sync during a move can have recorded the disk under its name on the carrier, which only a reconcile removes.
	if renamed {
		h.ReconcileVolumeRows(ctx, ps, es, proj)
	} else {
		h.pveSyncVolumes(ctx, es, proj)
	}
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
	httpx.OK(w, map[string]any{"result": map[string]any{}})
	return true
}

// pveCreateSecurityGroup creates a firewall group (SECURITY_GROUP).
func (h *Handler) pveCreateSecurityGroup(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, data map[string]any) {
	name := strAny(data["name"])
	if name == "" {
		h.fail(w, httpx.BadRequest("name is required"))
		return
	}
	if strings.ContainsAny(name, ":;") {
		h.fail(w, httpx.BadRequest("name must not contain ':' or ';'"))
		return
	}
	if herr := sgText("name", name, sgNameMax); herr != nil {
		h.fail(w, herr)
		return
	}
	// The description is the portal's alone (pve.SecurityGroupDescription): it never reaches Proxmox, and is held
	// to the same form as the text that does.
	description := ""
	if v := data["description"]; v != nil {
		s, ok := v.(string)
		if !ok {
			h.fail(w, httpx.BadRequest("description must be a string"))
			return
		}
		description = strings.TrimSpace(s)
	}
	if herr := sgText("description", description, sgDescriptionMax); herr != nil {
		h.fail(w, herr)
		return
	}
	// A group of that name switches a cluster's worker firewall on (pve/workerfw.go): only the platform makes one.
	if pve.IsWorkerGroupName(name) {
		h.fail(w, httpx.BadRequest("Names starting with \"k8s-\" are reserved for the security groups of Kubernetes clusters"))
		return
	}
	ps, ok := h.pveService(w, es)
	if !ok {
		return
	}
	ctx := r.Context()
	var id string
	refused, err := h.securityGroupLimited(ctx, proj, es, ps, "securityGroups", "", 1, func() (err error) {
		id, err = ps.CreateSecurityGroup(ctx, proj.ID, name)
		return err
	})
	if refused != nil {
		h.fail(w, refused)
		return
	}
	if err != nil {
		h.fail(w, pveVolumeErr(err)) // a busy firewall is "try again" (pve.ErrFirewallBusy), not a broken backend
		return
	}
	now := time.Now().UTC()
	cr := &cloud.CloudResource{
		ServiceID: es.ID, Region: h.pveRegion(proj, es), ProjectID: proj.ID,
		Type: cloud.TypeSecurityGroup, ExternalID: id,
		Data: map[string]any{"securityGroup": map[string]any{
			"id": id, "name": name, pve.SecurityGroupDescription: description, "security_group_rules": []any{},
		}},
		CreatedAt: &now, UpdatedAt: &now,
		Info: &cloud.Info{CreatedAt: &now, UpdatedAt: &now},
	}
	saved, ierr := h.cloud.Insert(ctx, cr)
	if ierr != nil {
		saved = cr
	}
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_CREATE", "", saved)
	httpx.OK(w, *saved)
}

// pveCreateImage snapshots a server into a project template (IMAGE).
// Body: {name, serverId} — the wizard's create{type:IMAGE, imageType:snapshot} shape.
func (h *Handler) pveCreateImage(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, data map[string]any) {
	if strAny(data["url"]) != "" {
		h.pveImportImage(w, r, u, proj, es, data)
		return
	}
	ctx := r.Context()
	name := strAny(data["name"])
	serverRef, serr := serverIDOf(data)
	if serr != nil {
		h.fail(w, serr)
		return
	}
	if name == "" || serverRef == "" {
		h.fail(w, httpx.BadRequest("name and serverId are required"))
		return
	}
	// An image is a VM too: its name meets the same rule at PVE.
	if herr := vmNameErr(name); herr != nil {
		h.fail(w, herr)
		return
	}
	serverExt, herr := h.pveServerRef(r, proj, es, serverRef)
	if herr != nil {
		h.fail(w, herr)
		return
	}
	ps, ok := h.pveService(w, es)
	if !ok {
		return
	}
	vm, verr := ps.ResolveVM(ctx, proj.ID, serverExt)
	if verr != nil || vm == nil {
		h.fail(w, serverLookupErr(verr))
		return
	}
	cfg, gerr := ps.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	if gerr != nil {
		h.fail(w, upstreamErr(computeBackend, gerr))
		return
	}
	if d := pveCapacityDisk(cfg, es.PVEEffectiveStorageClass); d != nil {
		h.fail(w, httpx.NewError(http.StatusConflict, http.StatusConflict, fmt.Sprintf(
			"Snapshots are not available on HDD capacity storage: volume %s is on storage %s. Detach it first, or protect it with backups",
			d.Slot, d.Storage)))
		return
	}
	if herr := h.enforcePVEQuota(ctx, proj, es, pveQuotaDemand{DiskGb: gibUp(vm.MaxDisk)}); herr != nil {
		h.fail(w, herr)
		return
	}
	started := time.Now().UTC()
	vmid, cerr := ps.CreateImage(ctx, proj.ID, serverExt, name)
	if cerr != nil {
		h.fail(w, pveVolumeErr(cerr))
		return
	}
	// The source VM's disks are what a clone of the image starts from.
	h.pveSaveImageRow(w, r, u, proj, es, name, vmid, vm.MaxDisk, started)
}

// pveSaveImageRow writes the IMAGE row of a new template and answers with it. The sampler would find it within a minute.
func (h *Handler) pveSaveImageRow(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, name string, vmid int, sizeBytes int64, started time.Time) {
	ctx := r.Context()
	now := time.Now().UTC()
	cr := &cloud.CloudResource{
		ServiceID: es.ID, Region: h.pveRegion(proj, es), ProjectID: proj.ID,
		Type: cloud.TypeImage, ExternalID: strconv.Itoa(vmid),
		Data: map[string]any{"image": map[string]any{
			"id": strconv.Itoa(vmid), "name": name, "status": "active", "visibility": "private",
			"size": sizeBytes, "min_disk": (sizeBytes + 1<<30 - 1) >> 30,
		}},
		CreatedAt: &now, UpdatedAt: &now,
		Info: &cloud.Info{CreatedAt: &now, UpdatedAt: &now},
	}
	h.pveArchiveStaleRow(ctx, cr, started)
	saved, ierr := h.cloud.Insert(ctx, cr)
	if ierr != nil {
		saved = cr
	}
	h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_CREATE", "", saved)
	httpx.OK(w, *saved)
}

// pveSecurityGroupAction handles rule CRUD on a SECURITY_GROUP row and the
// server-side ADD/REMOVE_SECURITY_GROUP attach. Returns handled.
func (h *Handler) pveSecurityGroupAction(w http.ResponseWriter, r *http.Request, u *user.User, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource, action string, data map[string]any) bool {
	ctx := r.Context()
	ps, err := h.pveFor(es)
	if err != nil {
		return false
	}
	if cr.Type == cloud.TypeServer && action == "LIST_SECURITY_GROUPS" {
		ids, err := ps.VMSecurityGroups(ctx, proj.ID, cr.ExternalID)
		if err != nil {
			h.fail(w, upstreamErr(computeBackend, err))
			return true
		}
		rows := []cloud.CloudResource{}
		for _, id := range ids {
			if g, err := h.cloud.FindByServiceIDAndExternalID(ctx, es.ID, id); err == nil && g != nil {
				rows = append(rows, *g)
			}
		}
		httpx.OK(w, map[string]any{"result": rows})
		return true
	}
	// Server-side attach/detach: the group is named in data.
	if cr.Type == cloud.TypeServer && (action == "ADD_SECURITY_GROUP" || action == "REMOVE_SECURITY_GROUP") {
		groupID := strAny(data["securityGroup"])
		if groupID == "" {
			groupID = strAny(data["name"])
		}
		if groupID == "" {
			groupID = strAny(data["securityGroupName"])
		}
		// Accept the cache id too.
		if g := h.projectRow(ctx, proj, cloud.TypeSecurityGroup, groupID); g != nil {
			if herr := h.otherLocationErr(ctx, proj, es, g); herr != nil {
				h.fail(w, herr)
				return true
			}
			groupID = g.ExternalID
		}
		// The console names the group by its display name.
		ids, gerr := ps.ServerSecurityGroups(ctx, proj.ID, []string{groupID}, es.PVENetworkConfig().CIDRPool)
		var notFound *pve.SecurityGroupNotFoundError
		if errors.As(gerr, &notFound) {
			h.fail(w, httpx.BadRequest("Security group not found: "+notFound.Ref))
			return true
		}
		if gerr != nil {
			h.fail(w, upstreamErr(computeBackend, gerr))
			return true
		}
		groupID = ids[0]
		var aerr error
		if action == "ADD_SECURITY_GROUP" {
			aerr = ps.AttachSecurityGroup(ctx, proj.ID, cr.ExternalID, groupID)
		} else {
			aerr = ps.DetachSecurityGroup(ctx, proj.ID, cr.ExternalID, groupID)
		}
		if aerr != nil {
			h.fail(w, pveVolumeErr(aerr))
			return true
		}
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
		httpx.OK(w, map[string]any{"result": map[string]any{}})
		return true
	}
	if cr.Type != cloud.TypeSecurityGroup {
		return false
	}
	switch action {
	case "LIST_RULES":
		rules := []any{}
		if sg, ok := cr.Data["securityGroup"].(map[string]any); ok {
			if rs, ok := sg["security_group_rules"].([]any); ok {
				rules = rs
			}
		}
		httpx.OK(w, map[string]any{"result": rules})
		return true
	case "ADD_RULE":
		rule, herr := sgRuleFromPayload(data)
		if herr != nil {
			h.fail(w, herr)
			return true
		}
		if herr := h.sgRemoteGroupByRow(ctx, proj, es, &rule); herr != nil {
			h.fail(w, herr)
			return true
		}
		refused, err := h.securityGroupLimited(ctx, proj, es, ps, "securityGroupRules", cr.ExternalID, 1, func() error {
			return ps.SGAddRule(ctx, proj.ID, cr.ExternalID, rule)
		})
		if refused != nil {
			h.fail(w, refused)
			return true
		}
		if err != nil {
			h.fail(w, sgRuleErr(err))
			return true
		}
		h.pveSyncSecurityGroups(ctx, es, proj, cr.ExternalID)
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
		result := map[string]any{}
		if rule.Type == "out" {
			result["warning"] = h.sgEgressNote(ctx, ps, es, proj, cr.ExternalID)
		}
		httpx.OK(w, map[string]any{"result": result})
		return true
	case "UPDATE_RULE":
		// The edit of a rule: the new rule is checked as ADD_RULE checks it, then takes the place of the one
		// listed under ruleId (pve.SGReplaceRule: add, then delete).
		ruleID := strAny(data["ruleId"])
		if ruleID == "" {
			h.fail(w, httpx.BadRequest("UPDATE_RULE needs ruleId: the id of the rule as LIST_RULES returns it"))
			return true
		}
		fields := maps.Clone(data)
		delete(fields, "ruleId")
		rule, herr := sgRuleFromPayload(fields)
		if herr != nil {
			h.fail(w, herr)
			return true
		}
		if herr := h.sgRemoteGroupByRow(ctx, proj, es, &rule); herr != nil {
			h.fail(w, herr)
			return true
		}
		refused, err := h.securityGroupLimited(ctx, proj, es, ps, "securityGroupRules", cr.ExternalID, 0, func() error {
			return ps.SGReplaceRule(ctx, proj.ID, cr.ExternalID, ruleID, rule)
		})
		if refused != nil {
			h.fail(w, refused)
			return true
		}
		if err != nil {
			h.pveSyncSecurityGroups(ctx, es, proj, cr.ExternalID) // the rule may have been added: the client's refresh shows what is there
			h.fail(w, sgRuleErr(err))
			return true
		}
		h.pveSyncSecurityGroups(ctx, es, proj, cr.ExternalID)
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
		result := map[string]any{}
		if rule.Type == "out" {
			result["warning"] = h.sgEgressNote(ctx, ps, es, proj, cr.ExternalID)
		}
		httpx.OK(w, map[string]any{"result": result})
		return true
	case "DELETE_RULE":
		// A position names whatever rule sits there now, so only the listed id is taken: with no id the old
		// code deleted rule 0.
		ruleID := strAny(data["ruleId"])
		if ruleID == "" {
			h.fail(w, httpx.BadRequest("DELETE_RULE needs ruleId: the id of the rule as LIST_RULES returns it"))
			return true
		}
		if err := ps.SGDeleteRule(ctx, proj.ID, cr.ExternalID, ruleID); err != nil {
			var changed *pve.ConflictError
			if errors.As(err, &changed) {
				h.pveSyncSecurityGroups(ctx, es, proj, cr.ExternalID) // so the client's refresh lists the rules as they are
			}
			h.fail(w, pveVolumeErr(err))
			return true
		}
		h.pveSyncSecurityGroups(ctx, es, proj, cr.ExternalID)
		h.cloudResourceAudit(u, proj, "CLOUD_RESOURCE_ACTION", action, cr)
		httpx.OK(w, map[string]any{"result": map[string]any{}})
		return true
	}
	return false
}

// sgRuleFields are the ADD_RULE keys a Proxmox security group rule can honour.
var sgRuleFields = []string{"direction", "protocol", "portRangeMin", "portRangeMax", "icmpType", "icmpCode", "remoteIpPrefix", "remoteGroupId", "description"}

// sgGroupRef is what remoteGroupId may be: a group's id or the id of its row. Checked before the text is used for
// anything, although no text of a request becomes a set name: the group is looked up, and the name derived from it.
var sgGroupRef = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// sgRemoteGroupByRow lets remoteGroupId be the id of the group's row, as ADD_SECURITY_GROUP takes it: the rule then
// names the group that row stands for. Whether the group is the project's is decided against Proxmox when the rule
// is written (pve.SGAddRule), not here; the row of a group on another provider is refused (otherLocationErr).
func (h *Handler) sgRemoteGroupByRow(ctx context.Context, proj *Project, es *externalservice.ExternalService, rule *pve.FirewallRule) *httpx.HTTPError {
	remote := &rule.Source
	if rule.Type == "out" {
		remote = &rule.Dest
	}
	ref := pve.RemoteGroupOf(*remote)
	if ref == "" {
		return nil
	}
	if g := h.projectRow(ctx, proj, cloud.TypeSecurityGroup, ref); g != nil {
		if herr := h.otherLocationErr(ctx, proj, es, g); herr != nil {
			return herr
		}
		*remote = pve.RemoteGroupRef(g.ExternalID)
	}
	return nil
}

// sgProtocols are the protocols a rule takes, each with its number; a rule may give the name or the number (as
// text), and the name is what is stored, so one protocol has one spelling in a group. They are the ones the lab
// wrote into a group and read back as nftables rules (PVE 9.2, 2026-11-30). Proxmox's API takes every name and
// number of a node's /etc/protocols; what a node's firewall makes of the others is not verified.
var sgProtocols = map[string]int{"icmp": 1, "ipencap": 4, "tcp": 6, "udp": 17, "gre": 47, "esp": 50, "ah": 51, "ospf": 89, "sctp": 132, "udplite": 136}

var sgProtocolByNumber = func() map[string]string {
	out := map[string]string{}
	for name, n := range sgProtocols {
		out[strconv.Itoa(n)] = name
	}
	return out
}()

// sgPortProtocols are the protocols a port range goes with.
var sgPortProtocols = []string{"tcp", "udp", "sctp"}

const sgProtocolHelp = "protocol must be one of tcp, udp, sctp, icmp, gre, esp, ah, ipencap, ospf, udplite, or the number of one of them, or empty for any"

// sgProtocol checks the protocol of a rule and returns the name Proxmox is given ("" for any).
func sgProtocol(p string) (string, *httpx.HTTPError) {
	p = strings.ToLower(p)
	if name, ok := sgProtocolByNumber[p]; ok {
		p = name
	}
	switch p {
	case "":
		return "", nil
	// The adverts between a load balancer's two appliances are admitted by the platform's own rule (pve.LBVRRPRule).
	case "vrrp", "112":
		return "", httpx.BadRequest("protocol vrrp (112) is not available in a security group")
	case "icmpv6", "ipv6-icmp", "58":
		return "", httpx.BadRequest("protocol icmpv6 (58) is not available: networks are IPv4 only")
	// On Proxmox the name ipip is protocol 94, not IP in IP: taken as written, the rule would open another protocol.
	case "ipip":
		return "", httpx.BadRequest("protocol ipip is not taken: on Proxmox that name is protocol 94. For IP in IP (protocol 4) use ipencap")
	}
	if _, ok := sgProtocols[p]; !ok {
		return "", httpx.BadRequest(sgProtocolHelp)
	}
	return p, nil
}

// sgICMPNumber reads icmpType or icmpCode of ADD_RULE data: -1 when absent, 400 unless a whole number from 0 to 255.
func sgICMPNumber(data map[string]any, key string) (int, *httpx.HTTPError) {
	v := data[key]
	if v == nil {
		return -1, nil
	}
	f, ok := v.(float64)
	if n := intAny(v); !ok || f != float64(n) || n < 0 || n > 255 {
		return 0, httpx.BadRequest(key + " must be a whole number from 0 to 255")
	}
	return int(f), nil
}

// sgICMPType maps icmpType and icmpCode to the name Proxmox stores ("" when the rule names no type). A type or pair
// pve.ICMPTypeName has no name for is refused: the nearest name would admit more than was asked.
func sgICMPType(data map[string]any, proto string) (string, *httpx.HTTPError) {
	typ, herr := sgICMPNumber(data, "icmpType")
	if herr != nil {
		return "", herr
	}
	code, herr := sgICMPNumber(data, "icmpCode")
	if herr != nil {
		return "", herr
	}
	switch {
	case typ < 0 && code < 0:
		return "", nil
	case proto != "icmp":
		return "", httpx.BadRequest("icmpType and icmpCode need protocol icmp")
	case typ < 0:
		return "", httpx.BadRequest("icmpCode needs icmpType")
	}
	if name, ok := pve.ICMPTypeName(typ, code); ok {
		return name, nil
	}
	return "", httpx.BadRequest(sgICMPHelp)
}

// sgICMPHelp names what pve.ICMPTypeName takes. The table is pinned by TestICMPTypeNames (pve): a name that joins
// it joins this text.
const sgICMPHelp = "That ICMP type cannot be written. icmpType takes 0 (echo reply), 3 (destination unreachable), 8 (echo request), " +
	"11 (time exceeded) or 13 (timestamp request), each for every code; icmpCode takes only 4 with icmpType 3 " +
	"(fragmentation needed). Leave both out to allow every ICMP type"

// sgRuleFromPayload validates ADD_RULE data and maps it to the PVE rule. Every key it cannot honour is refused:
// dropping one (action, log, priority) stored a wider rule than asked, e.g. a DROP as an ALLOW.
//
// remoteGroupId makes the remote the members of a security group. The rule comes back with pve.RemoteGroupRef of
// the text given, which is not yet a group: pve.SGAddRule resolves it to a group of the project or refuses.
func sgRuleFromPayload(data map[string]any) (pve.FirewallRule, *httpx.HTTPError) {
	var rule pve.FirewallRule
	var unknown []string
	for k, v := range data {
		// INVOKEACTION carries the action's own name inside data.
		if slices.Contains(sgRuleFields, k) || (k == "action" && (strings.EqualFold(strAny(v), "ADD_RULE") || strings.EqualFold(strAny(v), "UPDATE_RULE"))) {
			continue
		}
		unknown = append(unknown, k)
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return rule, httpx.BadRequest("Unsupported rule field: " + strings.Join(unknown, ", ") + ". A rule takes " + strings.Join(sgRuleFields, ", "))
	}
	text := map[string]string{}
	for _, k := range []string{"direction", "protocol", "remoteIpPrefix", "remoteGroupId", "description"} {
		if v := data[k]; v != nil {
			s, ok := v.(string)
			if !ok {
				return rule, httpx.BadRequest(k + " must be a string")
			}
			text[k] = strings.TrimSpace(s)
		}
	}
	if herr := sgText("description", text["description"], sgDescriptionMax); herr != nil {
		return rule, herr
	}
	proto, herr := sgProtocol(text["protocol"])
	if herr != nil {
		return rule, herr
	}
	rule = pve.FirewallRule{Type: "in", Action: "ACCEPT", Proto: proto, Comment: text["description"]}
	switch text["direction"] {
	case "", "ingress":
	case "egress":
		rule.Type = "out"
	default:
		return rule, httpx.BadRequest("direction must be ingress or egress")
	}
	hasPorts := slices.Contains(sgPortProtocols, rule.Proto)
	if rule.ICMPType, herr = sgICMPType(data, rule.Proto); herr != nil {
		return rule, herr
	}
	lo, herr := sgPort(data, "portRangeMin")
	if herr != nil {
		return rule, herr
	}
	hi, herr := sgPort(data, "portRangeMax")
	if herr != nil {
		return rule, herr
	}
	switch {
	case lo == 0 && hi != 0:
		return rule, httpx.BadRequest("portRangeMax needs portRangeMin")
	case hi != 0 && hi < lo:
		return rule, httpx.BadRequest("portRangeMax must not be below portRangeMin")
	case lo != 0 && !hasPorts:
		return rule, httpx.BadRequest("A port range needs protocol tcp, udp or sctp")
	case lo != 0 && (hi == 0 || hi == lo):
		rule.DPort = strconv.Itoa(lo)
	case lo != 0:
		rule.DPort = fmt.Sprintf("%d:%d", lo, hi)
	}
	if group := text["remoteGroupId"]; group != "" {
		if text["remoteIpPrefix"] != "" {
			return rule, httpx.BadRequest("A rule takes remoteIpPrefix or remoteGroupId, not both")
		}
		if !sgGroupRef.MatchString(group) {
			return rule, httpx.BadRequest("remoteGroupId must be the id of a security group of this project")
		}
		if rule.Type == "out" {
			rule.Dest = pve.RemoteGroupRef(group)
		} else {
			rule.Source = pve.RemoteGroupRef(group)
		}
	}
	if cidr := text["remoteIpPrefix"]; cidr != "" {
		addr := netip.Addr{}
		if p, err := netip.ParsePrefix(cidr); err == nil {
			if p.Masked() != p {
				return rule, httpx.BadRequest("remoteIpPrefix " + cidr + " has host bits set: use " + p.Masked().String())
			}
			addr = p.Addr()
		} else if addr, err = netip.ParseAddr(cidr); err != nil || addr.Zone() != "" {
			return rule, httpx.BadRequest("remoteIpPrefix must be a CIDR such as 203.0.113.0/24 or a single address")
		}
		// Networks here are IPv4 only, and what an IPv6 rule does on them is not verified: refused by name, not
		// stored and shown as if it filtered.
		if !addr.Is4() {
			return rule, httpx.BadRequest("remoteIpPrefix " + cidr + " is an IPv6 address. Networks are IPv4 only, so a rule takes an IPv4 CIDR or address")
		}
		// The remote of an inbound rule is its source, of an outbound rule its destination.
		if rule.Type == "out" {
			rule.Dest = cidr
		} else {
			rule.Source = cidr
		}
	}
	return rule, nil
}

// sgPort reads a port of ADD_RULE data: 0 when absent, 400 unless a whole number from 1 to 65535 (anything else
// read as "no port" would store a rule for every port).
func sgPort(data map[string]any, key string) (int, *httpx.HTTPError) {
	v := data[key]
	if v == nil {
		return 0, nil
	}
	n := intAny(v)
	if f, ok := v.(float64); ok && f != float64(n) {
		n = 0
	}
	if n < 1 || n > 65535 {
		return 0, httpx.BadRequest(key + " must be a whole number from 1 to 65535")
	}
	return n, nil
}

// pveSyncSecurityGroups reconciles the project's SG rows inline (best-effort): every group, or with group set only
// that one (after a rule write).
func (h *Handler) pveSyncSecurityGroups(ctx context.Context, es *externalservice.ExternalService, proj *Project, group string) {
	ps, err := h.pveFor(es)
	if err != nil {
		return
	}
	sync := ps.SecurityGroupSyncProvider(h.pveRegion(proj, es), proj.ID)
	sync.Group = group
	if rows, err := sync.List(ctx); err == nil {
		h.pveUpsertRows(ctx, es, rows)
	}
}

// pveCarryRowOnly keeps, over a fresh read from Proxmox, what only the row holds: a volume's label and a security
// group's description. Each is a no-op on a row of another type.
func pveCarryRowOnly(cached, fresh map[string]any) {
	pve.CarryVolumeLabel(cached, fresh)
	pve.CarrySecurityGroupDescription(cached, fresh)
}

// pveUpsertRows saves freshly listed rows: a new one is billed from now, an existing one only
// gets its data refreshed. A row another project holds under the id is not this project's to refresh: a volid names
// a VM number, a freed number goes to the next VM of any project, and the row of the destroyed disk can still be on
// record (a cluster worker scaled away is retired by its project's sync, not at once). That row stays as it is and
// the fresh one is not written: the disk gets its row from this project's sync once the other project's sync has
// retired the stale one. Writing onto it gave the other project this disk to read and to pay for. The row is read,
// compared and written in one transaction under the id lock (Repo.UpsertOwn): there is no earlier read to go stale.
func (h *Handler) pveUpsertRows(ctx context.Context, es *externalservice.ExternalService, rows []cloud.CloudResource) {
	now := time.Now().UTC()
	for i := range rows {
		rows[i].ServiceID = es.ID
		rows[i].CreatedAt, rows[i].UpdatedAt = &now, &now // the creation date is written on a new row only
		_, err := h.cloud.UpsertOwn(ctx, &rows[i], pveCarryRowOnly)
		var held *cloud.ExternalIDHeldError
		if errors.As(err, &held) {
			slog.Warn("cloud rows: the id is held by a row of another project, nothing is written", "service", es.ID, "type", rows[i].Type,
				"externalId", rows[i].ExternalID, "project", rows[i].ProjectID, "heldBy", held.ProjectID, "row", held.RowID)
		} else if err != nil {
			slog.Error("cloud rows: save a row", "service", es.ID, "type", rows[i].Type, "externalId", rows[i].ExternalID, "project", rows[i].ProjectID, "err", err)
		}
	}
}
