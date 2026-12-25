package kamajik8s

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// API paths for the kinds this client touches. Group/version pins:
//   - argoproj.io/v1alpha1 Application (ArgoCD — stable since 2018, no v1 planned)
//   - kamaji.clastix.io/v1alpha1 TenantControlPlane
//   - cluster.x-k8s.io/v1beta2 Cluster API (MachineDeployment)
const (
	pathApplications        = "/apis/argoproj.io/v1alpha1/namespaces/%s/applications"
	pathTenantControlPlanes = "/apis/kamaji.clastix.io/v1alpha1/namespaces/%s/tenantcontrolplanes"
	pathMachineDeployments  = "/apis/cluster.x-k8s.io/v1beta2/namespaces/%s/machinedeployments"
	pathSecrets             = "/api/v1/namespaces/%s/secrets"
	pathServices            = "/api/v1/namespaces/%s/services"
	pathNetworkPolicies     = "/apis/networking.k8s.io/v1/namespaces/%s/networkpolicies"
	pathVPAs                = "/apis/autoscaling.k8s.io/v1/namespaces/%s/verticalpodautoscalers"
	pathNamespaces          = "/api/v1/namespaces"
	fieldManager            = "proxcloud"
)

// Client is the minimal management-cluster API client. Safe for concurrent use.
type Client struct {
	rc   *restConfig
	http *http.Client
}

// New builds a Client from a raw kubeconfig (the provider secret's `kubeconfig` field).
func New(kubeconfigYAML string) (*Client, error) {
	rc, err := parseKubeconfig([]byte(kubeconfigYAML))
	if err != nil {
		return nil, err
	}
	return &Client{rc: rc, http: rc.httpClient()}, nil
}

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// NewInCluster builds a Client from the pod's service account (token + CA) and
// KUBERNETES_SERVICE_HOST/PORT. The token file is re-read periodically.
func NewInCluster() (*Client, error) {
	return newInCluster(saDir, os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT"))
}

func newInCluster(dir, host, port string) (*Client, error) {
	if host == "" || port == "" {
		return nil, errors.New("in-cluster: KUBERNETES_SERVICE_HOST/PORT not set")
	}
	ca, err := os.ReadFile(dir + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("in-cluster: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("in-cluster: ca.crt has no PEM certs")
	}
	rc := &restConfig{
		server:    "https://" + net.JoinHostPort(host, port),
		tlsCfg:    &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool},
		timeout:   30 * time.Second,
		tokenFile: dir + "/token",
	}
	if rc.bearer() == "" {
		return nil, errors.New("in-cluster: empty service account token")
	}
	return &Client{rc: rc, http: rc.httpClient()}, nil
}

// ErrUnreachable wraps transport failures (dial, TLS, timeout): the API server never answered.
// Callers map it to "service unavailable" instead of an internal error.
var ErrUnreachable = errors.New("kubernetes api unreachable")

// NotFound reports whether err is a Kubernetes 404 (returned as *APIError).
func NotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// APIError is a non-2xx Kubernetes API response.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("kubernetes api: %d: %s", e.Status, e.Message) }

// do runs one API call. body != nil is JSON-encoded. contentType overrides the default
// application/json (server-side apply needs application/apply-patch+yaml — JSON is valid YAML,
// so the payload stays JSON). 2xx with a body decodes into map[string]any; 404 on GET/DELETE
// returns (nil, *APIError{404}).
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body any, contentType string) (map[string]any, error) {
	return c.doH(ctx, method, path, query, body, contentType, nil)
}

// CreateNodeDryRunAs asks the API server to create node as user in groups (impersonation) with
// dryRun=All: authorization and admission run, nothing is stored. It probes what a node's own
// credential may do, e.g. whether NodeRestriction is on (the sandbox release gate).
func (c *Client) CreateNodeDryRunAs(ctx context.Context, user string, groups []string, node map[string]any) error {
	hdr := http.Header{"Impersonate-User": {user}, "Impersonate-Group": groups}
	_, err := c.doH(ctx, http.MethodPost, "/api/v1/nodes", url.Values{"dryRun": {"All"}}, node, "", hdr)
	return err
}

// doH is do with extra request headers.
func (c *Client) doH(ctx context.Context, method, path string, query url.Values, body any, contentType string, hdr http.Header) (map[string]any, error) {
	u := strings.TrimRight(c.rc.server, "/") + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("kubernetes api: encode body: %w", err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return nil, err
	}
	if body != nil {
		if contentType == "" {
			contentType = "application/json"
		}
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Accept", "application/json")
	if t := c.rc.bearer(); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		msg := string(raw)
		var status struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &status) == nil && status.Message != "" {
			msg = status.Message
		}
		return nil, &APIError{Status: res.StatusCode, Message: msg}
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("kubernetes api: decode response: %w", err)
	}
	return out, nil
}

// apply server-side-applies obj (which must carry apiVersion/kind/metadata.name) at path/{name}.
// force=true takes field ownership from any previous manager — proxcloud is the single writer for
// everything it applies, so conflicts always resolve our way.
func (c *Client) apply(ctx context.Context, path, name string, obj map[string]any) (map[string]any, error) {
	q := url.Values{"fieldManager": {fieldManager}, "force": {"true"}}
	return c.do(ctx, http.MethodPatch, path+"/"+name, q, obj, "application/apply-patch+yaml")
}

