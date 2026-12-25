package kamaji

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// K8sAPI is the management-cluster surface Service consumes — implemented by *kamajik8s.Client,
// fake-able in tests.
type K8sAPI interface {
	EnsureNamespace(ctx context.Context, name string, labels, annotations map[string]string) error
	GetNamespace(ctx context.Context, name string) (map[string]any, error)
	DeleteNamespace(ctx context.Context, name string) error
	ApplySecret(ctx context.Context, ns, name string, stringData map[string]string, labels, annotations map[string]string) error
	ApplyResourceSetSecret(ctx context.Context, ns, name string, stringData, labels map[string]string) error
	GetSecretData(ctx context.Context, ns, name string) (map[string][]byte, error)
	SecretAnnotations(ctx context.Context, ns, name string) (map[string]string, error)
	ListSecrets(ctx context.Context, ns, labelSelector string) ([]map[string]any, error)
	ListSecretsAllNamespaces(ctx context.Context, labelSelector string) ([]map[string]any, error)
	AnnotateSecret(ctx context.Context, ns, name string, annotations map[string]string) error
	DeleteSecret(ctx context.Context, ns, name string) error
	ApplyApplication(ctx context.Context, app map[string]any) error
	GetApplication(ctx context.Context, ns, name string) (map[string]any, error)
	ListApplications(ctx context.Context, ns, labelSelector string) ([]map[string]any, error)
	DeleteApplication(ctx context.Context, ns, name string) error
	GetTenantControlPlane(ctx context.Context, ns, name string) (map[string]any, error)
	ListTenantControlPlanes(ctx context.Context, ns, labelSelector string) ([]map[string]any, error)
	ListMachineDeployments(ctx context.Context, ns, labelSelector string) ([]map[string]any, error)
	ListCRs(ctx context.Context, group, version, plural, ns, labelSelector string) ([]map[string]any, error)
	ListCRsAllNamespaces(ctx context.Context, group, version, plural, labelSelector string) ([]map[string]any, error)
	DeleteCR(ctx context.Context, group, version, plural, ns, name string) error
	ListPersistentVolumes(ctx context.Context) ([]map[string]any, error)
}

// defaultFinalizeGrace: a cloud credentials secret younger than this is never treated as an orphan.
// This closes the create-race: CreateCluster applies the secret BEFORE the Application, so a
// concurrent finalize pass could otherwise see a fresh secret with no Application — the exact
// signature of a finished delete cascade — and destroy a cluster mid-create.
const defaultFinalizeGrace = 30 * time.Minute

// Service drives one kamaji provider (one management cluster). Built per external service via
// New (live) or NewWithAPI (tests).
type Service struct {
	api           K8sAPI
	cfg           Config
	serviceID     string
	finalizeGrace time.Duration
	onClusterGone func(ctx context.Context, computeServiceID, projectID, clusterID string) error
	onClusterLive func(ctx context.Context, computeServiceID, projectID, clusterID string) error
	// AppLock serializes the changes of one cluster's Application across API replicas (ShedLock.HoldWork), see lockApp, and
	// the turns of a provider's clusters (TakeChartTurn), whose work ends with the lock. Nil = no lock: tools and tests.
	AppLock func(ctx context.Context, name string, lease, wait time.Duration) (work context.Context, release func(), acquired bool, err error)
	// ProjectEnabled says, on a fresh read, whether a project is enabled. Only then does settleAutoscale start an
	// autoscaler again that a suspension paused (PauseAutoscalers). Nil: it never does.
	ProjectEnabled func(ctx context.Context, projectID string) (bool, error)
}

const (
	// appLockLease is the lease of a cluster's Application lock; its holder extends it while it works.
	appLockLease = 30 * time.Second
	// appLockWait is how long a change waits for another change of the same cluster.
	appLockWait = 30 * time.Second
)

// lockApp takes the lock of one cluster's Application: the read of the Application, what is decided from it, and the
// write or the deletes that follow are one step. Without it two changes that cross each write back what they read,
// and the later one undoes the other; and the later pass of the prune deletes a MachineDeployment that an edit between
// its read and its delete renders again. wait 0 does not wait for a lock that is held. Under a context of HoldApp for
// the same cluster it takes nothing: the lock is held already.
func (s *Service) lockApp(ctx context.Context, clusterID string, wait time.Duration) (release func(), acquired bool, err error) {
	name := s.appLockName(clusterID)
	if s.AppLock == nil || ctx.Value(heldApp{}) == name {
		return func() {}, true, nil
	}
	_, release, acquired, err = s.AppLock(ctx, name, appLockLease, wait)
	return release, acquired, err
}

func (s *Service) appLockName(clusterID string) string {
	return "k8s-app-" + s.serviceID + "-" + clusterID
}

// heldApp is the context key of the cluster lock HoldApp holds (its name).
type heldApp struct{}

// HoldApp takes the cluster's lock as a change does (waits appLockWait, then 409) and returns a context under which
// PatchClusterApp and the prune of that cluster do not take it again. For an action that writes before its change of
// the Application (a credential, a Secret, registry rows): taken before the first write, a busy cluster refuses the
// action with nothing written.
func (s *Service) HoldApp(ctx context.Context, clusterID string) (context.Context, func(), error) {
	release, acquired, err := s.lockApp(ctx, clusterID, appLockWait)
	if err != nil {
		return ctx, nil, err
	}
	if !acquired {
		return ctx, nil, errAppBusy()
	}
	return context.WithValue(ctx, heldApp{}, s.appLockName(clusterID)), release, nil
}

// errAppBusy is the answer of a change that waited appLockWait for another change of the same cluster.
func errAppBusy() error {
	return httpx.NewError(http.StatusConflict, http.StatusConflict, "Another change of this cluster is running. Try again in a moment.")
}

// OnClusterLive registers what the sweep runs on every live cluster it passes: bringing a cluster made by an older
// release onto the current grants. An error is logged and changes nothing else.
func (s *Service) OnClusterLive(f func(ctx context.Context, computeServiceID, projectID, clusterID string) error) {
	s.onClusterLive = f
}

// OnClusterGone registers what must outlive the delete cascade and run after it: revoking the
// cluster's PVE tokens and freeing its addresses. CAPMOX deletes the workers with that very token,
// so the delete path cannot do this itself. An error keeps the secret, so the next sweep retries.
func (s *Service) OnClusterGone(f func(ctx context.Context, computeServiceID, projectID, clusterID string) error) {
	s.onClusterGone = f
}

// ClusterSecrets is what a cluster runs under, written next to its Application and never into it.
type ClusterSecrets struct {
	// Cloud is the CAPMOX credential: url, token, secret.
	Cloud map[string]string
	// CSIManifest is the tenant-side proxmox-csi config, delivered by a ClusterResourceSet.
	CSIManifest string
	// CSIGateway is the data of the controller's Secret on the services cluster (CSIGatewaySecretName): its config
	// and the gateway's CA. Empty: no controller there.
	CSIGateway map[string]string
	// LBGateway is the data of the load balancer controller's Secret (LBGatewaySecretName): token and ca.crt. Empty: no
	// controller.
	LBGateway map[string]string
	// ComputeServiceID names the proxmox provider hosting the workers; the reaper needs it.
	ComputeServiceID string
}

// annotationComputeService records ClusterSecrets.ComputeServiceID on the cloud secret and on the marker.
const annotationComputeService = "proxcloud.io/compute-service"

// computeRecord is the Proxmox provider recorded at the cluster's create, "" when neither of its two Secrets names one. One
// of them is enough: losing the other must not send the cluster to whatever provider is named by now. Each is read by its
// name, because a list of the namespace's Secrets can be longer than the client reads.
func (s *Service) computeRecord(ctx context.Context, ns, clusterID string) (string, error) {
	recorded := ""
	for _, name := range []string{CloudSecretName(clusterID), MarkerSecretName(clusterID)} {
		annotations, err := s.api.SecretAnnotations(ctx, ns, name)
		if err != nil {
			return "", err
		}
		at := annotations[annotationComputeService]
		if at != "" && recorded != "" && at != recorded {
			return "", httpx.NewError(http.StatusConflict, http.StatusConflict,
				"The two records of the cluster's Proxmox provider do not agree, so nothing was changed. Contact the operator.").
				WithCause(fmt.Errorf("kamaji: cluster %s: secret %s names %s, secret %s names %s", clusterID, CloudSecretName(clusterID), recorded, name, at))
		}
		if at != "" {
			recorded = at
		}
	}
	return recorded, nil
}

// New builds a live Service from the provider config.
func New(cfg Config, serviceID string) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	kc, err := kamajik8s.New(cfg.Kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("kamaji: management kubeconfig: %w", err)
	}
	return &Service{api: kc, cfg: cfg, serviceID: serviceID, finalizeGrace: defaultFinalizeGrace}, nil
}

// NewWithAPI builds a Service over a fake API (tests).
func NewWithAPI(api K8sAPI, cfg Config, serviceID string) *Service {
	return &Service{api: api, cfg: cfg, serviceID: serviceID, finalizeGrace: defaultFinalizeGrace}
}

// Config exposes the provider config (read-only use: version catalog, chart pin).
func (s *Service) Config() Config { return s.cfg }

// ServiceID is the id of the Kubernetes provider this Service drives.
func (s *Service) ServiceID() string { return s.serviceID }

