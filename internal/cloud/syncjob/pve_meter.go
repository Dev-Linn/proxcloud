package syncjob

// pve_meter.go — the metering side of the Proxmox sync: a per-minute state sampler (one
// /cluster/resources call per provider, however many projects and VMs it holds), the task-log
// poller that reacts to out-of-portal changes in seconds, and the staleness alert.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
)

const (
	// taskPageLimit bounds one node's task read. /nodes/{n}/tasks lists newest first, so a node
	// running more VM tasks than this between two polls loses the oldest (the sampler still sees
	// their effect).
	taskPageLimit = 500
	// taskFirstLookback is how far a node with no cursor reads back.
	taskFirstLookback = time.Hour
	taskRetention     = 90 * 24 * time.Hour
	// orphanIPGrace mirrors the sync providers' vanish grace: a VM may be missing from a fresh page.
	orphanIPGrace    = 2 * time.Minute
	taskEventsAudit  = "VM_TASK"
	resourceProvider = "EXTERNAL_SERVICE"
)

// PublicIPLister lists a project's public-IP allocations on a service.
type PublicIPLister func(ctx context.Context, serviceID, projectID string) ([]project.PublicIP, error)

// PublicIPReleaser frees the address a VM holds on one NIC.
type PublicIPReleaser func(ctx context.Context, serviceID, serverID, nic string) error

// WithPublicIPs wires the allocations behind the FLOATING_IP billing rows (nil = no such rows).
func (j *Job) WithPublicIPs(list PublicIPLister, release PublicIPReleaser) *Job {
	j.publicIPs = list
	// Legacy bulk ReleaseNIC callback is intentionally NOT a cleanup authority.
	_ = release
	return j
}

// WithPublicIPInventory enables exact-generation orphan cleanup. Without this
// optional seam the sampler retains allocations (never falls back to ReleaseNIC).
func (j *Job) WithPublicIPInventory(r *project.PublicIPRepo) *Job {
	j.ipInventory = r
	return j
}

// WithAudit wires the system audit trail of the sampler and the poller (nil = none).
func (j *Job) WithAudit(a *audit.Service) *Job { j.audit = a; return j }

// proxmoxTargets lists the enabled proxmox providers with their enabled projects.
func (j *Job) proxmoxTargets(ctx context.Context) ([]externalservice.ExternalService, []project.Project, error) {
	services, err := j.services.ListByType(ctx, externalservice.TypeCloud)
	if err != nil {
		return nil, nil, err
	}
	out := services[:0]
	for i := range services {
		es := &services[i]
		if !es.IsDisabled() && es.IsProxmox() && es.ServiceEnabledInRegion("compute", es.PVERegion()) {
			out = append(out, *es)
		}
	}
	projects, err := j.projects.AllEnabled(ctx)
	return out, projects, err
}