// get returns the object, or (nil, nil) when it does not exist: a 404 alone. A 2xx without an object (an empty
// body, a 204, null) is an error, never taken for absent.
func (c *Client) get(ctx context.Context, path, name string) (map[string]any, error) {
	out, err := c.do(ctx, http.MethodGet, path+"/"+name, nil, nil, "")
	if NotFound(err) {
		return nil, nil
	}
	if err == nil && out == nil {
		return nil, fmt.Errorf("kubernetes api: GET %s/%s answered without an object", path, name)
	}
	return out, err
}

// list returns .items of a collection GET (optionally label-filtered).
func (c *Client) list(ctx context.Context, path, labelSelector string) ([]map[string]any, error) {
	var q url.Values
	if labelSelector != "" {
		q = url.Values{"labelSelector": {labelSelector}}
	}
	out, err := c.do(ctx, http.MethodGet, path, q, nil, "")
	if err != nil {
		return nil, err
	}
	items, _ := out["items"].([]any)
	res := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			res = append(res, m)
		}
	}
	return res, nil
}

// delete removes the object; an already-absent object is success (idempotent delete).
func (c *Client) delete(ctx context.Context, path, name string) error {
	_, err := c.do(ctx, http.MethodDelete, path+"/"+name, nil, nil, "")
	if NotFound(err) {
		return nil
	}
	return err
}

// EnsureNamespace applies the namespace with the given labels (create-or-update). annotations may be nil, and then
// the namespace is applied without any, as before they existed here.
func (c *Client) EnsureNamespace(ctx context.Context, name string, labels, annotations map[string]string) error {
	meta := map[string]any{"name": name, "labels": toAny(labels)}
	if len(annotations) > 0 {
		meta["annotations"] = toAny(annotations)
	}
	_, err := c.apply(ctx, pathNamespaces, name, map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   meta,
	})
	return err
}

// LabelPlatformRole names the platform node group a namespace with a NamespacePlacement is pinned to (kamaji, dbaas).
const LabelPlatformRole = "proxcloud.io/platform-role"

// The namespace annotations of the PodNodeSelector and PodTolerationRestriction admission plugins.
const (
	annotationNodeSelector       = "scheduler.alpha.kubernetes.io/node-selector"
	annotationDefaultTolerations = "scheduler.alpha.kubernetes.io/defaultTolerations"
)

// NamespacePlacement pins every pod of a namespace to a node group, whatever the chart that made the pod renders: the
// API server merges NodeSelector into each pod (and refuses one that conflicts) and adds Tolerations to it. Only an API
// server that runs both admission plugins does that; on any other the annotations change nothing.
type NamespacePlacement struct {
	NodeSelector map[string]string
	// Tolerations are Kubernetes toleration objects, passed on unchanged once Validate has checked them.
	Tolerations []map[string]any
}