// EnsureProjectNamespace creates/labels the project's namespace on the management cluster —
// the kamaji bootstrap leg (BootstrapKamajiOnto). With a NamespacePlacement it also pins the namespace's pods (the
// tenant control planes) to the kamaji node group.
func (s *Service) EnsureProjectNamespace(ctx context.Context, projectID string) error {
	labels := map[string]string{
		LabelProject:   projectID,
		LabelService:   s.serviceID,
		LabelManagedBy: ManagedByValue,
	}
	annotations := s.cfg.NamespacePlacement.Annotations()
	if annotations != nil {
		labels[kamajik8s.LabelPlatformRole] = "kamaji"
	}
	return s.api.EnsureNamespace(ctx, NamespaceFor(projectID), labels, annotations)
}

// CreateCluster provisions one cluster: cloud credentials secret (mgmt-side only) + Application
// CR. Returns the initial cached data payload (status PENDING until the first sync reads real
// health).
func (s *Service) CreateCluster(ctx context.Context, spec ClusterSpec, sec ClusterSecrets) (map[string]any, error) {
	if err := spec.ValidateCreate(s.cfg.Defaults); err != nil {
		return nil, err
	}
	if err := ValidateCreateAddons(s.cfg.ChartVersion, spec.Addons); err != nil {
		return nil, err
	}
	if err := ValidateGatewayFabricKubernetes(spec.Version, spec.Addons); err != nil {
		return nil, err
	}
	ns := NamespaceFor(spec.ProjectID)
	if err := s.EnsureProjectNamespace(ctx, spec.ProjectID); err != nil {
		return nil, fmt.Errorf("kamaji: ensure namespace: %w", err)
	}
	labels := map[string]string{LabelProject: spec.ProjectID, LabelService: s.serviceID, LabelManagedBy: ManagedByValue}
	if err := s.api.ApplySecret(ctx, ns, CloudSecretName(spec.ID), sec.Cloud, labels,
		map[string]string{annotationComputeService: sec.ComputeServiceID}); err != nil {
		return nil, fmt.Errorf("kamaji: apply cloud credentials secret: %w", err)
	}
	if sec.CSIManifest != "" {
		if err := s.api.ApplyResourceSetSecret(ctx, ns, CSISecretName(spec.ID),
			map[string]string{"csi.yaml": sec.CSIManifest}, labels); err != nil {
			return nil, fmt.Errorf("kamaji: apply csi secret: %w", err)
		}
	}
	if len(sec.CSIGateway) > 0 {
		if err := s.api.ApplySecret(ctx, ns, CSIGatewaySecretName(spec.ID), sec.CSIGateway, labels, nil); err != nil {
			return nil, fmt.Errorf("kamaji: apply csi gateway secret: %w", err)
		}
	}
	if len(sec.LBGateway) > 0 {
		if err := s.api.ApplySecret(ctx, ns, LBGatewaySecretName(spec.ID), sec.LBGateway, labels, nil); err != nil {
			return nil, fmt.Errorf("kamaji: apply load balancer gateway secret: %w", err)
		}
	}
	if err := s.api.ApplySecret(ctx, ns, MarkerSecretName(spec.ID), nil, labels,
		map[string]string{annotationComputeService: sec.ComputeServiceID}); err != nil {
		return nil, fmt.Errorf("kamaji: apply marker secret: %w", err)
	}
	values := BuildValues(s.cfg, spec)
	app := BuildApplication(s.cfg, spec, s.serviceID, s.cfg.ChartVersion, values)
	if err := s.api.ApplyApplication(ctx, app); err != nil {
		return nil, fmt.Errorf("kamaji: apply application: %w", err)
	}
	return clusterData(app, nil, nil), nil
}

// RecordCluster writes the marker before a create takes anything, so whatever it takes can be released by the sweep
// even if the create dies halfway. CreateCluster writes the same marker again.
func (s *Service) RecordCluster(ctx context.Context, projectID, clusterID, computeServiceID string) error {
	if err := s.EnsureProjectNamespace(ctx, projectID); err != nil {
		return fmt.Errorf("kamaji: ensure namespace: %w", err)
	}
	labels := map[string]string{LabelProject: projectID, LabelService: s.serviceID, LabelManagedBy: ManagedByValue}
	if err := s.api.ApplySecret(ctx, NamespaceFor(projectID), MarkerSecretName(clusterID), nil, labels,
		map[string]string{annotationComputeService: computeServiceID}); err != nil {
		return fmt.Errorf("kamaji: apply marker secret: %w", err)
	}
	return nil
}

// AbandonCluster undoes a create that failed: it releases what the cluster took now, then its secrets. Any error leaves
// the marker, and the sweep retries after the grace window.
func (s *Service) AbandonCluster(ctx context.Context, projectID, clusterID, computeServiceID string) error {
	if s.onClusterGone != nil {
		if err := s.onClusterGone(ctx, computeServiceID, projectID, clusterID); err != nil {
			return err
		}
	}
	ns := NamespaceFor(projectID)
	for _, name := range []string{CSISecretName(clusterID), CSIGatewaySecretName(clusterID), LBGatewaySecretName(clusterID), CloudSecretName(clusterID), MarkerSecretName(clusterID)} {
		if err := s.api.DeleteSecret(ctx, ns, name); err != nil {
			return err
		}
	}
	return nil
}

// DeleteCluster removes the cluster: Application delete only (the resources-finalizer cascades
// the rendered chart). The cloud credentials secret deliberately STAYS — the infrastructure
// provider authenticates with it to delete the worker VMs during the cascade, so removing it here
// would strand those cloud resources with stuck finalizers. FinalizeCluster (the release job the delete
// queues) or, as the backstop, the sync's sweep reaps the secret and GCs the namespace once the cascade has finished.
// Idempotent (absent objects are success). Ownership-guarded: an Application without the
// managed-by marker is NOT ours (a pre-proxcloud cluster or foreign app that happens to share the
// name) — refuse rather than cascade-delete it.
func (s *Service) DeleteCluster(ctx context.Context, projectID, clusterID string) error {
	app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, clusterID)
	if err != nil {
		return err
	}
	if app != nil {
		if !managedBy(app) {
			return fmt.Errorf("kamaji: cluster %s is not managed by proxcloud — refusing to delete", clusterID)
		}
		if err := s.api.DeleteApplication(ctx, s.cfg.ArgoNamespace, clusterID); err != nil {
			return fmt.Errorf("kamaji: delete application: %w", err)
		}
	}
	return nil
}

// FinalizeOrphans completes asynchronous cluster deletions for ONE project (teardown + tests);
// the periodic reaper is FinalizeAllOrphans. Returns how many secrets still await the cascade.
func (s *Service) FinalizeOrphans(ctx context.Context, projectID string) (int, error) {
	ns := NamespaceFor(projectID)
	sel := LabelProject + "=" + projectID + "," + LabelManagedBy + "=" + ManagedByValue
	secrets, err := s.api.ListSecrets(ctx, ns, sel)
	if err != nil {
		return 0, err
	}
	pending, _, err := s.finalizeNamespace(ctx, ns, projectID, secrets, "")
	return pending, err
}

// FinalizeCluster finishes ONE cluster whose delete was accepted (the release job, project.KamajiReleaseRunner): the
// sweep's checks and release for that cluster alone, without the creation grace. The grace guards a create that has
// not applied its Application yet; a delete is accepted only for a cluster whose Application was applied, so here an
// absent Application means the cascade is over. done: nothing of the cluster is left to release (now, or because the
// sweep was first). Not done with no error: the cascade is still running. An error (the management cluster does not
// answer, the release failed) releases nothing further and is safe to retry.
func (s *Service) FinalizeCluster(ctx context.Context, projectID, clusterID string) (done bool, err error) {
	ns := NamespaceFor(projectID)
	secrets, err := s.api.ListSecrets(ctx, ns, LabelProject+"="+projectID+","+LabelManagedBy+"="+ManagedByValue)
	if err != nil {
		return false, err
	}
	held := false
	for _, sec := range secrets {
		name := digStr(sec, "metadata", "name")
		held = held || name == MarkerSecretName(clusterID) || name == CloudSecretName(clusterID)
	}
	if !held {
		return true, nil
	}
	_, reaped, err := s.finalizeNamespace(ctx, ns, projectID, secrets, clusterID)
	return reaped > 0, err
}

// FinalizeAllOrphans is the service-level orphan sweep, run once per sync cycle: it scans EVERY
// managed cloud credentials secret of this provider across all namespaces — so leftovers of
// projects whose proxcloud doc is already gone (scheduled deletion, teardown) are still reaped —
// deletes finished-cascade secrets and GCs emptied project namespaces. Returns the number of
// secrets still awaiting their cascade.
func (s *Service) FinalizeAllOrphans(ctx context.Context) (int, error) {
	sel := LabelService + "=" + s.serviceID + "," + LabelManagedBy + "=" + ManagedByValue
	secrets, err := s.api.ListSecretsAllNamespaces(ctx, sel)
	if err != nil {
		return 0, err
	}
	byNS := map[string][]map[string]any{}
	for _, sec := range secrets {
		if ns := digStr(sec, "metadata", "namespace"); ns != "" {
			byNS[ns] = append(byNS[ns], sec)
		}
	}
	pending := 0
	var errs []error
	for ns, secs := range byNS {
		projectID := digStr(secs[0], "metadata", "labels", LabelProject)
		p, _, err := s.finalizeNamespace(ctx, ns, projectID, secs, "")
		pending += p
		if err != nil {
			errs = append(errs, err)
		}
	}
	return pending, errors.Join(errs...)
}

