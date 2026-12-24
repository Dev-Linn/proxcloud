//go:build integration

package integration

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/sso"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

func holds(t *testing.T, p *org.Policy, sub, orgID, key string) bool {
	t.Helper()
	ok, err := p.HasPermission(context.Background(), sub, orgID, key)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

// unreadable makes every read of a table fail, as a database that does not answer does, until the returned func runs.
func unreadable(t *testing.T, db *pgdoc.DB, table string) (restore func()) {
	t.Helper()
	rename := func(from, to string) {
		t.Helper()
		if _, err := db.Pool.Exec(context.Background(), `ALTER TABLE "`+table+`" RENAME COLUMN `+from+` TO `+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("doc", "unavailable_doc")
	return func() { rename("unavailable_doc", "doc") }
}

// readFault makes one read of a table fail, chosen by its number, so that a second or third look at an access can fail
// after the first one worked.
type readFault struct {
	mu    sync.Mutex
	table string
	n     int
	fired bool
}

func (r *readFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.table == "" || !strings.HasPrefix(q.SQL, "SELECT") || !strings.Contains(q.SQL, `"`+r.table+`"`) {
		return ctx
	}
	if r.n--; r.n != 0 {
		return ctx
	}
	r.fired = true
	gone, cancel := context.WithCancel(ctx)
	cancel()
	return gone
}

func (r *readFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// during runs do with the nth read of table failing and reports whether there was one.
func (r *readFault) during(table string, n int, do func()) bool {
	r.arm(table, n)
	do()
	return r.disarm()
}

func (r *readFault) arm(table string, n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.table, r.n, r.fired = table, n, false
}

func (r *readFault) disarm() (fired bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.table = ""
	return r.fired
}

// faultReads puts a readFault under every later query of db.
func faultReads(t *testing.T, db *pgdoc.DB) *readFault {
	t.Helper()
	fault, cfg := &readFault{}, db.Pool.Config()
	cfg.ConnConfig.Tracer = fault
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	db.Pool.Close()
	db.Pool = pool
	return fault
}

// The facts the policies collect from the store lead to the answers the checks gave before rbac.Decide. The old code is
// the judge here too (its other half, over every pattern, is TestDecideAnswersAsBefore in internal/platform/rbac).
func TestAccessAnswersAsBefore(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	oldRole := func(orgID, sub string) (string, bool) {
		m, err := f.orgs.FindMember(ctx, orgID, sub)
		if err != nil || m == nil {
			return "", false
		}
		return m.Role(), true
	}
	oldOrg := func(sub, orgID, key string) bool {
		role, ok := oldRole(orgID, sub)
		if !ok {
			return false
		}
		if rbac.IsStaticRole(role) {
			return rbac.RoleHasPermission(role, key)
		}
		perms, _ := f.orgs.RolePermissions(ctx, orgID, role)
		return rbac.Matches(perms, key)
	}
	oldProject := func(sub string, p *project.Project, key string) bool {
		if p.IsUserOwner(sub) {
			_, in := oldRole(p.OrganizationID, sub)
			if p.OrganizationID == "" || in {
				return rbac.RoleHasPermission(rbac.RoleAdmin, key)
			}
		}
		return oldOrg(sub, p.OrganizationID, key)
	}
	oldAccess := func(sub string, p *project.Project) bool {
		if p.OrganizationID == "" {
			return p.IsMember(sub)
		}
		role, ok := oldRole(p.OrganizationID, sub)
		return ok && (p.IsMember(sub) || role == "OWNER" || role == "ADMIN")
	}

	custom := map[string][]string{"ALL": {"*"}, "LOOKS": {rbac.ProjectCloudResourceRead}, "PROJECTS": {"project:*"}, "MONEY": {"billing_profile:*"}}
	members := map[string]string{"owner": rbac.RoleOwner, "admin": rbac.RoleAdmin, "member": rbac.RoleMember, "billing": rbac.RoleBilling, "gone_role": "DELETED"}
	for role := range custom {
		members["is_"+role] = role
	}
	o := f.org("acme", members)
	elsewhere := f.org("other", map[string]string{"stranger": rbac.RoleOwner})
	for role, permissions := range custom {
		if _, err := f.orgs.InsertRole(ctx, &org.Role{OrganizationID: o, Name: role, Permissions: permissions}); err != nil {
			t.Fatal(err)
		}
	}
	subs := []string{"stranger", "nobody", ""}
	for sub := range members {
		subs = append(subs, sub)
	}
	for _, orgID := range []string{o, elsewhere, ""} {
		for _, role := range []string{"", project.RoleMember, project.RoleOwner} {
			for _, sub := range subs {
				p := &project.Project{Name: "p", OrganizationID: orgID}
				if role != "" && sub != "" {
					p.Memberships = []project.Membership{{Sub: sub, Role: role}}
				}
				if got, err := f.projSvc.CanAccess(ctx, sub, p); err != nil || got != oldAccess(sub, p) {
					t.Fatalf("%q as %q in a project of %q: visible %v %v, before %v", sub, role, orgID, got, err, oldAccess(sub, p))
				}
				for _, key := range rbac.AllPermissions {
					if got, err := f.projPolicy.HasProjectPermission(ctx, sub, p, key); err != nil || got != (sub != "" && oldProject(sub, p, key)) {
						t.Fatalf("%q as %q in a project of %q, %s: %v %v, before %v", sub, role, orgID, key, got, err, oldProject(sub, p, key))
					}
					if got := holds(t, f.orgPolicy, sub, orgID, key); got != oldOrg(sub, orgID, key) {
						t.Fatalf("%q in %q, %s: %v, before %v", sub, orgID, key, got, oldOrg(sub, orgID, key))
					}
				}
			}
		}
	}
}

// A right that could not be read is a 503, on a page and on a write, and changes nothing: it is no refusal, and nobody
// is taken for somebody who left.
func TestAccessThatCannotBeReadIs503(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	o := f.org("acme", map[string]string{"owner": rbac.RoleOwner, "mia": rbac.RoleMember, "sue": "SUPPORT"})
	if _, err := f.orgs.InsertRole(ctx, &org.Role{OrganizationID: o, Name: "SUPPORT", Permissions: []string{"organization:*", "project:*"}}); err != nil {
		t.Fatal(err)
	}
	p, err := f.projSvc.CreateProject(ctx, "owner", "shop", o, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": "bp1", "organizationId": o, "status": billing.StatusActive})
	if _, err := f.db.C("organization").SetByID(ctx, o, pgdoc.M{"billingProfileId": "bp1"}, nil); err != nil {
		t.Fatal(err)
	}
	org.NewBillingHandler(f.orgSvc, f.orgPolicy, f.billing, nil, nil, nil, nil, nil, "", user.NewRepo(f.db), nil).Routes(f.router)
	f.person("kate", "liam")
	orgToken := f.sendInvite("owner", "/organizations/"+o+"/member", `{"email":"kate@example.invalid","role":"MEMBER"}`)
	projectToken := f.sendInvite("owner", "/project-invites/invite", `{"email":"liam@example.invalid","projectId":"`+p.ID+`"}`)

	calls := []struct {
		sub, method, path, body string
		after                   int // the answer once the store is back
	}{
		{"owner", http.MethodGet, "/project", "", 200},
		{"owner", http.MethodGet, "/project/" + p.ID, "", 200},
		{"owner", http.MethodGet, "/project/" + p.ID + "/members", "", 200},
		{"owner", http.MethodGet, "/project-invites/project/" + p.ID, "", 200},
		{"owner", http.MethodGet, "/organizations", "", 200},
		{"owner", http.MethodGet, "/organizations/" + o, "", 200},
		{"owner", http.MethodGet, "/organizations/" + o + "/members", "", 200},
		{"owner", http.MethodPost, "/project/" + p.ID + "/rename", `{"name":"shop 2"}`, 200},
		{"owner", http.MethodPut, "/organizations/" + o, `{"name":"acme"}`, 200},
		{"owner", http.MethodPut, "/organizations/" + o + "/member/mia/role", `{"role":"MEMBER"}`, 200},
		// The sender's right is what cannot be read: not "can no longer give this role".
		{"kate", http.MethodPost, "/organization-invites/accept/" + orgToken, "", 202},
		{"liam", http.MethodPost, "/project-invites/accept/" + projectToken, "", 202},
	}
	restore := unreadable(t, f.db, "organization_members")
	for _, c := range calls {
		code, body := f.do(c.sub, c.method, c.path, c.body)
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "Try again") || strings.Contains(body, "doc") {
			t.Errorf("%s %s: %d %s, want the 503", c.method, c.path, code, body)
		}
	}
	if in, err := f.projSvc.IsProjectMember(ctx, p.ID, "owner"); in || err == nil {
		t.Errorf("event stream: %v %v, want an error", in, err)
	}
	restore()

	// The role that a member holds, not the membership.
	restore = unreadable(t, f.db, "roleDefinition")
	f.want("sue", http.MethodGet, "/organizations", "", 503)
	f.want("sue", http.MethodGet, "/organizations/"+o, "", 503)
	f.want("sue", http.MethodGet, "/project/"+p.ID+"/members", "", 503)
	f.want("sue", http.MethodGet, "/project-invites/project/"+p.ID, "", 503) // not "only your own"
	f.want("sue", http.MethodGet, "/billing-profile", "", 503)
	f.want("sue", http.MethodGet, "/bill/bp1", "", 503)
	f.want("sue", http.MethodPost, "/project/"+p.ID+"/rename", `{"name":"x"}`, 503)
	f.want("mia", http.MethodPost, "/project/"+p.ID+"/rename", `{"name":"x"}`, 403)
	restore()

	restore = unreadable(t, f.db, "users")
	f.want("owner", http.MethodGet, "/project/"+p.ID, "", 503)
	restore()
	restore = unreadable(t, f.db, "project")
	f.want("owner", http.MethodGet, "/project/"+p.ID, "", 503)
	f.want("owner", http.MethodGet, "/project", "", 503)
	f.want("owner", http.MethodGet, "/project-invites/project/"+p.ID, "", 503)
	f.want("owner", http.MethodPost, "/project-invites/invite", `{"email":"x@example.invalid","projectId":"`+p.ID+`"}`, 503)
	f.want("liam", http.MethodPost, "/project-invites/accept/"+projectToken, "", 503) // not "Project invite not found"
	restore()
	restore = unreadable(t, f.db, "billingProfile")
	f.want("owner", http.MethodGet, "/billing-profile", "", 503) // not a list without it
	f.want("owner", http.MethodGet, "/bill/bp1", "", 503)
	restore()

	if got := f.project(p.ID); got.Name != "shop" || !got.IsMember("mia") {
		t.Fatalf("something was written meanwhile: %+v", got)
	}
	for _, c := range calls {
		f.want(c.sub, c.method, c.path, c.body, c.after)
	}
}

// Whichever of its looks at the access fails, first or last, a page answers an error or the whole page, never a refusal
// and never a page with less in it, and a write answers an error or is done.
func TestAnyAccessReadThatFailsIs503(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	o := f.org("acme", map[string]string{"owner": rbac.RoleOwner, "sue": "ALL", "mia": rbac.RoleMember})
	if _, err := f.orgs.InsertRole(ctx, &org.Role{OrganizationID: o, Name: "ALL", Permissions: []string{"*"}}); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, f.db, "externalService", pgdoc.M{"_id": "s3", "name": "s3", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
		"provider": "ceph-s3", "region": "r1", "s3Endpoint": "https://s3.example.invalid", "services": pgdoc.M{"object-store": pgdoc.M{"r1": true}}}})
	mustInsert(t, f.db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": "bp1", "organizationId": o, "status": billing.StatusActive, "currency": "USD"})
	mustInsert(t, f.db, "bill", pgdoc.M{"_id": "bill1", "billingProfileId": "bp1", "status": "SENT"})
	mustInsert(t, f.db, "project", pgdoc.M{"_id": "p1", "name": "shop", "organizationId": o, "status": project.StatusEnabled,
		"memberships": []pgdoc.M{{"sub": "sue", "role": project.RoleMember}}, "services": []pgdoc.M{{"serviceId": "s3", "region": "r1"}}})
	if _, err := f.db.C("organization").SetByID(ctx, o, pgdoc.M{"billingProfileId": "bp1"}, nil); err != nil {
		t.Fatal(err)
	}
	// Its value is shown to somebody who manages functions and hidden from a reader.
	mustInsert(t, f.db, "functions", pgdoc.M{"_id": "fn-0123456789abcdef", "projectId": "p1", "serviceId": "s3", "name": "f", "env": pgdoc.M{"COLOUR": "blue"}})
	f.projH.SetFunctions(func(*externalservice.ExternalService) (*function.Service, error) { return nil, function.ErrDisabled },
		f.db.C("functions"), f.db.C("function_deployments"), f.db.C("function_hosts"), nil)
	org.NewBillingHandler(f.orgSvc, f.orgPolicy, f.billing, nil, nil, nil, nil, nil, "", user.NewRepo(f.db), nil).Routes(f.router)
	fault := faultReads(t, f.db)

	// Where only the first reads of a table are the access, and later ones content that is left out by itself when it cannot
	// be read: the address of one member, one amount.
	accessReads := map[string]int{"/organizations/" + o + "/members users": 1, "/project/p1/cost-info billingProfile": 0}
	sweep := func(sub, method, path, body string, answer int) {
		t.Helper()
		code, whole := f.do(sub, method, path, body)
		if code != answer {
			t.Fatalf("%s %s: %d %s, want %d", method, path, code, whole, answer)
		}
		reads := 0
		for _, table := range []string{"users", "organization_members", "roleDefinition", "project", "billingProfile", "cloudResource"} {
			for n := 1; ; n++ {
				if last, some := accessReads[path+" "+table]; some && n > last {
					break
				}
				var got string
				if !fault.during(table, n, func() { code, got = f.do(sub, method, path, body) }) {
					break
				}
				reads++
				// 500 is a list that was allowed and could not be read.
				if code < http.StatusInternalServerError && (code != http.StatusOK || (method == http.MethodGet && got != whole)) {
					t.Errorf("%s %s, read %d of %s fails: %d %s\nwant an error or %s", method, path, n, table, code, got, whole)
				}
			}
		}
		if reads < 3 {
			t.Fatalf("%s %s: only %d reads: the test proves too little", method, path, reads)
		}
	}
	// What these pages leave out for somebody without the right is there, so a right read as "no" would show.
	for path, shown := range map[string]string{"/project/p1/resource-types": "s3.example.invalid", "/project/p1/functions": "blue", "/search/p1": "bill1",
		"/project/p1/cost-info": "balance", "/billing-profile": "bp1"} {
		if _, body := f.do("sue", http.MethodGet, path, ""); !strings.Contains(body, shown) {
			t.Fatalf("fixture: %s without %s: %s", path, shown, body)
		}
	}
	for _, path := range []string{"/project", "/project/p1", "/project/p1/members", "/project/p1/cost-info", "/project/p1/resource-types",
		"/project/p1/functions", "/project-invites/project/p1", "/search/p1", "/organizations", "/organizations/" + o, "/organizations/" + o + "/members",
		"/organizations/" + o + "/roles", "/billing-profile", "/billing-profile/bp1", "/bill/bp1", "/bill/bp1/cost-info"} {
		sweep("sue", http.MethodGet, path, "", 200)
	}
	sweep("owner", http.MethodPost, "/project/p1/rename", `{"name":"shop"}`, 200)
	sweep("owner", http.MethodPut, "/organizations/"+o, `{"name":"acme"}`, 200)
	sweep("owner", http.MethodPut, "/organizations/"+o+"/member/mia/role", `{"role":"MEMBER"}`, 200)
	// A resource that could not be looked up is not one that is not there.
	sweep("sue", http.MethodDelete, "/project/p1/cloud/nope", "", 404)
	sweep("sue", http.MethodPost, "/project/p1/cloud/nope/action", `{"action":"READ"}`, 404)

	// An owner whom one of the reads says nothing about does not lose the organization's delete to "only the owner can".
	for n := 1; fault.during("organization_members", n, func() {
		if code, body := f.do("owner", http.MethodDelete, "/organizations/"+o, ""); code != http.StatusServiceUnavailable && !strings.Contains(body, "project") {
			t.Errorf("delete, read %d fails: %d %s", n, code, body)
		}
	}); n++ {
	}
}

// A custom role that could not be read is not a role that does not exist, for an owner who gives it, for the person who
// accepts it, and for the rule that nobody changes a role above their own.
func TestTargetRoleThatCannotBeRead(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	o := f.org("acme", map[string]string{"owner": rbac.RoleOwner, "ada": rbac.RoleAdmin, "mia": rbac.RoleMember})
	f.person("kate")
	ids := map[string]string{}
	for role, permission := range map[string]string{"LOOKS": rbac.ProjectCloudResourceRead, "AUDITOR": rbac.OrganizationAudit} {
		r, err := f.orgs.InsertRole(ctx, &org.Role{OrganizationID: o, Name: role, Permissions: []string{permission}})
		if err != nil {
			t.Fatal(err)
		}
		ids[role] = r.ID
	}
	assign := func(role string, want int) {
		t.Helper()
		f.want("owner", http.MethodPut, "/organizations/"+o+"/member/mia/role", `{"role":"`+role+`"}`, want)
	}
	accept := "/organization-invites/accept/" + f.sendInvite("owner", "/organizations/"+o+"/member", `{"email":"kate@example.invalid","role":"LOOKS"}`)

	restore := unreadable(t, f.db, "roleDefinition")
	assign("LOOKS", 503)
	f.want("kate", http.MethodPost, accept, "", 503)
	f.want("owner", http.MethodPost, "/organizations/"+o+"/member", `{"email":"x@example.invalid","role":"LOOKS"}`, 503)
	restore()
	if got := f.role(o, "mia"); got != rbac.RoleMember {
		t.Fatalf("mia is %s", got)
	}
	assign("NOPE", 400)
	assign("LOOKS", 200)
	f.want("kate", http.MethodPost, accept, "", 202)

	fault := faultReads(t, f.db)
	fault.during("roleDefinition", 1, func() {
		f.want("ada", http.MethodPut, "/organizations/"+o+"/roles/"+ids["AUDITOR"], `{"permissions":["organization:read"]}`, 503)
	})
	fault.during("roleDefinition", 1, func() { f.want("ada", http.MethodDelete, "/organizations/"+o+"/roles/"+ids["AUDITOR"], "", 503) })
	if r, err := f.orgs.FindRoleByID(ctx, ids["AUDITOR"]); err != nil || r == nil || r.Permissions[0] != rbac.OrganizationAudit {
		t.Fatalf("an ADMIN changed a role above their own: %+v %v", r, err)
	}
	f.want("ada", http.MethodDelete, "/organizations/"+o+"/roles/"+ids["AUDITOR"], "", 403)
}

// The operator console with its own list of operators: a list that cannot be read takes nobody's permissions away, and
// only an operator is told that their role lacks something.
func TestOperatorThatCannotBeReadIs503(t *testing.T) {
	db := freshPG(t)
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "root", "role": "SUPER_ADMIN"})
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "sam", "role": "SUPPORT"})
	router := newAdminRouter(db, "", "", nil)
	call := func(sub, method, path, body string, want int, has string) string {
		t.Helper()
		w := doAdmin(router, &httpx.RequestContext{Sub: sub}, method, path, body)
		if got := w.Body.String(); w.Code != want || !strings.Contains(got, has) {
			t.Errorf("%s %s as %s: %d %s, want %d with %s", method, path, sub, w.Code, got, want, has)
		}
		return w.Body.String()
	}
	gates := []struct{ method, path, body string }{
		{http.MethodGet, "/admin/me", ""}, {http.MethodGet, "/admin/init", ""}, {http.MethodGet, "/admin/permissions", ""},
		{http.MethodGet, "/admin/setup/defaults", ""}, {http.MethodPost, "/admin/setup/defaults", `{"items":["quota"]}`},
	}
	restore := unreadable(t, db, "adminPermission")
	for _, g := range gates {
		if body := call("root", g.method, g.path, g.body, 503, "Try again"); strings.Contains(body, "details") {
			t.Errorf("%s: a read that failed is told as a missing permission: %s", g.path, body)
		}
	}
	restore()
	call("root", http.MethodGet, "/admin/me", "", 200, `"role":"SUPER_ADMIN"`)
	call("root", http.MethodGet, "/admin/permissions", "", 200, "")
	call("sam", http.MethodPost, "/admin/setup/defaults", `{"items":["quota"]}`, 403, `"code":"permission_missing"`)
	if body := call("nobody", http.MethodGet, "/admin/permissions", "", 403, "You do not have the required permission: admin:role:read"); strings.Contains(body, "details") {
		t.Errorf("somebody who is no operator is told about a role: %s", body)
	}
}