// Annotations renders the placement as namespace annotations; nil when it is empty.
func (p NamespacePlacement) Annotations() map[string]string {
	out := map[string]string{}
	if len(p.NodeSelector) > 0 {
		pairs := make([]string, 0, len(p.NodeSelector))
		for _, k := range slices.Sorted(maps.Keys(p.NodeSelector)) {
			pairs = append(pairs, k+"="+p.NodeSelector[k])
		}
		out[annotationNodeSelector] = strings.Join(pairs, ",")
	}
	if len(p.Tolerations) > 0 {
		b, _ := json.Marshal(p.Tolerations) // decoded from the provider's JSON config, so it encodes
		out[annotationDefaultTolerations] = string(b)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

var (
	labelKeyRE   = regexp.MustCompile(`^([a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?/)?[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	labelValueRE = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?)?$`)
)

// Validate refuses a selector that is not label keys and values: the plugin splits the annotation on "," and "=", so
// anything else would pin the pods to a different selector than the one configured. It refuses a toleration the API
// server would refuse too, or one with a field it would drop: nothing checks the annotation when the namespace is
// applied, and the plugin parses it on every pod create there, so a bad one would refuse every pod in the namespace.
func (p NamespacePlacement) Validate() error {
	for k, v := range p.NodeSelector {
		if !labelKeyRE.MatchString(k) || !labelValueRE.MatchString(v) {
			return fmt.Errorf("nodeSelector %q=%q is not a label key and value", k, v)
		}
	}
	if len(p.Tolerations) == 0 {
		return nil
	}
	b, err := json.Marshal(p.Tolerations)
	if err != nil {
		return fmt.Errorf("tolerations: %w", err)
	}
	// The fields of a core/v1 Toleration, decoded the way the plugin decodes the annotation.
	var ts []struct {
		Key, Operator, Value, Effect string
		TolerationSeconds            *int64
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ts); err != nil {
		return fmt.Errorf("tolerations: %w", err)
	}
	// The checks of the API server's pod validation (ValidateTolerations).
	for i, t := range ts {
		var bad string
		switch {
		case t.Key == "" && t.Operator != "Exists":
			bad = "an empty key needs operator Exists"
		case t.Key != "" && !labelKeyRE.MatchString(t.Key):
			bad = "key is not a label key"
		case !slices.Contains([]string{"", "Equal", "Exists"}, t.Operator):
			bad = "operator is not Equal or Exists"
		case t.Operator == "Exists" && t.Value != "":
			bad = "operator Exists takes no value"
		case !labelValueRE.MatchString(t.Value):
			bad = "value is not a label value"
		case !slices.Contains([]string{"", "NoSchedule", "PreferNoSchedule", "NoExecute"}, t.Effect):
			bad = "effect is not NoSchedule, PreferNoSchedule or NoExecute"
		case t.TolerationSeconds != nil && t.Effect != "NoExecute":
			bad = "tolerationSeconds needs effect NoExecute"
		}
		if bad != "" {
			return fmt.Errorf("tolerations[%d]: %s", i, bad)
		}
	}
	return nil
}

// GetNamespace returns the namespace object, or nil when absent.
func (c *Client) GetNamespace(ctx context.Context, name string) (map[string]any, error) {
	return c.get(ctx, pathNamespaces, name)
}

// ListNamespaces lists the namespaces matching labelSelector.
func (c *Client) ListNamespaces(ctx context.Context, labelSelector string) ([]map[string]any, error) {
	return c.list(ctx, pathNamespaces, labelSelector)
}

// DeleteNamespace removes the namespace (absent = success). Kubernetes finalizes the delete
// asynchronously, cascading to everything still inside.
func (c *Client) DeleteNamespace(ctx context.Context, name string) error {
	return c.delete(ctx, pathNamespaces, name)
}

// ApplySecret applies an Opaque secret with stringData (create-or-update). annotations may be nil.
func (c *Client) ApplySecret(ctx context.Context, ns, name string, stringData map[string]string, labels, annotations map[string]string) error {
	meta := map[string]any{"name": name, "namespace": ns, "labels": toAny(labels)}
	if len(annotations) > 0 {
		meta["annotations"] = toAny(annotations)
	}
	_, err := c.apply(ctx, fmt.Sprintf(pathSecrets, ns), name, map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   meta,
		"type":       "Opaque",
		"stringData": toAny(stringData),
	})
	return err
}

// ApplyResourceSetSecret writes a Secret a ClusterResourceSet may deliver into a workload cluster: the
// type is what CAPI insists on, and a Secret's type is immutable, so it cannot be a later patch.
func (c *Client) ApplyResourceSetSecret(ctx context.Context, ns, name string, stringData, labels map[string]string) error {
	_, err := c.apply(ctx, fmt.Sprintf(pathSecrets, ns), name, map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": name, "namespace": ns, "labels": toAny(labels)},
		"type":       "addons.cluster.x-k8s.io/resource-set",
		"stringData": toAny(stringData),
	})
	return err
}

// ListSecrets lists secrets in ns filtered by labelSelector, as full objects (metadata incl.
// labels/annotations — the orphan-finalize scan reads names and timestamps off them).
func (c *Client) ListSecrets(ctx context.Context, ns, labelSelector string) ([]map[string]any, error) {
	return c.list(ctx, fmt.Sprintf(pathSecrets, ns), labelSelector)
}

// ListSecretsAllNamespaces lists label-matched secrets across EVERY namespace (GET
// /api/v1/secrets) — the service-level orphan sweep, which must find leftovers of projects
// whose proxcloud doc is already gone (scheduled deletion) and so cannot be enumerated per
// project. metadata.namespace on each item routes the follow-up calls.
func (c *Client) ListSecretsAllNamespaces(ctx context.Context, labelSelector string) ([]map[string]any, error) {
	return c.list(ctx, "/api/v1/secrets", labelSelector)
}

// GetSecretData returns the base64-decoded .data of a secret, or nil when absent.
func (c *Client) GetSecretData(ctx context.Context, ns, name string) (map[string][]byte, error) {
	obj, err := c.get(ctx, fmt.Sprintf(pathSecrets, ns), name)
	if err != nil || obj == nil {
		return nil, err
	}
	data, _ := obj["data"].(map[string]any)
	out := make(map[string][]byte, len(data))
	for k, v := range data {
		s, _ := v.(string)
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, fmt.Errorf("secret %s/%s: decode %q: %w", ns, name, k, err)
		}
		out[k] = b
	}
	return out, nil
}

// SecretAnnotations reads the annotations of one Secret by its name, and hands on nothing of what it holds. nil when there
// is no such Secret, or it has none.
func (c *Client) SecretAnnotations(ctx context.Context, ns, name string) (map[string]string, error) {
	obj, err := c.get(ctx, fmt.Sprintf(pathSecrets, ns), name)
	if err != nil || obj == nil {
		return nil, err
	}
	meta, _ := obj["metadata"].(map[string]any)
	raw, _ := meta["annotations"].(map[string]any)
	var out map[string]string
	for k, v := range raw {
		if out == nil {
			out = map[string]string{}
		}
		out[k] = strValue(v)
	}
	return out, nil
}

// GetSecret reads one Secret by its name: its type and its base64-decoded .data. found is false when there is none.
// It is the load balancer controller's one read of a Secret (cmd/lb-controller): a GET of a name, never a list.
func (c *Client) GetSecret(ctx context.Context, ns, name string) (typ string, data map[string][]byte, found bool, err error) {
	obj, err := c.get(ctx, fmt.Sprintf(pathSecrets, ns), name)
	if err != nil || obj == nil {
		return "", nil, false, err
	}
	raw, _ := obj["data"].(map[string]any)
	data = make(map[string][]byte, len(raw))
	for k, v := range raw {
		b, err := base64.StdEncoding.DecodeString(strValue(v))
		if err != nil {
			return "", nil, false, fmt.Errorf("secret %s/%s: %s is not base64", ns, name, k)
		}
		data[k] = b
	}
	return strValue(obj["type"]), data, true, nil
}