// finalizeNamespace reaps finished-cascade cluster secrets in one namespace. A secret is an
// orphan only when ALL of: it is older than the finalize grace window (create-race guard — the
// secret is applied before the Application), a point-in-time GetApplication finds no
// Application (never a stale list), and the TCP + MachineDeployments are gone (the cascade
// authenticates with this secret; reaping early would strand cloud resources). The namespace is
// GC'd only on a pass that actually reaped something and verified nothing lives there anymore —
// an idle project's bootstrap namespace is never touched.
//
// only, when set, is FinalizeCluster's cluster: it skips the grace window, and every other cluster of the namespace is
// left to the sweep and counted as pending, which keeps the namespace.
func (s *Service) finalizeNamespace(ctx context.Context, ns, projectID string, secrets []map[string]any, only string) (pending, reaped int, err error) {
	var errs []error
	marked := map[string]bool{}
	for _, sec := range secrets {
		if cid, ok := strings.CutSuffix(digStr(sec, "metadata", "name"), markerSuffix); ok {
			marked[cid] = true
		}
	}
	for _, sec := range secrets {
		name := digStr(sec, "metadata", "name")
		cid, isMarker := strings.CutSuffix(name, markerSuffix)
		if !isMarker {
			// A cluster from before the marker still has its cloud secret until the cascade collects it.
			var isCloud bool
			if cid, isCloud = strings.CutSuffix(name, cloudSecretSuffix); !isCloud || marked[cid] {
				continue
			}
		}
		if only != "" && cid != only {
			pending++
			continue
		}
		if created, err := time.Parse(time.RFC3339, digStr(sec, "metadata", "creationTimestamp")); err == nil && only == "" {
			if time.Since(created) < s.finalizeGrace {
				// Possibly mid-create — the Application may not be applied yet. Counts as
				// pending: teardown reads pending as "the cascade may still need the tenant".
				pending++
				continue
			}
		}
		app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, cid)
		if err != nil {
			return pending, reaped, err
		}
		if app != nil {
			if dig(app, "metadata", "deletionTimestamp") != nil {
				pending++ // delete cascade in flight
			} else if compute := digStr(sec, "metadata", "annotations", annotationComputeService); s.onClusterLive != nil && compute != "" {
				if err := s.onClusterLive(ctx, compute, projectID, cid); err != nil {
					slog.Warn("kamaji: live cluster hook", "cluster", cid, "err", err) // the sweep and teardown go on
				}
			}
			continue // cluster alive (or deleting) — its secret is in use
		}
		tcp, err := s.findTCP(ctx, ns, cid)
		if err != nil {
			return pending, reaped, err
		}
		mds, err := s.api.ListMachineDeployments(ctx, ns, "cluster.x-k8s.io/cluster-name="+cid)
		if err != nil {
			return pending, reaped, err
		}
		if tcp != nil || len(mds) > 0 {
			pending++
			continue
		}
		// A Machine outlives its MachineDeployment while CAPMOX deletes the VM, with the token the release revokes.
		machines, err := s.api.ListCRs(ctx, capiGroup, capiVersion, "machines", ns, labelClusterName+"="+cid)
		var ae *kamajik8s.APIError
		if errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusNotFound) {
			// The ClusterRole of an older install (readProgress): the release's own look at the pool decides.
			machines, err = nil, nil
		}
		if err != nil {
			return pending, reaped, err
		}
		if len(machines) > 0 {
			pending++
			continue
		}
		if s.onClusterGone != nil {
			if err := s.onClusterGone(ctx, digStr(sec, "metadata", "annotations", annotationComputeService), projectID, cid); err != nil {
				errs = append(errs, fmt.Errorf("cluster %s: release infrastructure: %w", cid, err))
				pending++
				continue
			}
		}
		if err := s.api.DeleteSecret(ctx, ns, CSISecretName(cid)); err != nil {
			errs = append(errs, fmt.Errorf("cluster %s: delete csi secret: %w", cid, err))
			pending++
			continue
		}
		if err := s.api.DeleteSecret(ctx, ns, CSIGatewaySecretName(cid)); err != nil {
			errs = append(errs, fmt.Errorf("cluster %s: delete csi gateway secret: %w", cid, err))
			pending++
			continue
		}
		if err := s.api.DeleteSecret(ctx, ns, LBGatewaySecretName(cid)); err != nil {
			errs = append(errs, fmt.Errorf("cluster %s: delete load balancer gateway secret: %w", cid, err))
			pending++
			continue
		}
		if err := s.api.DeleteSecret(ctx, ns, CloudSecretName(cid)); err != nil {
			errs = append(errs, fmt.Errorf("cluster %s: delete cloud secret: %w", cid, err))
			pending++
			continue
		}
		if err := s.api.DeleteSecret(ctx, ns, MarkerSecretName(cid)); err != nil {
			errs = append(errs, fmt.Errorf("cluster %s: delete marker secret: %w", cid, err))
			pending++
			continue
		}
		reaped++
	}
	if reaped > 0 && pending == 0 {
		// Fresh look (never the caller's snapshot): any Application for this project means the
		// namespace is still in use.
		apps, err := s.api.ListApplications(ctx, s.cfg.ArgoNamespace,
			LabelProject+"="+projectID+","+LabelManagedBy+"="+ManagedByValue)
		if err != nil {
			errs = append(errs, err)
		} else if len(apps) == 0 {
			// The release above may have taken minutes (disks, a dataset): a create that wrote its marker meanwhile,
			// with no Application yet, is not in the caller's snapshot either.
			now, err := s.api.ListSecrets(ctx, ns, LabelProject+"="+projectID+","+LabelManagedBy+"="+ManagedByValue)
			if err != nil {
				errs = append(errs, err)
			} else if !slices.ContainsFunc(now, func(sec map[string]any) bool {
				name := digStr(sec, "metadata", "name")
				return strings.HasSuffix(name, markerSuffix) || strings.HasSuffix(name, cloudSecretSuffix)
			}) {
				if err := s.gcNamespace(ctx, ns); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return pending, reaped, errors.Join(errs...)
}

// RemoveProjectNamespace deletes the namespace of a project being torn down, which its bootstrap made whether or not it
// ever held any clusters. finalizeNamespace leaves that one alone on purpose, since a live project keeps it. The caller has
// seen FinalizeOrphans report nothing pending. An Application still there keeps the namespace.
func (s *Service) RemoveProjectNamespace(ctx context.Context, projectID string) error {
	apps, err := s.api.ListApplications(ctx, s.cfg.ArgoNamespace, LabelProject+"="+projectID+","+LabelManagedBy+"="+ManagedByValue)
	if err != nil || len(apps) > 0 {
		return err
	}
	return s.gcNamespace(ctx, NamespaceFor(projectID))
}

// gcNamespace deletes the project namespace once it demonstrably holds no cluster remnants —
// and only if proxcloud created it (ownership label on the namespace).
func (s *Service) gcNamespace(ctx context.Context, ns string) error {
	nsObj, err := s.api.GetNamespace(ctx, ns)
	if err != nil || nsObj == nil {
		return err
	}
	if !managedBy(nsObj) {
		return nil
	}
	tcps, err := s.api.ListTenantControlPlanes(ctx, ns, "")
	if err != nil {
		return err
	}
	mds, err := s.api.ListMachineDeployments(ctx, ns, "")
	if err != nil {
		return err
	}
	if len(tcps) > 0 || len(mds) > 0 {
		return nil
	}
	return s.api.DeleteNamespace(ctx, ns)
}

// ErrKubeconfigNotReady means the control plane or its generated Secret is absent.
var ErrKubeconfigNotReady = errors.New("kamaji: admin kubeconfig not ready")

func missingKubeconfigObject(clusterID, object string) error {
	return fmt.Errorf("%w: cluster %s: missing %s", ErrKubeconfigNotReady, clusterID, object)
}

// AdminKubeconfig fetches the cluster's admin kubeconfig from the Kamaji-generated secret —
// read-on-demand, streamed to the caller, NEVER stored in proxcloud (plan D5).
func (s *Service) AdminKubeconfig(ctx context.Context, projectID, clusterID string) ([]byte, error) {
	ns := NamespaceFor(projectID)
	tcp, err := s.findTCP(ctx, ns, clusterID)
	if err != nil {
		return nil, err
	}
	if tcp == nil {
		return nil, missingKubeconfigObject(clusterID, "control plane")
	}
	data, err := s.api.GetSecretData(ctx, ns, adminKubeconfigSecret(tcp, clusterID))
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, missingKubeconfigObject(clusterID, "secret")
	}
	// The secret holds the kubeconfig under "admin.conf" (kamaji convention); fall back to the
	// single value if the key differs across kamaji versions.
	fqdn := s.cfg.Defaults.ClusterFQDN(clusterID)
	if b, ok := data["admin.conf"]; ok {
		return publicKubeconfig(b, fqdn), nil
	}
	for _, b := range data {
		return publicKubeconfig(b, fqdn), nil
	}
	return nil, fmt.Errorf("kamaji: cluster %s: admin kubeconfig secret is empty", clusterID)
}

// publicKubeconfig rewrites every cluster server in the DOWNLOADED kubeconfig onto the
// cluster's public FQDN (the external-dns name of the API-server LoadBalancer). The Kamaji
// secret's own kubeconfig points at the LB address on the management network — nodes and
// in-cluster components keep using that; the customer operates from outside, over the DNS name
// the apiserver cert already carries as a SAN (BuildValues certSANs). The port is preserved.
// No DNS zone configured, or anything unparseable → the original bytes, unchanged.
func publicKubeconfig(kc []byte, fqdn string) []byte {
	if fqdn == "" {
		return kc
	}
	var doc map[string]any
	if err := yaml.Unmarshal(kc, &doc); err != nil {
		return kc
	}
	clusters, _ := doc["clusters"].([]any)
	changed := false
	for _, raw := range clusters {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		cl, ok := entry["cluster"].(map[string]any)
		if !ok {
			continue
		}
		server, _ := cl["server"].(string)
		u, err := url.Parse(server)
		if err != nil || u.Host == "" {
			continue
		}
		port := u.Port()
		if port == "" {
			port = "6443"
		}
		u.Host = net.JoinHostPort(fqdn, port)
		cl["server"] = u.String()
		changed = true
	}
	if !changed {
		return kc
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return kc
	}
	return out
}

// RotateKubeconfig triggers a Kamaji certificate rotation for the cluster's admin kubeconfig:
// annotating the secret with `certs.kamaji.clastix.io/rotate` makes the CertificateLifecycle
// controller regenerate it and roll the control plane
// (https://kamaji.clastix.io/guides/certs-lifecycle/). Every kubeconfig already handed out stops
// working — the caller is expected to have confirmed that with the user.
func (s *Service) RotateKubeconfig(ctx context.Context, projectID, clusterID string) error {
	ns := NamespaceFor(projectID)
	tcp, err := s.findTCP(ctx, ns, clusterID)
	if err != nil {
		return err
	}
	if tcp == nil {
		return missingKubeconfigObject(clusterID, "control plane")
	}
	err = s.api.AnnotateSecret(ctx, ns, adminKubeconfigSecret(tcp, clusterID),
		map[string]string{"certs.kamaji.clastix.io/rotate": ""})
	if kamajik8s.NotFound(err) {
		return missingKubeconfigObject(clusterID, "secret")
	}
	return err
}

// adminKubeconfigSecret is the Kamaji admin-kubeconfig secret for a control plane: `<tcp>-admin-
// kubeconfig` (https://kamaji.clastix.io/concepts/tenant-control-plane/). Prefers the TCP's own
// name so a hand-migrated cluster still resolves; falls back to the chart's derivation.
func adminKubeconfigSecret(tcp map[string]any, clusterID string) string {
	if name, _ := dig(tcp, "metadata", "name").(string); name != "" {
		return name + "-admin-kubeconfig"
	}
	return AdminKubeconfigSecretName(clusterID)
}

// liveApp reads the cluster's Application. None, or one being deleted, is ErrNoCluster: the cluster's release may have
// run already, so what a change makes for it (a credential, disk rows) would outlive it.
func (s *Service) liveApp(ctx context.Context, clusterID string) (map[string]any, error) {
	app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, clusterID)
	switch {
	case err != nil:
		return nil, err
	case app == nil:
		return nil, fmt.Errorf("kamaji: cluster %s: %w", clusterID, ErrNoCluster)
	case dig(app, "metadata", "deletionTimestamp") != nil:
		return nil, fmt.Errorf("kamaji: cluster %s: %w: it is being deleted", clusterID, ErrNoCluster)
	}
	return app, nil
}

