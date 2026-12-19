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
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// TestAdminConsoleProjectWritesKeepNameAndOrganization: the console's project create refuses a name of only spaces,
// and its update refuses a blank name or organization and an organization that does not exist, storing nothing.
func TestAdminConsoleProjectWritesKeepNameAndOrganization(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "organization", pgdoc.M{"_id": "o1", "name": "o1"})
	mustInsert(t, db, "project", pgdoc.M{"_id": "p1", "name": "p", "organizationId": "o1", "status": "ENABLED"})
	const iss, cid = "test-iss", "test-cid"
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, nil, nil, "", iss, cid)
	router := chi.NewRouter()
	h.Routes(router)
	do := func(method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub", Issuer: iss, Azp: cid}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	stored := func() (name, orgID string) {
		var p struct {
			Name           string `json:"name"`
			OrganizationID string `json:"organizationId"`
		}
		if _, err := db.C("project").Get(ctx, "p1", &p); err != nil {
			t.Fatal(err)
		}
		return p.Name, p.OrganizationID
	}
	for _, body := range []string{`{"projectName":"   ","organizationId":"o1"}`, `{"projectName":""}`} {
		if code, out := do(http.MethodPost, "/admin/project", body); code != http.StatusBadRequest {
			t.Errorf("create %s: %d %s, want 400", body, code, out)
		}
	}
	for _, c := range []struct {
		body string
		want int
	}{
		{`{"name":"","organizationId":"o1"}`, http.StatusBadRequest},
		{`{"name":"   ","organizationId":"o1"}`, http.StatusBadRequest},
		{`{"name":"q"}`, http.StatusBadRequest},
		{`{"name":"q","organizationId":"no-such-org"}`, http.StatusNotFound},
	} {
		code, out := do(http.MethodPut, "/admin/project/p1", c.body)
		if code != c.want {
			t.Errorf("update %s: %d %s, want %d", c.body, code, out, c.want)
		}
		if name, orgID := stored(); name != "p" || orgID != "o1" {
			t.Fatalf("update %s changed the project to %q %q", c.body, name, orgID)
		}
	}
	if code, out := do(http.MethodPut, "/admin/project/p1", `{"name":"q","organizationId":"o1"}`); code != http.StatusOK {
		t.Errorf("valid update: %d %s, want 200", code, out)
	}
	// An organization deleted under an existing project: keeping the stored organizationId still updates the
	// project; moving it to another missing organization is refused.
	mustInsert(t, db, "organization", pgdoc.M{"_id": "o2", "name": "o2"})
	mustInsert(t, db, "project", pgdoc.M{"_id": "p2", "name": "p2", "organizationId": "gone-org", "status": "ENABLED"})
	if code, out := do(http.MethodPut, "/admin/project/p2", `{"name":"r","organizationId":"gone-org"}`); code != http.StatusOK {
		t.Errorf("update keeping deleted org: %d %s, want 200", code, out)
	}
	if code, out := do(http.MethodPut, "/admin/project/p2", `{"name":"r2","organizationId":"gone-org-2"}`); code != http.StatusNotFound {
		t.Errorf("update moving to missing org: %d %s, want 404", code, out)
	}
}

// TestAdminConsoleOrganizationWritesNeedAKnownRole: the console's member add and role change refuse a role the
// organization does not have, and store nothing.
func TestAdminConsoleOrganizationWritesNeedAKnownRole(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "users", pgdoc.M{"_id": "u-owner", "sub": "owner", "email": "owner@example.invalid"})
	mustInsert(t, db, "users", pgdoc.M{"_id": "u-new", "sub": "new", "email": "new@example.invalid"})
	mustInsert(t, db, "organization", pgdoc.M{"_id": "o1", "name": "o1"})
	orgs := org.NewRepo(db)
	if _, err := orgs.AddMember(ctx, "o1", "owner", rbac.RoleOwner); err != nil {
		t.Fatal(err)
	}
	const iss, cid = "test-iss", "test-cid"
	h := admin.NewHandler(admin.NewRepo(db), nil, user.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, "", iss, cid)
	router := chi.NewRouter()
	h.Routes(router)
	do := func(method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub", Issuer: iss, Azp: cid}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	if code, out := do(http.MethodPost, "/admin/organizations/o1/member", `{"userId":"u-new","role":"NOT_A_ROLE"}`); code != http.StatusBadRequest ||
		!strings.Contains(out, "No role named 'NOT_A_ROLE' in this organization") {
		t.Errorf("add with unknown role: %d %s, want 400", code, out)
	}
	if m, _ := orgs.FindMember(ctx, "o1", "new"); m != nil {
		t.Fatalf("an unknown-role add stored a member: %+v", m)
	}
	if code, out := do(http.MethodPost, "/admin/organizations/o1/member", `{"userId":"u-new","role":"MEMBER"}`); code != http.StatusOK {
		t.Fatalf("valid add: %d %s", code, out)
	}
	if code, out := do(http.MethodPut, "/admin/organizations/o1/member/new/role", `{"role":"NOT_A_ROLE"}`); code != http.StatusBadRequest ||
		!strings.Contains(out, "No role named 'NOT_A_ROLE' in this organization") {
		t.Errorf("role change to unknown role: %d %s, want 400", code, out)
	}
	if m, _ := orgs.FindMember(ctx, "o1", "new"); m == nil || m.Role() != rbac.RoleMember {
		t.Fatalf("role after a refused change: %+v", m)
	}
}

// TestAdminConsoleUserWritesCheckEmail: the console's user edit refuses an email that is not an address and folds a
// valid one to lower case; a create refuses one that is not an address before asking the identity provider.
func TestAdminConsoleUserWritesCheckEmail(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "users", pgdoc.M{"_id": "u1", "sub": "s1", "email": "old@example.invalid", "firstName": "Old"})
	const iss, cid = "test-iss", "test-cid"
	h := admin.NewHandler(admin.NewRepo(db), nil, user.NewRepo(db), nil, nil, nil, nil, nil, nil, nil, "", iss, cid)
	router := chi.NewRouter()
	h.Routes(router)
	do := func(method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub", Issuer: iss, Azp: cid}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}
	email := func() string {
		var u struct {
			Email string `json:"email"`
		}
		if _, err := db.C("users").Get(ctx, "u1", &u); err != nil {
			t.Fatal(err)
		}
		return u.Email
	}
	if code, out := do(http.MethodPut, "/admin/user/u1", `{"sub":"s1","firstName":"Old","email":"not-an-address"}`); code != http.StatusBadRequest ||
		!strings.Contains(out, "email is not a valid address") {
		t.Errorf("edit with a non-address: %d %s, want 400", code, out)
	}
	if got := email(); got != "old@example.invalid" {
		t.Fatalf("a refused edit stored email %q", got)
	}
	if code, out := do(http.MethodPut, "/admin/user/u1", `{"sub":"s1","firstName":"Old","email":"New@Example.Invalid"}`); code != http.StatusOK {
		t.Fatalf("valid edit: %d %s", code, out)
	}
	if got := email(); got != "new@example.invalid" {
		t.Errorf("email stored %q, want folded new@example.invalid", got)
	}
	// Without a Keycloak service account the create answers 501 after the email checks: a bad address is 400 first.
	if code, out := do(http.MethodPost, "/admin/user", `{"email":"not-an-address"}`); code != http.StatusBadRequest ||
		!strings.Contains(out, "email is not a valid address") {
		t.Errorf("create with a non-address: %d %s, want 400", code, out)
	}
}
