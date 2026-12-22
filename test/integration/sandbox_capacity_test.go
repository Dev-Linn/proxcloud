//go:build integration

package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// A managed template create that cannot fit the cluster's free CPU and memory answers 409 and
// leaves no runtime owner, pin, dispatch or cache row behind: the capacity check runs before any
// runtime pin is committed (createSandboxResource), on the native and the E2B routes alike. This
// is the order guarantee of the change, on the real handler and PostgreSQL, so it runs in CI.
func TestSandboxCreateNoCapacityLeavesNoRuntimeRows(t *testing.T) {
	f, _, key := newTemplateFixture(t)
	ctx := context.Background()
	// The project's own template, its build image under the provider's template registry: a
	// managed image that would get a runtime pin if the create got past the capacity check.
	mustInsert(t, f.db, "sandbox_templates", pgdoc.M{
		"_id": "0123456789abcdef0123", "projectId": "pa", "name": "big", "cpu": 8, "memoryGiB": 2,
		"tags":   pgdoc.M{"default": "b"},
		"builds": []any{pgdoc.M{"buildID": "b", "status": "ready", "image": "192.0.2.226/t/pa/0123456789abcdef0123@sha256:" + strings.Repeat("a", 64)}},
	})
	f.cluster.mu.Lock()
	f.cluster.nodes = []map[string]any{{"metadata": map[string]any{"name": "small"}, "status": map[string]any{
		"allocatable": map[string]any{"cpu": "2", "memory": "2Gi"},
		"conditions":  []any{map[string]any{"type": "Ready", "status": "True"}}}}}
	f.cluster.mu.Unlock()
	want := "not enough free capacity: 8 CPU and 2 GiB requested"

	if code, body := f.e2b(key, http.MethodPost, "/sandboxes", `{"templateID":"big","timeout":60}`); code != http.StatusConflict || !strings.Contains(body, want) {
		t.Fatalf("E2B create: %d %s, want 409 %q", code, body, want)
	}
	if code, body := f.do(sbxA, http.MethodPost, "/project/pa/cloud", `{"type":"SANDBOX","data":{"template":"big","timeoutSeconds":60}}`); code != http.StatusConflict || !strings.Contains(body, want) {
		t.Fatalf("native create: %d %s, want 409 %q", code, body, want)
	}
	if f.cluster.count() != 0 {
		t.Fatalf("a refused create wrote %d objects to the cluster", f.cluster.count())
	}
	for _, table := range []string{"sandbox_runtime_start", "registry_pin", "registry_runtime_dispatch"} {
		var n int64
		if err := f.db.Pool.QueryRow(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("a refused create left %d %s rows", n, table)
		}
	}
	rows, err := f.rows.FindByServiceProjectAndType(ctx, "sbx", "pa", cloud.TypeSandbox)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Errorf("a refused create left %d sandbox rows", len(rows))
	}
	// Control: the same managed template with room on the node gets through, pins and creates, so
	// the empty tables above are the refusal's doing and not the template being unpinned.
	f.cluster.mu.Lock()
	f.cluster.nodes = nil
	f.cluster.mu.Unlock()
	if code, body := f.e2b(key, http.MethodPost, "/sandboxes", `{"templateID":"big","timeout":60}`); code != http.StatusCreated {
		t.Fatalf("fit create: %d %s", code, body)
	}
	for _, table := range []string{"sandbox_runtime_start", "registry_pin"} {
		var n int64
		if err := f.db.Pool.QueryRow(ctx, `SELECT count(*) FROM "`+table+`"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			t.Errorf("a fit managed create committed no %s rows", table)
		}
	}
}