// PatchClusterApp mutates the cluster's Application (read → guard ownership → mutate → full
// re-apply). The one reconcile path every post-create change goes through (plan §9). The read and the write are under
// the cluster's lock (lockApp): a change that finds another one running waits for it, and answers 409 after appLockWait.
// It never makes an Application: a cluster that is gone or being deleted, also after the write, is ErrNoCluster.
func (s *Service) PatchClusterApp(ctx context.Context, clusterID string, mutate func(app map[string]any) error) error {
	ctx, release, err := s.HoldApp(ctx, clusterID)
	if err != nil {
		return err
	}
	defer release()
	app, err := s.liveApp(ctx, clusterID)
	if err != nil {
		return err
	}
	if !managedBy(app) {
		return fmt.Errorf("kamaji: cluster %s is not managed by proxcloud — refusing to modify", clusterID)
	}
	if err := mutate(app); err != nil {
		return err
	}
	// The provider's repair setting is the cluster's, at every change: a cluster that arrives on a chart with the
	// MachineHealthCheck gets it, and a provider that changes the timeout or turns the repair off (0) reaches the
	// clusters that already carry a block. A chart that does not read the block is left as it is.
	if values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any); values != nil &&
		ChartHasMachineHealthCheck(digStr(app, "spec", "source", "targetRevision")) {
		if mhc := s.cfg.Defaults.MachineHealthCheckValues(digStr(app, "spec", "source", "targetRevision")); mhc != nil {
			values["machineHealthCheck"] = mhc
		} else {
			delete(values, "machineHealthCheck")
		}
	}
	// Re-apply the WHOLE spec plus the metadata proxcloud stamped at create — NOT a partial patch.
	// The Application was created via server-side apply by this same field manager, so a partial
	// apply is an ownership retraction: every owned field absent from the patch is REMOVED, and
	// the api server then rejects the result with 422 "spec.destination/spec.project: Required
	// value" (or silently drops the resources-finalizer and the display-name annotation). The
	// mutated values are already inside app's spec (mutate edited them in place).
	meta := map[string]any{
		"name":      clusterID,
		"namespace": s.cfg.ArgoNamespace,
	}
	// With the uid the API server changes this Application and no other: an apply without it makes a deleted cluster anew.
	for _, k := range []string{"labels", "annotations", "finalizers", "uid"} {
		if v := dig(app, "metadata", k); v != nil {
			meta[k] = v
		}
	}
	if turn, _ := ctx.Value(chartTurn{}).(turnOf); turn.cluster == clusterID {
		had, _ := meta["annotations"].(map[string]any)
		notes := map[string]any{}
		maps.Copy(notes, had)
		notes[AnnotationTurn] = turn.note
		meta["annotations"] = notes
	}
	patch := map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata":   meta,
		"spec":       app["spec"],
	}
	err = s.api.ApplyApplication(ctx, patch)
	// Read again whatever the apply answered: it is refused for a uid that is gone, and taken by an Application whose
	// delete has started, which it does not stop and which ArgoCD no longer syncs. No resourceVersion on the apply:
	// ArgoCD writes the status all the time, and a placement asks Proxmox between the read and the write. A read that
	// fails leaves the apply's own answer, and a caller that went away does not stop it: after an apply that was taken
	// the caller still has to clean up (kamajiPruneMachineDeployments).
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, gone := s.liveApp(rctx, clusterID); errors.Is(gone, ErrNoCluster) {
		return gone
	}
	return err
}

// PatchClusterValues mutates the Application's helm values in place (UPGRADE, SET_NODE_GROUPS…):
// same chart pin, same full re-apply.
func (s *Service) PatchClusterValues(ctx context.Context, clusterID string, mutate func(values map[string]any) error) error {
	return s.PatchClusterChartValues(ctx, clusterID, func(values map[string]any, _ string) error { return mutate(values) })
}

// PatchClusterChartValues is PatchClusterValues for a change that depends on the chart version the cluster is pinned
// to (its own targetRevision, not the provider's pin for new clusters): what a chart does not read must not be written.
func (s *Service) PatchClusterChartValues(ctx context.Context, clusterID string, mutate func(values map[string]any, chartVersion string) error) error {
	return s.PatchClusterApp(ctx, clusterID, func(app map[string]any) error {
		values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
		if values == nil {
			return fmt.Errorf("kamaji: cluster %s: application carries no values", clusterID)
		}
		if err := mutate(values, digStr(app, "spec", "source", "targetRevision")); err != nil {
			return err
		}
		// When the values last changed: the status sync counts a machine that is not made yet from here, not from
		// ArgoCD's previous sync (progress.go).
		meta, _ := app["metadata"].(map[string]any)
		ann, _ := meta["annotations"].(map[string]any)
		if ann == nil {
			ann = map[string]any{}
			meta["annotations"] = ann
		}
		ann[AnnotationChangedAt] = time.Now().UTC().Format(time.RFC3339)
		return nil
	})
}

// ClusterValues is one managed cluster's id and live chart values.
type ClusterValues struct {
	ID     string
	Values map[string]any
	// Live is the most machines the cluster's MachineDeployments ask for, or may be asked for by its autoscaler under the
	// limits they carry now (liveReplicas), and LiveSize the size of a machine the autoscaler adds there. They can be more than the values say until ArgoCD has applied those. Read by ReadLive alone.
	Live     map[string]map[string]int
	LiveSize map[string]MachineSize
}

// MachineSize is the size of a node group's machine.
type MachineSize struct{ Cores, MemoryMiB, DiskGiB int }