// AnnotateSecret adds/overwrites annotations on a secret, leaving everything else alone. A JSON
// merge-patch rather than an apply: the secret's data belongs to whoever created it (Kamaji, for
// the kubeconfig secrets proxcloud annotates to trigger a rotation) and must not change owner.
func (c *Client) AnnotateSecret(ctx context.Context, ns, name string, annotations map[string]string) error {
	patch := map[string]any{"metadata": map[string]any{"annotations": toAny(annotations)}}
	_, err := c.do(ctx, http.MethodPatch, fmt.Sprintf(pathSecrets, ns)+"/"+name, nil, patch, "application/merge-patch+json")
	return err
}

// PatchSecretData overwrites individual data keys on an EXISTING secret, leaving type, metadata
// and every other key alone — the AnnotateSecret discipline for payload: an SSA apply onto an
// operator-created secret would both fight its immutable `type` (CNPG mints basic-auth, ApplySecret
// hardcodes Opaque → 422) and retract labels this field manager applied earlier. A merge-patch
// touches only the named keys and never changes owner. 404 (secret not minted yet) surfaces as
// the *APIError so callers can say "not ready".
func (c *Client) PatchSecretData(ctx context.Context, ns, name string, stringData map[string]string) error {
	patch := map[string]any{"stringData": toAny(stringData)}
	_, err := c.do(ctx, http.MethodPatch, fmt.Sprintf(pathSecrets, ns)+"/"+name, nil, patch, "application/merge-patch+json")
	return err
}

