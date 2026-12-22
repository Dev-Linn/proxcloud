package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// The sandbox error contract (sandboxHTTPError; docs/managed-sandbox.md §3.1).
func TestSandboxHTTPError(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		status int
		ok     bool
	}{
		{"billing gate", errSandboxForbidden("the billing profile is suspended"), http.StatusForbidden, true},
		{"live quota", fmt.Errorf("%w: at most 10 sandboxes", sandbox.ErrQuotaExceeded), http.StatusTooManyRequests, true},
		{"no GPU capacity", fmt.Errorf("%w: 2× nvidia-3090 requested, 1 available on one node right now", sandbox.ErrNoGPUCapacity), http.StatusConflict, true},
		{"no CPU or memory capacity", fmt.Errorf("%w: 8 CPU and 16 GiB requested; the most free on one sandbox node is 4 CPU and 8 GiB", sandbox.ErrNoCapacity), http.StatusConflict, true},
		{"not found", sandbox.ErrNotFound, http.StatusNotFound, true},
		{"gone during startup", &sandbox.StartupError{Progress: sandbox.StartupProgress{Phase: "control-plane", Reason: "sandbox disappeared during startup", Terminal: true}, Cause: sandbox.ErrNotFound}, http.StatusNotFound, true},
		{"resourcequota backstop", fmt.Errorf("sandbox: create: %w", &kamajik8s.APIError{Status: 403, Message: `sandboxes "sbx-1" is forbidden: exceeded quota: proxcloud-sandbox`}), http.StatusTooManyRequests, true},
		{"exec start failure", &kamajik8s.APIError{Status: 400, Message: "exec failed: executable file not found in $PATH"}, http.StatusBadRequest, true},
		{"k8s validation", &kamajik8s.APIError{Status: 422, Message: "spec.podTemplate: Invalid value"}, http.StatusBadRequest, true},
		{"rbac / other k8s", &kamajik8s.APIError{Status: 403, Message: "forbidden: User system:serviceaccount:proxcloud-system:proxcloud"}, http.StatusServiceUnavailable, true},
		{"cluster unreachable", fmt.Errorf("%w: dial tcp 10.0.0.1:6443: i/o timeout", kamajik8s.ErrUnreachable), http.StatusServiceUnavailable, true},
		{"anything else", errors.New("boom"), 0, false},
	}
	for _, c := range cases {
		status, msg, ok := sandboxHTTPError(c.err)
		if status != c.status || ok != c.ok || (ok && msg == "") {
			t.Errorf("%s: got (%d, %q, %v), want (%d, _, %v)", c.name, status, msg, ok, c.status, c.ok)
		}
	}
	// A create that ran out of time names the phase it stopped in, not only "deadline".
	startup := &sandbox.StartupError{Progress: sandbox.StartupProgress{Phase: "scheduling", Reason: "waiting for a schedulable node"}, Cause: context.DeadlineExceeded}
	if status, msg, _ := sandboxHTTPError(startup); status != http.StatusServiceUnavailable || msg != "sandbox startup scheduling: waiting for a schedulable node" {
		t.Errorf("startup deadline: got (%d, %q)", status, msg)
	}
	// An RBAC/internal message must not leak to the customer.
	if _, msg, _ := sandboxHTTPError(&kamajik8s.APIError{Status: 403, Message: "forbidden: User system:serviceaccount:x"}); msg != "sandboxes are not available" {
		t.Errorf("internal 403 leaked: %q", msg)
	}
}

// A create that names no template says so: the bare "template not usable" named no cause.
func TestCreateWithoutATemplateSaysWhatIsMissing(t *testing.T) {
	_, _, _, err := (&Handler{}).resolveRuntimeCreateTemplate(context.Background(), "p1", "")
	if !errors.Is(err, sandbox.ErrBadTemplate) || err.Error() != "template not usable: a template name of 1 to 128 characters is required" {
		t.Fatalf("no template: %v", err)
	}
}

// logsCluster is execCluster's sandbox with logs to give; it keeps the number of lines it was asked for.
type logsCluster struct {
	execCluster
	asked int
}