// Groups are the cluster's node groups: those of its values, and after them those that left the values while their
// MachineDeployments are still there (a delete that failed or has not run yet). The autoscaler still grows such a one.
func (c ClusterValues) Groups() []GroupPlacement {
	out := GroupPlacements(c.Values)
	for _, name := range slices.Sorted(maps.Keys(c.Live)) {
		if !slices.ContainsFunc(out, func(g GroupPlacement) bool { return g.Name == name }) {
			size := c.LiveSize[name]
			out = append(out, GroupPlacement{Name: name, Autoscale: true, Cores: size.Cores, MemoryMiB: size.MemoryMiB, DiskGiB: size.DiskGiB})
		}
	}
	return out
}

// ListClusterValues lists the chart values of every cluster of this provider that is not being deleted: what each
// one asks Proxmox for, whether its workers exist yet or not.
func (s *Service) ListClusterValues(ctx context.Context) ([]ClusterValues, error) {
	apps, err := s.api.ListApplications(ctx, s.cfg.ArgoNamespace, LabelService+"="+s.serviceID+","+LabelManagedBy+"="+ManagedByValue)
	if err != nil {
		return nil, err
	}
	out := make([]ClusterValues, 0, len(apps))
	for _, app := range apps {
		values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
		if id := digStr(app, "metadata", "name"); id != "" && values != nil && dig(app, "metadata", "deletionTimestamp") == nil {
			out = append(out, ClusterValues{ID: id, Values: values})
		}
	}
	return out, nil
}

// ReadLive fills Live and LiveSize of clusters from one list of the MachineDeployments of the whole management cluster: of
// those whose autoscaler was ever turned on, since it goes by the limits on the objects and not by the values. With no such
// cluster nothing is read.
func (s *Service) ReadLive(ctx context.Context, clusters []ClusterValues) error {
	scales := func(c ClusterValues) bool {
		return Autoscales(c.Values) || dig(c.Values, "autoscaler", "enabled") == true
	}
	if !slices.ContainsFunc(clusters, scales) {
		return nil
	}
	mds, err := s.api.ListCRsAllNamespaces(ctx, capiGroup, capiVersion, "machinedeployments", labelNodeGroup)
	if err != nil {
		return err
	}
	for i := range clusters {
		if !scales(clusters[i]) {
			continue
		}
		_, clusters[i].Live, _ = liveReplicas(clusters[i].ID, mds)
		clusters[i].LiveSize = map[string]MachineSize{}
		for _, md := range mds {
			if group, node := groupNode(clusters[i].ID, md); node != "" {
				a, b := clusters[i].LiveSize[group], liveSize(md)
				clusters[i].LiveSize[group] = MachineSize{max(a.Cores, b.Cores), max(a.MemoryMiB, b.MemoryMiB), max(a.DiskGiB, b.DiskGiB)}
			}
		}
	}
	return nil
}

// liveSize is the size of the machines a MachineDeployment makes, by the annotations the autoscaler reads for a group
// without a machine: the chart puts the cores there, nine tenths of the memory and eight tenths of the disk. 0 without.
func liveSize(md map[string]any) MachineSize {
	n := func(key string) int {
		v, _ := strconv.Atoi(strings.TrimSuffix(digStr(md, "metadata", "annotations", "capacity.cluster-autoscaler.kubernetes.io/"+key), "Mi"))
		return v
	}
	return MachineSize{Cores: n("cpu"), MemoryMiB: (n("memory")*10 + 8) / 9, DiskGiB: (n("ephemeral-disk")*10 + 8*1024 - 1) / (8 * 1024)}
}

// AnnotationMaxSize is on every MachineDeployment an autoscaler may size, or could once: how far it may go.
const AnnotationMaxSize = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size"

// LiveReplicas is how many machines each node group of a cluster has now, per PVE node: the spec.replicas of its
// MachineDeployments, which the cluster autoscaler writes for a group that autoscales. A node is there with 0 when its
// object asks for none, and is missing when it has no object or its object is being deleted. most is what the autoscaler
// may raise each to: the maximum the object carries, or its size where that is more. unready is how many of now are not
// Ready. All three are of one list, so a machine that is added while they are read is in all of them or in none.
func (s *Service) LiveReplicas(ctx context.Context, projectID, clusterID string) (now, most, unready map[string]map[string]int, err error) {
	mds, err := s.api.ListMachineDeployments(ctx, NamespaceFor(projectID), labelClusterName+"="+clusterID)
	if err != nil {
		return nil, nil, nil, err
	}
	now, most, unready = liveReplicas(clusterID, mds)
	return now, most, unready, nil
}

func liveReplicas(clusterID string, mds []map[string]any) (now, most, unready map[string]map[string]int) {
	now, most, unready = map[string]map[string]int{}, map[string]map[string]int{}, map[string]map[string]int{}
	for _, md := range mds {
		group, node := groupNode(clusterID, md)
		n, set := intAt(md, "spec", "replicas")
		if node == "" || !set || dig(md, "metadata", "deletionTimestamp") != nil {
			continue
		}
		if now[group] == nil {
			now[group], most[group], unready[group] = map[string]int{}, map[string]int{}, map[string]int{}
		}
		ready, _ := intAt(md, "status", "readyReplicas")
		top, _ := strconv.Atoi(digStr(md, "metadata", "annotations", AnnotationMaxSize))
		now[group][node], most[group][node], unready[group][node] = n, max(n, top), max(n-ready, 0)
	}
	return now, most, unready
}

// WorkerNamePrefix starts the name of every machine, and so of every VM, of a node group on one PVE node: the name of its
// MachineDeployment, cut where Cluster API cuts a name it adds random characters to (58 of 63).
func WorkerNamePrefix(clusterID, group, node string) string {
	name := clusterID + "-" + group + "-" + node + "-"
	return name[:min(len(name), 58)]
}

// groupNode reads the node group and the PVE node of one of the cluster's MachineDeployments off its label and its name,
// <cluster>-<group>-<node>; both are "" for any other object.
func groupNode(clusterID string, md map[string]any) (group, node string) {
	group = digStr(md, "metadata", "labels", labelNodeGroup)
	node, ok := strings.CutPrefix(digStr(md, "metadata", "name"), clusterID+"-"+group+"-")
	if group == "" || !ok || digStr(md, "metadata", "labels", labelClusterName) != clusterID {
		return "", ""
	}
	return group, node
}

// UnreadyReplicas counts, per node group and PVE node, the replicas a cluster's MachineDeployments ask for and do
// not have ready. The chart names a MachineDeployment <cluster>-<group>-<node>.
func (s *Service) UnreadyReplicas(ctx context.Context, projectID, clusterID string) (map[string]map[string]int, error) {
	mds, err := s.api.ListMachineDeployments(ctx, NamespaceFor(projectID), labelClusterName+"="+clusterID)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]int{}
	for _, md := range mds {
		group := digStr(md, "metadata", "labels", labelNodeGroup)
		node, ok := strings.CutPrefix(digStr(md, "metadata", "name"), clusterID+"-"+group+"-")
		if group == "" || !ok {
			continue
		}
		want, _ := intAt(md, "spec", "replicas")
		ready, _ := intAt(md, "status", "readyReplicas")
		if out[group] == nil {
			out[group] = map[string]int{}
		}
		out[group][node] = max(want-ready, 0)
	}
	return out, nil
}

// BuiltTemplates are the node templates the cluster's worker machines were made from, as "<node>=<vmid>", and whether a
// machine of each ever came up as a node (Cluster API does not take a Machine's nodeRef away again). It is an error when
// the template of a machine that did cannot be told.
func (s *Service) BuiltTemplates(ctx context.Context, projectID, clusterID string) (map[string]bool, error) {
	ns := NamespaceFor(projectID)
	machines, err := s.api.ListCRs(ctx, capiGroup, capiVersion, "machines", ns, labelClusterName+"="+clusterID)
	if err != nil {
		return nil, err
	}
	infra, err := s.api.ListCRs(ctx, infraGroup, infraVersion, "proxmoxmachines", ns, "")
	if err != nil {
		return nil, err
	}
	pins := map[string]string{}
	for _, pm := range infra {
		node := digStr(pm, "spec", "sourceNode")
		if vmid, ok := intAt(pm, "spec", "templateID"); ok && node != "" {
			pins[digStr(pm, "metadata", "name")] = fmt.Sprintf("%s=%d", node, vmid)
		}
	}
	out := map[string]bool{}
	for _, m := range machines {
		if digStr(m, "metadata", "labels", labelClusterName) != clusterID {
			continue
		}
		pin, up := pins[digStr(m, "spec", "infrastructureRef", "name")], digStr(m, "status", "nodeRef", "name") != ""
		switch {
		case pin != "":
			out[pin] = out[pin] || up
		case up:
			return nil, fmt.Errorf("machine %s: the template it was made from is not known", digStr(m, "metadata", "name"))
		}
	}
	return out, nil
}

// MachineDeployment is one node group object of a cluster as the API server has it now: <cluster>-<group>-<node>.
type MachineDeployment struct {
	Name, NodeGroup string
	Deleting        bool
	Replicas        int // the machines it asks for now (spec.replicas)
}