// ApplyNetworkPolicy applies a networking.k8s.io/v1 NetworkPolicy (create-or-update; name and
// namespace from its metadata) — the dbaas namespace default-deny leg.
func (c *Client) ApplyNetworkPolicy(ctx context.Context, np map[string]any) error {
	meta, _ := np["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	ns, _ := meta["namespace"].(string)
	if name == "" || ns == "" {
		return fmt.Errorf("networkpolicy: metadata.name/namespace required")
	}
	_, err := c.apply(ctx, fmt.Sprintf(pathNetworkPolicies, ns), name, np)
	return err
}

// DeleteSecret removes a secret (absent = success).
func (c *Client) DeleteSecret(ctx context.Context, ns, name string) error {
	return c.delete(ctx, fmt.Sprintf(pathSecrets, ns), name)
}

// ApplyApplication applies an ArgoCD Application (create-or-update; name/namespace from its metadata).
func (c *Client) ApplyApplication(ctx context.Context, app map[string]any) error {
	meta, _ := app["metadata"].(map[string]any)
	name, _ := meta["name"].(string)
	ns, _ := meta["namespace"].(string)
	if name == "" || ns == "" {
		return fmt.Errorf("application: metadata.name/namespace required")
	}
	_, err := c.apply(ctx, fmt.Sprintf(pathApplications, ns), name, app)
	return err
}

// GetApplication returns the Application, or nil when absent.
func (c *Client) GetApplication(ctx context.Context, ns, name string) (map[string]any, error) {
	return c.get(ctx, fmt.Sprintf(pathApplications, ns), name)
}

// EndSync ends the sync of an Application that began at startedAt (status.operationState), as `argocd app
// terminate-op` does. The patch tests both facts first, so a sync that is over, or a newer one, is left alone: the API
// server then answers 422, which is no error here.
func (c *Client) EndSync(ctx context.Context, ns, name, startedAt string) error {
	const state = "/status/operationState/"
	_, err := c.do(ctx, http.MethodPatch, fmt.Sprintf(pathApplications, ns)+"/"+url.PathEscape(name), nil, []any{
		map[string]any{"op": "test", "path": state + "startedAt", "value": startedAt},
		map[string]any{"op": "test", "path": state + "phase", "value": "Running"},
		map[string]any{"op": "replace", "path": state + "phase", "value": "Terminating"},
	}, "application/json-patch+json")
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnprocessableEntity {
		return nil
	}
	return err
}

// ListApplications lists Applications in ns filtered by labelSelector.
func (c *Client) ListApplications(ctx context.Context, ns, labelSelector string) ([]map[string]any, error) {
	return c.list(ctx, fmt.Sprintf(pathApplications, ns), labelSelector)
}

// DeleteApplication removes the Application. The Application carries ArgoCD's resources-finalizer
// (set at create), so ArgoCD cascades the delete to everything the chart rendered.
func (c *Client) DeleteApplication(ctx context.Context, ns, name string) error {
	return c.delete(ctx, fmt.Sprintf(pathApplications, ns), name)
}

// GetService returns a core/v1 Service, or nil when absent. Read-only: the dbaas provider reads
// the LB ingress IP back off .status.loadBalancer.ingress of chart-rendered LoadBalancer Services.
func (c *Client) GetService(ctx context.Context, ns, name string) (map[string]any, error) {
	return c.get(ctx, fmt.Sprintf(pathServices, ns), name)
}

// PatchService applies a JSON merge patch to a Service: the load balancer controller's finalizer, guarded by the
// metadata.resourceVersion it names (409 when the Service changed since it was read; a merge patch replaces a list whole).
func (c *Client) PatchService(ctx context.Context, ns, name string, patch map[string]any) error {
	_, err := c.do(ctx, http.MethodPatch, fmt.Sprintf(pathServices, ns)+"/"+url.PathEscape(name), nil, patch, "application/merge-patch+json")
	return err
}

// PatchServiceStatus applies a JSON merge patch to a Service's status subresource: its load balancer address.
func (c *Client) PatchServiceStatus(ctx context.Context, ns, name string, patch map[string]any) error {
	_, err := c.do(ctx, http.MethodPatch, fmt.Sprintf(pathServices, ns)+"/"+url.PathEscape(name)+"/status", nil, patch, "application/merge-patch+json")
	return err
}

// GetVPA returns an autoscaling.k8s.io/v1 VerticalPodAutoscaler, or nil when absent (also nil
// when the VPA CRD is not installed — the 404 shape is identical). Read-only: the dbaas
// autoscale tick consumes .status.recommendation; the VPA runs in updateMode Off and never
// mutates pods itself.
func (c *Client) GetVPA(ctx context.Context, ns, name string) (map[string]any, error) {
	return c.get(ctx, fmt.Sprintf(pathVPAs, ns), name)
}

// ListPods lists pods in ns filtered by labelSelector. Read-only: the dbaas GET_LOGS leg finds a
// database's pods with it.
func (c *Client) ListPods(ctx context.Context, ns, labelSelector string) ([]map[string]any, error) {
	return c.list(ctx, fmt.Sprintf("/api/v1/namespaces/%s/pods", ns), labelSelector)
}

// PodLogs returns the tail of one container's stdout. Bounded by design: tailLines caps what
// the apiserver sends (default 500, max 5000) and the response read is capped at 8 MiB, so a
// chatty database cannot stream unbounded output through the API into a browser. Returns raw
// text, not JSON — this subresource does not speak it.
func (c *Client) PodLogs(ctx context.Context, ns, pod, container string, tailLines int) (string, error) {
	if tailLines <= 0 || tailLines > 5000 {
		tailLines = 500
	}
	q := url.Values{}
	q.Set("container", container)
	q.Set("tailLines", strconv.Itoa(tailLines))
	q.Set("timestamps", "true")
	body, err := c.raw(ctx, fmt.Sprintf("/api/v1/namespaces/%s/pods/%s/log?%s", ns, pod, q.Encode()))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// PodLogPrefix reads a bounded prefix, not a sliding tail. Build archives use it so a
// positional SDK cursor never changes meaning as more output arrives. Do not use limitBytes:
// kubelet may select the end of a log with that option. Bound the response locally instead.
func (c *Client) PodLogPrefix(ctx context.Context, ns, pod, container string, maxBytes int) (string, bool, error) {
	if maxBytes <= 0 || maxBytes > 1<<20 {
		maxBytes = 256 << 10
	}
	q := url.Values{"container": {container}, "timestamps": {"true"}}
	path := fmt.Sprintf("/api/v1/namespaces/%s/pods/%s/log?%s", ns, pod, q.Encode())
	body, err := c.rawLimit(ctx, path, int64(maxBytes)+1)
	if err != nil {
		return "", false, err
	}
	truncated := len(body) > maxBytes
	if truncated {
		body = body[:maxBytes]
	}
	return string(body), truncated, nil
}

// raw GETs a path whose response is NOT JSON (pods/log is plain text). Same auth and transport
// as do(), and the same 8 MiB read cap. NO Accept header: the apiserver content-negotiates even
// on pods/log and answers `Accept: text/plain` with 406 — the body is plain text regardless.
func (c *Client) raw(ctx context.Context, path string) ([]byte, error) {
	return c.rawLimit(ctx, path, 8<<20)
}

func (c *Client) rawLimit(ctx context.Context, path string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.rc.server, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	if t := c.rc.bearer(); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 300 {
		return nil, &APIError{Status: res.StatusCode, Message: strings.TrimSpace(string(body))}
	}
	return body, nil
}

// PodProxy GETs path from a plain HTTP port of a pod through the API server, as text.
func (c *Client) PodProxy(ctx context.Context, ns, pod string, port int, path string) ([]byte, error) {
	return c.raw(ctx, fmt.Sprintf("/api/v1/namespaces/%s/pods/http:%s:%d/proxy/%s", ns, pod, port, path))
}

// Readyz asks the API server's /readyz (plain text, not JSON): nil when it answers 2xx.
func (c *Client) Readyz(ctx context.Context) error {
	_, err := c.rawLimit(ctx, "/readyz", 4<<10)
	return err
}

// ListCRs lists any namespaced custom resource by group/version/plural, filtered by
// labelSelector. Read-only escape hatch for CRs that need no typed helper — the dbaas backup
// list, where the kind differs per engine. A missing CRD 404s the same way an empty list does,
// which is the right behaviour: an operator that is not installed simply has no backups.
func (c *Client) ListCRs(ctx context.Context, group, version, plural, ns, labelSelector string) ([]map[string]any, error) {
	items, err := c.list(ctx, crPath(group, version, plural, ns), labelSelector)
	if NotFound(err) {
		return nil, nil
	}
	return items, err
}

// crPath is the namespaced collection path of a custom resource.
func crPath(group, version, plural, ns string) string {
	return fmt.Sprintf("/apis/%s/%s/namespaces/%s/%s", group, version, ns, plural)
}

// ApplyCR server-side-applies a namespaced custom resource (obj carries apiVersion, kind,
// metadata.name and metadata.namespace). Create-or-update, proxcloud as the single field owner.
func (c *Client) ApplyCR(ctx context.Context, group, version, plural string, obj map[string]any) error {
	name, ns := metaNameNS(obj)
	if name == "" || ns == "" {
		return fmt.Errorf("%s: metadata.name/namespace required", plural)
	}
	_, err := c.apply(ctx, crPath(group, version, plural, ns), name, obj)
	return err
}

// GetCR returns a namespaced custom resource, or nil when absent.
func (c *Client) GetCR(ctx context.Context, group, version, plural, ns, name string) (map[string]any, error) {
	return c.get(ctx, crPath(group, version, plural, ns), name)
}

// DeleteCR removes a namespaced custom resource (absent = success).
func (c *Client) DeleteCR(ctx context.Context, group, version, plural, ns, name string) error {
	return c.delete(ctx, crPath(group, version, plural, ns), name)
}

// MergePatchCR applies a JSON merge patch to a namespaced custom resource and returns it.
func (c *Client) MergePatchCR(ctx context.Context, group, version, plural, ns, name string, patch map[string]any) (map[string]any, error) {
	return c.do(ctx, http.MethodPatch, crPath(group, version, plural, ns)+"/"+name, nil, patch, "application/merge-patch+json")
}

// SetScale sets spec.replicas of a namespaced, scalable resource (apps/v1 deployments) through its scale subresource:
// one merge patch, no read before it. The caller needs patch on <plural>/scale and nothing on the resource itself, and
// the write does not meet a server-side apply of the resource that names no replicas.
func (c *Client) SetScale(ctx context.Context, group, version, plural, ns, name string, replicas int) error {
	patch := map[string]any{"spec": map[string]any{"replicas": replicas}}
	_, err := c.do(ctx, http.MethodPatch, crPath(group, version, plural, ns)+"/"+url.PathEscape(name)+"/scale", nil, patch, "application/merge-patch+json")
	return err
}

// SetContainerImage sets the image of one container of an apps/v1 Deployment, as `kubectl set image` does. A
// Deployment that is not there answers NotFound.
func (c *Client) SetContainerImage(ctx context.Context, ns, name, container, image string) error {
	return c.patchContainer(ctx, ns, name, map[string]any{"name": container, "image": image})
}

// SetMemoryLimit sets the memory limit of one container of an apps/v1 Deployment, as `kubectl set resources` does. A
// Deployment that is not there answers NotFound.
func (c *Client) SetMemoryLimit(ctx context.Context, ns, name, container, limit string) error {
	return c.patchContainer(ctx, ns, name, map[string]any{"name": container, "resources": map[string]any{"limits": map[string]any{"memory": limit}}})
}

// patchContainer is a strategic merge patch, which merges spec.template.spec.containers by name, so every other
// container and every other field of this one stay.
func (c *Client) patchContainer(ctx context.Context, ns, name string, container map[string]any) error {
	patch := map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{container}}}}}
	_, err := c.do(ctx, http.MethodPatch, crPath("apps", "v1", "deployments", ns)+"/"+url.PathEscape(name), nil, patch, "application/strategic-merge-patch+json")
	return err
}