// RunPVEState is the fleet-wide sampler: SERVER, IMAGE and FLOATING_IP rows of every project, off
// one /cluster/resources page per provider. Returns the rows changed.
func (j *Job) RunPVEState(ctx context.Context) (int, error) {
	ctx = withInventoryFailures(ctx)
	services, projects, err := j.proxmoxTargets(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for i := range services {
		j.checkTenantPath(ctx, &services[i])
		total += j.samplePVE(ctx, &services[i], projects)
	}
	return total, j.meterDisabled(ctx, projects)
}

// meterDisabled keeps the heartbeat of each disabled Proxmox provider. It is not sampled, and the charge bills it at its
// last known state whatever its heartbeat says (billingjob writeOffStale), so none of that time may be announced or
// recorded as written off when it is enabled again (meterSampled).
func (j *Job) meterDisabled(ctx context.Context, projects []project.Project) error {
	services, err := j.services.ListByType(ctx, externalservice.TypeCloud)
	if err != nil {
		return err
	}
	for i := range services {
		es := &services[i]
		if !es.IsDisabled() || !es.IsProxmox() {
			continue
		}
		attached := map[string]string{}
		for k := range projects {
			if projects[k].HasService(es.ID) {
				attached[projects[k].ID] = projects[k].Name
			}
		}
		j.meterSampled(ctx, es, j.now(), attached, nil)
	}
	return nil
}

func (j *Job) samplePVE(ctx context.Context, es *externalservice.ExternalService, projects []project.Project) int {
	// The pass's inventories and observation read each VM's config and each permission path once.
	ctx = pve.WithPassReads(ctx)
	observation := j.beginIncidents(ctx, es)  // DB epoch BEFORE any external GET
	defer j.finishIncidents(ctx, observation) // unknown/error paths are observations too
	// Read the clock first: Reconcile treats it as the snapshot time, so a portal write that lands
	// while the page is in flight wins over the older page.
	now := j.now()
	ps, err := j.pveFor(es)
	if err != nil {
		incidentUnknown(observation)
		j.meterFailed(ctx, es, fmt.Errorf("build the Proxmox client: %w", err))
		return 0
	}
	// Asked first, so that a dead cluster costs the pass one wait and not one for each read below.
	// ponytail: one provider after the other; run them in parallel when a site has two clusters dead at once.
	if err := noAnswer(ctx, ps); err != nil {
		incidentUnreachable(observation)
		j.meterFailed(ctx, es, err)
		return 0
	}
	incidentNodes(observation, ps, ctx)
	page, err := ps.C.ClusterResources(ctx, "vm")
	if err != nil {
		incidentUnknown(observation)
		j.meterFailed(ctx, es, err)
		return 0
	}
	attached := map[string]string{} // id -> name of the projects this pass answers for
	unproved := map[string]error{}  // those it could not prove, and why
	region := es.PVERegion()
	count := 0
	for i := range projects {
		p := &projects[i]
		if !p.HasService(es.ID) {
			continue
		}
		attached[p.ID] = p.Name
		cached, err := j.cloud.FindByServiceProjectAndType(ctx, es.ID, p.ID, cloud.TypeServer)
		if err != nil {
			unproved[p.ID] = err
			j.log.Error("syncjob: read cached servers", "project", p.ID, "serviceId", es.ID, "err", err)
			incidentUnknown(observation)
			continue
		}
		byExt := make(map[string]*cloud.CloudResource, len(cached))
		for k := range cached {
			byExt[cached[k].ExternalID] = &cached[k]
		}
		serverProvider := ps.SampledServerProvider(region, p.ID, page, byExt)
		for _, prov := range []providers.Provider{
			serverProvider,
			ps.SampledImageProvider(region, p.ID, page),
		} {
			st, err := providers.Reconcile(ctx, prov, j.cloud, es.ID, now)
			if err != nil {
				if unproved[p.ID] == nil { // the first cause; the image read mostly repeats it
					unproved[p.ID] = err
				}
				markInventoryFailure(ctx, es.ID, p.ID)
				j.log.Warn("syncjob: VM inventory unverified; retaining rows and allocations, repair provider visibility", "project", p.ID, "serviceId", es.ID, "type", prov.Type(), "err", err)
			}
			count += st.Created + st.Updated + st.Deleted
		}
		if unproved[p.ID] != nil {
			incidentUnknown(observation)
			continue
		}
		if n, err := j.retireGoneDisks(ctx, serverProvider, es.ID, p.ID, now); err != nil {
			// As the full sync, which tries it too: the disk's row stays, the servers' proof stands.
			j.log.Warn("syncjob: the disks of a VM that is gone are not proved gone; retaining their rows", "project", p.ID, "serviceId", es.ID, "err", err)
		} else {
			count += n
		}
		if observation != nil {
			refs, err := j.cloud.FindByServiceProjectAndType(ctx, es.ID, p.ID, cloud.TypeServer)
			if err != nil {
				incidentUnknown(observation)
			} else {
				incidentServers(observation, serverProvider, ctx, refs)
			}
		}
		if err := j.releaseOrphanIPs(ctx, ps, es.ID, p.ID, page, byExt, now); err != nil {
			// A conservative IP hold is not a stale VM state sample. Keep its
			// derived rows, but do not stop unrelated healthy VM billing.
			j.log.Warn("syncjob: allocation absence unverified; retained exact allocation", "project", p.ID, "serviceId", es.ID, "err", err)
			continue
		}
		st, err := providers.Reconcile(ctx, j.floatingIPProvider(region, p.ID, es.ID), j.cloud, es.ID, now)
		if err != nil {
			unproved[p.ID] = err
			j.log.Error("syncjob: floating IP inventory", "project", p.ID, "serviceId", es.ID, "err", err)
		}
		count += st.Created + st.Updated + st.Deleted
	}
	j.meterSampled(ctx, es, now, attached, unproved)
	return count
}

// retireGoneDisks archives the project's VOLUME rows that p proves went with their VM (pve GoneDisks).
func (j *Job) retireGoneDisks(ctx context.Context, p *pve.ServerSyncProvider, serviceID, projectID string, now time.Time) (int, error) {
	volumes, err := j.cloud.FindByServiceProjectAndType(ctx, serviceID, projectID, cloud.TypeVolume)
	if err != nil {
		return 0, err
	}
	gone, err := p.GoneDisks(ctx, volumes)
	if err != nil {
		return 0, err
	}
	n := 0
	for i := range gone {
		archived, err := j.cloud.DeleteAndArchiveIfUnchanged(ctx, &gone[i], now)
		if err != nil {
			return n, err
		}
		if archived {
			n++
		}
	}
	return n, nil
}

// releaseOrphanIPs frees the addresses of VMs destroyed outside the portal, which would otherwise
// stay allocated and billed forever.
func (j *Job) releaseOrphanIPs(ctx context.Context, ps *pve.Service, serviceID, projectID string, page []pve.ClusterResource, rows map[string]*cloud.CloudResource, now time.Time) error {
	if j.publicIPs == nil || j.ipInventory == nil {
		return nil
	}
	allocs, err := j.publicIPs(ctx, serviceID, projectID)
	if err != nil {
		return err
	}
	listed := map[string]bool{}
	for _, r := range page {
		listed[strconv.Itoa(r.VMID)] = true
	}
	var problems []error
	for _, o := range orphanIPs(allocs, listed, rows, now) {
		old := rows[o.ServerID]
		if listed[o.ServerID] || old == nil || o.BeforeRow {
			problems = append(problems, &cloud.InventoryUntrustedError{Type: cloud.TypeServer, ExternalID: o.ServerID, Reason: "allocation generation unknown or VMID reused; manual repair required"})
			continue
		}
		if err := ps.ProveVMAndAddressUnused(ctx, projectID, old, o.IP); err != nil {
			problems = append(problems, err)
			continue
		}
		if _, err := j.ipInventory.ReleaseIfUnchanged(ctx, o, old); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

// orphanIPs picks the allocations that outlived their VM: the vmid is not listed anymore (past the
// pmxcfs grace), or, for a public NIC, its row is younger than the allocation, which means the vmid
// was reused, since a public NIC is normally attached to a VM that already has a row. A net0 address,
// and a public NIC plugged during the VM's build (BeforeRow), do not get that second check: they are
// allocated before the row exists. A load balancer pair's VIP has no VM to judge it by and is never an orphan here.
func orphanIPs(allocs []project.PublicIP, listed map[string]bool, rows map[string]*cloud.CloudResource, now time.Time) []project.PublicIP {
	var out []project.PublicIP
	for _, a := range allocs {
		if a.CreatedAt == nil || a.NIC == project.ReservedNIC || a.OwnedByLB() {
			continue
		}
		row := rows[a.ServerID]
		gone := !listed[a.ServerID] && now.Sub(*a.CreatedAt) > orphanIPGrace
		reused := a.IsPublic() && !a.BeforeRow && row != nil && row.CreatedAt != nil && row.CreatedAt.After(*a.CreatedAt)
		if gone || reused {
			out = append(out, a)
		}
	}
	return out
}

// meterSampled records a pass over a provider that answered. A project the pass could not prove waits alone
// (cloud.UnprovedProject): its rows stay as last known, past cloud.MeterStaleAfter the charge job writes its time off
// and one alert names it (alertWaits), and every other project is metered. A pass that proved no project is a failed
// sample of the provider. The heartbeat and the waiting projects are one write: a heartbeat that moved without them
// would read as every project proved. The stale times that end here are kept in it too (cloud.UnobservedTime).
//
// Whether to announce something is asked at the clock of the write, not of the pass's start: every charge that went by
// the state replaced here was for a time up to now, so none can have written off what is not announced. The stale time
// itself ends at the pass's start, when the project was read: one that stops while the pass runs was proved before.
//
// A disabled provider passes here with every project proved (meterDisabled): billing goes on for all of them.
func (j *Job) meterSampled(ctx context.Context, es *externalservice.ExternalService, now time.Time, attached map[string]string, unproved map[string]error) {
	state, err := j.cloud.MeterState(ctx, es.ID)
	if err != nil {
		j.log.Error("syncjob: read meter state", "serviceId", es.ID, "err", err)
		return
	}
	if state == nil {
		state = &cloud.MeterState{}
	}
	if es.IsDisabled() { // what was not announced before was billed: the clock starts again. The rest ends now.
		if state.AlertedAt == nil {
			state.LastOKAt = &now
		}
		for id := range attached {
			if w, waits := state.Unproved[id]; waits && w.AlertedAt == nil {
				w.LastOKAt = now
				state.Unproved[id] = w
			}
		}
	}
	at := j.now()
	lastOK := now // a provider or project that was never proved starts the clock
	if state.LastOKAt != nil {
		lastOK = *state.LastOKAt
	}
	j.alertWaits(es, state, at)
	unobserved := slices.DeleteFunc(state.Unobserved, func(u cloud.UnobservedTime) bool { return u.To.Before(at.AddDate(0, -2, 0)) }) // no open bill reaches back further
	waits := map[string]cloud.UnprovedProject{}
	for id, w := range state.Unproved {
		// Not of this pass: a disabled, deleted or detached project. A charge may still owe it its last interval.
		if _, ok := attached[id]; !ok && now.Sub(w.At) < taskRetention {
			waits[id] = w
		}
	}
	var cause error
	for _, id := range slices.Sorted(maps.Keys(attached)) {
		w, waited := state.Unproved[id]
		if !waited {
			w.LastOKAt = lastOK
		}
		if unproved[id] == nil {
			if w.AlertedAt != nil {
				j.log.Info("proxmox metering of a project recovered: its billing resumes", "serviceId", es.ID, "service", es.Name, "project", id, "lastOkAt", w.LastOKAt)
				j.providerAudit(es, "METERING_RECOVERED", audit.OutcomeSuccess, "", at, waitAbout(id, w))
			}
			if waited && w.Stale(now) {
				unobserved = append(unobserved, cloud.UnobservedTime{ProjectID: id, From: w.LastOKAt.Add(cloud.MeterStaleAfter), To: now})
			}
			continue
		}
		cause = unproved[id]
		w.Name, w.At, w.Reason = attached[id], now, waitReason(cause)
		waits[id] = w
	}
	if len(attached) > 0 && len(unproved) == len(attached) {
		if err := j.cloud.SetMeterFields(ctx, es.ID, pgdoc.M{"unproved": waits}); err != nil {
			j.log.Error("syncjob: save meter state", "serviceId", es.ID, "err", err)
		}
		j.meterFailed(ctx, es, fmt.Errorf("the VMs of no project could be proved, one because of: %w", cause))
		return
	}
	if state.Stale(now) {
		unobserved = append(unobserved, cloud.UnobservedTime{From: lastOK.Add(cloud.MeterStaleAfter), To: now})
	}
	j.alertStale(es, state, at, errors.New("no sample before this one was good"))
	if state.AlertedAt != nil {
		j.log.Info("proxmox metering recovered: billing resumes", "serviceId", es.ID, "service", es.Name, "staleSince", state.LastOKAt)
		j.providerAudit(es, "METERING_RECOVERED", audit.OutcomeSuccess, "", at, nil)
	}
	if err := j.cloud.SetMeterFields(ctx, es.ID, pgdoc.M{"lastOkAt": now, "unproved": waits, "unobserved": unobserved}, "alertedAt"); err != nil {
		j.log.Error("syncjob: save meter state", "serviceId", es.ID, "err", err)
	}
}

// alertWaits announces, once for each, the projects of the state whose wait has passed cloud.MeterStaleAfter, and reports
// whether there was one. It is asked before a pass, good or failed, changes the state: a project that is proved again, or
// was disabled while it waited, or waits on while the provider stops answering, has had its time written off too. A
// project last proved by the provider's last good sample goes stale with the provider, whose alert covers it.
func (j *Job) alertWaits(es *externalservice.ExternalService, state *cloud.MeterState, now time.Time) (alerted bool) {
	for _, id := range slices.Sorted(maps.Keys(state.Unproved)) {
		w := state.Unproved[id]
		if w.AlertedAt != nil || !w.Stale(now) || state.LastOKAt == nil || !w.LastOKAt.Before(*state.LastOKAt) {
			continue
		}
		j.log.Error("proxmox metering of a project stale: billing of its resources is stopped until its VMs can be proved again",
			"alert", "pve_metering_stale", "serviceId", es.ID, "service", es.Name, "project", id, "lastOkAt", w.LastOKAt, "err", w.Reason)
		j.providerAudit(es, "METERING_STALE", audit.OutcomeFailure, w.Reason, now, waitAbout(id, w))
		w.AlertedAt = &now
		state.Unproved[id] = w
		alerted = true
	}
	return alerted
}

// waitReason is what the operator reads: the lock or the node itself, not what the proof did about it.
func waitReason(err error) string {
	var u *cloud.InventoryUntrustedError
	if errors.As(err, &u) && u.ExternalID == "" && u.Err != nil {
		return u.Err.Error()
	}
	return err.Error()
}

func waitAbout(id string, w cloud.UnprovedProject) map[string]any {
	return map[string]any{"projectId": id, "project": w.Name, "lastOkAt": w.LastOKAt}
}

// meterFailed keeps the last-known state, and past cloud.MeterStaleAfter raises the alert once per
// outage (the charge job reads the same heartbeat and stops billing the provider's resources).
func (j *Job) meterFailed(ctx context.Context, es *externalservice.ExternalService, cause error) {
	now := j.now()
	j.log.Warn("syncjob: proxmox state sample failed, keeping last-known state", "serviceId", es.ID, "err", cause)
	state, err := j.cloud.MeterState(ctx, es.ID)
	if err != nil {
		j.log.Error("syncjob: read meter state", "serviceId", es.ID, "err", err)
		return
	}
	if state == nil || state.LastOKAt == nil {
		// A provider that has never answered still starts the clock.
		if err := j.cloud.SetMeterFields(ctx, es.ID, pgdoc.M{"lastOkAt": now}); err != nil {
			j.log.Error("syncjob: save meter state", "serviceId", es.ID, "err", err)
		}
		return
	}
	if j.alertWaits(es, state, now) {
		if err := j.cloud.SetMeterFields(ctx, es.ID, pgdoc.M{"unproved": state.Unproved}); err != nil {
			j.log.Error("syncjob: save meter state", "serviceId", es.ID, "err", err)
		}
	}
	if j.alertStale(es, state, now, cause) {
		if err := j.cloud.SetMeterFields(ctx, es.ID, pgdoc.M{"alertedAt": now}); err != nil {
			j.log.Error("syncjob: save meter state", "serviceId", es.ID, "err", err)
		}
	}
}

// alertStale announces once for each outage, and reports whether it did now, that the provider's last good sample is
// older than cloud.MeterStaleAfter. A good pass asks it too: the outage may have passed that age since the last failed
// one, and a charge in between has written the time off.
func (j *Job) alertStale(es *externalservice.ExternalService, state *cloud.MeterState, now time.Time, cause error) bool {
	if !state.Stale(now) || state.AlertedAt != nil {
		return false
	}
	j.log.Error("proxmox metering stale: billing of this provider's resources is stopped until it answers again",
		"alert", "pve_metering_stale", "serviceId", es.ID, "service", es.Name, "lastOkAt", state.LastOKAt, "err", cause)
	j.providerAudit(es, "METERING_STALE", audit.OutcomeFailure, cause.Error(), now, nil)
	state.AlertedAt = &now
	return true
}

func (j *Job) providerAudit(es *externalservice.ExternalService, action, outcome, errMsg string, now time.Time, metadata map[string]any) {
	if j.audit == nil {
		return
	}
	ev := audit.SystemEvent()
	ev.Action = action
	ev.ResourceType = resourceProvider
	ev.ResourceID = es.ID
	ev.ResourceDisplayName = es.Name
	ev.ResourceMetadata = metadata
	ev.Outcome = outcome
	ev.ErrorMessage = errMsg
	ev.Timestamp = &now
	j.audit.LogAsync(ev)
}

// floatingIPProvider turns a project's public-IP allocations into FLOATING_IP rows.
func (j *Job) floatingIPProvider(region, projectID, serviceID string) *floatingIPProvider {
	return &floatingIPProvider{list: j.publicIPs, region: region, projectID: projectID, serviceID: serviceID}
}

// floatingIPProvider: the allocation table is the truth, the row is derived from it
// (project.FloatingIPRow, which a cluster's balancer also writes for its own addresses as it takes them).
type floatingIPProvider struct {
	list                         PublicIPLister
	region, projectID, serviceID string
}

func (p *floatingIPProvider) Type() string          { return cloud.TypeFloatingIP }
func (p *floatingIPProvider) ProjectID() string     { return p.projectID }
func (p *floatingIPProvider) CompareKeys() []string { return []string{} }

// VanishGrace: the list is read before the rows, so an address a balancer's pass took in between has its row and is
// not in the list. Such a row is not archived while it is younger than the grace (its age is the allocation's), and
// a row archived less than the grace ago is not written again for being still listed. The figure is pve's providers'.
func (p *floatingIPProvider) VanishGrace() time.Duration { return 2 * time.Minute }

func (p *floatingIPProvider) List(ctx context.Context) ([]cloud.CloudResource, error) {
	if p.list == nil {
		return nil, nil
	}
	allocs, err := p.list(ctx, p.serviceID, p.projectID)
	if err != nil {
		return nil, err
	}
	out := make([]cloud.CloudResource, 0, len(allocs))
	for _, a := range allocs {
		if !a.IsPublic() {
			continue
		}
		row := project.FloatingIPRow(a, p.region)
		row.ServiceID, row.ProjectID = "", p.projectID // the reconcile names the service
		out = append(out, row)
	}
	return out, nil
}

// RunPVETasks polls every online node's task log past its cursor: a finished VM task is recorded
// once (LIST_EVENTS), audited when someone other than the platform ran it, and its project re-synced
// at once, so an out-of-portal change reaches the cache in seconds. Returns the tasks recorded.
func (j *Job) RunPVETasks(ctx context.Context) (int, error) {
	services, projects, err := j.proxmoxTargets(ctx)
	if err != nil {
		return 0, err
	}
	now := j.now()
	if err := j.cloud.PruneTaskEvents(ctx, now.Add(-taskRetention)); err != nil {
		j.log.Warn("syncjob: prune task events", "err", err)
	}
	total := 0
	for i := range services {
		total += j.pollPVETasks(ctx, &services[i], projects, now)
	}
	return total, nil
}

func (j *Job) pollPVETasks(ctx context.Context, es *externalservice.ExternalService, projects []project.Project, now time.Time) int {
	ps, err := j.pveFor(es)
	if err != nil {
		j.log.Error("syncjob: build pve client for task poll", "serviceId", es.ID, "err", err)
		return 0
	}
	nodes, err := ps.C.Nodes(ctx)
	if err != nil {
		j.log.Warn("syncjob: list nodes for task poll", "serviceId", es.ID, "err", err)
		return 0
	}
	state, err := j.cloud.MeterState(ctx, es.ID)
	if err != nil {
		j.log.Error("syncjob: read meter state", "serviceId", es.ID, "err", err)
		return 0
	}
	cursors := map[string]int64{}
	if state != nil {
		for k, v := range state.TaskCursors {
			cursors[k] = v
		}
	}
	owner := j.vmOwner(ctx, es, ps, projects)
	// A task's user is the token's user, without the token name.
	platformUser, _, _ := strings.Cut(es.PVEConfig().TokenID, "!")
	dirty := map[string]bool{}
	recorded := 0
	for _, node := range nodes {
		if node.Status != "online" {
			continue
		}
		since, known := cursors[node.Node]
		if !known {
			since = now.Add(-taskFirstLookback).Unix()
		}
		tasks, err := ps.C.NodeTasks(ctx, node.Node, since, taskPageLimit)
		if err != nil {
			j.log.Warn("syncjob: read node tasks", "serviceId", es.ID, "node", node.Node, "err", err)
			continue
		}
		next := nextTaskCursor(tasks, since)
		for i := range tasks {
			t := &tasks[i]
			if t.EndTime == 0 || !isVMTask(t) {
				continue
			}
			projectID := owner(t.ID)
			if projectID == "" {
				continue
			}
			fresh, err := j.cloud.InsertTaskEvent(ctx, taskEvent(es.ID, projectID, t))
			if err != nil {
				j.log.Error("syncjob: record task event", "upid", t.UPID, "err", err)
				next = since // retried on the next poll; the UPID key keeps it from doubling
				continue
			}
			if !fresh {
				continue
			}
			recorded++
			dirty[projectID] = true
			if t.User != platformUser {
				j.taskAudit(t, projectID, now)
			}
		}
		cursors[node.Node] = next
	}
	if err := j.cloud.SetMeterFields(ctx, es.ID, pgdoc.M{"taskCursors": cursors}); err != nil {
		j.log.Error("syncjob: save task cursors", "serviceId", es.ID, "err", err)
	}
	for projectID := range dirty {
		if err := j.SyncOne(ctx, projectID, es.ID); err != nil {
			j.log.Warn("syncjob: sync after task", "project", projectID, "serviceId", es.ID, "err", err)
		}
	}
	return recorded
}

// nextTaskCursor is the newest start seen, held back to the oldest task still running so its end
// is not missed. The start second is re-read on the next poll on purpose: a task started later in
// that second must not slip past (the UPID key absorbs the repeats).
func nextTaskCursor(tasks []pve.NodeTask, since int64) int64 {
	next := since
	var oldestRunning int64
	for i := range tasks {
		t := &tasks[i]
		next = max(next, t.StartTime)
		if t.EndTime == 0 && isVMTask(t) && (oldestRunning == 0 || t.StartTime < oldestRunning) {
			oldestRunning = t.StartTime
		}
	}
	if oldestRunning != 0 {
		next = min(next, oldestRunning)
	}
	return next
}

// vmOwner resolves a vmid to the enabled project holding it: the live pool when the VM is listed
// (a cached row may be a stale one from before the vmid was reused, maybe by another tenant), the
// cached row for a VM already gone. The page is read once, on the first lookup.
func (j *Job) vmOwner(ctx context.Context, es *externalservice.ExternalService, ps *pve.Service, projects []project.Project) func(vmid string) string {
	attached := map[string]bool{}
	for i := range projects {
		if projects[i].HasService(es.ID) {
			attached[projects[i].ID] = true
		}
	}
	var pools map[string]string
	return func(vmid string) string {
		if pools == nil {
			pools = map[string]string{}
			page, err := ps.C.ClusterResources(ctx, "vm")
			if err != nil {
				j.log.Warn("syncjob: list VMs for task poll", "serviceId", es.ID, "err", err)
			}
			for _, r := range page {
				id, _ := strings.CutPrefix(r.Pool, ps.PoolPrefix)
				pools[strconv.Itoa(r.VMID)] = id
			}
		}
		if id, listed := pools[vmid]; listed {
			if attached[id] {
				return id
			}
			return ""
		}
		if row, err := j.cloud.FindByServiceIDAndExternalID(ctx, es.ID, vmid); err == nil && row != nil && attached[row.ProjectID] {
			return row.ProjectID
		}
		return ""
	}
}

// isVMTask: a task that can change what a VM is or does. A console session also carries a vmid,
// so the check is on the type.
func isVMTask(t *pve.NodeTask) bool {
	if _, err := strconv.Atoi(t.ID); err != nil {
		return false
	}
	return strings.HasPrefix(t.Type, "qm") && t.Type != "qmtermproxy" ||
		strings.HasPrefix(t.Type, "ha") ||
		slices.Contains([]string{"resize", "vzdump"}, t.Type)
}

func taskEvent(serviceID, projectID string, t *pve.NodeTask) *cloud.TaskEvent {
	started := time.Unix(t.StartTime, 0).UTC()
	ended := time.Unix(t.EndTime, 0).UTC()
	return &cloud.TaskEvent{
		ID: t.UPID, ServiceID: serviceID, ProjectID: projectID, VMID: t.ID, Node: t.Node,
		Type: t.Type, User: t.User, Status: t.Status, StartedAt: &started, EndedAt: &ended,
	}
}

func (j *Job) taskAudit(t *pve.NodeTask, projectID string, now time.Time) {
	if j.audit == nil {
		return
	}
	ev := audit.SystemEvent()
	ev.EventContext = audit.ContextProject
	ev.ProjectID = projectID
	ev.Action = taskEventsAudit
	ev.ResourceType = cloud.TypeServer
	ev.ResourceID = t.ID
	// The project's members read this event: no PVE account or UPID (it names one), only what ran where. Only tasks
	// someone other than the platform ran are audited, so the actor is an operator.
	ev.ResourceMetadata = map[string]any{"type": t.Type, "by": "operator", "node": t.Node, "status": t.Status}
	ev.Outcome = audit.OutcomeSuccess
	if t.Status != "OK" {
		ev.Outcome = audit.OutcomeFailure
		ev.ErrorMessage = t.Status
	}
	ev.Timestamp = &now
	j.audit.LogAsync(ev)
}