// MachineDeployments lists the node group objects of a cluster: those that carry its name and a node group label.
func (s *Service) MachineDeployments(ctx context.Context, projectID, clusterID string) ([]MachineDeployment, error) {
	mds, err := s.api.ListMachineDeployments(ctx, NamespaceFor(projectID), labelClusterName+"="+clusterID)
	if err != nil {
		return nil, err
	}
	var out []MachineDeployment
	for _, md := range mds {
		o := MachineDeployment{Name: digStr(md, "metadata", "name"), NodeGroup: digStr(md, "metadata", "labels", labelNodeGroup),
			Deleting: dig(md, "metadata", "deletionTimestamp") != nil}
		o.Replicas, _ = intAt(md, "spec", "replicas")
		if o.Name != "" && o.NodeGroup != "" && digStr(md, "metadata", "labels", labelClusterName) == clusterID {
			out = append(out, o)
		}
	}
	return out, nil
}

// PruneMachineDeployments deletes the MachineDeployments of a cluster that its values no longer render, and returns
// their names. Cluster API puts an owner reference (the Cluster) on every MachineDeployment, and ArgoCD does not prune
// an owned object that left the manifests: a node group taken out of the values kept its workers until the cluster
// was deleted. The chart renders one MachineDeployment per group and per image pin, <cluster>-<group>-<node>, so the
// pin that leaves a kept group goes as well. Cluster API drains and deletes the machines of a deleted one.
//
// An object of a group the values still hold is not deleted before the group has its workers elsewhere
// (dueMachineDeployments): an upgrade that moves a group to an image on other nodes would otherwise drain every worker
// of the group at once, before one replacement exists. It is deleted by a later sync or read of the cluster
// (pruneReplaced), once the replacements are ready. Nothing bounds that wait.
//
// The ClusterRole lets the account delete any MachineDeployment; what this may delete is held here: the namespace of
// the cluster's project, the cluster-name and node-group labels compared again on each object, and only a name that
// the Application's values, as they are now, do not render. Values that render none, or a group whose names cannot be
// told, delete nothing: the chart fails the whole render for an image entry that is not <node>=<vmid>, and makes no
// replacement then.
//
// A delete that fails does not stop the others: the names that went are returned with the errors of the rest, joined.
func (s *Service) PruneMachineDeployments(ctx context.Context, projectID, clusterID string) ([]string, error) {
	return s.pruneMachineDeployments(ctx, projectID, clusterID, false)
}

// pruneMachineDeployments is PruneMachineDeployments; replacedOnly leaves the objects of a group that left the values
// and never had an autoscaler to the node group edits and upgrades, as before (the later pass, pruneReplaced).
func (s *Service) pruneMachineDeployments(ctx context.Context, projectID, clusterID string, replacedOnly bool) ([]string, error) {
	// Under the cluster's lock, so no change of the values falls between their read and the deletes. The later pass
	// does not wait for a change that runs: the next pass tries again.
	wait := appLockWait
	if replacedOnly {
		wait = 0
	}
	release, acquired, err := s.lockApp(ctx, clusterID, wait)
	if err != nil || (!acquired && replacedOnly) {
		return nil, err
	}
	if !acquired {
		return nil, errAppBusy()
	}
	defer release()
	ns := NamespaceFor(projectID)
	// The objects are read before the values: with the values read first, an object the sync controller made for
	// newer values in between is not in the old ones, and would be deleted. Read in this order, the values are never
	// older than the objects.
	mds, err := s.api.ListMachineDeployments(ctx, ns, labelClusterName+"="+clusterID)
	if err != nil {
		return nil, err
	}
	app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, clusterID)
	if err != nil {
		return nil, err
	}
	if app == nil || !managedBy(app) || digStr(app, "metadata", "labels", LabelService) != s.serviceID ||
		digStr(app, "metadata", "labels", LabelProject) != projectID || dig(app, "metadata", "deletionTimestamp") != nil {
		return nil, nil
	}
	values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
	var gone []string
	var errs []error
	for _, name := range dueMachineDeployments(clusterID, values, mds, replacedOnly) {
		if err := s.api.DeleteCR(ctx, capiGroup, capiVersion, "machinedeployments", ns, name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		gone = append(gone, name)
	}
	return gone, errors.Join(errs...)
}

// dueMachineDeployments names the MachineDeployments of mds that values no longer render and that may be deleted now.
//
// One of a group that left the values is due at once. For replacedOnly only when it carries the limits of an autoscaler:
// that one still grows, and holds room of other customers, until it is gone. One of a group the values still hold is
// due only when the group's rendered MachineDeployments have as many ready replicas as the group's machineCount, or as
// its machinePlacement places if it autoscales (its machineCount is the minimum, and an edit that moves the group places
// what runs): the group then has its count without this object's workers. A rendered object counts its status.readyReplicas up to
// its spec.replicas, so the one worker more of a rolling replacement does not stand in for a node that has none yet,
// and up to what the values place on its node (GroupPlacement.Baseline): right after an edit the object's spec is
// still the older render, and a ready worker that the same edit takes away does not stand in for one that is not
// made yet. One that does not exist yet, has no status or is being deleted counts 0.
func dueMachineDeployments(clusterID string, values map[string]any, mds []map[string]any, replacedOnly bool) []string {
	rendered := map[string]bool{}
	share := map[string]int{} // a rendered name: the replicas the values place on its node
	want := map[string]int{}
	for _, g := range GroupPlacements(values) {
		nodes, ok := chartImageNodes(g.Image)
		if g.Name == "" || !ok {
			return nil
		}
		want[g.Name] = g.Count
		placed := g.Baseline()
		if g.Autoscale {
			want[g.Name] = 0
			for _, n := range placed {
				want[g.Name] += n
			}
		}
		for _, node := range nodes {
			rendered[clusterID+"-"+g.Name+"-"+node] = true
			share[clusterID+"-"+g.Name+"-"+node] = placed[node]
		}
	}
	if len(rendered) == 0 {
		return nil
	}
	// The labels are compared again: the selector is the API server's word, the delete is ours.
	ours := func(md map[string]any) (name, group string, ok bool) {
		name, group = digStr(md, "metadata", "name"), digStr(md, "metadata", "labels", labelNodeGroup)
		return name, group, name != "" && group != "" && digStr(md, "metadata", "labels", labelClusterName) == clusterID &&
			dig(md, "metadata", "deletionTimestamp") == nil
	}
	ready := map[string]int{}
	for _, md := range mds {
		if name, group, ok := ours(md); ok && rendered[name] {
			asked, _ := intAt(md, "spec", "replicas")
			have, _ := intAt(md, "status", "readyReplicas")
			ready[group] += min(have, asked, share[name])
		}
	}
	var due []string
	for _, md := range mds {
		name, group, ok := ours(md)
		if !ok || rendered[name] {
			continue
		}
		count, kept := want[group]
		if (kept && ready[group] < count) || (!kept && replacedOnly && digStr(md, "metadata", "annotations", AnnotationMaxSize) == "") {
			continue
		}
		due = append(due, name)
	}
	return due
}

// pruneReplaced is the later pass of PruneMachineDeployments, run for each cluster by the services sync and by the
// read of a project's clusters (ClusterSyncProvider.List), with no request of the tenant: it deletes the
// MachineDeployments of a kept node group that the values no longer render, once the group's workers on its other
// nodes are ready, and those of a removed group with an autoscaler that the edit could not delete. Without it they would
// stay, and be billed, until the cluster's next node group edit or upgrade.
// app and mds are the pass's own reads and only say whether there is something to do; the delete reads again, under
// the cluster's lock, and leaves the cluster to the next pass while a change of it runs. Best effort: what fails is
// logged and tried again by the next pass.
func (s *Service) pruneReplaced(ctx context.Context, projectID, clusterID string, app map[string]any, mds []map[string]any) {
	values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
	if len(dueMachineDeployments(clusterID, values, mds, true)) == 0 {
		return
	}
	gone, err := s.pruneMachineDeployments(ctx, projectID, clusterID, true)
	if err != nil {
		slog.Warn("kamaji: a MachineDeployment of a node group that has its workers on other nodes now was not deleted, its workers stay until the next sync or read of the cluster; on a 403 apply deploy/mgmt-cluster/rbac.yaml again or move the managed-services platform to proxcloud-platform chart 0.1.4 or later",
			"cluster", clusterID, "deleted", gone, "err", err)
	}
	if len(gone) > 0 {
		slog.Info("kamaji: deleted the MachineDeployments a node group no longer needs", "cluster", clusterID, "deleted", gone)
	}
}

// errSettled ends a values patch that has nothing to write.
var errSettled = errors.New("kamaji: nothing to settle")

