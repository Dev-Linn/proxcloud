//go:build integration

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/platformconfig"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/internal/version"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// TestConsoleVersion: the operator console always gets the portal's version, the customer console unless
// branding.showVersion is false. An update that does not name the switch keeps it; a value that is no boolean is refused.
func TestConsoleVersion(t *testing.T) {
	ctx := context.Background()
	f := newAuthzFixture(t)
	o := f.org("acme", map[string]string{"owner": rbac.RoleOwner})
	p, err := f.projects.Insert(ctx, &project.Project{Name: "prod", Status: project.StatusEnabled, OrganizationID: o,
		Memberships: []project.Membership{{Sub: "owner", Role: project.RoleOwner}}, Services: []any{}, CustomInfo: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	const iss, cid = "test-iss", "test-cid"
	cfgs := platformconfig.NewRepo(f.db)
	h := admin.NewHandler(admin.NewRepo(f.db), nil, user.NewRepo(f.db), nil, nil, nil, nil, cfgs, nil, nil, "", iss, cid)
	router := chi.NewRouter()
	h.Routes(router)
	platformconfig.NewHandler(cfgs, "REMOTE_OIDC", "").Routes(router)
	do := func(rc *httpx.RequestContext, method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), rc)))
		return w.Code, w.Body.String()
	}
	operator := &httpx.RequestContext{Sub: "admin-sub", Issuer: iss, Azp: cid}
	field := `"version":"` + version.String() + `"`
	check := func(when string, shown bool) {
		t.Helper()
		code, body := f.do("owner", http.MethodGet, "/init/"+p.ID, "")
		if code != http.StatusOK || strings.Contains(body, field) != shown || (!shown && strings.Contains(body, "version")) {
			t.Errorf("%s: /init answered %d %s, version shown should be %v", when, code, body, shown)
		}
		if code, body := do(operator, http.MethodGet, "/admin/me", ""); code != http.StatusOK || !strings.Contains(body, field) {
			t.Errorf("%s: /admin/me answered %d %s", when, code, body)
		}
		for _, rc := range []*httpx.RequestContext{{}, {Sub: "owner"}} {
			if _, body := do(rc, http.MethodGet, "/platform-configuration/default", ""); strings.Contains(strings.ToLower(body), "version") {
				t.Errorf("%s: the public platform configuration names a version for %+v: %s", when, rc, body)
			}
		}
	}

	check("no configuration", true)
	mustInsert(t, f.db, "platformConfiguration", pgdoc.M{"_id": "cfg", "defaultConfiguration": true, "branding": pgdoc.M{"name": "Acme"}})
	check("a configuration from before the switch", true)

	put := func(body string, want int) {
		t.Helper()
		if code, out := do(operator, http.MethodPut, "/admin/platform-configuration/cfg", body); code != want {
			t.Fatalf("PUT %s: %d %s, want %d", body, code, out, want)
		}
	}
	put(`{"defaultConfiguration":true,"branding":{"name":"Acme","showVersion":false}}`, 200)
	check("off", false)
	put(`{"defaultConfiguration":true,"branding":{"name":"Beta"}}`, 200)
	check("off, then an update that does not know the switch", false)
	if c, _ := cfgs.CurrentAdminConfiguration(ctx); c.Branding.Name != "Beta" || c.Branding.ShowVersion == nil || *c.Branding.ShowVersion {
		t.Errorf("stored branding = %+v", c.Branding)
	}
	put(`{"defaultConfiguration":true}`, 200)
	check("off, then an update without branding", false)
	for _, bad := range []string{`"yes"`, `null`, `1`} {
		put(`{"defaultConfiguration":true,"branding":{"showVersion":`+bad+`}}`, 400)
		if code, out := do(operator, http.MethodPost, "/admin/platform-configuration", `{"branding":{"showVersion":`+bad+`}}`); code != 400 {
			t.Errorf("POST showVersion %s: %d %s, want 400", bad, code, out)
		}
	}
	check("off, then refused updates", false)
	put(`{"defaultConfiguration":true,"branding":{"showVersion":true}}`, 200)
	check("on again", true)

	// A customer gets nothing from the operator's profile.
	if code, body := do(&httpx.RequestContext{Sub: "owner", Issuer: "customers", Azp: "proxcloud-ui"}, http.MethodGet, "/admin/me", ""); code != http.StatusForbidden || strings.Contains(body, "version") {
		t.Errorf("/admin/me as a customer: %d %s, want 403", code, body)
	}
}
