package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

func tuRouter(h *Handler) http.Handler {
	r := chi.NewRouter()
	r.Route("/admin", func(r chi.Router) { h.routeTemplateUpdates(r); h.routeThirdPartyIntegration(r) })
	return r
}

func tuDo(h http.Handler, method, path, body string, rc *httpx.RequestContext) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(httpx.WithRC(req.Context(), rc))
	h.ServeHTTP(w, req)
	return w
}

// Every template-updates route is admin-only: a tenant token gets 403, never a GitHub call.
func TestTemplateUpdatesPermissionGates(t *testing.T) {
	h := &Handler{adminIssuer: "operator-realm"}
	r := tuRouter(h)
	tenant := &httpx.RequestContext{Sub: "tenant", Issuer: "tenant-realm"}
	routes := []struct{ method, path string }{
		{"GET", "/admin/template-updates"}, {"GET", "/admin/template-updates/status"}, {"GET", "/admin/template-updates/history"},
		{"GET", "/admin/template-updates/catalog"},
		{"POST", "/admin/template-updates/catalog/entries/proxcloud-vm-debian-14/approve"},
		{"POST", "/admin/template-updates/catalog/entries/proxcloud-vm-debian-14/reject"},
		{"POST", "/admin/template-updates/catalog/entries/proxcloud-vm-debian-14/reset"},
		{"POST", "/admin/template-updates/catalog/serial/reset"},
		{"POST", "/admin/template-updates/catalog/upload"},
		{"GET", "/admin/template-updates/placement/svc"}, {"POST", "/admin/template-updates/vm"}, {"POST", "/admin/template-updates/sandbox"},
		{"POST", "/admin/template-updates/sandbox/rollback"}, {"GET", "/admin/template-updates/sandbox/state"}, {"GET", "/admin/template-updates/sandbox/pins"},
		{"GET", "/admin/template-updates/templates"}, {"GET", "/admin/template-updates/blocklist"},
		{"POST", "/admin/template-updates/templates/x/smoke"}, {"POST", "/admin/template-updates/templates/x/publish"},
		{"POST", "/admin/template-updates/templates/x/withdraw"}, {"DELETE", "/admin/template-updates/templates/x"},
		{"GET", "/admin/template-updates/publish-all"}, {"POST", "/admin/template-updates/publish-all"},
	}
	for _, rt := range routes {
		if w := tuDo(r, rt.method, rt.path, "{}", tenant); w.Code != http.StatusForbidden {
			t.Errorf("%s %s as tenant: %d", rt.method, rt.path, w.Code)
		}
	}
	// An operator credential passes the gate; the unwired service answers 503, the sandbox mirror (flag off) 501.
	op := &httpx.RequestContext{SigV4KeyID: "pk-test"}
	if w := tuDo(r, "GET", "/admin/template-updates", "", op); w.Code != http.StatusServiceUnavailable {
		t.Errorf("unwired discovery: %d", w.Code)
	}
	if w := tuDo(r, "GET", "/admin/template-updates/catalog", "", op); w.Code != http.StatusServiceUnavailable {
		t.Errorf("unwired catalog: %d", w.Code)
	}
	for _, path := range []string{"/admin/template-updates/sandbox", "/admin/template-updates/sandbox/rollback"} {
		if w := tuDo(r, "POST", path, "{}", op); w.Code != http.StatusNotImplemented || !strings.Contains(w.Body.String(), "images.yaml") {
			t.Errorf("%s with the flag off: %d %s", path, w.Code, w.Body.String())
		}
	}
}

// PROXCLOUD_TEMPLATE_UPDATES_SANDBOX_ENABLED off (the default): mirror and rollback answer 501 even with the service
// wired, before any GitHub, registry or cluster call; the read-only pin list stays available.
func TestSandboxUpdatesFlagOffByDefault(t *testing.T) {
	h := &Handler{adminIssuer: "operator-realm"}
	called := false
	h.SetTemplateUpdates(&templateupdates.Service{Token: func(context.Context) (string, string, error) { called = true; return "ghp_x", "i", nil }})
	h.SetSandboxCluster(func(*externalservice.ExternalService) (SandboxCluster, error) {
		called = true
		return nil, errors.New("no")
	})
	r := tuRouter(h)
	op := &httpx.RequestContext{SigV4KeyID: "pk"}
	body := `{"serviceId":"s","name":"base","digest":"sha256:` + strings.Repeat("a", 64) + `","confirmDigest":"sha256:` + strings.Repeat("a", 64) + `"}`
	if w := tuDo(r, "POST", "/admin/template-updates/sandbox", body, op); w.Code != http.StatusNotImplemented {
		t.Fatalf("mirror with the flag off: %d %s", w.Code, w.Body.String())
	}
	if w := tuDo(r, "POST", "/admin/template-updates/sandbox/rollback", `{"serviceId":"s","name":"base","confirmDigest":"x"}`, op); w.Code != http.StatusNotImplemented {
		t.Fatalf("rollback with the flag off: %d", w.Code)
	}
	if called {
		t.Fatal("a disabled endpoint reached GitHub or the cluster")
	}
	st := h.templateUpdates.GetStatus(context.Background())
	if st.SandboxMirror {
		t.Fatal("status reports the sandbox mirror enabled")
	}
}