// settleAutoscale is the later pass of a cluster whose node groups autoscale, run after pruneReplaced and like it: with
// no request of the tenant, best effort, not waiting for a change that runs. In one write, and only when something
// differs, it brings the groups' shares back to normal (settledGroups) and starts an autoscaler again that a suspension
// paused (unpausable), and names the node groups that announce MetalLB's addresses (Announcers). app and mds are the
// pass's own reads and only say whether there is something to do.
func (s *Service) settleAutoscale(ctx context.Context, projectID, clusterID string, app map[string]any, mds []map[string]any) {
	values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
	paused := dig(values, "autoscaler", "paused") == true && time.Since(parseTime(digStr(app, "metadata", "annotations", AnnotationChangedAt))) >= pauseHolds
	if _, changed := settledGroups(clusterID, values, mds); !changed && !paused && slices.Equal(Announcers(values, readyNodes(clusterID, mds)), Announcing(values)) {
		return
	}
	release, acquired, err := s.lockApp(ctx, clusterID, 0)
	if err != nil || !acquired {
		return // the next pass tries again
	}
	defer release()
	ctx = context.WithValue(ctx, heldApp{}, s.appLockName(clusterID))
	unpaused := false
	// The objects before the values, as in pruneMachineDeployments.
	if mds, err = s.api.ListMachineDeployments(ctx, NamespaceFor(projectID), labelClusterName+"="+clusterID); err == nil {
		err = s.PatchClusterChartValues(ctx, clusterID, func(values map[string]any, _ string) error {
			groups, changed := settledGroups(clusterID, values, mds)
			if changed {
				values["nodeGroups"] = groups
			}
			changed = SettleAnnouncers(values, readyNodes(clusterID, mds)) || changed
			if paused && dig(values, "autoscaler", "paused") == true && s.unpausable(ctx, projectID, clusterID, mds) {
				autoscalerBlock(values)["paused"] = false
				changed, unpaused = true, true
			}
			if !changed {
				return errSettled
			}
			return nil
		})
	}
	switch {
	case err == nil && unpaused:
		pausedSeen.Delete(s.pausedKey(clusterID))
		slog.Info("kamaji: the autoscaler of a cluster runs again after a suspension", "cluster", clusterID)
	case err != nil && !errors.Is(err, errSettled):
		slog.Warn("kamaji: the autoscaling shares of a cluster were not settled, the next sync or read of the cluster tries again", "cluster", clusterID, "err", err)
	}
}

// errAnnounceChart refuses FixedNodesAnnounce on a cluster chart that would ignore it.
var errAnnounceChart = httpx.NewError(http.StatusConflict, http.StatusConflict,
	"This choice needs a newer platform version of this cluster. Apply the platform update on the cluster page, then turn it on. Without one on offer, contact the operator.")

// SetFixedNodesAnnounce writes the choice of FixedNodesAnnounce, and the node groups that announce by the nodes that are
// Ready now. settleAutoscale names them later where they are not Ready yet.
func (s *Service) SetFixedNodesAnnounce(ctx context.Context, projectID, clusterID string, on bool) error {
	mds, err := s.api.ListMachineDeployments(ctx, NamespaceFor(projectID), labelClusterName+"="+clusterID)
	if err != nil {
		return err
	}
	return s.PatchClusterChartValues(ctx, clusterID, func(values map[string]any, chartVersion string) error {
		if on && !ChartHasAnnouncers(chartVersion) {
			return errAnnounceChart
		}
		metallb, _ := dig(values, "proxmox", "metallb").(map[string]any)
		if metallb == nil {
			return fmt.Errorf("kamaji: cluster %s: the values carry no MetalLB", clusterID)
		}
		metallb["fixedNodesAnnounce"] = on
		SettleAnnouncers(values, readyNodes(clusterID, mds))
		return nil
	})
}

// readyNodes is how many nodes of each node group are Ready.
func readyNodes(clusterID string, mds []map[string]any) map[string]int {
	out := map[string]int{}
	for _, md := range mds {
		group, _ := groupNode(clusterID, md)
		n, _ := intAt(md, "status", "readyReplicas")
		out[group] += n
	}
	return out
}

// settledGroups is values' nodeGroups with the shares of every group that autoscales brought back to normal, and
// whether that changed any. Shares of the maximum above it go as machines leave (LowerMax). The shares of the minimum
// that a move to other nodes raised to what ran (the temporary count) go back to the minimum once no MachineDeployment
// is left on a node the values do not name. values is not changed.
func settledGroups(clusterID string, values map[string]any, mds []map[string]any) ([]any, bool) {
	raw, _ := values["nodeGroups"].([]any)
	groups := GroupPlacements(values)
	if len(groups) != len(raw) {
		return nil, false
	}
	live, _, _ := liveReplicas(clusterID, mds)
	out, changed := slices.Clone(raw), false
	for i, g := range groups {
		if !g.Autoscale || len(g.PlacementMax) == 0 {
			continue
		}
		nodes, least := g.Nodes(), g.Baseline()
		moving := slices.ContainsFunc(mds, func(md map[string]any) bool {
			group, node := groupNode(clusterID, md)
			return group == g.Name && !slices.Contains(nodes, node)
		})
		sum := 0
		for _, n := range least {
			sum += n
		}
		if sum > g.Count && !moving {
			least = pve.RemoveReplicas(least, sum-g.Count, nil, nil)
		}
		most := LowerMax(g.PlacementMax, live[g.Name], least, g.Max, nodes)
		next := maps.Clone(raw[i].(map[string]any))
		next["machinePlacement"], next["machinePlacementMax"] = placementValue(least), placementValue(most)
		if !reflect.DeepEqual(next["machinePlacement"], placementValue(g.Baseline())) || !reflect.DeepEqual(next["machinePlacementMax"], placementValue(g.PlacementMax)) {
			out[i], changed = next, true
		}
	}
	return out, changed
}

// How a suspension's pause of the autoscalers and its end are timed.
var (
	pauseWait = 90 * time.Second // how long PauseAutoscalers waits for ArgoCD
	pausePoll = 2 * time.Second
	// pauseHolds is how long a pause stands before anything may end it. An operator's disable pauses the machines first
	// and sets the project DISABLED after that: until then the project reads as enabled and its machines as ready.
	pauseHolds   = 10 * time.Minute
	unpauseAfter = 30 * time.Minute // when an autoscaler starts again although not every machine is ready
)

// pausedSeen is when a paused cluster of an enabled project was first looked at (<service>/<cluster> → time.Time).
// ponytail: in process memory, so a restart or another replica starts the unpauseAfter clock again; the machines being
// ready is what normally ends the wait. Store the time on the Application if that turns out too long.
var pausedSeen sync.Map

// unpausable reports whether the paused autoscaler of a cluster may start again: the project is enabled, on a fresh
// read, and every machine asked for is ready, or unpauseAfter has passed since the first look. Nodes that come back from
// a suspension are not ready at first, and an autoscaler would take them for broken or add machines for their pods.
func (s *Service) unpausable(ctx context.Context, projectID, clusterID string, mds []map[string]any) bool {
	if s.ProjectEnabled == nil {
		return false
	}
	enabled, err := s.ProjectEnabled(ctx, projectID)
	if err != nil {
		slog.Warn("kamaji: project not read, its cluster's autoscaler stays paused", "cluster", clusterID, "project", projectID, "err", err)
		return false
	}
	if !enabled {
		pausedSeen.Delete(s.pausedKey(clusterID))
		return false
	}
	first, _ := pausedSeen.LoadOrStore(s.pausedKey(clusterID), time.Now())
	unready := slices.ContainsFunc(mds, func(md map[string]any) bool {
		want, _ := intAt(md, "spec", "replicas")
		ready, _ := intAt(md, "status", "readyReplicas")
		return ready < want
	})
	return !unready || time.Since(first.(time.Time)) >= unpauseAfter
}

func (s *Service) pausedKey(clusterID string) string { return s.serviceID + "/" + clusterID }

// PauseAutoscalers stops the autoscaler of every cluster of a project that has a node group which autoscales, before a
// suspension pauses the project's machines: the pods of a paused machine go Pending after about five minutes, and an
// autoscaler would add machines, which bill, for them. A change the management cluster refuses is tried again. It returns
// once ArgoCD has synced every change, or an error after pauseWait; the caller goes on either way. A cluster that is
// paused already is left alone, so a walk that repeats only repeats what failed. settleAutoscale starts them again.
func (s *Service) PauseAutoscalers(ctx context.Context, projectID string) error {
	apps, err := s.api.ListApplications(ctx, s.cfg.ArgoNamespace,
		LabelProject+"="+projectID+","+LabelService+"="+s.serviceID+","+LabelManagedBy+"="+ManagedByValue)
	if err != nil {
		return err
	}
	var unwritten, waiting []string
	for _, app := range apps {
		id := digStr(app, "metadata", "name")
		values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
		if dig(app, "metadata", "deletionTimestamp") != nil || !Autoscales(values) || dig(values, "autoscaler", "paused") == true {
			continue
		}
		pausedSeen.Delete(s.pausedKey(id))
		unwritten = append(unwritten, id)
	}
	failed := map[string]error{}
	gone := func(id string) bool { // deleted since the list: nothing to stop
		app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, id)
		return err == nil && app == nil
	}
	for deadline := time.Now().Add(pauseWait); ; {
		unwritten = slices.DeleteFunc(unwritten, func(id string) bool {
			failed[id] = s.PatchClusterValues(ctx, id, func(values map[string]any) error {
				autoscalerBlock(values)["paused"] = true
				return nil
			})
			if failed[id] == nil {
				waiting = append(waiting, id)
			}
			return failed[id] == nil || gone(id)
		})
		waiting = slices.DeleteFunc(waiting, func(id string) bool {
			app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, id)
			return err == nil && app == nil || err == nil && digStr(app, "status", "sync", "status") == "Synced" &&
				dig(app, "status", "sync", "comparedTo", "source", "helm", "valuesObject", "autoscaler", "paused") == true
		})
		if len(unwritten)+len(waiting) == 0 {
			return nil
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(pausePoll):
		}
	}
	var errs []error
	for _, id := range unwritten {
		errs = append(errs, fmt.Errorf("cluster %s: %w", id, failed[id]))
	}
	if len(waiting) > 0 {
		errs = append(errs, fmt.Errorf("the autoscalers of %s are not stopped yet: ArgoCD has not synced the change", strings.Join(waiting, ", ")))
	}
	return errors.Join(errs...)
}

