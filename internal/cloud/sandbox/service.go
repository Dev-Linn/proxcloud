package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/sandboxenv"
)

// K8sAPI is the sandbox-cluster surface Service consumes: implemented by *kamajik8s.Client,
// fake-able in tests.
type K8sAPI interface {
	EnsureNamespace(ctx context.Context, name string, labels, annotations map[string]string) error
	GetNamespace(ctx context.Context, name string) (map[string]any, error)
	DeleteNamespace(ctx context.Context, name string) error
	ApplyResourceQuota(ctx context.Context, rq map[string]any) error
	ApplyCR(ctx context.Context, group, version, plural string, obj map[string]any) error
	GetCR(ctx context.Context, group, version, plural, ns, name string) (map[string]any, error)
	DeleteCR(ctx context.Context, group, version, plural, ns, name string) error
	MergePatchCR(ctx context.Context, group, version, plural, ns, name string, patch map[string]any) (map[string]any, error)
	ListCRs(ctx context.Context, group, version, plural, ns, labelSelector string) ([]map[string]any, error)
	Exec(ctx context.Context, ns, pod, container string, cmd []string, stdin []byte, maxOutput int) (*kamajik8s.ExecResult, error)
	PodLogs(ctx context.Context, ns, pod, container string, tailLines int) (string, error)
	ApplyCore(ctx context.Context, plural string, obj map[string]any) error
	GetCore(ctx context.Context, plural, ns, name string) (map[string]any, error)
	DeleteCore(ctx context.Context, plural, ns, name string) error
	ListPods(ctx context.Context, ns, labelSelector string) ([]map[string]any, error)
	ListPodsAllNamespaces(ctx context.Context, labelSelector string) ([]map[string]any, error)
	ListNodes(ctx context.Context) ([]map[string]any, error)
	GetSecretData(ctx context.Context, ns, name string) (map[string][]byte, error)
	ExecStream(ctx context.Context, ns, pod, container string, cmd []string, w io.Writer, maxStderr int) (int, string, error)
	ListCRsAllNamespaces(ctx context.Context, group, version, plural, labelSelector string) ([]map[string]any, error)
}

// Logs returns the newest lines of the sandbox's output (envd + start command), timestamped.
func (s *Service) Logs(ctx context.Context, projectID, id string, tailLines int) (string, error) {
	if _, err := s.get(ctx, projectID, id); err != nil {
		return "", err
	}
	return s.api.PodLogs(ctx, NamespaceFor(projectID), id, "main", tailLines)
}

// Errors the HTTP layer maps to 4xx.
var (
	ErrNotFound      = errors.New("sandbox not found")
	ErrQuotaExceeded = errors.New("sandbox quota exceeded")
)

// Service drives one sandbox provider (one sandbox cluster).
type Service struct {
	api                      K8sAPI
	cfg                      Config
	serviceID                string
	now                      func() time.Time
	requireBuildPins         bool
	requireRuntimeCreatePins bool
}

// New builds a live Service from the provider config.
func New(cfg Config, serviceID string) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	kc, err := kamajik8s.New(cfg.Kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("sandbox: cluster kubeconfig: %w", err)
	}
	s := NewWithAPI(kc, cfg, serviceID)
	s.requireBuildPins = true
	s.requireRuntimeCreatePins = true
	return s, nil
}

// NewWithAPI builds a Service over any K8sAPI (tests).
func NewWithAPI(api K8sAPI, cfg Config, serviceID string) *Service {
	return &Service{api: api, cfg: cfg.WithDefaults(), serviceID: serviceID, now: time.Now}
}

// SetNowForTest replaces the service's clock, so a test decides how long an exec took. Never set outside tests.
func (s *Service) SetNowForTest(now func() time.Time) { s.now = now }

// Config exposes the defaulted provider config (catalog, limits).
func (s *Service) Config() Config { return s.cfg }

// ServiceID is the sandbox provider this service belongs to.
func (s *Service) ServiceID() string { return s.serviceID }

func (s *Service) ownerSelector(projectID string) string {
	return LabelProject + "=" + projectID + "," + LabelManagedBy + "=" + ManagedByValue + "," + LabelService + "=" + s.serviceID
}

// ensureTenantNamespace creates/labels sb-<projectId> and leaves its quota alone. On a shared cluster it then binds
// SharedRole to the portal's identity there (EnsureTenantNamespace).
func (s *Service) ensureTenantNamespace(ctx context.Context, projectID string) error {
	return EnsureTenantNamespace(ctx, s.api, s.cfg.Shared, s.serviceID, projectID, NamespaceFor(projectID), SharedRole, nil)
}

// TenantNamespaceAPI is what EnsureTenantNamespace writes with.
type TenantNamespaceAPI interface {
	EnsureNamespace(ctx context.Context, name string, labels, annotations map[string]string) error
	ApplyCR(ctx context.Context, group, version, plural string, obj map[string]any) error
}

// EnsureTenantNamespace creates/labels a project's namespace ns for one kind of tenant workload: sb-<projectId> with
// SharedRole for sandboxes, fn-<projectId> with FunctionRole for functions. The namespace always carries the owner
// labels and LabelTenant, which is what puts it under the pod policy and the egress guardrail; extra adds labels and
// cannot change those. On a shared cluster it then binds role to the portal's identity in ns: until that RoleBinding
// exists the identity can do nothing in the namespace, and the cluster's admission policies let it bind only the role
// that fits the namespace's prefix, and nowhere else. The first call that rests on the binding goes through
// AfterBinding.
func EnsureTenantNamespace(ctx context.Context, api TenantNamespaceAPI, shared bool, serviceID, projectID, ns, role string, extra map[string]string) error {
	labels := map[string]string{}
	for k, v := range extra {
		labels[k] = v
	}
	labels[LabelProject], labels[LabelService], labels[LabelManagedBy], labels[LabelTenant] = projectID, serviceID, ManagedByValue, "true"
	if err := api.EnsureNamespace(ctx, ns, labels, nil); err != nil || !shared {
		return err
	}
	return api.ApplyCR(ctx, "rbac.authorization.k8s.io", "v1", "rolebindings", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": SharedAccount, "namespace": ns, "labels": map[string]any{LabelManagedBy: ManagedByValue, LabelService: serviceID}},
		"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": role},
		"subjects": []any{map[string]any{"kind": "ServiceAccount", "name": SharedAccount, "namespace": SharedAccountNS}},
	})
}