// Mirroring needs admin:service:manage: SUPPORT (read-only) gets 403 even with the feature on.
func TestSandboxUpdatesNeedManage(t *testing.T) {
	h := &Handler{adminIssuer: "operator-realm"}
	h.SetTemplateUpdates(&templateupdates.Service{SandboxEnabled: true})
	r := tuRouter(h)
	tenant := &httpx.RequestContext{Sub: "tenant", Issuer: "tenant-realm"}
	for _, path := range []string{"/admin/template-updates/sandbox", "/admin/template-updates/sandbox/rollback"} {
		if w := tuDo(r, "POST", path, "{}", tenant); w.Code != http.StatusForbidden {
			t.Errorf("%s as tenant: %d", path, w.Code)
		}
	}
	if !rbac.Matches(rolePermissions("SUPPORT"), templateUpdatesReadPerm) || rbac.Matches(rolePermissions("SUPPORT"), templateUpdatesManagePerm) {
		t.Fatal("SUPPORT must see the sandbox state but not start a mirror or rollback")
	}
	// An unconfirmed digest is refused before any provider lookup.
	op := &httpx.RequestContext{SigV4KeyID: "pk"}
	if w := tuDo(r, "POST", "/admin/template-updates/sandbox", `{"serviceId":"s","name":"base","digest":"sha256:`+strings.Repeat("a", 64)+`","confirmDigest":""}`, op); w.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed digest: %d %s", w.Code, w.Body.String())
	}
	if w := tuDo(r, "POST", "/admin/template-updates/sandbox", `{"serviceId":"s","name":"base","token":"x"}`, op); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown body field: %d", w.Code)
	}
}

// publish=true at import is refused with 400 before any provider or GitHub call (backward-compatible
// parsing: the field still decodes; false/absent is ignored).
func TestTemplateUpdatesPublishAtImportRefused(t *testing.T) {
	h := &Handler{adminIssuer: "operator-realm"}
	h.SetTemplateUpdates(&templateupdates.Service{Token: func(context.Context) (string, string, error) {
		t.Fatal("GitHub token read for a refused request")
		return "", "", nil
	}})
	w := tuDo(tuRouter(h), "POST", "/admin/template-updates/vm", `{"package":"proxcloud-vm-debian-13","digest":"sha256:x","confirmDigest":"sha256:x","serviceId":"s","node":"n","importStorage":"i","diskStorage":"d","publish":true}`, &httpx.RequestContext{SigV4KeyID: "pk"})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "publish_at_import_removed") {
		t.Fatalf("publish at import: %d %s", w.Code, w.Body.String())
	}
}

// Read vs manage: the built-in SUPPORT role can view template updates but not start one; ADMIN can.
func TestTemplateUpdatesRoleKeys(t *testing.T) {
	support, admin := rolePermissions("SUPPORT"), rolePermissions("ADMIN")
	if !rbac.Matches(support, templateUpdatesReadPerm) || rbac.Matches(support, templateUpdatesManagePerm) {
		t.Fatal("SUPPORT must read but not manage template updates")
	}
	if !rbac.Matches(admin, templateUpdatesManagePerm) {
		t.Fatal("ADMIN must manage template updates")
	}
	if rbac.Matches(rolePermissions("BILLING_ADMIN"), templateUpdatesReadPerm) {
		t.Fatal("BILLING_ADMIN must not see template updates")
	}
}

// Without a GitHub integration the page says so (409) instead of listing anonymously.
func TestTemplateUpdatesRequiresIntegration(t *testing.T) {
	h := &Handler{adminIssuer: "operator-realm"}
	h.SetTemplateUpdates(&templateupdates.Service{Token: func(context.Context) (string, string, error) { return "", "", nil }})
	w := tuDo(tuRouter(h), "GET", "/admin/template-updates", "", &httpx.RequestContext{SigV4KeyID: "pk"})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "GitHub integration") {
		t.Fatalf("no integration: %d %s", w.Code, w.Body.String())
	}
}