// ListCRsAllNamespaces lists a custom resource across every namespace, filtered by labelSelector.
func (c *Client) ListCRsAllNamespaces(ctx context.Context, group, version, plural, labelSelector string) ([]map[string]any, error) {
	return c.list(ctx, fmt.Sprintf("/apis/%s/%s/%s", group, version, plural), labelSelector)
}

// ApplyResourceQuota server-side-applies a core/v1 ResourceQuota (create-or-update).
func (c *Client) ApplyResourceQuota(ctx context.Context, rq map[string]any) error {
	name, ns := metaNameNS(rq)
	if name == "" || ns == "" {
		return fmt.Errorf("resourcequota: metadata.name/namespace required")
	}
	_, err := c.apply(ctx, corePath("resourcequotas", ns), name, rq)
	return err
}

// corePath is the collection path of a namespaced core (v1) resource, e.g. pods, configmaps.
func corePath(plural, ns string) string { return fmt.Sprintf("/api/v1/namespaces/%s/%s", ns, plural) }

// ApplyCore server-side-applies a namespaced core/v1 object (Pod, ConfigMap, Secret …).
func (c *Client) ApplyCore(ctx context.Context, plural string, obj map[string]any) error {
	name, ns := metaNameNS(obj)
	if name == "" || ns == "" {
		return fmt.Errorf("%s: metadata.name/namespace required", plural)
	}
	_, err := c.apply(ctx, corePath(plural, ns), name, obj)
	return err
}

// MergePatchCore applies a JSON merge patch to a namespaced core/v1 object. It needs patch alone: neither a read nor a
// delete of the object, which is how a caller that may not read Secrets empties one.
func (c *Client) MergePatchCore(ctx context.Context, plural, ns, name string, patch map[string]any) error {
	_, err := c.do(ctx, http.MethodPatch, corePath(plural, ns)+"/"+url.PathEscape(name), nil, patch, "application/merge-patch+json")
	return err
}