// tenantNamespaces are the sb-* namespaces of this service on a shared cluster, where the identity may list
// namespaces cluster-wide and everything else only inside the ones it bound.
func (s *Service) tenantNamespaces(ctx context.Context) ([]string, error) {
	api, ok := s.api.(NamespaceLister)
	if !ok {
		return nil, fmt.Errorf("sandbox: namespace lister unavailable")
	}
	return TenantNamespaces(ctx, api, s.serviceID, "sb-")
}

// NamespaceLister lists namespaces by label.
type NamespaceLister interface {
	ListNamespaces(ctx context.Context, labelSelector string) ([]map[string]any, error)
}

// TenantNamespaces are the tenant namespaces of one service whose name starts with prefix ("sb-" for sandboxes, "fn-"
// for functions) and that are not being deleted. Both kinds carry LabelTenant, so the prefix is what keeps a list of
// one kind out of the namespaces of the other, where the identity holds another role or none.
func TenantNamespaces(ctx context.Context, api NamespaceLister, serviceID, prefix string) ([]string, error) {
	items, err := api.ListNamespaces(ctx, LabelTenant+"=true,"+LabelService+"="+serviceID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, it := range items {
		if name := digStr(it, "metadata", "name"); strings.HasPrefix(name, prefix) && dig(it, "metadata", "deletionTimestamp") == nil {
			out = append(out, name)
		}
	}
	return out, nil
}

// listCRsAll and listPodsAll list across every project. A sandbox cluster of its own answers that in one call; on a
// shared cluster the identity has no cluster-wide read (it would see every platform pod), so the list is made
// namespace by namespace over this service's sb-* namespaces.
// ponytail: one call per project namespace; a paged fan-out if a shared cluster ever holds hundreds of projects.
func (s *Service) listCRsAll(ctx context.Context, group, version, plural, labelSelector string) ([]map[string]any, error) {
	if !s.cfg.Shared {
		return s.api.ListCRsAllNamespaces(ctx, group, version, plural, labelSelector)
	}
	return s.perNamespace(ctx, func(ns string) ([]map[string]any, error) {
		return s.api.ListCRs(ctx, group, version, plural, ns, labelSelector)
	})
}

func (s *Service) listPodsAll(ctx context.Context, labelSelector string) ([]map[string]any, error) {
	if !s.cfg.Shared {
		return s.api.ListPodsAllNamespaces(ctx, labelSelector)
	}
	return s.perNamespace(ctx, func(ns string) ([]map[string]any, error) { return s.api.ListPods(ctx, ns, labelSelector) })
}

func (s *Service) perNamespace(ctx context.Context, list func(ns string) ([]map[string]any, error)) ([]map[string]any, error) {
	nss, err := s.tenantNamespaces(ctx)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, ns := range nss {
		items, err := list(ns)
		if kamajik8s.NotFound(err) { // deleted since the list
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
	}
	return out, nil
}

// EnsureProjectNamespace creates/labels sb-<projectId> and its ResourceQuota (the bootstrap
// leg). LabelTenant is load-bearing: it is what puts the namespace under the cluster-wide egress
// guardrail. The quota is the hard backstop behind the create-time checks in CreateSandbox
// (which can race between two concurrent creates): the provider limits, lowered to the project's
// quota when q is set.
func (s *Service) EnsureProjectNamespace(ctx context.Context, projectID string, q *ProjectQuota) error {
	ns := NamespaceFor(projectID)
	if err := s.ensureTenantNamespace(ctx, projectID); err != nil {
		return err
	}
	l := s.cfg.Limits
	pods, cpu, memMb, gpus := l.MaxConcurrent, l.MaxConcurrent*l.MaxCPU, l.MaxConcurrent*l.MaxMemoryGiB*1024, l.MaxConcurrentGPUs
	if q != nil {
		pods, cpu, memMb, gpus = min(pods, q.Sandboxes), min(cpu, q.VCPUs), min(memMb, q.RAMMb), min(gpus, q.GPUs)
	}
	return s.afterBinding(ctx, func() error { return s.applyQuota(ctx, projectID, ns, pods, cpu, memMb, gpus) })
}

// sharedBindingWait is how long the first call into a namespace waits for its RoleBinding to count.
var sharedBindingWait = 3 * time.Second

// afterBinding runs the first namespaced call after ensureTenantNamespace (AfterBinding).
func (s *Service) afterBinding(ctx context.Context, call func() error) error {
	return AfterBinding(ctx, s.cfg.Shared, call)
}

// AfterBinding runs the first namespaced call after EnsureTenantNamespace. On a shared cluster that call rests on a
// RoleBinding written a moment ago, and the API server authorizes from a cache that follows its writes: a 403 right
// after the write is the cache, so the call is tried again for a few seconds. A 403 that stays is returned.
// ponytail: a fixed wait; watch the RoleBinding's resourceVersion in a SubjectAccessReview if a busy API server needs longer.
func AfterBinding(ctx context.Context, shared bool, call func() error) error {
	err := call()
	if !shared {
		return err
	}
	for deadline := time.Now().Add(sharedBindingWait); err != nil && time.Now().Before(deadline); err = call() {
		var ae *kamajik8s.APIError
		if !errors.As(err, &ae) || ae.Status != 403 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return err
}

func (s *Service) applyQuota(ctx context.Context, projectID, ns string, pods, cpu, memMb, gpus int) error {
	return s.api.ApplyResourceQuota(ctx, map[string]any{
		"apiVersion": "v1",
		"kind":       "ResourceQuota",
		"metadata": map[string]any{
			"name":      "proxcloud-sandbox",
			"namespace": ns,
			"labels":    map[string]any{LabelProject: projectID, LabelService: s.serviceID, LabelManagedBy: ManagedByValue},
		},
		"spec": map[string]any{
			"hard": map[string]any{
				"pods":                       strconv.Itoa(pods),
				"requests.cpu":               strconv.Itoa(cpu),
				"requests.memory":            fmt.Sprintf("%dMi", memMb),
				"requests." + ResourceGPU:    strconv.Itoa(gpus),
				"count/sandboxes." + CRGroup: strconv.Itoa(pods),
			},
		},
	})
}

// The project's pull Secret (TemplatePullSecret in sb-<project>) and build Secret (BuildSecretFor in sbx-build) are
// not written here: the registry's account sync writes them with that project's own accounts
// (docs/managed-sandbox.md §6). Copying one shared account into every namespace, as before, let a node escape read
// every tenant's templates.

// DeleteProjectNamespace removes sb-<projectId> and everything left in it (project teardown).
// Refuses a namespace proxcloud does not own for this service.
func (s *Service) DeleteProjectNamespace(ctx context.Context, projectID string) error {
	ns := NamespaceFor(projectID)
	obj, err := s.api.GetNamespace(ctx, ns)
	if err != nil || obj == nil {
		return err
	}
	if !s.owns(obj, projectID) {
		return fmt.Errorf("sandbox: namespace %s is not managed by this service", ns)
	}
	return s.api.DeleteNamespace(ctx, ns)
}

// live lists the project's sandboxes on the cluster, skipping terminating ones.
//
// On a shared cluster the identity holds its rights in sb-<projectId> through the RoleBinding made with the namespace,
// so a list in a namespace that is not there answers 403. That is "no sandboxes" when a read of the namespace itself
// (a right the identity holds cluster-wide) says it does not exist: a project attached before sandboxes were switched
// off and built again has none until its first create, and its read must not fail every minute until then. A 403 in a
// namespace that exists stays an error (buildPods has the same rule and the reason).
func (s *Service) live(ctx context.Context, projectID string) ([]map[string]any, error) {
	items, err := s.api.ListCRs(ctx, CRGroup, CRVersion, CRPlural, NamespaceFor(projectID), s.ownerSelector(projectID))
	var ae *kamajik8s.APIError
	if errors.As(err, &ae) && ae.Status == http.StatusForbidden {
		if ns, nerr := s.api.GetNamespace(ctx, NamespaceFor(projectID)); nerr == nil && ns == nil {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	out := items[:0]
	for _, it := range items {
		if dig(it, "metadata", "deletionTimestamp") == nil {
			out = append(out, it)
		}
	}
	return out, nil
}

// CreateSandbox validates the spec, enforces the per-project concurrency limits against the
// LIVE cluster (not the cache, which lags), and applies the Sandbox CR. Returns the cache row's
// data payload. A preallocated spec.ID requires its exact opaque CREATE proof;
// otherwise the service mints a fresh server identity here.
func (s *Service) CreateSandbox(ctx context.Context, spec *Spec) (map[string]any, error) {
	// Freeze maps/pointers before validation; the caller only receives server ID.
	caller := spec
	frozen := CloneCreateSpec(*spec)
	spec = &frozen
	if err := spec.Validate(s.cfg); err != nil {
		return nil, err
	}
	runtimeAnnotations, err := s.consumeRuntimeCreate(spec)
	if err != nil {
		return nil, err
	}
	caller.ID = spec.ID
	if err := s.EnsureProjectNamespace(ctx, spec.ProjectID, spec.Quota); err != nil {
		return nil, fmt.Errorf("sandbox: ensure namespace: %w", err)
	}
	live, err := s.live(ctx, spec.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("sandbox: list: %w", err)
	}
	l := s.cfg.Limits
	if len(live)+1 > l.MaxConcurrent {
		return nil, fmt.Errorf("%w: at most %d sandboxes may run at once", ErrQuotaExceeded, l.MaxConcurrent)
	}
	if spec.Quota != nil {
		if err := spec.Quota.check(live, spec); err != nil {
			return nil, err
		}
	}
	if spec.GPUs() > 0 {
		held := 0
		for _, it := range live {
			held += gpuCount(it)
		}
		if held+spec.GPUs() > l.MaxConcurrentGPUs {
			return nil, fmt.Errorf("%w: at most %d GPUs may be held at once (%d in use)", ErrQuotaExceeded, l.MaxConcurrentGPUs, held)
		}
	}
	shutdown, err := ShutdownTimeFor(s.cfg, s.now(), spec.TimeoutSeconds)
	if err != nil {
		return nil, err
	}
	if s.cfg.Envd {
		// envd always requires its access token (E2B's `secure` is always on).
		spec.envdToken = newToken()
	}
	if spec.AllowPublicTraffic != nil && !*spec.AllowPublicTraffic {
		spec.trafficToken = newToken()
	}
	cr := BuildCR(s.cfg, s.serviceID, *spec, shutdown)
	stampRuntimeCreate(cr, runtimeAnnotations)
	armStartup(cr, s.cfg, spec.TimeoutSeconds, s.now())
	if err := s.api.ApplyCR(ctx, CRGroup, CRVersion, CRPlural, cr); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = s.DeleteSandbox(cleanup, spec.ProjectID, spec.ID)
		return nil, fmt.Errorf("sandbox: create: %w", err)
	}
	// The egress policy is owned by the CR, so it needs the CR's uid. Without it the sandbox has
	// no internet (fail closed); roll the sandbox back rather than hand out a crippled one.
	if err := s.applyEgress(ctx, spec.ProjectID, spec.ID, spec.Network); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = s.api.DeleteCR(cleanup, CRGroup, CRVersion, CRPlural, NamespaceFor(spec.ProjectID), spec.ID)
		return nil, fmt.Errorf("sandbox: egress policy: %w", err)
	}
	return sandboxData(cr), nil
}

// applyEgress (re)writes the sandbox's CiliumNetworkPolicy.
func (s *Service) applyEgress(ctx context.Context, projectID, id string, n *Network) error {
	obj, err := s.get(ctx, projectID, id)
	if err != nil {
		return err
	}
	pol, err := BuildEgressPolicy(NamespaceFor(projectID), id, LabelSandboxID, SandboxOwner(digStr(obj, "metadata", "uid")), n)
	if err != nil {
		return err
	}
	return s.api.ApplyCR(ctx, CNPGroup, CNPVersion, CNPPlural, pol)
}

// SetNetwork replaces a running sandbox's egress rules (E2B PUT /sandboxes/{id}/network).
func (s *Service) SetNetwork(ctx context.Context, projectID, id string, n *Network) error {
	if err := n.Validate(); err != nil {
		return err
	}
	if err := s.applyEgress(ctx, projectID, id, n); err != nil {
		return err
	}
	var ann any // nil removes the annotation (merge patch)
	if n != nil {
		ann = n.stored()
	}
	_, err := s.api.MergePatchCR(ctx, CRGroup, CRVersion, CRPlural, NamespaceFor(projectID), id,
		map[string]any{"metadata": map[string]any{"annotations": map[string]any{AnnotationNetwork: ann}}})
	return err
}

// Access is what a client needs to talk to a sandbox's envd and ports. Read from the live CR,
// never cached (the cache payload must not carry credentials).
type Access struct {
	EnvdAccessToken    string
	TrafficAccessToken string
	Network            *Network
	Metadata           map[string]string
}

// AccessFor returns the sandbox's tokens and network policy.
func (s *Service) AccessFor(ctx context.Context, projectID, id string) (*Access, error) {
	obj, err := s.get(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	return AccessOf(obj), nil
}

// AccessOf reads the tokens, metadata and network rules from a Sandbox CR (live or saved).
func AccessOf(obj map[string]any) *Access {
	a := &Access{
		TrafficAccessToken: digStr(obj, "spec", "podTemplate", "metadata", "annotations", AnnotationTrafficToken),
		Metadata:           metadataOf(obj),
	}
	if env, ok := firstContainer(obj)["env"].([]any); ok {
		for _, e := range env {
			if m, ok := e.(map[string]any); ok && str(m["name"]) == "PROXCLOUD_ENVD_ACCESS_TOKEN" {
				a.EnvdAccessToken = str(m["value"])
			}
		}
	}
	if raw := digStr(obj, "metadata", "annotations", AnnotationNetwork); raw != "" {
		var n Network
		if json.Unmarshal([]byte(raw), &n) == nil {
			a.Network = &n
		}
	}
	return a
}

func metadataOf(obj map[string]any) map[string]string {
	raw := digStr(obj, "metadata", "annotations", AnnotationMetadata)
	if raw == "" {
		return nil
	}
	var m map[string]string
	_ = json.Unmarshal([]byte(raw), &m)
	return m
}

func newToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// get returns the project's sandbox, refusing objects proxcloud does not own for this
// service+project (a customer can only ever address their own namespace, but the guard keeps a
// mislabelled or hand-made object out of reach).
func (s *Service) get(ctx context.Context, projectID, id string) (map[string]any, error) {
	// IDs come from URLs: anything that is not an sbx- ID never reaches a Kubernetes API path.
	if !ValidID(id) {
		return nil, ErrNotFound
	}
	obj, err := s.api.GetCR(ctx, CRGroup, CRVersion, CRPlural, NamespaceFor(projectID), id)
	if err != nil {
		return nil, err
	}
	if obj == nil || !s.owns(obj, projectID) {
		return nil, ErrNotFound
	}
	return obj, nil
}

// Alive is nil when the sandbox exists and is not being deleted (ErrNotFound otherwise): a sandbox a kill is removing
// still reads with GetSandbox until its pod is gone.
func (s *Service) Alive(ctx context.Context, projectID, id string) error {
	obj, err := s.get(ctx, projectID, id)
	if err == nil && dig(obj, "metadata", "deletionTimestamp") != nil {
		return ErrNotFound
	}
	return err
}

// GetSandbox returns the live data payload of one sandbox.
func (s *Service) GetSandbox(ctx context.Context, projectID, id string) (map[string]any, error) {
	obj, err := s.get(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if dig(obj, "metadata", "deletionTimestamp") != nil {
		return nil, ErrNotFound
	}
	if err := s.pinRunningSince(ctx, obj); err != nil {
		return nil, err
	}
	data := s.observed(sandboxData(obj))
	if data["ready"] != true {
		pod, err := s.api.GetCore(ctx, "pods", NamespaceFor(projectID), id)
		if err != nil {
			return nil, err
		}
		data["startup"] = startupProgress(pod)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data, nil
}

// observed stamps a PENDING payload with when it was read (seenPendingAt): the latest moment the sandbox is known not to
// have been running, which bills a sandbox that ends before any read sees it running (MarkVanished).
func (s *Service) observed(d map[string]any) map[string]any {
	if d["status"] == StatusPending {
		d["seenPendingAt"] = s.now().UTC().Format(time.RFC3339)
	}
	return d
}

// pinRunningSince commits Ready+TTL only after a UID-scoped candidate is durable.
// A retry after an ambiguous/failed final patch must retain that candidate across
// Ready flaps or replicas. Initial candidate writes that never persist cannot prove
// a historical observation; they return unavailable rather than claim readiness.
func (s *Service) pinRunningSince(ctx context.Context, obj map[string]any) error {
	if digStr(obj, "metadata", "annotations", AnnotationRunningSince) != "" {
		return nil
	}
	pending := digStr(obj, "metadata", "annotations", AnnotationStartupPending) == "true"
	candidate := digStr(obj, "metadata", "annotations", AnnotationReadyCandidate)
	if !conditionTrue(obj, "Ready") && (!pending || candidate == "") {
		return nil
	}
	rv, uid := digStr(obj, "metadata", "resourceVersion"), digStr(obj, "metadata", "uid")
	if rv == "" || uid == "" {
		return fmt.Errorf("sandbox: ready identity/version missing")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if dig(obj, "metadata", "deletionTimestamp") != nil {
		return ErrNotFound
	}
	at := conditionTransition(obj, "Ready")
	if pending {
		if candidate != "" {
			if digStr(obj, "metadata", "annotations", AnnotationReadyCandidateUID) != uid {
				return fmt.Errorf("sandbox: ready candidate identity changed")
			}
			at = candidate
		}
		readyAt, err := time.Parse(time.RFC3339, at)
		oldEnd, e := time.Parse(time.RFC3339, endOf(obj))
		if err != nil || e != nil || readyAt.After(s.now()) {
			return context.DeadlineExceeded
		}
		if !s.now().Before(oldEnd) {
			return errStartupLifetimeExpired
		}
		if candidate == "" {
			patch := map[string]any{"metadata": map[string]any{"uid": uid, "resourceVersion": rv, "annotations": map[string]any{AnnotationReadyCandidate: at, AnnotationReadyCandidateUID: uid}}}
			observed, err := s.api.MergePatchCR(ctx, CRGroup, CRVersion, CRPlural, digStr(obj, "metadata", "namespace"), digStr(obj, "metadata", "name"), patch)
			if err != nil {
				return err
			}
			if digStr(observed, "metadata", "uid") != uid || digStr(observed, "metadata", "annotations", AnnotationReadyCandidateUID) != uid || digStr(observed, "metadata", "annotations", AnnotationReadyCandidate) == "" {
				return fmt.Errorf("sandbox: durable ready candidate was not observed")
			}
			// Read the authoritative post-CAS state, including its new resourceVersion.
			for k, v := range observed {
				obj[k] = v
			}
			return s.pinRunningSince(ctx, obj)
		}
	}
	readyAt, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return fmt.Errorf("sandbox: ready timestamp missing or invalid")
	}
	annPatch := map[string]any{AnnotationRunningSince: at}
	patch := map[string]any{"metadata": map[string]any{"uid": uid, "resourceVersion": rv, "annotations": annPatch}}
	if pending {
		seconds, err := strconv.Atoi(digStr(obj, "metadata", "annotations", AnnotationRuntimeSeconds))
		if err != nil || seconds < 1 || seconds > s.cfg.Limits.MaxTimeoutSeconds {
			return fmt.Errorf("sandbox: runtime timeout missing")
		}
		end := readyAt.Add(time.Duration(seconds) * time.Second)
		// Even a persisted candidate does not grant access after its real runtime end.
		if !s.now().Before(end) {
			return errStartupLifetimeExpired
		}
		annPatch[AnnotationStartupPending] = nil
		if digStr(obj, "metadata", "annotations", AnnotationAutoPause) == "true" {
			annPatch[AnnotationEndAt] = end.UTC().Format(time.RFC3339)
			end = end.Add(AutoPauseGrace)
		}
		patch["spec"] = map[string]any{"shutdownTime": end.UTC().Format(time.RFC3339)}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	observed, err := s.api.MergePatchCR(ctx, CRGroup, CRVersion, CRPlural, digStr(obj, "metadata", "namespace"), digStr(obj, "metadata", "name"), patch)
	if err != nil {
		return err
	}
	if digStr(observed, "metadata", "uid") != uid || digStr(observed, "metadata", "annotations", AnnotationRunningSince) != at || digStr(observed, "metadata", "annotations", AnnotationStartupPending) == "true" {
		return fmt.Errorf("sandbox: ready lifetime commit was not observed")
	}
	// Update only after the server confirms the exact identity and lifetime commit.
	for k, v := range observed {
		obj[k] = v
	}
	return ctx.Err()
}

// DeleteSandbox deletes one sandbox. Already gone = success.
func (s *Service) DeleteSandbox(ctx context.Context, projectID, id string) error {
	if _, err := s.get(ctx, projectID, id); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	return s.api.DeleteCR(ctx, CRGroup, CRVersion, CRPlural, NamespaceFor(projectID), id)
}

// SetTimeout moves the sandbox's end to now+timeoutSeconds (keepalive / shorten). An auto-pause
// sandbox moves its end-at, and its shutdownTime to end-at + AutoPauseGrace.
func (s *Service) SetTimeout(ctx context.Context, projectID, id string, timeoutSeconds int) (map[string]any, error) {
	cur, err := s.get(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	if !conditionTrue(cur, "Ready") && digStr(cur, "metadata", "annotations", AnnotationStartupPending) == "true" {
		return nil, ErrNotRunning
	}
	if err := s.pinRunningSince(ctx, cur); err != nil {
		return nil, err
	}
	shutdown, err := ShutdownTimeFor(s.cfg, s.now(), timeoutSeconds)
	if err != nil {
		return nil, err
	}
	patch := map[string]any{"spec": map[string]any{"shutdownTime": shutdown.Format(time.RFC3339)}}
	if digStr(cur, "metadata", "annotations", AnnotationAutoPause) == "true" {
		patch["metadata"] = map[string]any{"annotations": map[string]any{AnnotationEndAt: shutdown.Format(time.RFC3339)}}
		patch["spec"] = map[string]any{"shutdownTime": shutdown.Add(AutoPauseGrace).Format(time.RFC3339)}
	}
	obj, err := s.api.MergePatchCR(ctx, CRGroup, CRVersion, CRPlural, NamespaceFor(projectID), id, patch)
	if err != nil {
		return nil, err
	}
	return sandboxData(obj), nil
}

// ShutdownAt sets the time the cluster removes the sandbox (spec.shutdownTime), outside the timeout limits: a pause
// holds a sandbox past its end until its image is ready, and puts the old time back if the pause fails. Its end-at
// (autoPause) stays as it is.
func (s *Service) ShutdownAt(ctx context.Context, projectID, id string, t time.Time) error {
	if _, err := s.get(ctx, projectID, id); err != nil {
		return err
	}
	_, err := s.api.MergePatchCR(ctx, CRGroup, CRVersion, CRPlural, NamespaceFor(projectID), id,
		map[string]any{"spec": map[string]any{"shutdownTime": t.UTC().Format(time.RFC3339)}})
	return err
}

// Exec limits. The output cap keeps one call's response bounded; long-running work belongs in
// a background process the agent polls.
const (
	DefaultExecTimeout = 60 * time.Second
	MaxExecTimeout     = 10 * time.Minute
	MaxExecOutput      = 1 << 20 // per stream
	maxExecStdin       = 1 << 20
	// execKillGrace is how much longer than its command a call under `sandbox-init -exec` may take, so that the answer
	// of a command killed at its timeout, with what it wrote until then, still arrives.
	execKillGrace = 5 * time.Second
)

// AnnotationExecKill keeps whether the sandbox's sandbox-init has -exec ("true" or "false"): Exec asks once.
const AnnotationExecKill = "proxcloud.io/exec-kill"

// ErrNotRunning: exec on a sandbox that is not Ready yet.
var ErrNotRunning = errors.New("sandbox is not running yet")

// Exec runs one command in the sandbox and waits for it (bounded by timeout). stdin may be nil.
// The command runs inside gVisor as the image's user; nothing here reaches the node.
//
// The exec API of Kubernetes ends a call without ending its process, so the command runs under `sandbox-init -exec`
// (cmd/sandbox-init/exec.go), which kills it and its process group at the timeout. That answer is
// context.DeadlineExceeded together with the result: what the command wrote until then.
//
// A node's runtime may be older than -exec. Whether this sandbox's has it is asked once, with `sandbox-init -ready
// -exec`, which carries nothing of the caller and which every runtime answers without side effects, and the answer is
// kept on the CR (AnnotationExecKill). Without -exec the command runs as it is, and nothing ends it at the timeout.
// A question that got no answer is ErrExecNotRun or, when it only failed, counts as "without -exec" for this call;
// neither is kept.
func (s *Service) Exec(ctx context.Context, projectID, id string, cmd []string, stdin []byte, timeout time.Duration) (*kamajik8s.ExecResult, error) {
	if len(cmd) == 0 {
		return nil, fmt.Errorf("%w: command is required", ErrBadExec)
	}
	if len(stdin) > maxExecStdin {
		return nil, fmt.Errorf("%w: stdin is larger than %d bytes", ErrBadExec, maxExecStdin)
	}
	if timeout <= 0 {
		timeout = DefaultExecTimeout
	}
	if timeout > MaxExecTimeout {
		return nil, fmt.Errorf("%w: timeoutSeconds must be at most %d", ErrBadExec, int(MaxExecTimeout.Seconds()))
	}
	obj, err := s.get(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	if !conditionTrue(obj, "Ready") {
		return nil, ErrNotRunning
	}
	// agent-sandbox names the pod after the Sandbox; "main" is the container BuildCR renders.
	ns, helper := NamespaceFor(projectID), RuntimeMountPath+"/sandbox-init"
	ann := map[string]any{}
	kill := digStr(obj, "metadata", "annotations", AnnotationExecKill)
	if kill == "" {
		pctx, pcancel := context.WithTimeout(ctx, execKillGrace)
		probe, err := s.api.Exec(pctx, ns, id, "main", []string{helper, "-ready", "-exec"}, nil, 0)
		pcancel()
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			return nil, fmt.Errorf("%w: the sandbox did not answer in time; try again", ErrExecNotRun)
		case err != nil:
			// No helper in the pod, or the question did not get through: as without -exec, and the next exec asks again.
		case probe.ExitCode == sandboxenv.ExecSupported:
			kill = "true"
		case probe.ExitCode >= 0 && probe.ExitCode <= 2: // the ready check, or arguments it does not know
			kill = "false"
		}
		if kill != "" { // any other exit says nothing about the runtime and is not kept
			ann[AnnotationExecKill] = kill
		}
	}
	deadline, argv := timeout, cmd
	if kill == "true" {
		deadline, argv = timeout+execKillGrace, append([]string{helper, "-exec", timeout.String()}, cmd...)
	}
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	// Record trusted native exec activity before and after the call (never its command/output).
	mark := func(at time.Time) error {
		ann[AnnotationLastExec] = at.UTC().Format(time.RFC3339Nano)
		_, err := s.api.MergePatchCR(context.WithoutCancel(ctx), CRGroup, CRVersion, CRPlural, ns, id, map[string]any{"metadata": map[string]any{"annotations": ann}})
		return err
	}
	if err := mark(s.now().Add(timeout)); err != nil {
		return nil, err
	}
	defer func() { _ = mark(s.now()) }()
	start := s.now()
	res, err := s.api.Exec(ctx, ns, id, "main", argv, stdin, MaxExecOutput)
	if err != nil || kill != "true" {
		return res, err
	}
	// sandbox-init has only the command's own streams and exit code to answer on, so a command can imitate these
	// answers, and then gets them for itself and nothing more.
	switch {
	case res.ExitCode == 2 && strings.HasPrefix(res.Stderr, sandboxenv.ExecUnknownPrefix):
		// The runtime under this sandbox was replaced by one without -exec after it had answered: nothing ran. The
		// answer is dropped with the patch that records the exec, and the command is not run again here.
		// ponytail: a command that prints this prefix and exits 2 gets this 503 for itself, once, and one more
		// question to the runtime on its next exec; nothing more.
		ann[AnnotationExecKill] = nil
		return nil, fmt.Errorf("%w: the sandbox's runtime changed; try again", ErrExecNotRun)
	case res.ExitCode == sandboxenv.ExecFailed && strings.HasPrefix(res.Stderr, sandboxenv.ExecFailedPrefix):
		// The 400 the API server gave for a command that cannot be started, before -exec stood in between. Fixed
		// words: nothing of the stream is passed on as the error.
		return nil, &kamajik8s.APIError{Status: http.StatusBadRequest, Message: "exec failed: the command could not be started (is its executable in the image?)"}
	case res.ExitCode == sandboxenv.ExecTimedOut && s.now().Sub(start) >= timeout:
		// ponytail: a command that itself exits 124 at the very limit reads as killed; before the limit 124 is its own
		// exit code. A status file written by sandbox-init if the two must ever be told apart.
		return res, fmt.Errorf("exec: %w", context.DeadlineExceeded)
	}
	return res, nil
}

// ErrBadExec: an invalid exec request (400).
var ErrBadExec = errors.New("invalid exec request")

// ErrExecNotRun: the sandbox could not be asked or its runtime changed, and nothing of the caller's ran (503, retry).
var ErrExecNotRun = errors.New("the command was not run")

// ListSandboxes returns the project's live sandboxes as cache payloads keyed by id.
func (s *Service) ListSandboxes(ctx context.Context, projectID string) (map[string]map[string]any, error) {
	items, err := s.live(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]any, len(items))
	for _, it := range items {
		if id := digStr(it, "metadata", "name"); id != "" {
			if err := s.pinRunningSince(ctx, it); err != nil {
				return nil, err
			}
			out[id] = s.observed(sandboxData(it))
		}
	}
	return out, nil
}

func (s *Service) owns(obj map[string]any, projectID string) bool {
	return digStr(obj, "metadata", "labels", LabelManagedBy) == ManagedByValue &&
		digStr(obj, "metadata", "labels", LabelService) == s.serviceID &&
		digStr(obj, "metadata", "labels", LabelProject) == projectID
}

// Status values in the cached payload. A DELETED row carries its end (endedAt), which the charge bills up to (see
// MarkDeleted and MarkVanished).
const (
	StatusPending = "PENDING"
	StatusRunning = "RUNNING"
	StatusDeleted = "DELETED"
)

// MarkDeleted turns a cached payload into its final state: status DELETED, endedAt = end.
func MarkDeleted(d map[string]any, end time.Time) map[string]any {
	out := make(map[string]any, len(d)+2)
	for k, v := range d {
		out[k] = v
	}
	out["status"] = StatusDeleted
	out["endedAt"] = end.UTC().Format(time.RFC3339)
	return out
}

// sandboxData maps a Sandbox CR to the cached `data` payload. Environment VALUES are never
// copied (customers pass secrets that way); only the variable names are kept.
func sandboxData(obj map[string]any) map[string]any {
	c := firstContainer(obj)
	status := StatusPending
	runningSince := digStr(obj, "metadata", "annotations", AnnotationRunningSince)
	if runningSince != "" {
		// Started once: it stays billable while its pod exists, even through a container restart.
		status = StatusRunning
	} else if conditionTrue(obj, "Ready") && digStr(obj, "metadata", "annotations", AnnotationStartupPending) != "true" {
		status = StatusRunning
		runningSince = conditionTransition(obj, "Ready")
	}
	d := map[string]any{
		"name":            digStr(obj, "metadata", "annotations", AnnotationDisplayName),
		"template":        digStr(obj, "metadata", "annotations", AnnotationTemplate),
		"image":           str(c["image"]),
		"cpu":             intOf(dig(c, "resources", "limits", "cpu")),
		"memoryGiB":       memGiB(dig(c, "resources", "limits", "memory")),
		"gpuCount":        intOf(dig(c, "resources", "limits", ResourceGPU)),
		"gpuModel":        digStr(obj, "spec", "podTemplate", "spec", "nodeSelector", LabelGPU),
		"status":          status,
		"ready":           conditionTrue(obj, "Ready") && digStr(obj, "metadata", "annotations", AnnotationStartupPending) != "true",
		"shutdownTime":    endOf(obj),
		"egressBandwidth": digStr(obj, "spec", "podTemplate", "metadata", "annotations", "kubernetes.io/egress-bandwidth"),
	}
	if digStr(obj, "metadata", "annotations", AnnotationRuntimeSeconds) != "" {
		d["runtimeClock"] = "ready"
	}
	if created := digStr(obj, "metadata", "creationTimestamp"); created != "" {
		d["startedAt"] = created
	}
	// runningSince is when the sandbox became Ready: billing starts here, not at create.
	if runningSince != "" {
		d["runningSince"] = runningSince
	}
	var envNames []any
	if env, ok := c["env"].([]any); ok {
		for _, e := range env {
			if m, ok := e.(map[string]any); ok && !strings.HasPrefix(str(m["name"]), "PROXCLOUD_") && str(m["name"]) != "E2B_SANDBOX_ID" {
				envNames = append(envNames, str(m["name"]))
			}
		}
	}
	if md := metadataOf(obj); len(md) > 0 {
		d["metadata"] = md
	}
	// The outbound rules are not a secret: the console shows them. Absent = none were set (open internet).
	if n := AccessOf(obj).Network; n != nil {
		d["network"] = n.View()
	}
	d["publicTraffic"] = digStr(obj, "spec", "podTemplate", "metadata", "annotations", AnnotationTrafficToken) == ""
	if len(envNames) > 0 {
		d["envNames"] = envNames
	}
	return d
}

// endOf is when the sandbox ends for the customer (and billing): end-at for auto-pause
// sandboxes, else shutdownTime.
func endOf(obj map[string]any) string {
	if e := digStr(obj, "metadata", "annotations", AnnotationEndAt); e != "" {
		return e
	}
	return digStr(obj, "spec", "shutdownTime")
}

// Due is one auto-pause sandbox whose end has passed.
type Due struct{ ProjectID, ID string }

// DueForAutoPause lists this service's auto-pause sandboxes past their end-at.
func (s *Service) DueForAutoPause(ctx context.Context) ([]Due, error) {
	items, err := s.listCRsAll(ctx, CRGroup, CRVersion, CRPlural, LabelManagedBy+"="+ManagedByValue+","+LabelService+"="+s.serviceID)
	if err != nil {
		return nil, err
	}
	var out []Due
	for _, it := range items {
		if digStr(it, "metadata", "annotations", AnnotationAutoPause) != "true" || digStr(it, "metadata", "annotations", AnnotationStartupPending) == "true" || dig(it, "metadata", "deletionTimestamp") != nil {
			continue
		}
		end, err := time.Parse(time.RFC3339, digStr(it, "metadata", "annotations", AnnotationEndAt))
		if err == nil && !end.After(s.now()) {
			out = append(out, Due{ProjectID: digStr(it, "metadata", "labels", LabelProject), ID: digStr(it, "metadata", "name")})
		}
	}
	return out, nil
}

// RegistryRefsInUse lists every image the cluster references right now: the containers of every
// Sandbox CR (any labels, terminating ones too) and the source/destination refs of build and
// snapshot pods in sbx-build. Registry pruning must keep all of them.
func (s *Service) RegistryRefsInUse(ctx context.Context) ([]string, error) {
	crs, err := s.listCRsAll(ctx, CRGroup, CRVersion, CRPlural, "")
	if err != nil {
		return nil, err
	}
	var refs []string
	for _, cr := range crs {
		cs, _ := dig(cr, "spec", "podTemplate", "spec", "containers").([]any)
		for _, c := range cs {
			if m, ok := c.(map[string]any); ok {
				refs = append(refs, str(m["image"]))
			}
		}
	}
	pods, err := s.buildPods(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, p := range pods {
		for _, k := range []string{"initContainers", "containers"} {
			cs, _ := dig(p, "spec", k).([]any)
			for _, c := range cs {
				m, _ := c.(map[string]any)
				env, _ := m["env"].([]any)
				for _, e := range env {
					em, _ := e.(map[string]any)
					switch str(em["name"]) {
					case "SRC", "BASE", "DEST":
						refs = append(refs, str(em["value"]))
					}
				}
				args, _ := m["args"].([]any)
				for _, a := range args {
					if v := str(a); s.cfg.fromTemplateRegistry(v) {
						refs = append(refs, v)
					} else if d, ok := strings.CutPrefix(v, "--destination="); ok {
						refs = append(refs, d)
					}
				}
			}
		}
	}
	warmRefs, err := s.WarmRegistryRefs(ctx)
	if err != nil {
		return nil, err
	} // unknown intent must block registry pruning
	refs = append(refs, warmRefs...)
	return refs, nil
}

func gpuCount(obj map[string]any) int {
	return intOf(dig(firstContainer(obj), "resources", "limits", ResourceGPU))
}

func firstContainer(obj map[string]any) map[string]any {
	cs, _ := dig(obj, "spec", "podTemplate", "spec", "containers").([]any)
	if len(cs) == 0 {
		return map[string]any{}
	}
	c, _ := cs[0].(map[string]any)
	if c == nil {
		return map[string]any{}
	}
	return c
}

func conditionTrue(obj map[string]any, typ string) bool {
	conds, _ := dig(obj, "status", "conditions").([]any)
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if str(m["type"]) == typ {
			return str(m["status"]) == "True"
		}
	}
	return false
}

// conditionTransition is the condition's lastTransitionTime ("" when absent).
func conditionTransition(obj map[string]any, typ string) string {
	conds, _ := dig(obj, "status", "conditions").([]any)
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if str(m["type"]) == typ {
			return str(m["lastTransitionTime"])
		}
	}
	return ""
}

func dig(m map[string]any, path ...string) any {
	var cur any = m
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

func digStr(m map[string]any, path ...string) string { return str(dig(m, path...)) }

func str(v any) string {
	s, _ := v.(string)
	return s
}

// intOf reads a quantity that proxcloud itself wrote: a plain integer, as string or number.
func intOf(v any) int {
	switch x := v.(type) {
	case string:
		n, _ := strconv.Atoi(x)
		return n
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	}
	return 0
}

// memGiB reads "<n>Gi" (the only memory form BuildCR writes).
func memGiB(v any) int {
	s := str(v)
	if len(s) > 2 && s[len(s)-2:] == "Gi" {
		n, _ := strconv.Atoi(s[:len(s)-2])
		return n
	}
	return 0
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
