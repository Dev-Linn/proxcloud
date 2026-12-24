// Package syncjob is the minimal live resource-sync driver: for each ENABLED project, for
// each CLOUD external service it is attached to, list the cloud's SERVER + PORT resources and
// upsert them into the `cloudResource` cache (stamped with the ProxCloud project id + region) so
// the metrics job + charge loop have a cache to read.
//
// This is the read-sync MVP — the full createOrUpdate dispatch (shouldBeDeleted /
// isNeededToUpdate / delete-of-vanished + the wasUserDeletedAfter guard) is a later slice.
// The CloudClient build is injectable (live default), so the walk is testable.
package syncjob

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/metrics"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
)

// CephClientFactory builds an ADMIN-keyed ceph-s3 CloudClient scoped to a project's RGW user (uidPrefix +
// project id). Admin keys are enough for the bucket list+stats the sync/billing meter reads (no
// project S3 keys needed). Injectable so the ceph sync walk is testable against a fake.
type CephClientFactory func(ctx context.Context, es *externalservice.ExternalService, region, projectID string) (*client.Client, error)

// KamajiFactory builds the Managed-Kubernetes service for a kamaji provider (management-cluster
// client from the provider kubeconfig). Injectable so the kamaji sync walk is testable.
type KamajiFactory func(es *externalservice.ExternalService) (*kamaji.Service, error)

// DbaasFactory builds the Managed-Database service for a dbaas provider (DB-cluster client from
// the provider kubeconfig). Injectable so the dbaas sync walk is testable.
type DbaasFactory func(es *externalservice.ExternalService) (*dbaas.Service, error)

// ProxmoxFactory builds the Proxmox VE service for a proxmox provider (admin-token client).
// Injectable so the pve sync walk is testable against an httptest fake.
type ProxmoxFactory func(es *externalservice.ExternalService) (*pve.Service, error)

// SandboxFactory builds the sandbox service for a sandbox provider. Injectable for tests.
type SandboxFactory func(es *externalservice.ExternalService) (*sandbox.Service, error)

type Job struct {
	sandboxFor    SandboxFactory
	projects      *project.Repo
	services      *externalservice.Service
	cloud         *cloud.Repo
	cephClientFor CephClientFactory
	kamajiFor     KamajiFactory
	dbaasFor      DbaasFactory
	pveFor        ProxmoxFactory
	publicIPs     PublicIPLister
	ipInventory   *project.PublicIPRepo
	audit         *audit.Service
	incidents     PVEIncidentRecorder
	sdnLock       *lock.ShedLock
	installedOn   func(ctx context.Context, serviceID string) (bool, error)
	runActive     func(ctx context.Context, installationID string) (bool, error)
	shareAccess   func(ctx context.Context, projectID string) error
	staleSeeds    func(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) error
	loadBalancers func(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) error
	workerFW      func(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) error
	nodeTemplates func(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) error
	csiVolumes    func(region, projectID string, es *externalservice.ExternalService) providers.Provider
	now           func() time.Time
	log           *slog.Logger
	// projectTimeout bounds one project's pass in Run (0 = none); runs counts Run calls, for the rotating start.
	projectTimeout time.Duration
	runs           atomic.Int64
}

func New(projects *project.Repo, services *externalservice.Service, cloudRepo *cloud.Repo, log *slog.Logger) *Job {
	if log == nil {
		log = slog.Default()
	}
	return &Job{
		projects: projects, services: services, cloud: cloudRepo,
		cephClientFor: func(ctx context.Context, es *externalservice.ExternalService, region, projectID string) (*client.Client, error) {
			return es.ObjectClient(ctx, region, "", "", es.RGWUIDFor(projectID))
		},
		kamajiFor: func(es *externalservice.ExternalService) (*kamaji.Service, error) {
			return kamaji.New(es.KamajiConfig(), es.ID)
		},
		dbaasFor: func(es *externalservice.ExternalService) (*dbaas.Service, error) {
			return es.DbaasService(nil)
		},
		pveFor: func(es *externalservice.ExternalService) (*pve.Service, error) {
			return pve.NewService(es.PVEConfig(), es.ID, es.PVEPoolPrefix())
		},
		sandboxFor: func(es *externalservice.ExternalService) (*sandbox.Service, error) {
			return sandbox.New(es.SandboxConfig(), es.ID)
		},
		now: func() time.Time { return time.Now().UTC() },
		log: log,
	}
}

func (j *Job) WithCephClientFactory(f CephClientFactory) *Job { j.cephClientFor = f; return j }
func (j *Job) WithKamajiFactory(f KamajiFactory) *Job         { j.kamajiFor = f; return j }
func (j *Job) WithDbaasFactory(f DbaasFactory) *Job           { j.dbaasFor = f; return j }
func (j *Job) WithProxmoxFactory(f ProxmoxFactory) *Job       { j.pveFor = f; return j }
func (j *Job) WithSandboxFactory(f SandboxFactory) *Job       { j.sandboxFor = f; return j }
func (j *Job) WithNow(now func() time.Time) *Job              { j.now = now; return j }

// WithProjectTimeout bounds one project's pass in the services sync (0 = no bound).
func (j *Job) WithProjectTimeout(d time.Duration) *Job { j.projectTimeout = d; return j }

// WithSDNLock enables the isolation reconcile: it edits the rules a network change also edits, so
// it takes the same lock (nil = no reconcile).
func (j *Job) WithSDNLock(l *lock.ShedLock) *Job { j.sdnLock = l; return j }