func TestSandboxKeyThatCannotBeCheckedIs503(t *testing.T) {
	f, key, _ := newE2BFixture(t, gatesHold)
	call := func() (int, string) { return f.e2b(key, http.MethodGet, "/v2/sandboxes", "") }
	if code, body := call(); code != http.StatusOK {
		t.Fatalf("fixture: %d %s", code, body)
	}
	for _, table := range []string{"sandbox_api_keys", "users", "project", "organization_members"} {
		restore := unreadable(t, f.db, table)
		if code, body := call(); code != http.StatusServiceUnavailable || !strings.Contains(body, `"code":503`) || !strings.Contains(body, "Try again") {
			t.Errorf("%s cannot be read: %d %s, want 503", table, code, body)
		}
		restore()
	}
	// A member who left is still refused.
	if _, err := f.db.C("organization_members").DeleteMany(context.Background(), pgdoc.M{"sub": sbxA}); err != nil {
		t.Fatal(err)
	}
	if code, body := call(); code != http.StatusForbidden {
		t.Errorf("member gone: %d %s, want 403", code, body)
	}
}

// The way in for an owner when the organization's provider is down must not look like "you are no owner" because the
// membership could not be read, nor open without it.
func TestBreakGlassOwnerThatCannotBeRead(t *testing.T) {
	e := newSSOEnv(t)
	id := e.org(t, "acme", "owner")
	e.verified(t, id, "acme.test")
	mustInsert(t, e.db, "users", pgdoc.M{"sub": "owner", "email": "boss@acme.test"})
	e.configure(t, id, func(r *sso.PutRequest) { r.EnforceSSO, r.BreakGlassSubs = true, []string{"owner"} })
	ctx, rc := context.Background(), local("owner", "boss@acme.test")
	if got := e.svc.Guard(ctx, rc); got != "" {
		t.Fatalf("fixture: %q", got)
	}
	restore := unreadable(t, e.db, "organization_members")
	if got := e.svc.Guard(ctx, rc); got != sso.RefusedUnavailable {
		t.Errorf("membership cannot be read: %q, want %q", got, sso.RefusedUnavailable)
	}
	restore()
	if got := e.svc.Guard(ctx, rc); got != "" {
		t.Errorf("after: %q", got)
	}
	// Nor does it say so when the owner is chosen.
	put := func() error {
		_, err := e.svc.Put(ctx, &user.User{Sub: "owner"}, id, sso.PutRequest{Protocol: "oidc", DiscoveryURL: "https://idp.example.invalid", ClientID: "c", BreakGlassSubs: []string{"owner"}})
		return err
	}
	var he *httpx.HTTPError
	restore = unreadable(t, e.db, "organization_members")
	if err := put(); !errors.As(err, &he) || he.Status != http.StatusServiceUnavailable {
		t.Errorf("choose a break-glass owner who cannot be read: %v, want the 503", err)
	}
	restore()
}

