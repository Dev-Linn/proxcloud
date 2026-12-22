//go:build integration

package integration

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/sso"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// orgRows counts what names the organization, by table.
func orgRows(t *testing.T, db *pgdoc.DB, orgID string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	for _, table := range []string{"organization_members", "organizationInvite", "roleDefinition", "org_identity_provider", "org_sso_domain", "project"} {
		n, err := db.C(table).Count(t.Context(), pgdoc.M{"organizationId": orgID})
		if err != nil {
			t.Fatal(err)
		}
		out[table] = n
	}
	n, err := db.C("organization").Count(t.Context(), pgdoc.M{"_id": orgID})
	if err != nil {
		t.Fatal(err)
	}
	out["organization"] = n
	return out
}

// seedOrg stores an organization with an owner, a pending invitation, a custom role and a billing profile with a bill and a
// promotion redemption.
func seedOrg(t *testing.T, db *pgdoc.DB, id string) {
	t.Helper()
	mustInsert(t, db, "organization", pgdoc.M{"_id": id, "name": "Org " + id, "billingProfileId": "bp-" + id})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": id, "sub": "owner", "roles": []string{"OWNER"}})
	mustInsert(t, db, "organizationInvite", pgdoc.M{"organizationId": id, "email": "i@example.invalid", "role": "MEMBER", "token": "tok-" + id,
		"expiresAt": time.Now().UTC().Add(time.Hour)})
	mustInsert(t, db, "roleDefinition", pgdoc.M{"organizationId": id, "name": "OPS", "permissions": []string{"organization:read"}})
	mustInsert(t, db, "billingProfile", pgdoc.M{"_id": "bp-" + id, "organizationId": id})
	mustInsert(t, db, "bill", pgdoc.M{"billingProfileId": "bp-" + id})
	mustInsert(t, db, "promotionCodeRedemption", pgdoc.M{"organizationId": id})
}