// WithPlatformInstallations wires the lookup of a provider's managed-services installation (any phase, a draft too).
// Only such a provider gets the provider-level isolation write; nil (the platform feature is off) = none does.
func (j *Job) WithPlatformInstallations(f func(ctx context.Context, serviceID string) (bool, error)) *Job {
	j.installedOn = f
	return j
}

// WithPlatformRunActive wires whether a run of a managed-services installation is not finished. The sandbox pass asks
// it to tell a provider whose sandboxes a run is still building from one that lost its kubeconfig (logSandboxWorkers);
// nil = every missing kubeconfig is an error.
func (j *Job) WithPlatformRunActive(f func(ctx context.Context, installationID string) (bool, error)) *Job {
	j.runActive = f
	return j
}

// WithShareAccess wires the reconcile of a project's file share exports to its addresses (nil = none).
func (j *Job) WithShareAccess(f func(ctx context.Context, projectID string) error) *Job {
	j.shareAccess = f
	return j
}

// SyncOne runs the sync for a single project — the admin POST /project/{id}/sync leg.
// serviceID == "" syncs every attached CLOUD service but only
// when the project is ENABLED (gated on isProjectActive); a non-blank
// serviceID syncs just that service with NO active gate (the scoped branch has none).
// ponytail: no distributed lock — the cron sync is idempotent-upsert so a concurrent run is
// harmless. Add a datastore lock (servicesSync-{p}-{es}, ~2min) if syncs ever fight.
func (j *Job) SyncOne(ctx context.Context, projectID, serviceID string) error {
	ctx = withRunAnswers(withInventoryFailures(ctx))
	p, err := j.projects.FindByID(ctx, projectID)
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("project %s not found", projectID)
	}
	if serviceID == "" {
		if !p.IsEnabled() {
			return nil
		}
		j.syncProject(ctx, p, map[string]*externalservice.ExternalService{})
		return nil
	}
	es, err := j.services.Get(ctx, serviceID)
	if err != nil {
		return err
	}
	if es == nil {
		return fmt.Errorf("external service %s not found", serviceID)
	}
	if es.Type != externalservice.TypeCloud {
		return nil
	}
	j.syncService(ctx, p, es)
	return nil
}

// WithStaleSeeds wires the cleanup of seeds whose VM is gone (nil = none).
func (j *Job) WithStaleSeeds(f func(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) error) *Job {
	j.staleSeeds = f
	return j
}

// WithCSIVolumes wires the VOLUME rows of a project's tenant cluster disks on a Proxmox provider, from the CSI
// gateway's registry (nil = none). They reconcile after the PVE volumes, which leave them alone.
func (j *Job) WithCSIVolumes(f func(region, projectID string, es *externalservice.ExternalService) providers.Provider) *Job {
	j.csiVolumes = f
	return j
}

// WithLoadBalancers wires the pass over a provider's load balancers (nil = none).
func (j *Job) WithLoadBalancers(f func(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) error) *Job {
	j.loadBalancers = f
	return j
}

// WithWorkerFirewalls wires the pass that keeps the workers of protected Kubernetes clusters behind the VM firewall
// (project.Handler.ReconcileWorkerFirewalls; nil = none).
func (j *Job) WithWorkerFirewalls(f func(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) error) *Job {
	j.workerFW = f
	return j
}

// WithNodeTemplates wires the pass over the templates Template updates imported for a provider: onboot on the
// Kubernetes node templates, a graphical display on all of them (templateupdates.SyncImportedTemplates; nil = none).
func (j *Job) WithNodeTemplates(f func(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) error) *Job {
	j.nodeTemplates = f
	return j
}

// startAtBoot makes the machines of tenant Kubernetes clusters start with their Proxmox node: onboot on the node
// templates this portal imported, which every new clone copies, and on the running workers of the clusters this
// portal has (docs/managed-services.md, "After a Proxmox node reboots"). Both write only what lacks it. The template
// pass also moves a template with a serial display to a graphical one (docs/template-updates.md); a template does not
// run, so that write lands at once.
func (j *Job) startAtBoot(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) {
	if j.nodeTemplates != nil {
		if err := j.nodeTemplates(ctx, ps, es); err != nil {
			j.log.Warn("syncjob: imported templates start at boot and display", "serviceId", es.ID, "err", err)
		}
	}
	err := ps.StartWorkersAtBoot(ctx, func(ctx context.Context, projectID, clusterID string) (bool, error) {
		clusters, err := j.cloud.FindByProjectAndType(ctx, projectID, cloud.TypeKubernetesCluster)
		return slices.ContainsFunc(clusters, func(c cloud.CloudResource) bool { return c.ExternalID == clusterID }), err
	})
	if err != nil {
		j.log.Warn("syncjob: kubernetes workers start at boot", "serviceId", es.ID, "err", err)
	}
}

