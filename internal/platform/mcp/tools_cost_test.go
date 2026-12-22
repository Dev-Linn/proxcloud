package mcp

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// get_project_cost hands on the API's answer as it is, the missing figures included, and its description says that a
// missing one is unknown and which amount is with tax.
func TestProjectCostToolPassesTheAnswerOn(t *testing.T) {
	const answer = `{"data":{"currency":"USD","accountCredit":0,"payableCurrency":"EUR"}}`
	root := chi.NewRouter()
	root.Get("/api/v1/project/p1/cost-info", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(answer)) })
	h := testHandler()
	h.SetRoot(root)
	d := bucketTool(t, "get_project_cost")
	ctx := context.WithValue(context.Background(), credKey{}, cred{jwt: "x.y.z"})
	if status, body, err := h.dispatch(ctx, d, map[string]any{"id": "p1"}); err != nil || status != http.StatusOK || string(body) != answer {
		t.Fatalf("get_project_cost = %d %s (%v), want %s", status, body, err, answer)
	}
	for _, part := range []string{"payableAmount is what is left to pay with tax on issued bills, in payableCurrency", "before tax", "a missing field is unknown, not zero"} {
		if !strings.Contains(d.desc, part) {
			t.Errorf("description lacks %q: %s", part, d.desc)
		}
	}
}