// The 403 says what is missing, where and what the caller holds, and names nobody. Its text is what it was. Who may not
// see the project reads nothing about it.
func TestRefusalSaysWhatIsMissing(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	o := f.org("Example Ltd", map[string]string{"olga": rbac.RoleOwner, "mia": rbac.RoleMember, "sue": "SUPPORT", "ada": rbac.RoleAdmin})
	f.org("elsewhere", map[string]string{"stranger": rbac.RoleOwner})
	if _, err := f.orgs.InsertRole(ctx, &org.Role{OrganizationID: o, Name: "SUPPORT", Permissions: []string{rbac.OrganizationRead, rbac.ProjectCloudResourceRead}}); err != nil {
		t.Fatal(err)
	}
	p, err := f.projSvc.CreateProject(ctx, "olga", "shop", o, []string{"mia", "sue"})
	if err != nil {
		t.Fatal(err)
	}
	// In the organization and not in the project; a role that an ADMIN cannot change, since it holds what an ADMIN does not.
	f.person("otto", "aud")
	for role, permissions := range map[string][]string{"OUTSIDE": {rbac.OrganizationRead}, "AUDITOR": {rbac.OrganizationRead, rbac.OrganizationAudit}} {
		if _, err := f.orgs.InsertRole(ctx, &org.Role{OrganizationID: o, Name: role, Permissions: permissions}); err != nil {
			t.Fatal(err)
		}
	}
	for sub, role := range map[string]string{"otto": "OUTSIDE", "aud": "AUDITOR"} {
		if _, err := f.orgs.AddMember(ctx, o, sub, role); err != nil {
			t.Fatal(err)
		}
	}
	outside := `"message":"You do not have permission to perform this action on this project: Add/remove project members",` +
		`"details":{"code":"not_a_member","permission":"project:manage_members","description":"Add/remove project members"}}`
	place := `"organization":{"id":"` + o + `","name":"Example Ltd"}`
	shop := `"project":{"id":"` + p.ID + `","name":"shop"},` + place
	onProject := "You do not have permission to perform this action on this project: "
	for _, c := range []struct{ name, sub, method, path, body, want string }{
		{"a built-in role", "mia", http.MethodDelete, "/project/" + p.ID, "",
			`"message":"` + onProject + `Delete projects","details":{"code":"permission_missing","permission":"project:delete","description":"Delete projects",` +
				shop + `,"role":"MEMBER","roleIn":"organization","grantedBy":["OWNER","ADMIN"]}`},
		{"a role of the organization's own", "sue", http.MethodPost, "/project/" + p.ID + "/rename", `{"name":"x"}`,
			`"permission":"project:update","description":"Edit project settings",` + shop + `,"role":"SUPPORT","roleIn":"organization","grantedBy":["OWNER","ADMIN"]}`},
		{"the organization itself", "ada", http.MethodDelete, "/organizations/" + o, "",
			`"message":"You do not have permission to perform this action: Delete organizations","details":{"code":"permission_missing","permission":"organization:delete",` +
				`"description":"Delete organizations",` + place + `,"role":"ADMIN","roleIn":"organization","grantedBy":["OWNER"]}`},
		{"a stranger who knows the id", "stranger", http.MethodPost, "/project-invites/invite", `{"email":"x@example.invalid","projectId":"` + p.ID + `"}`,
			outside},
		{"a member of the organization who is not in the project", "otto", http.MethodPost, "/project-invites/invite", `{"email":"x@example.invalid","projectId":"` + p.ID + `"}`,
			outside},
		{"somebody whose role only an owner can change", "aud", http.MethodPost, "/organizations/" + o + "/member", `{"email":"x@example.invalid","role":"MEMBER"}`,
			`"permission":"organization:manage_members","description":"Add/remove users from organization",` + place + `,"role":"AUDITOR","roleIn":"organization","grantedBy":["OWNER"]}`},
		{"a role with more than one's own", "ada", http.MethodPost, "/organizations/" + o + "/roles", `{"name":"DELETER","permissions":["organization:read","organization:delete"]}`,
			`"message":"A role cannot hold permissions your own role does not","details":{"code":"permission_missing","permission":"organization:delete",` +
				`"description":"Delete organizations",` + place + `,"role":"ADMIN","roleIn":"organization","grantedBy":["OWNER"]}`},
		{"giving a role with more than one's own", "ada", http.MethodPut, "/organizations/" + o + "/member/mia/role", `{"role":"AUDITOR"}`,
			`so you cannot grant, change or remove it","details":{"code":"permission_missing","permission":"organization:audit",` +
				`"description":"View audit logs",` + place + `,"role":"ADMIN","roleIn":"organization","grantedBy":["OWNER"]}`},
	} {
		code, body := f.do(c.sub, c.method, c.path, c.body)
		if code != http.StatusForbidden || !strings.Contains(body, c.want) {
			t.Errorf("%s: %d %s\nwant %s", c.name, code, body, c.want)
		}
		if strings.Contains(body, "olga") || strings.Contains(body, "@") {
			t.Errorf("%s: the answer names a person: %s", c.name, body)
		}
	}
	// The advice holds: whom it names can do it, and whom it leaves out cannot.
	f.want("ada", http.MethodPut, "/organizations/"+o+"/member/aud/role", `{"role":"ADMIN"}`, 403)
	f.want("olga", http.MethodPut, "/organizations/"+o+"/member/aud/role", `{"role":"ADMIN"}`, 200)
	f.want("aud", http.MethodPost, "/organizations/"+o+"/member", `{"email":"x@example.invalid","role":"MEMBER"}`, 202)
	f.want("ada", http.MethodPut, "/organizations/"+o+"/member/sue/role", `{"role":"ADMIN"}`, 200)

	// The console offers "<your name>'s organization" to a new person. The refusal carries that name exactly as every member
	// reads it in the list of their organizations, and nothing else about its owner.
	o2 := f.org("Olga Example's organization", map[string]string{"olga": rbac.RoleOwner, "mia": rbac.RoleMember})
	named := `"id":"` + o2 + `","name":"Olga Example's organization"`
	_, list := f.do("mia", http.MethodGet, "/organizations", "")
	_, refusal := f.do("mia", http.MethodDelete, "/organizations/"+o2, "")
	if !strings.Contains(list, named) || !strings.Contains(refusal, `"organization":{`+named+`}`) || strings.Contains(refusal, `"olga"`) || strings.Contains(refusal, "@") {
		t.Errorf("an organization with a person's name:\n%s\n%s", list, refusal)
	}
	if code, body := f.do("stranger", http.MethodDelete, "/organizations/"+o2, ""); code != http.StatusBadRequest || strings.Contains(body, "Olga") {
		t.Errorf("a stranger reads the name: %d %s", code, body)
	}

	// A project that is not there and one that is somebody else's: one answer, as before.
	for _, id := range []string{p.ID, "nope"} {
		code, body := f.do("stranger", http.MethodDelete, "/project/"+id, "")
		if code != http.StatusNotFound || body != `{"errors":{"code":404,"message":"The project with id `+id+` was not found. "}}`+"\n" {
			t.Errorf("stranger, %s: %d %s", id, code, body)
		}
	}
	// Whoever takes an invitation learns nothing about the rights of its sender.
	f.person("kate")
	token := f.sendInvite("ada", "/organizations/"+o+"/member", `{"email":"kate@example.invalid","role":"MEMBER"}`)
	f.want("olga", http.MethodPut, "/organizations/"+o+"/member/ada/role", `{"role":"MEMBER"}`, 200)
	code, body := f.do("kate", http.MethodPost, "/organization-invites/accept/"+token, "")
	if code != http.StatusForbidden || !strings.Contains(body, "can no longer give this role") || strings.Contains(body, "details") {
		t.Errorf("invitation of a sender without the right: %d %s", code, body)
	}
}