// Run syncs every ENABLED project's CLOUD-service resources. Returns the total SERVER+PORT
// resources synced. Per-project / per-service failures are logged and skipped.
func (j *Job) Run(ctx context.Context) (int, error) {
	ctx = withRunAnswers(withInventoryFailures(ctx))
	projects, err := j.projects.AllEnabled(ctx)
	if err != nil {
		return 0, err
	}
	esCache := map[string]*externalservice.ExternalService{}
	total := 0
	// A run has a time limit (the scheduler's), so it may not get to every project. The walk starts one project
	// further at every run: the projects a short run leaves out are the first of the next, never always the same.
	start := 0
	if n := len(projects); n > 0 {
		start = int(j.runs.Add(1)-1) % n
	}
	for k := range projects {
		if ctx.Err() != nil {
			j.log.Warn("syncjob: the run ended before every project was synced; the rest come first at the next run",
				"synced", k, "projects", len(projects), "err", ctx.Err())
			return total, ctx.Err()
		}
		p := &projects[(start+k)%len(projects)]
		j.askClusters(ctx, p, esCache)
		// One project whose provider hangs must not use up the run for the projects after it.
		pctx, cancel := ctx, context.CancelFunc(func() {})
		if j.projectTimeout > 0 {
			pctx, cancel = context.WithTimeout(ctx, j.projectTimeout)
		}
		total += j.syncProject(pctx, p, esCache)
		if pctx.Err() != nil && ctx.Err() == nil {
			j.log.Warn("syncjob: a project's sync hit its time limit; what it did not get to waits for the next run", "project", p.ID, "limit", j.projectTimeout)
		}
		cancel()
	}
	j.sweepKamajiOrphans(ctx)
	j.sweepDbaasOrphans(ctx)
	j.detectProxmoxCapabilities(ctx)
	return total, nil
}

// detectProxmoxCapabilities re-detects every proxmox provider's storage capabilities once per
// sync cycle (config.capabilities), so a storage added, removed or disabled — or a node joining
// or leaving — shows up without an admin action.
func (j *Job) detectProxmoxCapabilities(ctx context.Context) {
	services, err := j.services.ListByType(ctx, externalservice.TypeCloud)
	if err != nil {
		j.log.Error("syncjob: list services for pve capability detection", "err", err)
		return
	}
	for i := range services {
		es := &services[i]
		if es.IsDisabled() || !es.IsProxmox() {
			continue
		}
		ps, err := j.pveFor(es)
		if err != nil {
			j.log.Error("syncjob: build pve client for capability detection", "serviceId", es.ID, "err", err)
			continue
		}
		if !j.answers(ctx, ps, es) {
			continue
		}
		if _, err := j.services.DetectPVECapabilities(ctx, es, ps.C); err != nil {
			j.log.Warn("syncjob: pve capability detection", "serviceId", es.ID, "err", err)
		}
		j.checkFirewallEnforced(ctx, ps, es)
		j.checkNetworkChanges(ctx, ps, es)
		// A project whose inventory could not be proved in this run (inventoryFailed) holds back only what deletes on
		// the word of a list: its own rows and what follows them (syncProxmoxService), and of the provider's passes
		// the seed sweep (a seed whose SERVER row is gone) and the sandbox pass's sweep (firewall generations no
		// worker it lists refers to).
		untrusted := inventoryFailed(ctx, es.ID, "")
		if j.staleSeeds != nil && !untrusted {
			if err := j.staleSeeds(ctx, ps, es); err != nil {
				j.log.Warn("syncjob: drop stale seeds", "serviceId", es.ID, "err", err)
			}
		}
		// The passes from here on run whatever a project's inventory said. None reads the rows a failed proof kept:
		// each asks Proxmox itself and acts on the portal's own records (the balancer rows, the address allocations,
		// the provider's settings, the clusters), and none removes anything because a VM is missing from a list. They
		// repair and add. The load balancer pass starts a stopped appliance and loads a config again: in the
		// v0.11.0-rc.1 drill a stopped appliance made its project untrusted, which stopped this pass, the one that
		// starts it, and with it the provider isolation, worker firewalls, start at boot and sandbox fence of every
		// tenant of the provider (N2-1). A tenant's change and a cluster's controller run the same apply at any time
		// without asking this sync.
		if j.loadBalancers != nil {
			if err := j.loadBalancers(ctx, ps, es); err != nil {
				j.log.Warn("syncjob: load balancers", "serviceId", es.ID, "err", err)
			}
		}
		j.reconcileProviderIsolation(ctx, ps, es)
		if j.workerFW != nil {
			if err := j.workerFW(ctx, ps, es); err != nil {
				j.log.Error("syncjob: kubernetes worker firewalls", "serviceId", es.ID, "err", err)
			}
		}
		j.startAtBoot(ctx, ps, es)
		if err := j.reconcileSandboxWorkers(ctx, ps, es, !untrusted); err != nil {
			j.logSandboxWorkers(ctx, es, err)
		}
	}
}

// Audit actions of the site's firewall state: one row when a provider stops enforcing (or for another reason than
// before), one when it enforces again.
const (
	auditFirewallNotEnforced = "FIREWALL_NOT_ENFORCED"
	auditFirewallEnforced    = "FIREWALL_ENFORCED"
)

// checkFirewallEnforced reads, once per sync cycle, whether the provider's site applies firewall rules at all
// (pve.FirewallNotEnforcing) and stores the answer as config.firewallEnforced {ok, reason, at}: the provider's page
// and the tenant's service answer show it. A change of the answer is an ERROR line (INFO when it enforces again) and
// one audit row; a pass that reads what the last one read writes only the time. A rule of the product's that Proxmox
// skips is the state's warning (operator only, ok stays true): one WARN line when it changes. A site that cannot be
// asked keeps its last state: an unreachable Proxmox is not a firewall that is off. Nothing is refused or repaired here.
func (j *Job) checkFirewallEnforced(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) {
	reason, warning, err := ps.C.FirewallNotEnforcing(ctx)
	if err != nil {
		j.log.Warn("syncjob: read the site's firewall state; the stored state stays", "serviceId", es.ID, "err", err)
		return
	}
	now := j.now()
	next := externalservice.PVEFirewallEnforced{OK: reason == "", Reason: reason, Warning: warning, At: now}
	prev, known := es.PVEFirewallEnforced()
	if err := j.services.SetPVEFirewallEnforced(ctx, es.ID, next); err != nil {
		j.log.Error("syncjob: save the site's firewall state", "serviceId", es.ID, "err", err)
		return // not announced: the next pass still sees the change
	}
	if warning != "" && warning != prev.Warning {
		j.log.Warn("proxmox firewall skips a rule of this product: a rule names an IP set that is gone",
			"serviceId", es.ID, "service", es.Name, "warning", warning)
	}
	switch {
	case known && prev.OK == next.OK && prev.Reason == next.Reason, !known && next.OK:
	case !next.OK:
		j.log.Error("proxmox firewall not enforcing: security groups, address filters and tenant isolation are not applied on this provider",
			"alert", "pve_firewall_not_enforced", "serviceId", es.ID, "service", es.Name, "reason", reason)
		j.providerAudit(es, auditFirewallNotEnforced, audit.OutcomeFailure, reason, now, nil)
	default:
		j.log.Info("proxmox firewall enforcing again", "serviceId", es.ID, "service", es.Name, "was", prev.Reason)
		j.providerAudit(es, auditFirewallEnforced, audit.OutcomeSuccess, "", now, nil)
	}
}

