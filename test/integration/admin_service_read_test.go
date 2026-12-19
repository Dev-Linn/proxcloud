//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// GET /api/v1/admin/service/{id} for an unknown id answers HTTP 404 with errors.code 404, like the
// neighbouring admin reads (it used to answer HTTP 400 with code 404).
func TestAdminServiceByIDUnknown404(t *testing.T) {
	db := freshPG(t)
	const iss, cid = "test-iss", "test-cid"
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, nil, nil, "", iss, cid)
	r := chi.NewRouter()
	h.Routes(r)
	req := httptest.NewRequest(http.MethodGet, "/admin/service/no-such-provider", nil)
	req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub", Issuer: iss, Azp: cid}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404: %s", w.Code, w.Body)
	}
	var env struct {
		Errors struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("answer not JSON: %v: %s", err, w.Body)
	}
	if env.Errors.Code != http.StatusNotFound || !strings.Contains(env.Errors.Message, "Cloud provider is not found") {
		t.Errorf("errors=%+v, want code 404 and the Cloud provider message", env.Errors)
	}
}