func (c *logsCluster) PodLogs(_ context.Context, _, _, _ string, tailLines int) (string, error) {
	c.asked = tailLines
	return "line\n", nil
}

// GET_LOGS above the documented maximum is answered, and the cluster is asked for the maximum only.
func TestSandboxLogsCapsTailLinesAtTheMaximum(t *testing.T) {
	cluster := &logsCluster{}
	h := &Handler{sandboxFor: func(*externalservice.ExternalService) (*sandbox.Service, error) {
		return sandbox.NewWithAPI(cluster, sandbox.Config{}, "svc"), nil
	}}
	w := httptest.NewRecorder()
	h.sandboxLogs(w, httptest.NewRequest(http.MethodPost, "/", nil), &Project{ID: "p1"}, &externalservice.ExternalService{ID: "svc"},
		&cloud.CloudResource{ExternalID: "sbx-0123456789abcdef"}, map[string]any{"tailLines": float64(maxLogLines + 1)})
	if w.Code != http.StatusOK || cluster.asked != maxLogLines {
		t.Fatalf("got %d %s, asked the cluster for %d lines", w.Code, w.Body, cluster.asked)
	}
}

// fitAPI is the sandbox cluster for the capacity refusal test: one ready node and a count of CR writes.
type fitAPI struct {
	sandbox.K8sAPI
	nodes   []map[string]any
	applies int
}

func (a *fitAPI) EnsureNamespace(context.Context, string, map[string]string, map[string]string) error {
	return nil
}
func (a *fitAPI) ApplyResourceQuota(context.Context, map[string]any) error { return nil }
func (a *fitAPI) ListCRs(context.Context, string, string, string, string, string) ([]map[string]any, error) {
	return nil, nil
}
func (a *fitAPI) ListNodes(context.Context) ([]map[string]any, error) { return a.nodes, nil }
func (a *fitAPI) ListPodsAllNamespaces(context.Context, string) ([]map[string]any, error) {
	return nil, nil
}
func (a *fitAPI) ApplyCR(context.Context, string, string, string, map[string]any) error {
	a.applies++
	return nil
}

// A create that cannot fit the free CPU/memory capacity answers 409 with the shortfall and writes
// nothing to the cluster; the E2B-compatible API answers the same through its own mapping.
func TestSandboxCreateNoCapacityIs409(t *testing.T) {
	api := &fitAPI{nodes: []map[string]any{{"metadata": map[string]any{"name": "n1"}, "status": map[string]any{
		"allocatable": map[string]any{"cpu": "2", "memory": "4Gi"},
		"conditions":  []any{map[string]any{"type": "Ready", "status": "True"}}}}}}
	cfg := sandbox.Config{Templates: map[string]sandbox.Template{"python": {Image: "python:3.12-slim", CPU: 1, MemoryGiB: 2}}}
	ss := sandbox.NewWithAPI(api, cfg, "svc")
	h := &Handler{}
	_, err := h.createSandboxResource(context.Background(), &Project{ID: "p1"}, &externalservice.ExternalService{ID: "svc"}, ss, &sandbox.Spec{ProjectID: "p1", Template: "python", CPU: 8, MemoryGiB: 2})
	if !errors.Is(err, sandbox.ErrNoCapacity) {
		t.Fatalf("create: %v, want ErrNoCapacity", err)
	}
	if api.applies != 0 {
		t.Fatalf("a refused create wrote %d objects", api.applies)
	}
	w := httptest.NewRecorder()
	h.sandboxFail(w, err)
	var body struct {
		Errors struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Errors.Code != http.StatusConflict || !strings.Contains(body.Errors.Message, "8 CPU and 2 GiB requested") {
		t.Fatalf("native answer: %d %s", w.Code, w.Body)
	}
	if status, msg := e2bError(err); status != http.StatusConflict || !strings.Contains(msg, "8 CPU and 2 GiB requested") {
		t.Fatalf("E2B answer: %d %q", status, msg)
	}
}