// Audit actions of the site's network changes: one row when they are paused (or for another reason than before), one
// when they go through again.
const (
	auditNetworkChangesPaused  = "NETWORK_CHANGES_PAUSED"
	auditNetworkChangesResumed = "NETWORK_CHANGES_RESUMED"
)

// checkNetworkChanges stores, once per sync cycle, whether a network change would be refused on the provider's site
// (pve.Service.BeforeApply) as config.networkChanges {ok, reason, at}: the provider's page and the setup status show it.
// Announced like the firewall state: an ERROR line and an audit row on a change only. A node that cannot be read is one
// of the reasons; a site whose list of nodes or SDN layout cannot be read keeps its last state. So does a site with a
// change in progress (the lock is busy): until a node has loaded it, Proxmox calls that node's configuration too old.
// The refusal itself does not wait for this: every change reads the site fresh.
func (j *Job) checkNetworkChanges(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) {
	unlock, ok, err := j.lockSDN(ctx)
	if err != nil {
		j.log.Warn("syncjob: read whether network changes can be applied: sdn lock; the stored state stays", "serviceId", es.ID, "err", err)
	}
	if err != nil || !ok {
		return
	}
	err = ps.BeforeApply(ctx)
	unlock()
	var paused *pve.ApplyRefused
	reason := ""
	if errors.As(err, &paused) {
		reason = paused.Reason
	} else if err != nil {
		j.log.Warn("syncjob: read whether network changes can be applied; the stored state stays", "serviceId", es.ID, "err", err)
		return
	}
	now := j.now()
	prev, _ := es.PVENetworkChanges()
	if err := j.services.SetPVENetworkChanges(ctx, es.ID, externalservice.PVENetworkChanges{OK: reason == "", Reason: reason, At: now}); err != nil {
		j.log.Error("syncjob: save whether network changes can be applied", "serviceId", es.ID, "err", err)
		return // not announced: the next pass still sees the change
	}
	switch {
	case prev.Reason == reason: // also a first read that finds nothing
	case reason != "":
		j.log.Error("network changes are paused on this provider: applying one could cut tenants off the platform or activate an edit that somebody has not applied",
			"alert", "network_changes_paused", "serviceId", es.ID, "service", es.Name, "reason", reason)
		j.providerAudit(es, auditNetworkChangesPaused, audit.OutcomeFailure, reason, now, nil)
	default:
		j.log.Info("network changes are applied again", "serviceId", es.ID, "service", es.Name, "was", prev.Reason)
		j.providerAudit(es, auditNetworkChangesResumed, audit.OutcomeSuccess, "", now, nil)
	}
}

// lockSDN takes the lock that a network change holds while it is staged and applied; !ok = one is in progress. A
// job without the lock (WithSDNLock) has none to wait for.
func (j *Job) lockSDN(ctx context.Context) (unlock func(), ok bool, err error) {
	if j.sdnLock == nil {
		return func() {}, true, nil
	}
	start := j.sdnLock.Now(ctx)
	ok, err = j.sdnLock.Lock(ctx, project.SDNApplyLockName, project.SDNApplyMaxFor, start)
	return func() {
		_ = j.sdnLock.Unlock(context.WithoutCancel(ctx), project.SDNApplyLockName, 0, start, j.sdnLock.Now(ctx))
	}, ok, err
}

func (j *Job) syncProject(ctx context.Context, p *project.Project, esCache map[string]*externalservice.ExternalService) int {
	count := 0
	for _, serviceID := range p.ServiceIDs() {
		es, err := j.cachedService(ctx, serviceID, esCache)
		if err != nil {
			j.log.Error("syncjob: resolve external service", "project", p.ID, "serviceId", serviceID, "err", err)
			continue
		}
		if es.Type != externalservice.TypeCloud {
			continue
		}
		count += j.syncService(ctx, p, es)
	}
	return count
}

// cachedService is a provider as this run read it first.
func (j *Job) cachedService(ctx context.Context, id string, esCache map[string]*externalservice.ExternalService) (*externalservice.ExternalService, error) {
	if es := esCache[id]; es != nil {
		return es, nil
	}
	es, err := j.services.Get(ctx, id)
	if err == nil {
		esCache[id] = es
	}
	return es, err
}

// syncsProxmox reports whether es is a Proxmox provider the sync reads.
func syncsProxmox(es *externalservice.ExternalService) bool {
	return es.IsProxmox() && es.ServiceEnabledInRegion("compute", es.PVERegion())
}