// A GitHub integration is validated live before it is stored, and the token never reaches the
// response. h.repo is nil: reaching the insert would panic, so a refusal proves nothing was stored.
func TestGitHubIntegrationValidatedBeforeSave(t *testing.T) {
	const pat = "ghp_SAVE_TEST_TOKEN_0123456789"
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+pat {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"message":"Bad credentials"}`)
			return
		}
		w.Header().Set("X-OAuth-Scopes", "repo")
		fmt.Fprint(w, `{"login":"octo"}`)
	}))
	defer gh.Close()
	h := &Handler{adminIssuer: "operator-realm", githubOptions: templateupdates.Options{APIBase: gh.URL},
		githubCountFn: func(context.Context) (int64, error) { return 0, nil }}
	r := tuRouter(h)
	op := &httpx.RequestContext{SigV4KeyID: "pk"}
	for name, body := range map[string]string{
		"no token":     `{"thirdParty":"GitHub","secret":{}}`,
		"bad token":    `{"thirdParty":"GitHub","secret":{"token":"ghp_wrong"}}`,
		"no scope":     `{"thirdParty":"GitHub","secret":{"token":"` + pat + `"}}`,
		"extra secret": `{"thirdParty":"GitHub","secret":{"token":"` + pat + `","password":"x"}}`,
	} {
		w := tuDo(r, "POST", "/admin/integrations", body, op)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), pat) {
			t.Errorf("%s: token echoed", name)
		}
	}
	// Item 8: a second GitHub integration is refused (before any GitHub call).
	h.githubCountFn = func(context.Context) (int64, error) { return 1, nil }
	if w := tuDo(r, "POST", "/admin/integrations", `{"thirdParty":"GitHub","secret":{"token":"`+pat+`"}}`, op); w.Code != http.StatusConflict {
		t.Errorf("second integration: %d %s", w.Code, w.Body.String())
	}
}

// Item 7: on update a present token must be a non-empty string; an absent one keeps the stored PAT.
func TestGitHubTokenUpdateRules(t *testing.T) {
	h := &Handler{}
	ctx := context.Background()
	for name, secret := range map[string]any{
		"empty":      map[string]any{"token": ""},
		"blank":      map[string]any{"token": "   "},
		"number":     map[string]any{"token": 42},
		"null":       map[string]any{"token": nil},
		"not object": "ghp_x",
	} {
		if err := h.githubIntegrationCheck(ctx, secret, false); err == nil {
			t.Errorf("%s: accepted on update", name)
		}
	}
	for name, secret := range map[string]any{"absent secret": nil, "absent token": map[string]any{}} {
		if err := h.githubIntegrationCheck(ctx, secret, false); err != nil {
			t.Errorf("%s: %v (must keep the stored token)", name, err)
		}
		if err := h.githubIntegrationCheck(ctx, secret, true); err == nil {
			t.Errorf("%s: accepted on create", name)
		}
	}
}

// Item 5: replaying a template-update job needs admin:service:manage. Checked through the
// permission chooser with a BILLING_ADMIN-like grant set.
func TestTemplateUpdateReplayPermission(t *testing.T) {
	if !rbac.Matches(rolePermissions("BILLING_ADMIN"), "admin:bill:manage") {
		t.Skip("BILLING_ADMIN no longer manages bills")
	}
	if rbac.Matches(rolePermissions("BILLING_ADMIN"), templateUpdatesManagePerm) {
		t.Fatal("BILLING_ADMIN must not replay template update jobs")
	}
}

// Publish on all nodes: reading needs admin:service:read and advancing admin:service:manage (SUPPORT reads only); an
// unconfirmed digest or an unknown body field is refused before any provider or GitHub call.
func TestTemplateUpdatesPublishAllGates(t *testing.T) {
	h := &Handler{adminIssuer: "operator-realm"}
	called := false
	h.SetTemplateUpdates(&templateupdates.Service{VMEnabled: true, Token: func(context.Context) (string, string, error) { called = true; return "ghp_x", "i", nil }})
	r := tuRouter(h)
	op := &httpx.RequestContext{SigV4KeyID: "pk"}
	d := "sha256:" + strings.Repeat("a", 64)
	for _, body := range []string{
		`{"serviceId":"s","package":"proxcloud-vm-ubuntu-2604-k8s","digest":"` + d + `","confirmDigest":""}`,
		`{"serviceId":"s","package":"proxcloud-vm-ubuntu-2604-k8s","digest":"` + d + `","confirmDigest":"sha256:` + strings.Repeat("b", 64) + `"}`,
		`{"serviceId":"s","package":"","digest":"` + d + `","confirmDigest":"` + d + `"}`,
		`{"serviceId":"s","package":"p","digest":"` + d + `","confirmDigest":"` + d + `","node":"pve1"}`,
	} {
		if w := tuDo(r, "POST", "/admin/template-updates/publish-all", body, op); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, w.Code, w.Body.String())
		} else if strict := strings.Contains(body, `"node"`); !strict && !strings.Contains(w.Body.String(), `"code":"confirm_digest"`) {
			// The same code the report read gives for a malformed digest (docs/api.md).
			t.Errorf("%s: the refusal carries no code: %s", body, w.Body.String())
		}
	}
	// Confirmed, but no provider is wired: refused, nothing called.
	body := `{"serviceId":"s","package":"p","digest":"` + d + `","confirmDigest":"` + d + `"}`
	if w := tuDo(r, "POST", "/admin/template-updates/publish-all", body, op); w.Code != http.StatusServiceUnavailable {
		t.Errorf("unwired provider: %d %s", w.Code, w.Body.String())
	}
	if called {
		t.Fatal("a refused publish-all reached GitHub")
	}
	if !rbac.Matches(rolePermissions("SUPPORT"), templateUpdatesReadPerm) || rbac.Matches(rolePermissions("SUPPORT"), templateUpdatesManagePerm) {
		t.Fatal("SUPPORT must read the report but not advance it")
	}
}

// Publish on all nodes: a read without serviceId or digest, and a POST without serviceId, are refused with 400 naming
// what is missing, after the permission gate and before any provider lookup; with both, the read of an id the lookup
// refuses still answers 409 provider_missing.
func TestTemplateUpdatesPublishAllNeedsParameters(t *testing.T) {
	h := &Handler{adminIssuer: "operator-realm", esSvc: externalservice.NewService(nil, nil),
		pveFor: func(*externalservice.ExternalService) (*pve.Service, error) {
			t.Fatal("a provider was opened")
			return nil, nil
		}}
	h.SetTemplateUpdates(&templateupdates.Service{VMEnabled: true})
	r := tuRouter(h)
	op := &httpx.RequestContext{SigV4KeyID: "pk"}
	d := "sha256:" + strings.Repeat("a", 64)
	gone := "removed%2Fsvc" // not a well-formed id: refused by the id check, not by a lookup that finds nothing
	for query, missing := range map[string]string{
		"":                                      "Give the serviceId and the digest to read",
		"?digest=" + d:                          "Give the serviceId to read",
		"?serviceId=" + gone:                    "Give the digest to read",
		"?serviceId=%20%20&digest=%20":          "Give the serviceId and the digest to read",
		"?ServiceId=" + gone + "&Digest=" + d:   "Give the serviceId and the digest to read",
		"?serviceId=" + gone + "&digest=%20%20": "Give the digest to read",
	} {
		w := tuDo(r, "GET", "/admin/template-updates/publish-all"+query, "", op)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"confirm_digest"`) || !strings.Contains(w.Body.String(), missing) {
			t.Errorf("%q: %d %s (want 400 confirm_digest %q)", query, w.Code, w.Body.String(), missing)
		}
	}
	for _, id := range []string{"", "  "} {
		body := `{"serviceId":"` + id + `","package":"p","digest":"` + d + `","confirmDigest":"` + d + `"}`
		w := tuDo(r, "POST", "/admin/template-updates/publish-all", body, op)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"confirm_digest"`) || !strings.Contains(w.Body.String(), "serviceId") {
			t.Errorf("POST %s: %d %s (want 400 confirm_digest naming the serviceId)", body, w.Code, w.Body.String())
		}
	}
	tenant := &httpx.RequestContext{Sub: "tenant", Issuer: "tenant-realm"}
	if w := tuDo(r, "GET", "/admin/template-updates/publish-all", "", tenant); w.Code != http.StatusForbidden {
		t.Errorf("without the permission: %d %s (want the 403 first)", w.Code, w.Body.String())
	}
	if w := tuDo(r, "POST", "/admin/template-updates/publish-all", `{"serviceId":""}`, tenant); w.Code != http.StatusForbidden {
		t.Errorf("POST without the permission: %d %s (want the 403 first)", w.Code, w.Body.String())
	}
	w := tuDo(r, "GET", "/admin/template-updates/publish-all?serviceId="+gone+"&digest="+d, "", op)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"provider_missing"`) {
		t.Errorf("an id that is not well-formed: %d %s", w.Code, w.Body.String())
	}
}