// DryRunMergePatchCore asks the API server for the same patch with dryRun=All: authorization and admission run, nothing
// is stored.
func (c *Client) DryRunMergePatchCore(ctx context.Context, plural, ns, name string, patch map[string]any) error {
	_, err := c.do(ctx, http.MethodPatch, corePath(plural, ns)+"/"+url.PathEscape(name), url.Values{"dryRun": {"All"}}, patch, "application/merge-patch+json")
	return err
}

// clusterPath is the collection path of a cluster-scoped kind; group "" is the core API (/api/v1).
func clusterPath(group, version, plural string) string {
	if group == "" {
		return fmt.Sprintf("/api/%s/%s", version, plural)
	}
	return fmt.Sprintf("/apis/%s/%s/%s", group, version, plural)
}

// ApplyClusterScoped server-side-applies a cluster-scoped object (ClusterRoleBinding, ClusterRole …;
// group "" for core kinds). obj carries apiVersion, kind and metadata.name and no metadata.namespace:
// a namespace there means a namespaced kind sent to the wrong path, so it is refused.
func (c *Client) ApplyClusterScoped(ctx context.Context, group, version, plural string, obj map[string]any) error {
	name, ns := metaNameNS(obj)
	if name == "" || ns != "" {
		return fmt.Errorf("%s: metadata.name required, metadata.namespace not allowed", plural)
	}
	_, err := c.apply(ctx, clusterPath(group, version, plural), name, obj)
	return err
}

// GetClusterScoped reads one cluster-scoped object (group "" for core kinds).
func (c *Client) GetClusterScoped(ctx context.Context, group, version, plural, name string) (map[string]any, error) {
	return c.get(ctx, clusterPath(group, version, plural), name)
}

// DeleteClusterScoped deletes one cluster-scoped object (group "" for core kinds).
func (c *Client) DeleteClusterScoped(ctx context.Context, group, version, plural, name string) error {
	return c.delete(ctx, clusterPath(group, version, plural), name)
}

// CreateServiceAccountToken asks for a token of service account ns/name (TokenRequest, the API behind
// `kubectl create token`): no Secret holds it, and deleting the account revokes it. The API server may
// shorten ttl (--service-account-max-token-expiration), so the expiry it granted is returned.
func (c *Client) CreateServiceAccountToken(ctx context.Context, ns, name string, ttl time.Duration) (string, time.Time, error) {
	out, err := c.do(ctx, http.MethodPost, corePath("serviceaccounts", ns)+"/"+name+"/token", nil, map[string]any{
		"apiVersion": "authentication.k8s.io/v1",
		"kind":       "TokenRequest",
		"spec":       map[string]any{"expirationSeconds": int64(ttl / time.Second)},
	}, "")
	if err != nil {
		return "", time.Time{}, err
	}
	status, _ := out["status"].(map[string]any)
	token := strValue(status["token"])
	exp, err := time.Parse(time.RFC3339, strValue(status["expirationTimestamp"]))
	if token == "" || err != nil {
		return "", time.Time{}, fmt.Errorf("serviceaccount %s/%s: token request answered without token or expiry", ns, name)
	}
	return token, exp, nil
}

// AccessCheck is the resource a SelfSubjectAccessReview asks about ("" group = core, "*" = any).
type AccessCheck struct {
	Namespace string `json:"namespace,omitempty"`
	Verb      string `json:"verb"`
	Group     string `json:"group,omitempty"`
	Resource  string `json:"resource"`
	Name      string `json:"name,omitempty"`
}

// CanI reports whether this client's own credential may do check (SelfSubjectAccessReview, the API
// behind `kubectl auth can-i`). An answer without status counts as denied.
func (c *Client) CanI(ctx context.Context, check AccessCheck) (bool, error) {
	out, err := c.do(ctx, http.MethodPost, "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", nil, map[string]any{
		"apiVersion": "authorization.k8s.io/v1",
		"kind":       "SelfSubjectAccessReview",
		"spec":       map[string]any{"resourceAttributes": check},
	}, "")
	if err != nil {
		return false, err
	}
	status, _ := out["status"].(map[string]any)
	allowed, _ := status["allowed"].(bool)
	return allowed, nil
}

// CreateCore creates (never applies/upserts) a namespaced object. Together with ReplaceCore's
// resourceVersion check this supports bounded multi-replica controllers without a CRI client.
func (c *Client) CreateCore(ctx context.Context, plural string, obj map[string]any) error {
	meta, _ := obj["metadata"].(map[string]any)
	_, err := c.do(ctx, http.MethodPost, corePath(plural, strValue(meta["namespace"])), nil, obj, "")
	return err
}
func strValue(v any) string { s, _ := v.(string); return s }

// ReplaceCore requires metadata.resourceVersion: stale writers are rejected by Kubernetes.
func (c *Client) ReplaceCore(ctx context.Context, plural string, obj map[string]any) error {
	meta, _ := obj["metadata"].(map[string]any)
	if strValue(meta["resourceVersion"]) == "" {
		return errors.New("replace core requires resourceVersion")
	}
	_, err := c.do(ctx, http.MethodPut, corePath(plural, strValue(meta["namespace"]))+"/"+strValue(meta["name"]), nil, obj, "")
	return err
}