func (j *Job) syncService(ctx context.Context, p *project.Project, es *externalservice.ExternalService) int {
	// ceph-s3: sync only the object-store (buckets) via an admin-keyed client.
	if es.IsObjectStore() {
		return j.syncCephService(ctx, p, es)
	}
	// kamaji: sync only the managed k8s clusters off the management cluster.
	if es.IsKamaji() {
		return j.syncKamajiService(ctx, p, es)
	}
	// dbaas: sync only the managed databases off the DB cluster.
	if es.IsDbaas() {
		return j.syncDbaasService(ctx, p, es)
	}
	// proxmox: sync the project pool's VMs, disks, templates, networks and security groups.
	if es.IsProxmox() {
		return j.syncProxmoxService(ctx, p, es)
	}
	if es.IsTrueNAS() {
		return j.syncTrueNASService(ctx, p, es)
	}
	if es.IsPowerDNS() {
		return j.syncPowerDNSService(ctx, p, es)
	}
	if es.IsSandbox() {
		n, err := j.syncSandboxService(ctx, p, es)
		// A DISABLED provider's failing read is reported by the minutely read, once per run (RunSandboxState).
		if err != nil && !es.IsDisabled() {
			j.log.Error("syncjob: reconcile sandboxes", "project", p.ID, "serviceId", es.ID, "err", err)
		}
		return n
	}
	// No other provider kinds exist.
	return 0
}

// syncCephService reconciles the project's ceph-s3 buckets (the only synced type for a ceph provider): an
// admin-keyed client lists the buckets OWNED BY this project's RGW user (admin-ops `uid` filter) WITH
// stats, so the BUCKET cache carries the {objectCount, sizeInBytes, sizeInGb} the existing "bucket"
// pricing rules rate. That uid filter IS the leak-guard: it returns only this project's buckets, even
// though the RGW bucket namespace is global.
func (j *Job) syncCephService(ctx context.Context, p *project.Project, es *externalservice.ExternalService) int {
	region := es.CephRegion()
	// Honour the provider's Services-tab toggle. Its key is not always the signing region.
	if !es.ObjectStoreEnabled() {
		return 0
	}
	cc, err := j.cephClientFor(ctx, es, region, p.ID)
	if err != nil {
		j.log.Error("syncjob: build ceph client", "project", p.ID, "serviceId", es.ID, "region", region, "err", err)
		return 0
	}
	st, err := providers.Reconcile(ctx, providers.NewBucketProvider(cc, region, p.ID), j.cloud, es.ID, j.now())
	if err != nil {
		j.log.Error("syncjob: reconcile ceph buckets", "project", p.ID, "serviceId", es.ID, "region", region, "err", err)
	}
	return st.Created + st.Updated
}

// syncTrueNASService reconciles the project's file shares and their usage off the NAS.
func (j *Job) syncTrueNASService(ctx context.Context, p *project.Project, es *externalservice.ExternalService) int {
	region := es.CephRegion()
	if !es.ServiceEnabledInRegion("shares", region) {
		return 0
	}
	// A project bound to duplicate NAS parents has no single export owner.
	// Refuse before even caching duplicate SHARE rows (which would double bill).
	var nas []*externalservice.ExternalService
	for _, id := range p.ServiceIDs() {
		other, err := j.services.Get(ctx, id)
		if errors.Is(err, externalservice.ErrNotFound) {
			continue
		}
		if err != nil {
			j.log.Error("syncjob: resolve share owner", "project", p.ID, "serviceId", id, "err", err)
			return 0
		}
		if other.IsTrueNAS() {
			nas = append(nas, other)
		}
	}
	if err := externalservice.ValidateTrueNASOwner(es, nas); err != nil {
		j.log.Error("syncjob: conflicting share owners; exports unchanged", "project", p.ID, "serviceId", es.ID, "err", err)
		return 0
	}
	ts, err := es.TrueNASService()
	if err != nil {
		j.log.Error("syncjob: build truenas client", "project", p.ID, "serviceId", es.ID, "err", err)
		return 0
	}
	defer ts.C.Close()
	st, err := providers.Reconcile(ctx, ts.ShareSyncProvider(region, p.ID), j.cloud, es.ID, j.now())
	if err != nil {
		j.log.Error("syncjob: reconcile shares", "project", p.ID, "serviceId", es.ID, "err", err)
	}
	if j.shareAccess != nil && !inventoryFailed(ctx, "", p.ID) {
		if err := j.shareAccess(ctx, p.ID); err != nil {
			j.log.Error("syncjob: reconcile share access", "project", p.ID, "serviceId", es.ID, "err", err)
		}
	}
	return st.Created + st.Updated
}

// syncPowerDNSService reconciles the project's DNS zones, by the account field on the server.
func (j *Job) syncPowerDNSService(ctx context.Context, p *project.Project, es *externalservice.ExternalService) int {
	region := es.CephRegion()
	if !es.ServiceEnabledInRegion("dns", region) {
		return 0
	}
	ds, err := es.PowerDNSService()
	if err != nil {
		j.log.Error("syncjob: build powerdns client", "project", p.ID, "serviceId", es.ID, "err", err)
		return 0
	}
	st, err := providers.Reconcile(ctx, ds.ZoneSyncProvider(region, p.ID), j.cloud, es.ID, j.now())
	if err != nil {
		j.log.Error("syncjob: reconcile zones", "project", p.ID, "serviceId", es.ID, "err", err)
	}
	return st.Created + st.Updated
}

