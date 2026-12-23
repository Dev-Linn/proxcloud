package platformlife

import (
	"strings"
	"testing"
	"time"
)

// Only a machine whose VM has been up for joinTimeout, that has no Node and that nobody deletes is named.
func TestNeverJoined(t *testing.T) {
	const named = "Machine m1 (VM 114) has been up for 9 minutes and has not joined the cluster"
	for name, c := range map[string]struct {
		edit func(m, pm map[string]any)
		want []string // nil = nothing is said
	}{
		"stuck": {func(_, _ map[string]any) {}, []string{named, "kubectl -n pc-platform delete machine m1. Cluster API makes a new one"}},
		"a control plane machine": {func(m, _ map[string]any) {
			m["metadata"].(map[string]any)["labels"] = map[string]any{"cluster.x-k8s.io/control-plane": ""}
		}, []string{named, "Do not delete it before"}},
		"it has a Node": {func(m, _ map[string]any) { m["status"].(map[string]any)["nodeRef"] = map[string]any{"name": "m1"} }, nil},
		"it runs":       {func(m, _ map[string]any) { m["status"].(map[string]any)["phase"] = "Running" }, nil},
		"on its way out": {func(m, _ map[string]any) {
			m["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-23T17:00:00Z"
		}, nil},
		"still joining": {func(_, pm map[string]any) { provisioned(pm, "True", time.Minute) }, nil},
		"no VM yet":     {func(_, pm map[string]any) { provisioned(pm, "False", time.Hour) }, nil},
	} {
		m := map[string]any{"metadata": map[string]any{"name": "m1"}, "status": map[string]any{"phase": "Provisioned"},
			"spec": map[string]any{"infrastructureRef": map[string]any{"name": "m1-infra"}}}
		pm := map[string]any{"metadata": map[string]any{"name": "m1-infra"}}
		provisioned(pm, "True", 9*time.Minute+time.Second)
		c.edit(m, pm)
		note := neverJoined([]map[string]any{m}, []map[string]any{{"metadata": map[string]any{"name": "other"}}, pm}, map[string]int{"m1": 114})
		if (note == "") != (c.want == nil) {
			t.Errorf("%s: %q", name, note)
		}
		for _, w := range c.want {
			if !strings.Contains(note, w) {
				t.Errorf("%s: no %q in %q", name, w, note)
			}
		}
	}
}

func provisioned(pm map[string]any, status string, ago time.Duration) {
	pm["status"] = map[string]any{"conditions": []any{map[string]any{"type": vmProvisioned, "status": status, "lastTransitionTime": time.Now().Add(-ago).UTC().Format(time.RFC3339)}}}
}
