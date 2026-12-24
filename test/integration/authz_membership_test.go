//go:build integration

package integration

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/platformconfig"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/projectinvite"
	"github.com/mutex-solutions/proxcloud/internal/platform/promotion"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// authzFixture is the real organization, role and project handlers on one Postgres, wired as
// cmd/api wires them (the project service propagates a new organization member).
type authzFixture struct {
	t          *testing.T
	db         *pgdoc.DB
	orgs       *org.Repo
	orgSvc     *org.Service
	orgPolicy  *org.Policy
	projects   *project.Repo
	projSvc    *project.Service
	projPolicy *project.Policy
	billing    *billing.Repo
	projH      *project.Handler
	invites    *projectinvite.Handler
	router     chi.Router
}

func newAuthzFixture(t *testing.T) *authzFixture {
	t.Helper()
	ctx := context.Background()
	db := freshPG(t)
	f := &authzFixture{t: t, db: db, orgs: org.NewRepo(db), projects: project.NewRepo(db), billing: billing.NewRepo(db)}
	users := user.NewRepo(db)
	for _, ensure := range []func(context.Context) error{f.orgs.EnsureIndexes, f.projects.EnsureIndexes, users.EnsureIndexes} {
		if err := ensure(ctx); err != nil {
			t.Fatal(err)
		}
	}
	as := audit.NewService(audit.NewRepo(db), slog.New(slog.NewTextHandler(io.Discard, nil)))
	f.orgPolicy = org.NewPolicy(f.orgs)
	f.orgSvc = org.NewService(f.orgs, f.billing, nil)
	f.projSvc = project.NewService(f.projects, f.orgs, f.billing, users, platformconfig.NewRepo(db))
	f.projPolicy = project.NewPolicy(f.orgPolicy)
	orgH := org.NewHandler(f.orgSvc, f.orgPolicy, f.orgs, users, as)
	orgH.SetProjectMemberAdder(f.projSvc)
	roleH := org.NewRoleHandler(org.NewRoleService(f.orgs), f.orgSvc, f.orgPolicy, users, as)
	f.projH = project.NewHandler(f.projSvc, f.projPolicy, f.orgSvc, users, as, f.billing, cloud.NewRepo(db),
		externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key")), pricing.NewRepo(db), nil, "r1")
	inviteRepo := projectinvite.NewRepo(db)
	if err := inviteRepo.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	f.invites = projectinvite.NewHandler(inviteRepo, users, f.projSvc, f.orgs, as, nil, "https://console.example.invalid")
	f.router = chi.NewRouter()
	orgH.Routes(f.router)
	roleH.Routes(f.router)
	f.projH.Routes(f.router)
	f.invites.Routes(f.router)
	return f
}

// person makes an account with an IdP-verified address <sub>@example.invalid.
func (f *authzFixture) person(subs ...string) {
	f.t.Helper()
	now := time.Now().UTC()
	for _, sub := range subs {
		mustInsert(f.t, f.db, "users", user.User{Sub: sub, Email: sub + "@example.invalid", EmailConfirmedAt: &now})
	}
}

// org makes an organization with the given members (sub -> role); every member gets an account.
func (f *authzFixture) org(name string, members map[string]string) string {
	f.t.Helper()
	ctx := context.Background()
	o, err := f.orgs.Insert(ctx, &org.Organization{Name: name, CustomInfo: map[string]any{}})
	if err != nil {
		f.t.Fatal(err)
	}
	for sub, role := range members {
		if u, _ := user.NewRepo(f.db).FindBySub(ctx, sub); u == nil {
			f.person(sub)
		}
		if _, err := f.orgs.AddMember(ctx, o.ID, sub, role); err != nil {
			f.t.Fatal(err)
		}
	}
	return o.ID
}

func (f *authzFixture) do(sub, method, path, body string) (int, string) {
	f.t.Helper()
	return f.doRC(&httpx.RequestContext{Sub: sub}, method, path, body)
}

// doRC is do with the whole request context: how the caller signed in.
func (f *authzFixture) doRC(rc *httpx.RequestContext, method, path, body string) (int, string) {
	f.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(httpx.WithRC(req.Context(), rc))
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

func (f *authzFixture) want(sub, method, path, body string, status int) {
	f.t.Helper()
	if code, got := f.do(sub, method, path, body); code != status {
		f.t.Fatalf("%s %s %s as %s: got %d %s, want %d", method, path, body, sub, code, got, status)
	}
}

func (f *authzFixture) project(id string) *project.Project {
	f.t.Helper()
	p, err := f.projects.FindByID(context.Background(), id)
	if err != nil || p == nil {
		f.t.Fatalf("project %s: %v %v", id, p, err)
	}
	return p
}

func (f *authzFixture) role(orgID, sub string) string {
	f.t.Helper()
	m, err := f.orgs.FindMember(context.Background(), orgID, sub)
	if err != nil {
		f.t.Fatal(err)
	}
	if m == nil {
		return ""
	}
	return m.Role()
}

func projectRole(p *project.Project, sub string) string {
	for _, m := range p.Memberships {
		if m.Sub == sub {
			return m.Role
		}
	}
	return ""
}

// H1. An organization ADMIN is a project OWNER of every project made while they were one, and a project OWNER holds
// admin-level permissions on the project. Removing or demoting them in the organization must take that away, and a
// membership row that is left behind anyway must open nothing.
func TestRemovedOrDemotedMemberLosesTheProjects(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	o := f.org("acme", map[string]string{"owner": rbac.RoleOwner, "eve": rbac.RoleAdmin, "dan": rbac.RoleAdmin, "mia": rbac.RoleMember})
	p, err := f.projSvc.CreateProject(ctx, "owner", "prod", o, nil)
	if err != nil {
		t.Fatal(err)
	}
	if projectRole(p, "eve") != project.RoleOwner || projectRole(p, "dan") != project.RoleOwner || projectRole(p, "mia") != project.RoleMember {
		t.Fatalf("fixture: project roles are not derived from the organization roles: %+v", p.Memberships)
	}
	if err := f.projPolicy.RequireProjectPermission(ctx, "eve", p, rbac.ProjectDelete); err != nil {
		t.Fatalf("fixture: eve cannot delete before the removal: %v", err)
	}
	rename := `{"name":"mine now"}`

	t.Run("removed from the organization", func(t *testing.T) {
		f.want("owner", http.MethodDelete, "/organizations/"+o+"/member/eve", "", 200)
		stored := f.project(p.ID)
		if stored.IsMember("eve") {
			t.Fatalf("the project membership outlived the organization membership: %+v", stored.Memberships)
		}
		if got, _ := f.projSvc.GetProject(ctx, "eve", p.ID); got != nil {
			t.Fatal("a removed member still opens the project")
		}
		f.want("eve", http.MethodPost, "/project/"+p.ID+"/rename", rename, 404)
		f.want("eve", http.MethodDelete, "/project/"+p.ID, "", 404)
		if views, err := f.projSvc.ListForSub(ctx, "eve"); err != nil || len(views) != 0 {
			t.Fatalf("a removed member still lists projects: %v %v", views, err)
		}
		// The others are as they were.
		if projectRole(stored, "owner") != project.RoleOwner || projectRole(stored, "dan") != project.RoleOwner || projectRole(stored, "mia") != project.RoleMember {
			t.Fatalf("the removal touched other members: %+v", stored.Memberships)
		}
		// Removing someone who is not a member any more is not an error.
		f.want("owner", http.MethodDelete, "/organizations/"+o+"/member/eve", "", 200)
	})

	t.Run("demoted in the organization", func(t *testing.T) {
		f.want("owner", http.MethodPut, "/organizations/"+o+"/member/dan/role", `{"role":"MEMBER"}`, 200)
		stored := f.project(p.ID)
		if projectRole(stored, "dan") != project.RoleMember {
			t.Fatalf("a demoted admin is still project OWNER: %+v", stored.Memberships)
		}
		f.want("dan", http.MethodPost, "/project/"+p.ID+"/rename", rename, 403)
		f.want("dan", http.MethodDelete, "/project/"+p.ID, "", 403)
		// What a member holds stays: the project is still theirs to work in.
		if err := f.projPolicy.RequireProjectPermission(ctx, "dan", stored, rbac.ProjectCloudResourceManage); err != nil {
			t.Fatalf("a demoted admin lost the member's permissions too: %v", err)
		}
		f.want("dan", http.MethodGet, "/project/"+p.ID, "", 200)
		// A promotion resets nothing.
		f.want("owner", http.MethodPut, "/project/"+p.ID+"/members/mia/role", `{"role":"OWNER"}`, 200)
		f.want("owner", http.MethodPut, "/organizations/"+o+"/member/mia/role", `{"role":"ADMIN"}`, 200)
		if got := projectRole(f.project(p.ID), "mia"); got != project.RoleOwner {
			t.Fatalf("a promotion reset an explicit project OWNER: %s", got)
		}
	})

	t.Run("a membership row left behind opens nothing", func(t *testing.T) {
		// What a removal before this fix left: ghost is not in the organization and still a project OWNER.
		f.person("ghost")
		stale, err := f.projects.Insert(ctx, &project.Project{Name: "stale", Status: project.StatusEnabled, OrganizationID: o,
			Memberships: []project.Membership{{Sub: "owner", Role: project.RoleOwner}, {Sub: "ghost", Role: project.RoleOwner}},
			Services:    []any{}, CustomInfo: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := f.projSvc.GetProject(ctx, "ghost", stale.ID); got != nil {
			t.Fatal("a project OWNER outside the organization opens the project")
		}
		for _, perm := range []string{rbac.ProjectUpdate, rbac.ProjectDelete, rbac.ProjectManageMembers, rbac.ProjectCloudResourceRead, rbac.ProjectCloudResourceManage} {
			if err := f.projPolicy.RequireProjectPermission(ctx, "ghost", stale, perm); err == nil {
				t.Fatalf("a project OWNER outside the organization holds %s", perm)
			}
		}
		f.want("ghost", http.MethodDelete, "/project/"+stale.ID, "", 404)
		if in, err := f.projSvc.IsProjectMember(ctx, stale.ID, "ghost"); in || err != nil {
			t.Fatal("a project OWNER outside the organization may follow the project's event stream")
		}
		if views, _ := f.projSvc.ListForSub(ctx, "ghost"); len(views) != 0 {
			t.Fatalf("listed: %v", views)
		}
		// The organization can take its project back: an owner who left is removable, one who is in is not.
		f.want("owner", http.MethodDelete, "/project/"+stale.ID+"/members?sub=owner", "", 400)
		f.want("owner", http.MethodDelete, "/project/"+stale.ID+"/members?sub=ghost", "", 200)
		if f.project(stale.ID).IsMember("ghost") {
			t.Fatal("the owner who left is still on the project")
		}
	})

	t.Run("coming back starts from no project", func(t *testing.T) {
		f.person("back")
		old, err := f.projects.Insert(ctx, &project.Project{Name: "old", Status: project.StatusEnabled, OrganizationID: o,
			Memberships: []project.Membership{{Sub: "owner", Role: project.RoleOwner}, {Sub: "back", Role: project.RoleOwner}},
			Services:    []any{}, CustomInfo: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		f.join("owner", o, "back", `{"email":"back@example.invalid","role":"MEMBER","projectIds":[]}`)
		if f.project(old.ID).IsMember("back") {
			t.Fatal("a member who was added again got an old project OWNER membership back")
		}
		// Asked for, the projects are given, as a member.
		f.want("owner", http.MethodDelete, "/organizations/"+o+"/member/back", "", 200)
		f.join("owner", o, "back", fmt.Sprintf(`{"email":"back@example.invalid","role":"MEMBER","projectIds":[%q]}`, old.ID))
		if got := projectRole(f.project(old.ID), "back"); got != project.RoleMember {
			t.Fatalf("project role after being added again: %q", got)
		}
		f.want("back", http.MethodGet, "/project/"+old.ID, "", 200)
	})
}

// M1. organization:manage_roles and organization:manage_members, which an ADMIN holds, must not be enough to become
// OWNER, to remove or demote the owner, or to hand out permissions the caller does not hold.
func TestOnlyAnOwnerGrantsOrTakesTheOwnerRole(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	o := f.org("acme", map[string]string{"owner": rbac.RoleOwner, "admin": rbac.RoleAdmin, "mia": rbac.RoleMember, "ned": rbac.RoleMember})
	f.person("newbie", "second")
	member := "/organizations/" + o + "/member"

	t.Run("an admin cannot reach OWNER", func(t *testing.T) {
		f.want("admin", http.MethodPut, member+"/admin/role", `{"role":"OWNER"}`, 403)
		f.want("admin", http.MethodPut, member+"/mia/role", `{"role":"OWNER"}`, 403)
		f.want("admin", http.MethodPost, member, `{"email":"newbie@example.invalid","role":"OWNER","projectIds":[]}`, 403)
		f.want("admin", http.MethodDelete, member+"/owner", "", 403)
		f.want("admin", http.MethodPut, member+"/owner/role", `{"role":"MEMBER"}`, 403)
		f.want("admin", http.MethodPut, member+"/owner/role", `{"role":"ADMIN"}`, 403)
		for sub, want := range map[string]string{"owner": rbac.RoleOwner, "admin": rbac.RoleAdmin, "mia": rbac.RoleMember, "newbie": ""} {
			if got := f.role(o, sub); got != want {
				t.Fatalf("%s is %q after the refused attempts, want %q", sub, got, want)
			}
		}
	})

	t.Run("the last owner stays", func(t *testing.T) {
		f.want("owner", http.MethodDelete, member+"/owner", "", 400)
		f.want("owner", http.MethodPut, member+"/owner/role", `{"role":"ADMIN"}`, 400)
		if got := f.role(o, "owner"); got != rbac.RoleOwner {
			t.Fatalf("owner is %q", got)
		}
		// The rule is the repository's, so no other path can break it either.
		if err := f.orgs.RemoveMember(ctx, o, "owner"); err != org.ErrLastOwner {
			t.Fatalf("repo remove of the last owner: %v", err)
		}
		if err := f.orgs.UpdateMemberRole(ctx, o, "owner", rbac.RoleMember); err != org.ErrLastOwner {
			t.Fatalf("repo demotion of the last owner: %v", err)
		}
	})

	t.Run("what an admin could do before still works", func(t *testing.T) {
		f.want("admin", http.MethodPut, member+"/mia/role", `{"role":"ADMIN"}`, 200)
		f.want("admin", http.MethodPut, member+"/mia/role", `{"role":"MEMBER"}`, 200)
		f.join("admin", o, "newbie", `{"email":"newbie@example.invalid","role":"ADMIN","projectIds":[]}`)
		f.want("admin", http.MethodDelete, member+"/newbie", "", 200)
		f.want("admin", http.MethodDelete, member+"/ned", "", 200)
		f.want("admin", http.MethodPut, member+"/nobody/role", `{"role":"MEMBER"}`, 404)
	})

	t.Run("an owner hands the role on", func(t *testing.T) {
		f.join("owner", o, "second", `{"email":"second@example.invalid","role":"OWNER","projectIds":[]}`)
		f.want("second", http.MethodPut, member+"/owner/role", `{"role":"ADMIN"}`, 200) // two owners: one may step down
		f.want("owner", http.MethodDelete, member+"/second", "", 403)                   // and is then an admin like any other
		f.want("second", http.MethodDelete, member+"/second", "", 400)                  // the last owner again
		if f.role(o, "owner") != rbac.RoleAdmin || f.role(o, "second") != rbac.RoleOwner {
			t.Fatalf("owner=%s second=%s", f.role(o, "owner"), f.role(o, "second"))
		}
	})

	t.Run("custom roles carry nothing the caller lacks", func(t *testing.T) {
		o2 := f.org("roles", map[string]string{"owner": rbac.RoleOwner, "admin": rbac.RoleAdmin, "mia": rbac.RoleMember, "rex": rbac.RoleMember})
		roles := "/organizations/" + o2 + "/roles"
		member := "/organizations/" + o2 + "/member"
		// An ADMIN holds neither organization:delete nor organization:audit, so cannot mint a role that does.
		f.want("admin", http.MethodPost, roles, `{"name":"ROOT","permissions":["*"]}`, 403)
		f.want("admin", http.MethodPost, roles, `{"name":"DELETER","permissions":["organization:delete"]}`, 403)
		f.want("admin", http.MethodPost, roles, `{"name":"ORGWIDE","permissions":["organization:*"]}`, 403)
		f.want("admin", http.MethodPost, roles, `{"name":"VIEWER","permissions":["organization:read"]}`, 200)
		viewer, err := f.orgs.FindRoleByOrgAndName(ctx, o2, "VIEWER")
		if err != nil || viewer == nil {
			t.Fatalf("VIEWER: %v %v", viewer, err)
		}
		// Nor grow one afterwards, which every holder would get at once.
		f.want("admin", http.MethodPut, roles+"/"+viewer.ID, `{"permissions":["*"]}`, 403)
		f.want("admin", http.MethodPut, roles+"/"+viewer.ID, `{"permissions":["organization:read","project:create"]}`, 200)
		f.want("owner", http.MethodPost, roles, `{"name":"ROOT","permissions":["*"]}`, 200)
		root, _ := f.orgs.FindRoleByOrgAndName(ctx, o2, "ROOT")
		// Nor give out, shrink or delete a role above their own.
		f.want("admin", http.MethodPut, member+"/mia/role", `{"role":"ROOT"}`, 403)
		f.want("admin", http.MethodPut, member+"/admin/role", `{"role":"ROOT"}`, 403)
		f.want("admin", http.MethodPut, roles+"/"+root.ID, `{"permissions":["organization:read"]}`, 403)
		f.want("admin", http.MethodDelete, roles+"/"+root.ID, "", 403)
		f.want("admin", http.MethodPut, member+"/mia/role", `{"role":"VIEWER"}`, 200)
		// A member holding it is out of an admin's reach too.
		f.want("owner", http.MethodPut, member+"/rex/role", `{"role":"ROOT"}`, 200)
		f.want("admin", http.MethodDelete, member+"/rex", "", 403)
		f.want("admin", http.MethodPut, member+"/rex/role", `{"role":"MEMBER"}`, 403)
		// Every permission is still not the OWNER role.
		f.want("rex", http.MethodPut, member+"/rex/role", `{"role":"OWNER"}`, 403)
		f.want("rex", http.MethodDelete, member+"/owner", "", 403)
		f.want("rex", http.MethodPut, member+"/admin/role", `{"role":"ROOT"}`, 200)
		if f.role(o2, "owner") != rbac.RoleOwner || f.role(o2, "rex") != "ROOT" || f.role(o2, "mia") != "VIEWER" {
			t.Fatalf("owner=%s rex=%s mia=%s", f.role(o2, "owner"), f.role(o2, "rex"), f.role(o2, "mia"))
		}
	})
}

// M2. Moving a project took project:update, which a project OWNER holds whatever their organization role, and any
// membership of the target: a plain member could carry the organization's project off to an organization of their own.
func TestProjectMoveIsDecidedByBothOrganizations(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	src := f.org("src", map[string]string{"owner": rbac.RoleOwner, "pat": rbac.RoleMember, "sam": rbac.RoleMember, "lee": rbac.RoleMember})
	dst := f.org("dst", map[string]string{"pat": rbac.RoleOwner, "sam": rbac.RoleMember, "tom": rbac.RoleAdmin})
	p, err := f.projects.Insert(ctx, &project.Project{Name: "prod", Status: project.StatusEnabled, OrganizationID: src,
		Memberships: []project.Membership{{Sub: "pat", Role: project.RoleOwner}, {Sub: "sam", Role: project.RoleOwner}, {Sub: "lee", Role: project.RoleMember}},
		Services:    []any{}, CustomInfo: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	move := "/project/" + p.ID + "/organization"
	to := func(id string) string { return fmt.Sprintf(`{"organizationId":%q}`, id) }

	// pat is a project OWNER and owns the target, but is a plain member of the source.
	f.want("pat", http.MethodPut, move, to(dst), 403)
	if got := f.project(p.ID); got.OrganizationID != src || len(got.Memberships) != 3 {
		t.Fatalf("a refused move changed the project: %+v", got)
	}
	// The source's owner cannot push it into an organization they are not in,
	f.want("owner", http.MethodPut, move, to(dst), 400)
	// nor into one where they may not create projects.
	if _, err := f.orgs.InsertRole(ctx, &org.Role{OrganizationID: dst, Name: "VIEWER", Permissions: []string{rbac.OrganizationRead}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.orgs.AddMember(ctx, dst, "owner", "VIEWER"); err != nil {
		t.Fatal(err)
	}
	f.want("owner", http.MethodPut, move, to(dst), 403)
	if got := f.project(p.ID); got.OrganizationID != src {
		t.Fatalf("moved: %+v", got)
	}

	// Allowed on both sides: an owner of the source who may create projects in the target.
	if err := f.orgs.UpdateMemberRole(ctx, dst, "owner", rbac.RoleMember); err != nil {
		t.Fatal(err)
	}
	f.want("owner", http.MethodPut, move, to(dst), 200)
	got := f.project(p.ID)
	if got.OrganizationID != dst {
		t.Fatalf("not moved: %+v", got)
	}
	for sub, want := range map[string]string{
		"owner": project.RoleMember, // the mover, kept; a plain member of the target, as if they had created it there
		"pat":   project.RoleOwner,  // an owner of the target keeps project OWNER
		"sam":   project.RoleMember, // a plain member of the target does not
		"lee":   "",                 // not in the target organization
		"tom":   "",                 // never on the project; reaches it as an admin of the target
	} {
		if role := projectRole(got, sub); role != want {
			t.Errorf("%s on the moved project: %q, want %q (%+v)", sub, role, want, got.Memberships)
		}
	}
	f.want("lee", http.MethodGet, "/project/"+p.ID, "", 404)
	f.want("owner", http.MethodGet, "/project/"+p.ID, "", 200)
	f.want("tom", http.MethodGet, "/project/"+p.ID, "", 200)
}

// M4. The older cloud read routes asked for membership only. A custom role is a list of what its holders may do, so
// one without project:cloud_resource:read must not read the project's resources through them.
func TestLegacyCloudReadsNeedTheReadPermission(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	o := f.org("acme", map[string]string{"owner": rbac.RoleOwner, "mia": rbac.RoleMember})
	for name, perms := range map[string][]string{
		"ACCOUNTANT": {rbac.OrganizationRead, rbac.BillingProfileRead, rbac.BillingProfileReadInvoices},
		"STAFFING":   {rbac.OrganizationRead, rbac.ProjectManageMembers},
		"READER":     {rbac.OrganizationRead, rbac.ProjectCloudResourceRead},
	} {
		if _, err := f.orgs.InsertRole(ctx, &org.Role{OrganizationID: o, Name: name, Permissions: perms}); err != nil {
			t.Fatal(err)
		}
	}
	f.person("bill", "hr", "ro")
	for sub, role := range map[string]string{"bill": "ACCOUNTANT", "hr": "STAFFING", "ro": "READER"} {
		if _, err := f.orgs.AddMember(ctx, o, sub, role); err != nil {
			t.Fatal(err)
		}
	}
	var ms []project.Membership
	for _, sub := range []string{"owner", "mia", "bill", "hr", "ro"} {
		ms = append(ms, project.Membership{Sub: sub, Role: project.RoleMember})
	}
	p, err := f.projects.Insert(ctx, &project.Project{Name: "prod", Status: project.StatusEnabled, OrganizationID: o,
		Memberships: ms, Services: []any{}, CustomInfo: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	mustInsert(t, f.db, "cloudResource", pgdoc.M{"_id": "srv-1", "projectId": p.ID, "serviceId": "svc", "externalId": "100", "type": cloud.TypeServer,
		"data": pgdoc.M{"name": "db-primary"}})

	reads := []struct{ method, path, body string }{
		{http.MethodPost, "/project/" + p.ID + "/resource?type=SERVER", "{}"},
		{http.MethodGet, "/project/" + p.ID + "/cloud/srv-1", ""},
		{http.MethodPost, "/project/" + p.ID + "/cloud/action", `{"type":"SERVER","action":"LIST_FLAVORS"}`},
		{http.MethodGet, "/init/" + p.ID, ""},
		{http.MethodGet, "/search/" + p.ID, ""},
		{http.MethodGet, "/project/" + p.ID + "/cost-info", ""},
		{http.MethodGet, "/project/" + p.ID + "/quota-usage", ""},
		{http.MethodGet, "/project/" + p.ID + "/resources/counts", ""},
		{http.MethodGet, "/project/" + p.ID + "/resource/count", ""},
		{http.MethodGet, "/project/" + p.ID + "/resource-types", ""},
		{http.MethodGet, "/project/" + p.ID + "/gpu-capacity", ""},
		{http.MethodGet, "/project/" + p.ID + "/members", ""},
	}
	for _, rd := range reads {
		// A member of the project whose role does not read cloud resources is refused, and told so (403, not the
		// 404 of a project that is not theirs).
		code, body := f.do("bill", rd.method, rd.path, rd.body)
		if code != http.StatusForbidden {
			t.Errorf("%s %s without project:cloud_resource:read: %d %s, want 403", rd.method, rd.path, code, body)
		}
		if strings.Contains(body, "db-primary") {
			t.Errorf("%s %s leaked a resource: %s", rd.method, rd.path, body)
		}
		// The built-in roles and a custom role that names the permission read as before.
		for _, sub := range []string{"mia", "owner", "ro"} {
			if code, body := f.do(sub, rd.method, rd.path, rd.body); code != http.StatusOK {
				t.Errorf("%s %s as %s: %d %s, want 200", rd.method, rd.path, sub, code, body)
			}
		}
	}
	// The resource is really behind the list route, so the 403 above kept something back.
	if _, body := f.do("mia", http.MethodGet, "/search/"+p.ID, ""); !strings.Contains(body, "db-primary") {
		t.Errorf("search as a member does not show the project's server: %s", body)
	}
	// The member list is also for those who manage the members.
	f.want("hr", http.MethodGet, "/project/"+p.ID+"/members", "", 200)
	f.want("hr", http.MethodGet, "/search/"+p.ID, "", 403)
}

// L1. Redeeming a promotion code mints credit on the organization's billing profile and uses up the organization's
// one redemption: a change to the profile, which membership alone must not allow.
func TestPromotionRedeemNeedsBillingProfileUpdate(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	o := f.org("acme", map[string]string{"owner": rbac.RoleOwner, "admin": rbac.RoleAdmin, "mia": rbac.RoleMember})
	f.person("stranger")
	org0, err := f.orgs.FindByID(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	org0.BillingProfileID = "bp-1"
	if err := f.orgs.Save(ctx, org0); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": "bp-1", "organizationId": o, "status": billing.StatusActive})
	mustInsert(t, f.db, "promotionCode", pgdoc.M{"code": "WELCOME", "amount": 10})
	for _, table := range []string{"promotionalCredit", "promotionCodeRedemption"} {
		if err := f.db.C(table).Ensure(ctx); err != nil {
			t.Fatal(err)
		}
	}
	r := chi.NewRouter()
	promotion.NewHandler(f.billing, org.PromotionRedeemTarget(f.orgSvc, f.orgPolicy)).Routes(r)
	redeem := func(sub string) int {
		req := httptest.NewRequest(http.MethodPost, "/promotion/bp-1/code?code=WELCOME", nil)
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: sub}))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	credits := func() int64 {
		n, err := f.db.C("promotionalCredit").Count(ctx, pgdoc.M{})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if code := redeem("mia"); code != http.StatusForbidden {
		t.Fatalf("a member redeemed: %d", code)
	}
	if code := redeem("stranger"); code != http.StatusNotFound {
		t.Fatalf("a non-member: %d, want the profile's 404", code)
	}
	if n := credits(); n != 0 {
		t.Fatalf("%d credits minted by refused redeems", n)
	}
	if code := redeem("admin"); code != http.StatusOK {
		t.Fatalf("an admin could not redeem: %d", code)
	}
	if n := credits(); n != 1 {
		t.Fatalf("%d credits after the admin's redeem, want 1", n)
	}
}