// syncProxmoxService reconciles the project's SERVER, VOLUME, IMAGE, NETWORK, SECURITY_GROUP and
// FLOATING_IP resources off the PVE cluster and the public-IP allocations. The project-pool filter is the leak-guard: only this project's pool members are
// listed, and Reconcile's delete-of-vanished scan is ProjectScoped.
func (j *Job) syncProxmoxService(ctx context.Context, p *project.Project, es *externalservice.ExternalService) int {
	region := es.PVERegion()
	if !syncsProxmox(es) {
		return 0
	}
	ps, err := j.pveFor(es)
	if err != nil {
		j.log.Error("syncjob: build pve client", "project", p.ID, "serviceId", es.ID, "region", region, "err", err)
		return 0
	}
	if !j.answers(ctx, ps, es) {
		return 0
	}
	count := 0
	now := j.now()
	// Before the lists: what a create that never finished left is destroyed on the word of its own mark, not of an
	// absence, so it needs no proved inventory, and the lists below no longer see it.
	j.removeStaleBuilds(ctx, ps, p, es)
	serverProvider := ps.ServerSyncProvider(region, p.ID, es.PVEGPUAliasOf)
	groupProvider := ps.SecurityGroupSyncProvider(region, p.ID)
	provs := []providers.Provider{
		serverProvider,
		ps.VolumeSyncProvider(region, p.ID, es.PVEVolumeProfileFunc()),
		ps.ImageSyncProvider(region, p.ID),
		ps.NetworkSyncProvider(region, p.ID),
		groupProvider,
		j.floatingIPProvider(region, p.ID, es.ID),
	}
	if j.csiVolumes != nil {
		provs = append(provs, j.csiVolumes(region, p.ID, es))
	}
	// The proof is one project's (pve.vmInventory: its pool, its VMs), so a failure stops this project's types that
	// follow and its isolation and cleanup below, and no other project's: each proves its own inventory before any
	// write. Asking for the provider here stopped every project synced after the failed one, at every run.
	for _, prov := range provs {
		if inventoryFailed(ctx, "", p.ID) {
			break
		}
		st, err := providers.Reconcile(ctx, prov, j.cloud, es.ID, now)
		if err != nil {
			var untrusted *cloud.InventoryUntrustedError
			if errors.As(err, &untrusted) {
				markInventoryFailure(ctx, es.ID, p.ID)
				j.log.Warn("syncjob: provider visibility unverified; cached inventory preserved, the error names the cause (docs/vm-inventory-safety.md)", "project", p.ID, "serviceId", es.ID, "region", region, "type", prov.Type(), "err", err)
			} else {
				j.log.Error("syncjob: reconcile pve", "project", p.ID, "serviceId", es.ID, "region", region, "type", prov.Type(), "err", err)
			}
		}
		count += st.Created + st.Updated
	}
	for _, vm := range serverProvider.Skipped() {
		if vm.Reason == pve.SkipUnmanaged {
			j.log.Warn("syncjob: a VM in the project pool has no proxcloud tag and no row: not a server, not billed; tag it to adopt it or move it out of the pool",
				"project", p.ID, "serviceId", es.ID, "vmid", vm.VMID, "name", vm.Name, "node", vm.Node)
		} else {
			j.log.Info("syncjob: a server is still being built, no row yet", "project", p.ID, "serviceId", es.ID, "vmid", vm.VMID, "name", vm.Name, "node", vm.Node)
		}
	}
	if inventoryFailed(ctx, "", p.ID) {
		return count // do not rewrite isolation or run cleanup from an untrusted read
	}
	if err := serverProvider.ReconcileVerifiedProtection(ctx); err != nil {
		j.log.Warn("syncjob: verified protection reconcile", "project", p.ID, "serviceId", es.ID, "err", err)
		var untrusted *cloud.InventoryUntrustedError
		if errors.As(err, &untrusted) {
			markInventoryFailure(ctx, es.ID, p.ID)
			return count
		}
	}
	j.reconcileIsolation(ctx, ps, p, es)
	// Rules that allow the members of a group: each such group's set holds its members again (pve/memberset.go).
	if err := ps.ReconcileMemberSets(ctx, p.ID, groupProvider.NamesMembers()); err != nil {
		j.log.Warn("syncjob: security group members, no set was changed from an incomplete read; retrying on the next sync", "project", p.ID, "serviceId", es.ID, "err", err)
	}
	// Servers asked to filter their outbound traffic: each one that does not read so is written back (rule A9).
	if err := project.ReconcileServerEgress(ctx, j.cloud.DB(), j.audit, ps, es.ID, p.ID, now); err != nil {
		j.log.Warn("syncjob: outbound filters of servers, retrying on the next sync", "project", p.ID, "serviceId", es.ID, "err", err)
	}
	if err := ps.ShowGraphicalDisplay(ctx, p.ID); err != nil {
		j.log.Warn("syncjob: graphical display, retrying on the next sync", "project", p.ID, "serviceId", es.ID, "err", err)
	}
	if _, err := ps.RemoveBlankVMs(ctx, p.ID); err != nil {
		j.log.Warn("syncjob: remove blank VMs, retrying on the next sync", "project", p.ID, "serviceId", es.ID, "err", err)
	}
	return count
}

// sweptReleaseTimeout bounds freeing a destroyed build's addresses, which runs past the end of the sync's context.
const sweptReleaseTimeout = 30 * time.Second

