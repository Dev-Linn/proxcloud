package project

// cloud_quota_reserve_pve.go — what a server create holds of its project's quota while it builds.
//
// The quota counts cached rows, and a server's row exists only once its build is done, minutes after the check. Fifty
// creates sent together all read the same usage and all passed. A create now takes the project's quota lock, checks
// the quota against the rows AND the reservations of the creates still building, and writes its own reservation
// before the lock is released; the next check counts it. The reservation goes when the create ends, either way, after
// the rows it stood for are written. One whose create died with its pod runs out by itself (ExpiresAt). A create that
// answered 202 holds it until its job ends, as long as its row may be pending (cloud_server_job_pve.go).
//
// A cluster's create and node group edit hold theirs the same way (kamajiHoldQuota), and a cluster's own volume is
// checked and registered under the same lock (CSIDiskQuota). Every other check of the same quota (a volume, a resize)
// reads the reservations too, without taking the lock: it sees a building server, and is itself still check-then-act.
// A public address is checked and taken in one step (pveTakePublicIP).

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// PVEReservation is one hold on a project's quota (collection pveQuotaReservation): a building server's, or what an edit
// adds to a cluster's node groups until its values are written (kamajiHoldQuota).
type PVEReservation struct {
	ID        string `json:"id"`
	ServiceID string `json:"serviceId"`
	ProjectID string `json:"projectId"`
	VCPUs     int    `json:"vcpus"`
	RAMMb     int    `json:"ramMb"`
	DiskGb    int    `json:"diskGb"`
	Servers   int    `json:"servers"`
	GPUModel  string `json:"gpuModel,omitempty"` // normalized alias
	GPUCount  int    `json:"gpuCount,omitempty"`
	// GPUMappings are the PCI mappings the create picked on Node: no other create of the provider picks them meanwhile.
	GPUMappings []string `json:"gpuMappings,omitempty"`
	// Node is where a building server was placed: every later placement counts it there (pveQueuedServers).
	Node string `json:"node,omitempty"`
	// VMID is set on a hold of GPUMappings alone, for a server that a restore or a rollback gives them back to
	// (holdGPUsBack). It takes no quota, and the server counts as the VM it is.
	VMID int `json:"vmid,omitempty"`
	// Ended is set on such a hold when its request is over and the server did not come back.
	Ended bool `json:"ended,omitempty"`
	// Holder names what the platform builds the server for (a load balancer's id), "" for a tenant's server.
	Holder    string    `json:"holder,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// pveReservationTTL outlives any create and its rollback (pve.BuildingGrace is the same reasoning for the VM).
func pveReservationTTL() time.Duration { return pve.BuildingGrace() }

type PVEReservationRepo struct {
	col   *pgdoc.Store
	ready atomic.Bool // the tables below exist: set by the first create that made sure of them
}

func NewPVEReservationRepo(db *pgdoc.DB) *PVEReservationRepo {
	return &PVEReservationRepo{col: db.C("pveQuotaReservation")}
}

// SetPVEReservations wires the store (nil = creates check the quota without holding it: tools and tests).
func (h *Handler) SetPVEReservations(r *PVEReservationRepo) { h.pveReservations = r }

// active lists the reservations matching filter that have not run out, and drops the ones that have.
func (r *PVEReservationRepo) active(ctx context.Context, filter pgdoc.M, now time.Time) ([]PVEReservation, error) {
	var rows []PVEReservation
	if err := r.col.Find(ctx, filter, &rows); err != nil {
		return nil, err
	}
	live := rows[:0]
	for _, row := range rows {
		if row.ExpiresAt.After(now) {
			live = append(live, row)
		} else if _, err := r.col.DeleteByID(ctx, row.ID); err != nil {
			slog.Warn("pve quota: drop a reservation that ran out", "id", row.ID, "err", err)
		}
	}
	return live, nil
}

func (r *PVEReservationRepo) release(ctx context.Context, id string) {
	// The create's own context may be over; the reservation must still go.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if _, err := r.col.DeleteByID(ctx, id); err != nil {
		slog.Warn("pve quota: release a reservation; it runs out by itself", "id", id, "err", err)
	}
}

// dropHolder drops what the builds for holder left held. The caller knows that none of them is still at work.
func (r *PVEReservationRepo) dropHolder(ctx context.Context, svcID, projectID, holder string) error {
	_, err := r.col.DeleteMany(ctx, pgdoc.M{"serviceId": svcID, "projectId": projectID, "holder": holder})
	return err
}

// reserved is what the project's building servers hold on the provider, as usage.
func (h *Handler) pveReserved(ctx context.Context, projectID, svcID string) (pveQuotaDemand, map[string]int, error) {
	gpus := map[string]int{}
	if h.pveReservations == nil {
		return pveQuotaDemand{}, gpus, nil
	}
	rows, err := h.pveReservations.active(ctx, pgdoc.M{"serviceId": svcID, "projectId": projectID}, time.Now().UTC())
	if err != nil {
		return pveQuotaDemand{}, nil, err
	}
	var u pveQuotaDemand
	for _, r := range rows {
		u.VCPUs, u.RAMMb, u.DiskGb, u.Servers = u.VCPUs+r.VCPUs, u.RAMMb+r.RAMMb, u.DiskGb+r.DiskGb, u.Servers+r.Servers
		if r.GPUCount > 0 {
			gpus[r.GPUModel] += r.GPUCount
		}
	}
	return u, gpus, nil
}

func pveQuotaLock(svcID, projectID string) string { return "pve-quota:" + svcID + ":" + projectID }

// reservePVEServer is the quota gate of a server create: the resource quota and the GPU quota, checked and held in
// one step per project. release gives the hold back; call it once the server's rows are written, or the create failed.
//
// holder is the load balancer the server is built for, "" for a tenant's create. The platform tries such a build again
// by itself, so a holder has one reservation: a new attempt takes the place of the one before, whose process died with
// it. Without that, the attempts of a build that ends its process added up until they filled the project's quota (issue
// #1195). The one before is never a build still at work: one runs at a time per balancer (lbBuildLock).
func (h *Handler) reservePVEServer(ctx context.Context, proj *Project, es *externalservice.ExternalService, d pveQuotaDemand, gpuModel string, gpuCount int, holder string) (id string, release func(), herr *httpx.HTTPError) {
	check := func(ctx context.Context) *httpx.HTTPError {
		if gpuCount > 0 {
			if err := h.checkPVEGPUQuota(ctx, proj, es, gpuModel, gpuCount, nil); err != nil {
				return err
			}
		}
		return h.enforcePVEQuota(ctx, proj, es, d)
	}
	return h.holdPVEQuota(ctx, proj, es, d, gpuModel, gpuCount, holder, check)
}

// holdPVEQuota runs check and records d as held, in one step per project (reservePVEServer).
func (h *Handler) holdPVEQuota(ctx context.Context, proj *Project, es *externalservice.ExternalService, d pveQuotaDemand, gpuModel string, gpuCount int, holder string, check func(context.Context) *httpx.HTTPError) (id string, release func(), herr *httpx.HTTPError) {
	if h.pveReservations == nil {
		return "", func() {}, check(ctx)
	}
	now := time.Now().UTC()
	res := PVEReservation{
		ID: pgdoc.NewID(), ServiceID: es.ID, ProjectID: proj.ID,
		VCPUs: d.VCPUs, RAMMb: d.RAMMb, DiskGb: d.DiskGb, Servers: d.Servers,
		Holder: holder, CreatedAt: now, ExpiresAt: now.Add(pveReservationTTL()),
	}
	if gpuCount > 0 {
		res.GPUModel, res.GPUCount = cloud.NormalizeGPUAlias(gpuModel), gpuCount
	}
	// The tables have to exist before the transaction: a statement that meets a missing one aborts it, where the
	// same statement outside a transaction creates it: the reservations, the providers with autoscaled clusters, and one read of the rows and of the volumes. Until that has
	// worked once in this process, every create tries it: one that failed (the database away for a moment, a create
	// whose client left) must not leave the tables missing and every later create of the pod answering 503.
	if !h.pveReservations.ready.Load() {
		err := h.pveReservations.col.Ensure(ctx)
		if err == nil {
			err = kamajiScaled(h.cloud.DB()).Ensure(ctx)
		}
		if err == nil {
			_, err = h.cloud.FindAllByProjectID(ctx, proj.ID)
		}
		if err == nil && h.csiGW != nil && h.csiGW.Reg != nil {
			_, err = h.csiGW.Reg.ProjectBytes(ctx, proj.ID, es.ID)
		}
		if err != nil {
			slog.Warn("pve quota: create the reservation table", "err", err)
		} else {
			h.pveReservations.ready.Store(true)
		}
	}
	db := h.pveReservations.col.DB()
	err := db.WithTx(ctx, func(tc context.Context) error {
		if err := db.LockXact(tc, pveQuotaLock(es.ID, proj.ID)); err != nil {
			return err
		}
		if holder != "" {
			if err := h.pveReservations.dropHolder(tc, es.ID, proj.ID, holder); err != nil {
				return err
			}
		}
		// Read in this transaction (read committed): each statement sees what the creates before this one committed
		// while it waited for the lock, and no second connection is needed while the lock is held.
		if herr = check(tc); herr != nil {
			return nil
		}
		_, err := h.pveReservations.col.InsertOne(tc, res)
		return err
	})
	if err != nil {
		slog.Error("pve quota: reserve", "project", proj.ID, "serviceId", es.ID, "err", err)
		return "", nil, errQuotaUsageUnavailable()
	}
	if herr != nil {
		return "", nil, herr
	}
	return res.ID, func() { h.pveReservations.release(ctx, res.ID) }, nil
}

// pvePlaced records on a create's reservation the node it was placed on and the GPU mappings it takes there, before the
// place lock is released: the next placement counts both. A reservation that is gone (it ran out) holds nothing, so that
// is an error.
func (h *Handler) pvePlaced(ctx context.Context, reservationID, node string, gpuMappings []string) error {
	if h.pveReservations == nil || reservationID == "" {
		return nil
	}
	set := pgdoc.M{"node": node}
	if len(gpuMappings) > 0 {
		set["gpuMappings"] = gpuMappings
	}
	found, err := h.pveReservations.col.SetByID(ctx, reservationID, set, nil)
	if err == nil && !found {
		err = fmt.Errorf("reservation %s is gone", reservationID)
	}
	return err
}

// GPUHolds answers the GPU mappings of the servers that are placed on the provider and not built, and of those being
// restored or rolled back. Their reservation lasts until the action ended, so it covers the time in which the VM's config
// names none of them (pve.Service.GPUCards).
func (h *Handler) GPUHolds(ctx context.Context, es *externalservice.ExternalService) ([]pve.GPUHold, error) {
	if h.pveReservations == nil {
		return nil, nil
	}
	now := time.Now().UTC()
	held, err := h.pveReservations.active(ctx, pgdoc.M{"serviceId": es.ID}, now)
	if err != nil {
		return nil, fmt.Errorf("the servers being placed: %w", err)
	}
	var out []pve.GPUHold
	for _, r := range held {
		if len(r.GPUMappings) > 0 {
			out = append(out, pve.GPUHold{Node: r.Node, MappingIDs: r.GPUMappings, VMID: r.VMID, AtWork: now.Sub(r.CreatedAt) < pveReservationTTL()})
		}
	}
	return out, nil
}

func gpuHoldID(svcID, serverExtID, request string) string {
	return "gpus:" + svcID + ":" + serverExtID + ":" + request
}

// gpuHolds is the filter for the holds of holdGPUsBack for a server.
func gpuHolds(svcID, serverExtID string) pgdoc.M {
	vmid, _ := strconv.Atoi(serverExtID)
	return pgdoc.M{"serviceId": svcID, "vmid": vmid}
}

// holdGPUsBack holds the cards that a restore or a rollback of cr to target gives it, and refuses it when one of them has
// gone to another server since: two servers would name one card, and only the first of them would start. While a restore
// runs, and for good when it failed, the VM's config names no card, so without the hold a create would get them and the
// next restore, the only way back, would be refused.
//
// It is one step with the creates, under the place lock. Each request has a hold of its own, so that one that ends does
// not take that of another which is about to begin. settleGPUHold ends it.
func (h *Handler) holdGPUsBack(ctx context.Context, ps *pve.Service, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource, target pve.VMConfig, request string) error {
	if !pve.HasPassthrough(target) {
		return nil
	}
	vm, err := ps.ResolveVM(ctx, proj.ID, cr.ExternalID)
	if err != nil {
		return err
	}
	if vm == nil {
		return serverLookupErr(nil)
	}
	work, unlock, err := h.placeLockRequest(ctx, es.ID)
	if err != nil {
		return err
	}
	defer unlock()
	cards, err := h.gpuCards(work, ps, es, "")
	if err != nil {
		return err
	}
	var ids []string
	for _, card := range cards.NamedBy(vm.Node, target) {
		if card.NodeDown {
			return httpx.NewError(http.StatusConflict, http.StatusConflict,
				fmt.Sprintf("The host of this server does not answer, so it is not known whether its %s GPU is free. Try again in a moment", card.Alias))
		}
		if card.HeldByOther(vm.VMID) {
			return httpx.NewError(http.StatusConflict, http.StatusConflict,
				fmt.Sprintf("Another server uses a %s GPU that this one had then. It can go back once that GPU is free", card.Alias))
		}
		ids = append(ids, card.MappingID)
	}
	if h.pveReservations == nil || len(ids) == 0 {
		return nil
	}
	now := time.Now().UTC()
	id := gpuHoldID(es.ID, cr.ExternalID, request)
	// It does not run out: a failed restore can wait for the next one as long as its server is there.
	if err := h.pveReservations.col.Upsert(work, id, PVEReservation{ID: id, ServiceID: es.ID, ProjectID: proj.ID, Node: vm.Node, VMID: vm.VMID,
		GPUMappings: ids, CreatedAt: now, ExpiresAt: now.AddDate(100, 0, 0)}); err != nil {
		slog.Error("hold the GPUs of a restore", "project", proj.ID, "server", cr.ExternalID, "err", err)
		return errQuotaUsageUnavailable()
	}
	return nil
}

// settleGPUHold ends the hold of holdGPUsBack, however the action ended. It stays while the server's config does not name
// its cards: a restore failed, or its task outlived the request. The request that brings the server back also ends the
// holds left by those before it, but not that of one still at work: its restore may be about to begin.
func (h *Handler) settleGPUHold(ctx context.Context, ps *pve.Service, proj *Project, es *externalservice.ExternalService, cr *cloud.CloudResource, request string) {
	if h.pveReservations == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second) // the client may have left
	defer cancel()
	id := gpuHoldID(es.ID, cr.ExternalID, request)
	now := time.Now().UTC()
	held, err := h.pveReservations.active(ctx, gpuHolds(es.ID, cr.ExternalID), now)
	if err == nil && len(held) == 0 {
		return
	}
	settled := false
	if err == nil {
		settled, err = ps.GPUsSettled(ctx, proj.ID, cr.ExternalID)
	}
	if err != nil {
		slog.Warn("the GPUs of a restore stay held", "project", proj.ID, "server", cr.ExternalID, "err", err)
	}
	if !settled {
		if _, err := h.pveReservations.col.SetByID(ctx, id, pgdoc.M{"ended": true}, nil); err != nil {
			slog.Warn("mark the GPU hold of a restore as ended", "id", id, "err", err)
		}
		return
	}
	for _, r := range held {
		if r.ID == id || r.Ended || now.Sub(r.CreatedAt) >= pveReservationTTL() {
			h.pveReservations.release(ctx, r.ID)
		}
	}
}

// gpuCards reads the provider's GPU cards with who holds them (pve.Service.GPUCards), the holds of GPUHolds included.
func (h *Handler) gpuCards(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService, alias string) (pve.GPUCards, error) {
	return ps.GPUCards(ctx, alias, es.PVEGPUAliasOf, func(ctx context.Context) ([]pve.GPUHold, error) { return h.GPUHolds(ctx, es) })
}

// addressOverQuota is the floatingIps quota's refusal, told apart from a pool that has no address.
type addressOverQuota struct{ *httpx.HTTPError }

func (e *addressOverQuota) Unwrap() error { return e.HTTPError }

// pveTakePublicIP takes one more address of pn for owner's public NIC, if the project's floatingIps quota has room for
// it. allocate is PublicIPRepo's Allocate or AllocateBeforeRow. The check and the allocation are one step per project:
// two clusters' first Services, or a server's attach beside one, would each see the same room.
func (h *Handler) pveTakePublicIP(ctx context.Context, proj *Project, es *externalservice.ExternalService, owner string, pn *externalservice.PVEPublicNetwork,
	allocate func(ctx context.Context, serviceID, projectID, serverID, nic string, pn externalservice.PVEPublicNetwork) (*PublicIP, error)) (ip *PublicIP, err error) {
	var refused *httpx.HTTPError
	_, err = h.cloud.DB().WithAdvisoryLock(ctx, "pve-floating-ips:"+es.ID+":"+proj.ID, false, func() error {
		if refused = h.enforcePVEQuota(ctx, proj, es, pveQuotaDemand{FloatingIPs: 1}); refused != nil {
			return nil
		}
		var err error
		ip, err = allocate(ctx, es.ID, proj.ID, owner, publicNIC, *pn)
		return err
	})
	if refused != nil {
		return nil, &addressOverQuota{refused}
	}
	return ip, err
}

// checkPVEGPUQuota is enforcePVEGPUQuota with the building servers' GPUs counted.
func (h *Handler) checkPVEGPUQuota(ctx context.Context, proj *Project, es *externalservice.ExternalService, gpuModel string, gpuCount int, replaced *cloud.CloudResource) *httpx.HTTPError {
	model := cloud.NormalizeGPUAlias(gpuModel)
	limit, limited := gpuLimitFor(pveQuotaLimits(proj, es), model)
	if !limited {
		return nil
	}
	_, building, err := h.pveReserved(ctx, proj.ID, es.ID) // before the rows, as in pveHeldAndRows
	if err != nil {
		return errQuotaUsageUnavailable()
	}
	usage, err := h.cloud.GPUUsageByProject(ctx, proj.ID)
	if err != nil {
		return errQuotaUsageUnavailable()
	}
	used := usage[model]
	if replaced != nil {
		if srv, ok := replaced.Data["server"].(map[string]any); ok {
			if flv, ok := srv["flavor"].(map[string]any); ok {
				if m, n := cloud.GPUFromFlavor(flv["extra_specs"]); n > 0 && cloud.NormalizeGPUAlias(m) == model {
					used = max(used-n, 0)
				}
			}
		}
	}
	used += building[model]
	if used+gpuCount > limit {
		return httpx.NewError(http.StatusConflict, http.StatusConflict,
			fmt.Sprintf("GPU quota exceeded for %s: %d in use, %d requested, limit %d", model, used, gpuCount, limit))
	}
	return nil
}