// GetCore returns a namespaced core/v1 object, or nil when absent.
func (c *Client) GetCore(ctx context.Context, plural, ns, name string) (map[string]any, error) {
	return c.get(ctx, corePath(plural, ns), name)
}

// DeleteCore removes a namespaced core/v1 object (absent = success).
func (c *Client) DeleteCore(ctx context.Context, plural, ns, name string) error {
	return c.delete(ctx, corePath(plural, ns), name)
}

// DeleteCoreUID deletes only the independently observed object instance.
func (c *Client) DeleteCoreUID(ctx context.Context, plural, ns, name, uid string) error {
	if uid == "" {
		return errors.New("delete core requires UID")
	}
	_, err := c.do(ctx, http.MethodDelete, corePath(plural, ns)+"/"+url.PathEscape(name), nil, map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]any{"uid": uid}}, "")
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == 404 {
		return nil
	}
	return err
}

// ListPodsAllNamespaces lists pods in every namespace filtered by labelSelector.
func (c *Client) ListPodsAllNamespaces(ctx context.Context, labelSelector string) ([]map[string]any, error) {
	return c.list(ctx, "/api/v1/pods", labelSelector)
}

// ListServicesAllNamespaces lists the Services of every namespace.
func (c *Client) ListServicesAllNamespaces(ctx context.Context) ([]map[string]any, error) {
	return c.list(ctx, "/api/v1/services", "")
}

// ListNodes lists the cluster's nodes.
func (c *Client) ListNodes(ctx context.Context) ([]map[string]any, error) {
	return c.list(ctx, "/api/v1/nodes", "")
}

// DeleteNode deletes the Node name while its uid is still uid: a Node that was replaced under the same name since it
// was read is left alone (409). Absent = success.
func (c *Client) DeleteNode(ctx context.Context, name, uid string) error {
	if uid == "" {
		return errors.New("delete node requires UID")
	}
	_, err := c.do(ctx, http.MethodDelete, "/api/v1/nodes/"+url.PathEscape(name), nil, map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]any{"uid": uid}}, "")
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == 404 {
		return nil
	}
	return err
}

// SetNodeTaints replaces a Node's taints, guarded by the resourceVersion it was read at (409 if it changed since).
func (c *Client) SetNodeTaints(ctx context.Context, name, resourceVersion string, taints []any) error {
	if taints == nil {
		taints = []any{}
	}
	patch := map[string]any{"metadata": map[string]any{"resourceVersion": resourceVersion}, "spec": map[string]any{"taints": taints}}
	_, err := c.do(ctx, http.MethodPatch, "/api/v1/nodes/"+url.PathEscape(name), nil, patch, "application/merge-patch+json")
	return err
}

// GetDaemonSet returns an apps/v1 DaemonSet, or nil when absent.
func (c *Client) GetDaemonSet(ctx context.Context, ns, name string) (map[string]any, error) {
	return c.get(ctx, fmt.Sprintf("/apis/apps/v1/namespaces/%s/daemonsets", ns), url.PathEscape(name))
}

// PatchDaemonSet applies a JSON merge patch to a DaemonSet. A patch that names metadata.resourceVersion is refused
// with 409 when the object changed since it was read (optimistic concurrency); a merge patch replaces lists whole.
func (c *Client) PatchDaemonSet(ctx context.Context, ns, name string, patch map[string]any) (map[string]any, error) {
	return c.do(ctx, http.MethodPatch, fmt.Sprintf("/apis/apps/v1/namespaces/%s/daemonsets/%s", ns, url.PathEscape(name)), nil, patch, "application/merge-patch+json")
}

// Server is the API server URL of the kubeconfig.
func (c *Client) Server() string { return c.rc.server }

// ListPersistentVolumes lists the cluster's PersistentVolumes.
func (c *Client) ListPersistentVolumes(ctx context.Context) ([]map[string]any, error) {
	return c.list(ctx, "/api/v1/persistentvolumes", "")
}

func metaNameNS(obj map[string]any) (name, ns string) {
	meta, _ := obj["metadata"].(map[string]any)
	name, _ = meta["name"].(string)
	ns, _ = meta["namespace"].(string)
	return name, ns
}

// GetTenantControlPlane returns the Kamaji TCP, or nil when absent.
func (c *Client) GetTenantControlPlane(ctx context.Context, ns, name string) (map[string]any, error) {
	return c.get(ctx, fmt.Sprintf(pathTenantControlPlanes, ns), name)
}

// ListTenantControlPlanes lists TCPs in ns (labelSelector optional).
func (c *Client) ListTenantControlPlanes(ctx context.Context, ns, labelSelector string) ([]map[string]any, error) {
	return c.list(ctx, fmt.Sprintf(pathTenantControlPlanes, ns), labelSelector)
}

// ListMachineDeployments lists CAPI MachineDeployments in ns filtered by labelSelector
// (cluster.x-k8s.io/cluster-name=<cluster> scopes to one cluster's node groups).
func (c *Client) ListMachineDeployments(ctx context.Context, ns, labelSelector string) ([]map[string]any, error) {
	return c.list(ctx, fmt.Sprintf(pathMachineDeployments, ns), labelSelector)
}

func toAny[V any](m map[string]V) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