// removeStaleBuilds destroys the VMs a create left unfinished in the project's pool (pve.RemoveStaleBuilds) and frees
// the address each held right after its destroy: such a VM never had a row, so nothing else frees its allocation (the
// orphan pass flags it every minute and skips the project's floating IPs). The release does not end with the sync's
// context (the project bound, the run limit, a shutdown), since the VM is already gone, and takes only this project's
// allocations of that vmid made before the destroy: the vmid may be a new create's by then. Its seed has no row
// either and goes with the seed sweep.
func (j *Job) removeStaleBuilds(ctx context.Context, ps *pve.Service, p *project.Project, es *externalservice.ExternalService) {
	err := ps.RemoveStaleBuilds(ctx, p.ID, func(vmid int, destroyBegan time.Time) {
		id := strconv.Itoa(vmid)
		if j.ipInventory != nil {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sweptReleaseTimeout)
			err := j.ipInventory.ReleaseServerBefore(rctx, es.ID, p.ID, id, destroyBegan)
			cancel()
			if err != nil {
				j.log.Error("syncjob: free the addresses of a removed unfinished server", "project", p.ID, "serviceId", es.ID, "vmid", vmid, "err", err)
			}
		}
		if j.audit != nil {
			now := j.now()
			ev := audit.SystemEvent()
			ev.Action = "CLOUD_RESOURCE_BUILD_REMOVED"
			ev.ProjectID = p.ID
			ev.ResourceType = cloud.TypeServer
			ev.ResourceID = id
			ev.Outcome = audit.OutcomeSuccess
			ev.ResourceMetadata = map[string]any{"serviceId": es.ID, "reason": "the create never finished"}
			ev.Timestamp = &now
			j.audit.LogAsync(ev)
		}
	})
	if err != nil {
		j.log.Warn("syncjob: remove unfinished servers, retrying on the next sync", "project", p.ID, "serviceId", es.ID, "err", err)
	}
}

// reconcileProviderIsolation writes the isolation DROPs of a provider that carries a managed-services installation,
// project or not: a provider with no project had none until its first tenant network, so the managed-services preflight
// could not pass on a cluster where another portal already has tenant networks. Only that preflight needs the write, so
// every other provider is left as before: no lock, no PVE request, no log line. Same lock as the per-project reconcile;
// a busy lock waits for the next cycle. From the lookup on, every way out without a write leaves a log line: the
// preflight sends the operator to this sync. A disabled provider never gets here (detectProxmoxCapabilities skips
// it), and the preflight's isolation row says so (platformlife.Preflight.ProviderDisabled).
func (j *Job) reconcileProviderIsolation(ctx context.Context, ps *pve.Service, es *externalservice.ExternalService) {
	netCfg := es.PVENetworkConfig()
	if j.installedOn == nil || j.sdnLock == nil || netCfg.CIDRPool == "" {
		return
	}
	if has, err := j.installedOn(ctx, es.ID); err != nil {
		j.log.Warn("syncjob: provider isolation: read the managed-services installation, retried on the next sync", "serviceId", es.ID, "err", err)
		return
	} else if !has {
		return
	}
	unlock, ok, err := j.lockSDN(ctx)
	if err != nil {
		j.log.Warn("syncjob: provider isolation: sdn lock, retried on the next sync", "serviceId", es.ID, "err", err)
		return
	}
	if !ok {
		j.log.Info("syncjob: provider isolation: the sdn lock is busy, skipped until the next sync", "serviceId", es.ID)
		return
	}
	defer unlock()
	if err := ps.ReconcileProviderIsolation(ctx, netCfg.CIDRPool, netCfg.BlockedCIDRs, netCfg.SandboxCIDRs, es.PVESandboxEndpoints()...); err != nil {
		j.log.Log(ctx, providerIsolationLevel(err), "syncjob: reconcile provider isolation", "serviceId", es.ID, "err", err)
	}
}

// providerIsolationLevel: a refusal (pve.ErrIsolationRefused) comes back on every cycle until someone changes the
// config or the cluster, and the per-project path keeps working meanwhile, so it is a warning; a failed call is an error.
func providerIsolationLevel(err error) slog.Level {
	if errors.Is(err, pve.ErrIsolationRefused) {
		return slog.LevelWarn
	}
	return slog.LevelError
}

// reconcileIsolation brings the project's firewall rules to the current rule set: a project made
// before a rule change gets it here instead of at its next network change, and a rule deleted by
// hand comes back. A busy lock skips this project until the next cycle.
// ponytail: one short lock per project per cycle, so a network create can hit the usual "retry in a
// moment" 409 during a sync. Take it only on detected drift if that ever shows up on a big cluster.
func (j *Job) reconcileIsolation(ctx context.Context, ps *pve.Service, p *project.Project, es *externalservice.ExternalService) {
	netCfg := es.PVENetworkConfig()
	if j.sdnLock == nil || netCfg.CIDRPool == "" {
		return
	}
	unlock, ok, err := j.lockSDN(ctx)
	if err != nil || !ok {
		return
	}
	defer unlock()
	rows, err := j.cloud.FindByServiceProjectAndType(ctx, es.ID, p.ID, cloud.TypeNetwork)
	if err != nil {
		j.log.Error("syncjob: read verified isolation inventory", "project", p.ID, "serviceId", es.ID, "err", err)
		return
	}
	var cidrs []string
	for i := range rows {
		cidrs = append(cidrs, pve.NetworkCIDRs(&rows[i])...)
	}
	if err := ps.ReconcileIsolationInventory(ctx, p.ID, netCfg.CIDRPool, netCfg.BlockedCIDRs, netCfg.SandboxCIDRs, cidrs, es.PVESandboxEndpoints()...); err != nil {
		j.log.Error("syncjob: reconcile isolation", "project", p.ID, "serviceId", es.ID, "err", err)
	}
}