// chartImageNodes lists the nodes of an image string as the chart reads it, and reports whether the chart renders it:
// every comma-separated entry must be <node>=<vmid> (node-groups.yaml fails the render otherwise). ImageNodes skips
// an entry it cannot read, which is right for placing and wrong for telling what is rendered.
func chartImageNodes(image string) ([]string, bool) {
	var nodes []string
	for _, pin := range strings.Split(image, ",") {
		kv := strings.Split(pin, "=")
		if len(kv) != 2 || kv[0] == "" || kv[1] == "" || strings.ContainsFunc(pin, unicode.IsSpace) {
			return nil, false
		}
		nodes = append(nodes, kv[0])
	}
	return nodes, true
}

// SetChartVersion re-pins the cluster's Application onto a chart version (the "platform
// update"). ArgoCD re-renders the SAME desired state with the new chart — which may roll the
// CCM or, when the machine-template output changes between chart versions, the nodes
// (surge-first per the chart's rollout strategy). A cluster with a load balancer controller gets the portal's
// controller image with it (Config.LBControllerImage): the bump is when an operator or the tenant moves a cluster onto
// the portal's versions, and nothing else re-pins it (C12).
func (s *Service) SetChartVersion(ctx context.Context, clusterID, version string) error {
	if version == "" {
		return fmt.Errorf("kamaji: chart version is required")
	}
	ctx, release, err := s.HoldChart(ctx, clusterID, version)
	if err != nil {
		return err
	}
	defer release()
	return s.PatchClusterApp(ctx, clusterID, func(app map[string]any) error {
		src, _ := dig(app, "spec", "source").(map[string]any)
		if src == nil {
			return fmt.Errorf("kamaji: cluster %s: application carries no source", clusterID)
		}
		if err := validateAddonChartTransition(app, version); err != nil {
			return err
		}
		src["targetRevision"] = version
		if values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any); s.cfg.LBControllerBehind(values) {
			values["loadBalancer"].(map[string]any)["image"] = s.cfg.LBControllerImage
		}
		return nil
	})
}

// EnableLBController gives an existing cluster its load balancer controller, or a new credential (rotation), in one
// Application apply: the controller's Secret (lbSecret: token and ca.crt) first, then the chart pinned to chartVersion
// with the loadBalancer block. The mode a cluster already has is kept; a cluster without the block gets lb.Default,
// which the operator's action passes as false (class-only): MetalLB's class never changes on a cluster.
func (s *Service) EnableLBController(ctx context.Context, projectID, clusterID, chartVersion string, lb LBController, lbSecret map[string]string) error {
	if !ChartHasLBController(chartVersion) {
		return fmt.Errorf("kamaji: chart %s has no load balancer controller, %s or later is needed", chartVersion, LBControllerChartVersion)
	}
	app, err := s.liveApp(ctx, clusterID)
	if err != nil {
		return err
	}
	if !managedBy(app) || digStr(app, "metadata", "labels", LabelProject) != projectID {
		return fmt.Errorf("kamaji: cluster %s not found", clusterID)
	}
	if err := validateAddonChartTransition(app, chartVersion); err != nil {
		return err
	}
	labels := map[string]string{LabelProject: projectID, LabelService: s.serviceID, LabelManagedBy: ManagedByValue}
	if err := s.api.ApplySecret(ctx, NamespaceFor(projectID), LBGatewaySecretName(clusterID), lbSecret, labels, nil); err != nil {
		return fmt.Errorf("kamaji: apply load balancer gateway secret: %w", err)
	}
	return s.PatchClusterApp(ctx, clusterID, func(app map[string]any) error {
		src, _ := dig(app, "spec", "source").(map[string]any)
		values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
		if src == nil || values == nil {
			return fmt.Errorf("kamaji: cluster %s: application carries no values", clusterID)
		}
		if err := validateAddonChartTransition(app, chartVersion); err != nil {
			return err
		}
		if cur, ok := values["loadBalancer"].(map[string]any); ok {
			lb.Default = cur["default"] == true
		}
		src["targetRevision"] = chartVersion
		values["loadBalancer"] = LBValues(clusterID, lb)
		return nil
	})
}

// ClusterPin is one managed cluster's chart pin — the admin bump surface's row.
type ClusterPin struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ProjectID    string `json:"projectId"`
	ChartVersion string `json:"chartVersion"`
	// LoadBalancer is the cluster's load balancer mode (LBMode): "default", "class-only" or empty (MetalLB alone).
	LoadBalancer string `json:"loadBalancer,omitempty"`
	// LBControllerBehind: the cluster's controller runs another image than the portal pins now
	// (Config.LBControllerBehind). A bump moves it, also on a cluster that is on the provider's chart.
	LBControllerBehind bool `json:"lbControllerBehind,omitempty"`
	// BlockVolumes says where the cluster's proxmox-csi controller runs: "gateway" (the services cluster, through the
	// CSI gateway), "tenant" (inside the cluster, with a Proxmox token, as an early release made it), "shared" (the same
	// place for good: the provider runs shared workers) or "" (no block volumes).
	BlockVolumes string `json:"blockVolumes"`
	// StorageClasses are the block classes, the default first; RWX says whether it also has the NFS one.
	StorageClasses []string `json:"storageClasses"`
	RWX            bool     `json:"rwx"`
	// Replicas is how many API servers its hosted control plane has. MoveOrder goes by it.
	Replicas int `json:"-"`
}

// MoveOrder sorts pins into the order in which a bump of all clusters moves them: one API server before three. Three
// that start take the CPU of their machines from an API server without a CPU request, and a cluster that has no other
// one is away for that long. Once it has moved, its own request protects it.
func MoveOrder(pins []ClusterPin) {
	slices.SortStableFunc(pins, func(a, b ClusterPin) int { return cmp.Compare(a.Replicas, b.Replicas) })
}

// Behind says whether a bump onto the provider's chart pin would change the cluster: its chart, or its load balancer
// controller's image alone.
func (p ClusterPin) Behind(pin string) bool { return p.ChartVersion != pin || p.LBControllerBehind }

// ListClusterPins lists every proxcloud-managed cluster on this provider with its chart pin
// (ownership-labelled Applications only — pre-proxcloud clusters stay invisible).
func (s *Service) ListClusterPins(ctx context.Context) ([]ClusterPin, error) {
	apps, err := s.api.ListApplications(ctx, s.cfg.ArgoNamespace, LabelService+"="+s.serviceID+","+LabelManagedBy+"="+ManagedByValue)
	if err != nil {
		return nil, err
	}
	out := make([]ClusterPin, 0, len(apps))
	for _, app := range apps {
		if dig(app, "metadata", "deletionTimestamp") != nil {
			continue
		}
		id := digStr(app, "metadata", "name")
		if id == "" {
			continue
		}
		values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
		classes, rwx := storageOf(values)
		names, block := make([]string, 0, len(classes)), ""
		for _, c := range classes {
			names, block = append(names, c.Name), "tenant"
		}
		switch {
		case block == "":
		case digStr(values, "proxmox", "csi", "gateway", "secretName") != "":
			block = "gateway"
		case s.cfg.Defaults.Shared != nil:
			block = "shared"
		}
		cp, _ := values["kamajiControlPlane"].(map[string]any)
		replicas, _ := intAt(cp, "replicas")
		out = append(out, ClusterPin{
			Replicas:     replicas,
			BlockVolumes: block, StorageClasses: names, RWX: rwx,
			ID:                 id,
			Name:               digStr(app, "metadata", "annotations", AnnotationDisplayName),
			ProjectID:          digStr(app, "metadata", "labels", LabelProject),
			ChartVersion:       digStr(app, "spec", "source", "targetRevision"),
			LoadBalancer:       LBMode(values),
			LBControllerBehind: s.cfg.LBControllerBehind(values),
		})
	}
	return out, nil
}

// findTCP resolves the cluster's TenantControlPlane. The chart names the KamajiControlPlane
// `<clusterID>-kamaji-cp` and the Kamaji CAPI provider gives the TenantControlPlane the same name,
// so that is the direct hit; the fallback is the label the provider stamps on it,
// `cluster.x-k8s.io/cluster-name` (both confirmed against a live management cluster). Nil when the
// control plane has not been provisioned yet.
func (s *Service) findTCP(ctx context.Context, ns, clusterID string) (map[string]any, error) {
	tcp, err := s.api.GetTenantControlPlane(ctx, ns, ControlPlaneName(clusterID))
	if err != nil || tcp != nil {
		return tcp, err
	}
	list, err := s.api.ListTenantControlPlanes(ctx, ns, "cluster.x-k8s.io/cluster-name="+clusterID)
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return list[0], nil
}

// dig walks nested map[string]any keys; nil when any hop is absent.
func dig(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func digStr(m map[string]any, keys ...string) string {
	s, _ := dig(m, keys...).(string)
	return s
}