func TestAdminAPIOrganizationDelete(t *testing.T) {
	ctx := t.Context()
	e := newDeleteEnv(t)
	seedOrg(t, e.db, "o1")
	seedOrg(t, e.db, "o2")
	whole := map[string]int64{"organization": 1, "organization_members": 1, "organizationInvite": 1, "roleDefinition": 1}
	untouched := func(when string) {
		t.Helper()
		for table, n := range orgRows(t, e.db, "o1") {
			if want, ok := whole[table]; ok && n != want {
				t.Fatalf("%s: %d rows in %s, want %d: a refusal changes nothing", when, n, table, want)
			}
		}
	}

	e.want(t, http.MethodDelete, "/organizations/no-such", http.StatusNotFound, `{"error":{"code":"NOT_FOUND","message":"Not Found"}}`)

	// Any project refuses, one being deleted or already torn down too.
	for i, status := range []string{project.StatusEnabled, project.StatusDeleteInProgress, project.StatusDeleted} {
		mustInsert(t, e.db, "project", pgdoc.M{"_id": "p" + string(rune('1'+i)), "status": status, "organizationId": "o1"})
	}
	e.want(t, http.MethodDelete, "/organizations/o1", http.StatusConflict,
		`{"error":{"code":"ORGANIZATION_HAS_PROJECTS","message":"Organization still has 3 project(s). Delete them first."}}`)
	for _, id := range []string{"p1", "p2"} {
		if _, err := e.db.C("project").DeleteByID(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	e.want(t, http.MethodDelete, "/organizations/o1", http.StatusConflict, "Organization still has 1 project(s)")
	untouched("projects")
	if _, err := e.db.C("project").DeleteByID(ctx, "p3"); err != nil {
		t.Fatal(err)
	}

	// So does a configured identity provider, and a domain claim with no provider, pending or verified.
	hasSSO := `{"error":{"code":"ORGANIZATION_HAS_SSO","message":"Remove the organization's SSO configuration and domains first."}}`
	for table, doc := range map[string]pgdoc.M{
		"org_identity_provider": {"_id": "x", "organizationId": "o1", "alias": "org-aaaaaaaaaaaa", "protocol": "oidc"},
		"org_sso_domain":        {"_id": "x", "organizationId": "o1", "domain": "acme.test", "token": "t"},
	} {
		mustInsert(t, e.db, table, doc)
		e.want(t, http.MethodDelete, "/organizations/o1", http.StatusConflict, hasSSO)
		untouched(table)
		if _, err := e.db.C(table).DeleteByID(ctx, "x"); err != nil {
			t.Fatal(err)
		}
	}
	e.deletes(t, "o1", 0)

	// A failure in the transaction undoes all of it, and says to send it again without the database's words.
	if _, err := e.db.Pool.Exec(ctx, `CREATE FUNCTION no_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'down'; END $$;
		CREATE TRIGGER no_delete BEFORE DELETE ON organization FOR EACH ROW EXECUTE FUNCTION no_delete()`); err != nil {
		t.Fatal(err)
	}
	e.want(t, http.MethodDelete, "/organizations/o1", http.StatusBadRequest,
		`{"error":{"code":"BAD_REQUEST","message":"The organization could not be deleted. Send the request again."}}`)
	untouched("a failed transaction")
	if _, err := e.db.Pool.Exec(ctx, `DROP TRIGGER no_delete ON organization`); err != nil {
		t.Fatal(err)
	}

	if code, body := e.call(e.api, http.MethodDelete, "/organizations/o1", ""); code != http.StatusNoContent || body != "" {
		t.Fatalf("delete = %d %q", code, body)
	}
	for table, n := range orgRows(t, e.db, "o1") {
		if n != 0 {
			t.Errorf("%d rows left in %s", n, table)
		}
	}
	for table, n := range orgRows(t, e.db, "o2") {
		if n != whole[table] {
			t.Errorf("the other organization has %d rows in %s, want %d", n, table, whole[table])
		}
	}
	for _, table := range []string{"billingProfile", "bill", "promotionCodeRedemption"} {
		if n, err := e.db.C(table).Count(ctx, pgdoc.M{}); err != nil || n != 2 {
			t.Errorf("%s: %d rows, %v: billing history is kept", table, n, err)
		}
	}
	ev := e.deletes(t, "o1", 1)[0]
	if ev.EventContext != audit.ContextPlatform || ev.ResourceType != "ORGANIZATION" || ev.ResourceDisplayName != "Org o1" || ev.Actor == nil || ev.Actor.ID != "pk-test" {
		t.Fatalf("event %+v", ev)
	}
	e.want(t, http.MethodDelete, "/organizations/o1", http.StatusNotFound, "NOT_FOUND")
}

// The operator console and the owner's own delete run the same operation: they keep their words and their one audit event,
// and take the invitations and roles too.
func TestConsoleOrganizationDeleteIsTheSharedOne(t *testing.T) {
	e := newDeleteEnv(t)
	// Ids as the platform makes them: the middleware's event takes the resource id from the path by its shape.
	const byOperator, byOwner = "665f2a1bb8d34a0012340001", "665f2a1bb8d34a0012340002"
	seedOrg(t, e.db, byOperator)
	seedOrg(t, e.db, byOwner)
	mustInsert(t, e.db, "users", pgdoc.M{"sub": "owner", "email": "owner@example.invalid"})
	orgSvc := org.NewService(e.orgs, nil, nil)
	r := chi.NewRouter()
	org.NewHandler(orgSvc, org.NewPolicy(e.orgs), e.orgs, user.NewRepo(e.db), e.audit).Routes(r)
	customer := func(path string) (int, string) {
		req := httptest.NewRequest(http.MethodDelete, path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "owner"})))
		return w.Code, w.Body.String()
	}
	for id, del := range map[string]func() (int, string){
		byOperator: func() (int, string) {
			return e.call(e.console, http.MethodDelete, "/admin/organizations/"+byOperator, "")
		},
		byOwner: func() (int, string) { return customer("/organizations/" + byOwner) },
	} {
		mustInsert(t, e.db, "project", pgdoc.M{"_id": "p", "status": project.StatusEnabled, "organizationId": id})
		if code, body := del(); code != http.StatusBadRequest || !strings.Contains(body, "Cannot delete organization with associated projects. Please delete or move all projects first.") {
			t.Fatalf("%s with a project: %d %s", id, code, body)
		}
		if _, err := e.db.C("project").DeleteByID(t.Context(), "p"); err != nil {
			t.Fatal(err)
		}
		mustInsert(t, e.db, "org_sso_domain", pgdoc.M{"_id": "d", "organizationId": id, "domain": "acme.test"})
		if code, body := del(); code != http.StatusBadRequest || !strings.Contains(body, "SSO configuration and domains first") {
			t.Fatalf("%s with a domain: %d %s", id, code, body)
		}
		if _, err := e.db.C("org_sso_domain").DeleteByID(t.Context(), "d"); err != nil {
			t.Fatal(err)
		}
		if code, body := del(); code != http.StatusOK || !strings.Contains(body, "Successful operation") {
			t.Fatalf("%s: %d %s", id, code, body)
		}
		for table, n := range orgRows(t, e.db, id) {
			if n != 0 {
				t.Errorf("%s: %d rows left in %s", id, n, table)
			}
		}
		e.deletes(t, id, 1)
	}
	if code, body := e.call(e.console, http.MethodDelete, "/admin/organizations/"+byOperator, ""); code != http.StatusNotFound || !strings.Contains(body, "Organization not found") {
		t.Fatalf("repeat: %d %s", code, body)
	}
}