// syncKamajiService reconciles the project's KUBERNETES_CLUSTER resources off the kamaji
// management cluster (Applications labelled with the project id, enriched from the TCP +
// MachineDeployments). The project-label filter is the leak-guard: only this project's
// clusters are listed, and Reconcile's delete-of-vanished scan is ProjectScoped.
func (j *Job) syncKamajiService(ctx context.Context, p *project.Project, es *externalservice.ExternalService) int {
	region := es.KamajiRegion()
	if !es.ServiceEnabledInRegion("kubernetes", region) {
		return 0
	}
	ks, err := j.kamajiFor(es)
	if err != nil {
		j.log.Error("syncjob: build kamaji client", "project", p.ID, "serviceId", es.ID, "region", region, "err", err)
		return 0
	}
	st, err := providers.Reconcile(ctx, ks.SyncProvider(region, p.ID), j.cloud, es.ID, j.now())
	if err != nil {
		j.log.Error("syncjob: reconcile kamaji clusters", "project", p.ID, "serviceId", es.ID, "region", region, "err", err)
	}
	return st.Created + st.Updated
}

// sweepKamajiOrphans runs each kamaji provider's service-level orphan sweep once per sync cycle:
// deleted clusters whose ArgoCD cascade has finished get their cloud credentials secret reaped
// and (when the project namespace empties out) the namespace GC'd. Service-level
// on purpose — it must also reap leftovers of projects whose proxcloud doc is already gone
// (scheduled deletion, teardown), which no per-project walk can visit.
func (j *Job) sweepKamajiOrphans(ctx context.Context) {
	services, err := j.services.ListByType(ctx, externalservice.TypeCloud)
	if err != nil {
		j.log.Error("syncjob: list services for kamaji sweep", "err", err)
		return
	}
	for i := range services {
		es := &services[i]
		if es.IsDisabled() || !es.IsKamaji() {
			continue
		}
		ks, err := j.kamajiFor(es)
		if err != nil {
			j.log.Error("syncjob: build kamaji service for sweep", "serviceId", es.ID, "err", err)
			continue
		}
		pending, err := ks.FinalizeAllOrphans(ctx)
		if err != nil {
			j.log.Warn("syncjob: kamaji orphan sweep", "serviceId", es.ID, "pending", pending, "err", err)
		}
	}
}

// syncDbaasService reconciles the project's DATABASE_CLUSTER resources off the DB cluster
// (Applications labelled with the project id, enriched with the LB Service's ingress IP). The
// project-label filter is the leak-guard, same as kamaji.
func (j *Job) syncDbaasService(ctx context.Context, p *project.Project, es *externalservice.ExternalService) int {
	region := es.DbaasRegion()
	if !es.ServiceEnabledInRegion("database", region) {
		return 0
	}
	ds, err := j.dbaasFor(es)
	if err != nil {
		j.log.Error("syncjob: build dbaas client", "project", p.ID, "serviceId", es.ID, "region", region, "err", err)
		return 0
	}
	st, err := providers.Reconcile(ctx, ds.SyncProvider(region, p.ID), j.cloud, es.ID, j.now())
	if err != nil {
		j.log.Error("syncjob: reconcile dbaas databases", "project", p.ID, "serviceId", es.ID, "region", region, "err", err)
	}
	// Autoscale tick rides the same cadence: VPA recommendation (brain) → bounded values patch
	// (hand) — declared size moves, so billing follows automatically. Disk leg only when the
	// provider carries a Prometheus metrics config (kubelet volume-stats fill ratios).
	var diskUsage dbaas.DiskUsageFunc
	if es.MetricsSource() == externalservice.MetricsSourcePrometheus {
		if prom, perr := metrics.NewPrometheus(es.PrometheusMetricsConfig()); perr == nil {
			diskUsage = func(ctx context.Context, ns string) (map[string]float64, error) {
				q := fmt.Sprintf(`max by (persistentvolumeclaim) (kubelet_volume_stats_used_bytes{namespace=%q} / kubelet_volume_stats_capacity_bytes{namespace=%q})`, ns, ns)
				return prom.InstantValues(ctx, q, "persistentvolumeclaim")
			}
		} else {
			j.log.Warn("syncjob: dbaas prometheus client", "serviceId", es.ID, "err", perr)
		}
	}
	if bumped, aerr := ds.AutoscaleTick(ctx, p.ID, diskUsage); aerr != nil {
		j.log.Warn("syncjob: dbaas autoscale tick", "project", p.ID, "serviceId", es.ID, "bumped", bumped, "err", aerr)
	}
	return st.Created + st.Updated
}

// sweepDbaasOrphans runs each dbaas provider's service-level orphan sweep once per sync cycle:
// deleted databases whose ArgoCD cascade has finished (LB Service gone) get their marker + auth
// secrets reaped and (when the project namespace empties out) the namespace GC'd.
func (j *Job) sweepDbaasOrphans(ctx context.Context) {
	services, err := j.services.ListByType(ctx, externalservice.TypeCloud)
	if err != nil {
		j.log.Error("syncjob: list services for dbaas sweep", "err", err)
		return
	}
	for i := range services {
		es := &services[i]
		if es.IsDisabled() || !es.IsDbaas() {
			continue
		}
		ds, err := j.dbaasFor(es)
		if err != nil {
			j.log.Error("syncjob: build dbaas service for sweep", "serviceId", es.ID, "err", err)
			continue
		}
		pending, err := ds.FinalizeAllOrphans(ctx)
		if err != nil {
			j.log.Warn("syncjob: dbaas orphan sweep", "serviceId", es.ID, "pending", pending, "err", err)
		}
	}
}