// Opening the SSO page makes a draft provider, which no page removes: it does not hold the organization, and its alias is
// retired with it. A verified domain does hold it, and once released another organization can claim it.
func TestOrganizationDeleteAndSSO(t *testing.T) {
	e := newSSOEnv(t)
	ctx := t.Context()
	actor := &user.User{Sub: "actor"}
	a, b := e.org(t, "A", "owner-a"), e.org(t, "B", "owner-b")
	draft, err := e.svc.Draft(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	e.verified(t, a, "acme.test")
	if _, err := e.orgs.DeleteOrganization(ctx, a); !errors.Is(err, org.ErrHasSSO) {
		t.Fatalf("with a verified domain: %v", err)
	}
	if err := e.svc.OperatorReleaseDomain(ctx, "op", "acme.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.orgs.DeleteOrganization(ctx, a); err != nil {
		t.Fatalf("with a draft: %v", err)
	}
	if n, _ := e.db.C("org_identity_provider").Count(ctx, pgdoc.M{}); n != 0 {
		t.Fatal("the draft stayed")
	}
	requireSSORetiredRow(t, e, draft.Alias)
	e.verified(t, b, "acme.test")

	// Nothing of SSO can be put into the deleted organization, and a configuration in flight leaves no broker behind.
	_, err = e.svc.Draft(ctx, a)
	wantStatus(t, err, http.StatusNotFound)
	_, err = e.svc.ClaimDomain(ctx, actor, a, "other.test")
	wantStatus(t, err, http.StatusNotFound)
	c := e.org(t, "C", "owner-c")
	e.configure(t, c, nil)
	if _, err := e.orgs.DeleteOrganization(ctx, c); !errors.Is(err, org.ErrHasSSO) {
		t.Fatalf("with a configured provider: %v", err)
	}
	if err := e.svc.Delete(ctx, actor, c); err != nil {
		t.Fatal(err)
	}
	if _, err := e.orgs.DeleteOrganization(ctx, c); err != nil {
		t.Fatal(err)
	}
}

// Every writer that puts a row into an organization waits for a delete under way, and is refused with 404 once it is
// done: nothing is left pointing at a deleted organization. The test holds the organization's lock in a transaction of its
// own, starts the writer, sees it wait for that lock, deletes the organization and commits.
func TestOrganizationDeleteAgainstEveryWriter(t *testing.T) {
	sv := newSSOEnv(t) // one database; its services stand in for cmd/api's
	db := sv.db
	users := user.NewRepo(db)
	projects := project.NewRepo(db)
	svc := project.NewService(projects, sv.orgs, billing.NewRepo(db), users, nil)
	auditSvc := audit.NewService(audit.NewRepo(db), slog.New(slog.NewTextHandler(io.Discard, nil)))
	actor := &user.User{Sub: "actor"}
	console := chi.NewRouter()
	admin.NewHandler(admin.NewRepo(db), nil, users, nil, nil, nil, nil, nil, auditSvc, nil, "", "test-iss", "test-cid").Routes(console)
	customer := chi.NewRouter()
	org.NewHandler(org.NewService(sv.orgs, nil, nil), org.NewPolicy(sv.orgs), sv.orgs, users, auditSvc).Routes(customer)
	if err := projects.EnsureIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, db, "billingProfile", pgdoc.M{"_id": "bp"})
	for _, sub := range []string{"owner", "new"} {
		mustInsert(t, db, "users", pgdoc.M{"_id": "u-" + sub, "sub": sub, "email": sub + "@example.invalid"})
	}
	call := func(h http.Handler, rc *httpx.RequestContext, method, path, body string) error {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), rc)))
		if w.Code >= 300 {
			return httpx.NewError(w.Code, w.Code, w.Body.String())
		}
		return nil
	}
	operator := &httpx.RequestContext{Sub: "admin-sub", Issuer: "test-iss", Azp: "test-cid"}
	ctx := context.Background()
	writers := []struct {
		name  string
		seed  func(t *testing.T, id string)
		write func(id string) error
	}{
		{"admin api project create", nil, func(id string) error {
			code, body := adminAPICall(t, db, http.MethodPost, "/projects", `{"name":"p","organization_id":"`+id+`"}`)
			return codeError(code, body)
		}},
		{"admin api member add", nil, func(id string) error {
			code, body := adminAPICall(t, db, http.MethodPost, "/organizations/"+id+"/members", `{"sub":"new","role":"MEMBER"}`)
			return codeError(code, body)
		}},
		{"console project create", nil, func(id string) error {
			return call(console, operator, http.MethodPost, "/admin/project", `{"projectName":"p","organizationId":"`+id+`"}`)
		}},
		{"customer project create", nil, func(id string) error {
			_, err := svc.CreateProject(ctx, "owner", "p", id, nil)
			return err
		}},
		{"customer project move", func(t *testing.T, id string) {
			mustInsert(t, db, "organization", pgdoc.M{"_id": "from-" + id, "name": "from"})
			mustInsert(t, db, "project", pgdoc.M{"_id": "p-" + id, "name": "p", "status": "ENABLED", "organizationId": "from-" + id})
		}, func(id string) error {
			p, err := projects.FindByID(ctx, "p-"+id)
			if err == nil {
				_, err = svc.MoveToOrganization(ctx, p, id, "owner", project.StatusEnabled)
			}
			return err
		}},
		{"console project move", func(t *testing.T, id string) {
			mustInsert(t, db, "organization", pgdoc.M{"_id": "from-" + id, "name": "from"})
			mustInsert(t, db, "project", pgdoc.M{"_id": "p-" + id, "name": "p", "status": "ENABLED", "organizationId": "from-" + id})
		}, func(id string) error {
			return call(console, operator, http.MethodPut, "/admin/project/p-"+id, `{"name":"p","organizationId":"`+id+`"}`)
		}},
		{"customer role create", nil, func(id string) error {
			_, err := org.NewRoleService(sv.orgs).Create(ctx, id, "VIEW", "", []string{"organization:read"})
			return err
		}},
		{"console role create", nil, func(id string) error {
			return call(console, operator, http.MethodPost, "/admin/organizations/"+id+"/roles", `{"name":"VIEW","permissions":["organization:read"]}`)
		}},
		{"invitation", nil, func(id string) error {
			return call(customer, &httpx.RequestContext{Sub: "owner"}, http.MethodPost, "/organizations/"+id+"/member", `{"email":"x@example.invalid","role":"MEMBER"}`)
		}},
		{"sso draft", nil, func(id string) error { _, err := sv.svc.Draft(ctx, id); return err }},
		{"sso configuration", nil, func(id string) error {
			_, err := sv.svc.Put(ctx, actor, id, sso.PutRequest{Protocol: "oidc", DiscoveryURL: sv.kc.URL + "/realms/x/.well-known/openid-configuration",
				ClientID: "c", ClientSecret: "s", Enabled: true})
			return err
		}},
		// A draft already there: the write that waits is the provider's save, after the broker was made.
		{"sso configuration of a draft", func(t *testing.T, id string) {
			if _, err := sv.svc.Draft(ctx, id); err != nil {
				t.Fatal(err)
			}
		}, func(id string) error {
			_, err := sv.svc.Put(ctx, actor, id, sso.PutRequest{Protocol: "oidc", DiscoveryURL: sv.kc.URL + "/realms/x/.well-known/openid-configuration",
				ClientID: "c", ClientSecret: "s", Enabled: true})
			return err
		}},
		{"sso domain claim", nil, func(id string) error { _, err := sv.svc.ClaimDomain(ctx, actor, id, id+".test"); return err }},
	}
	for i, w := range writers {
		t.Run(w.name, func(t *testing.T) {
			id := "org-" + string(rune('a'+i))
			mustInsert(t, db, "organization", pgdoc.M{"_id": id, "name": id, "billingProfileId": "bp"})
			mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": id, "sub": "owner", "roles": []string{"OWNER"}})
			if w.seed != nil {
				w.seed(t, id)
			}
			done := make(chan error, 1)
			if err := db.WithTx(t.Context(), func(tc context.Context) error {
				if err := db.LockXact(tc, "org-members:"+id); err != nil {
					return err
				}
				go func() { done <- w.write(id) }()
				waitBlocked(t, db, "advisory")
				_, err := sv.orgs.DeleteOrganization(tc, id)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var he *httpx.HTTPError
			if err := <-done; !errors.As(err, &he) || he.Status != http.StatusNotFound {
				t.Fatalf("the write after the delete = %v, want 404", err)
			}
			for table, n := range orgRows(t, db, id) {
				if n != 0 {
					t.Errorf("%d rows of %s point at a deleted organization", n, table)
				}
			}
			sv.kc.mu.Lock()
			if len(sv.kc.instances) != 0 {
				t.Errorf("a broker stayed: %v", sv.kc.instances)
			}
			sv.kc.mu.Unlock()
		})
	}

	// The other order: the write commits first, and the delete that waited sees it.
	t.Run("a project created first", func(t *testing.T) {
		mustInsert(t, db, "organization", pgdoc.M{"_id": "first", "name": "first"})
		done := make(chan error, 1)
		if err := sv.orgs.InOrganization(t.Context(), "first", func(tc context.Context) error {
			go func() { _, err := sv.orgs.DeleteOrganization(ctx, "first"); done <- err }()
			waitBlocked(t, db, "advisory")
			_, err := db.C("project").InsertOne(tc, pgdoc.M{"_id": "pf", "status": "ENABLED", "organizationId": "first"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, org.ErrHasProjects) {
			t.Fatalf("the delete missed the project: %v", err)
		}
	})
}

// Moves of two projects between the same two organizations in opposite directions take the two locks in one order: no
// deadlock.
func TestOppositeProjectMovesDoNotDeadlock(t *testing.T) {
	ctx := t.Context()
	e := newDeleteEnv(t)
	if err := e.orgs.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		mustInsert(t, e.db, "organization", pgdoc.M{"_id": id, "name": id})
		mustInsert(t, e.db, "project", pgdoc.M{"_id": "p-" + id, "name": "p", "status": "ENABLED", "organizationId": id})
	}
	for range 30 {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, id := range []string{"p-a", "p-b"} {
			wg.Go(func() {
				p, err := e.projects.FindByID(ctx, id)
				if err == nil {
					to := map[string]string{"a": "b", "b": "a"}[p.OrganizationID]
					_, err = e.svc.MoveToOrganization(ctx, p, to, "owner", project.StatusEnabled)
				}
				errs[i] = err
			})
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
}

func codeError(code int, body string) error {
	if code < 300 {
		return nil
	}
	return httpx.NewError(code, code, body)
}
