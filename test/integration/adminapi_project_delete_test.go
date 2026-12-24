//go:build integration

package integration

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/adminapi"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// deleteEnv is the Admin API and the operator console over one database, wired for deletes as cmd/api wires them.
type deleteEnv struct {
	db       *pgdoc.DB
	orgs     *org.Repo
	projects *project.Repo
	svc      *project.Service
	audit    *audit.Service
	api      http.Handler
	console  http.Handler
}

func newDeleteEnv(t *testing.T) *deleteEnv {
	t.Helper()
	db := freshPG(t)
	e := &deleteEnv{db: db, orgs: org.NewRepo(db), projects: project.NewRepo(db), audit: audit.NewService(audit.NewRepo(db), slog.Default())}
	users := user.NewRepo(db)
	e.svc = project.NewService(e.projects, e.orgs, nil, users, nil)
	h := adminapi.NewHandler(db, e.orgs, users, nil, e.audit, "", "")
	h.SetDeleteProject(e.svc.DeleteNowIdempotent)
	api := chi.NewRouter()
	h.Routes(api)
	e.api = api
	console := chi.NewRouter()
	admin.NewHandler(admin.NewRepo(db), nil, users, nil, nil, nil, nil, nil, e.audit, nil, "", "test-iss", "test-cid").Routes(console)
	e.console = console
	return e
}

func (e *deleteEnv) call(h http.Handler, method, path, body string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rc := &httpx.RequestContext{SigV4KeyID: "pk-test"}
	if h == e.console {
		rc = &httpx.RequestContext{Sub: "admin-sub", Issuer: "test-iss", Azp: "test-cid"}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), rc)))
	return w.Code, w.Body.String()
}

// want fails t unless the Admin API answers method path with code and a body holding part.
func (e *deleteEnv) want(t *testing.T, method, path string, code int, part string) {
	t.Helper()
	if c, b := e.call(e.api, method, path, ""); c != code || !strings.Contains(b, part) {
		t.Fatalf("%s %s: %d %s, want %d with %s", method, path, c, b, code, part)
	}
}

// deletes returns the DELETE events of a resource once there are at least n (events are written behind the answer), and
// waits a little for one too many.
func (e *deleteEnv) deletes(t *testing.T, resourceID string, n int) []audit.AuditEvent {
	t.Helper()
	read := func() []audit.AuditEvent {
		evs, err := e.audit.QueryAll(t.Context(), audit.Filter{ResourceID: resourceID, Action: audit.ActionDelete}, 50)
		if err != nil {
			t.Fatal(err)
		}
		return evs
	}
	for deadline := time.Now().Add(5 * time.Second); len(read()) < n && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	time.Sleep(200 * time.Millisecond)
	evs := read()
	if len(evs) != n {
		t.Fatalf("%d DELETE events of %s, want %d: %+v", len(evs), resourceID, n, evs)
	}
	return evs
}

func (e *deleteEnv) project(t *testing.T, id string) pgdoc.M {
	t.Helper()
	var p pgdoc.M
	if _, err := e.db.C("project").Get(t.Context(), id, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// Every status row of the design's project table: what is answered, written and audited.
func TestAdminAPIProjectDelete(t *testing.T) {
	past := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	e := newDeleteEnv(t)
	seed := func(t *testing.T, doc pgdoc.M) {
		t.Helper()
		if _, err := e.db.C("project").DeleteMany(t.Context(), pgdoc.M{}); err != nil {
			t.Fatal(err)
		}
		mustInsert(t, e.db, "project", doc)
	}

	e.want(t, http.MethodDelete, "/projects/no-such", http.StatusNotFound, `{"error":{"code":"NOT_FOUND","message":"Not Found"}}`)

	t.Run("no deletion job", func(t *testing.T) {
		e.svc.SetNoDeletionJob(true)
		defer e.svc.SetNoDeletionJob(false)
		for _, status := range []string{project.StatusEnabled, project.StatusDeleteInProgress} {
			seed(t, pgdoc.M{"_id": "nojob", "name": "n", "status": status, "scheduledForDeletionAt": past})
			before := e.project(t, "nojob")
			e.want(t, http.MethodDelete, "/projects/nojob", http.StatusConflict, `"code":"PROJECT_DELETION_UNAVAILABLE","message":"This installation cannot delete a project yet`)
			if after := e.project(t, "nojob"); after["status"] != before["status"] || after["updatedAt"] != before["updatedAt"] {
				t.Fatalf("a refusal wrote: %v, was %v", after, before)
			}
		}
		// An unknown id is 404 there too.
		e.want(t, http.MethodDelete, "/projects/no-such", http.StatusNotFound, "NOT_FOUND")
		e.deletes(t, "nojob", 0)
	})

	for _, status := range []string{project.StatusEnabled, project.StatusDisabled, project.StatusScheduledForDeletion} {
		t.Run(status, func(t *testing.T) {
			id := "p-" + strings.ToLower(status)
			seed(t, pgdoc.M{"_id": id, "name": "production", "status": status, "organizationId": "o1", "billingProfileId": "bp1"})
			e.want(t, http.MethodDelete, "/projects/"+id, http.StatusAccepted, `{"data":{"id":"`+id+`","name":"production","status":"DELETE_IN_PROGRESS","organization_id":"o1"`)
			p := e.project(t, id)
			if p["status"] != project.StatusDeleteInProgress || p["organizationId"] != "o1" || p["billingProfileId"] != "bp1" {
				t.Fatalf("stored %v", p)
			}
			if stopped := p["billingStoppedAt"] != nil; stopped != (status == project.StatusEnabled) {
				t.Fatalf("from %s billingStoppedAt = %v", status, p["billingStoppedAt"])
			}
			if due, err := e.projects.ScheduledForDeletion(t.Context(), time.Now().UTC().Add(time.Second)); err != nil || len(due) != 1 {
				t.Fatalf("the next sweep does not take it: %v %v", due, err)
			}
			// The repeat is the same answer, with no write and no second event.
			e.want(t, http.MethodDelete, "/projects/"+id, http.StatusAccepted, `"status":"DELETE_IN_PROGRESS"`)
			if again := e.project(t, id); again["updatedAt"] != p["updatedAt"] {
				t.Fatalf("the repeat wrote: %v, was %v", again["updatedAt"], p["updatedAt"])
			}
			ev := e.deletes(t, id, 1)[0]
			if ev.EventContext != audit.ContextPlatform || ev.ResourceType != "PROJECT" || ev.ResourceDisplayName != "production" ||
				ev.Outcome != audit.OutcomeSuccess || ev.Actor == nil || ev.Actor.ID != "pk-test" {
				t.Fatalf("event %+v", ev)
			}
			// The other surfaces keep their refusal of the repeat.
			var he *httpx.HTTPError
			if _, err := e.svc.DeleteNow(t.Context(), id); !errors.As(err, &he) || he.Status != http.StatusBadRequest {
				t.Fatalf("DeleteNow on a deleting project: %v", err)
			}
		})
	}

	t.Run("in progress without a schedule", func(t *testing.T) {
		seed(t, pgdoc.M{"_id": "stranded", "name": "n", "status": project.StatusDeleteInProgress})
		e.want(t, http.MethodDelete, "/projects/stranded", http.StatusAccepted, `"status":"DELETE_IN_PROGRESS"`)
		if due, err := e.projects.ScheduledForDeletion(t.Context(), time.Now().UTC().Add(time.Second)); err != nil || len(due) != 1 {
			t.Fatalf("still stranded: %v %v", due, err)
		}
	})

	t.Run("deleted", func(t *testing.T) {
		seed(t, pgdoc.M{"_id": "gone", "name": "n", "status": project.StatusDeleted, "scheduledForDeletionAt": past})
		e.want(t, http.MethodDelete, "/projects/gone", http.StatusAccepted, `"status":"DELETED"`)
		if p := e.project(t, "gone"); p["status"] != project.StatusDeleted || p["updatedAt"] != nil {
			t.Fatalf("wrote %v", p)
		}
		e.deletes(t, "gone", 0)
	})

	// A teardown that left resources, or a row no sweep selects, is not "about to be removed": the request asks for
	// another teardown.
	t.Run("deleted with resources left", func(t *testing.T) {
		seed(t, pgdoc.M{"_id": "left", "name": "n", "status": project.StatusDeleted, "scheduledForDeletionAt": past})
		mustInsert(t, e.db, "cloudResource", pgdoc.M{"_id": "r1", "projectId": "left", "type": "BUCKET", "externalId": "b"})
		e.want(t, http.MethodDelete, "/projects/left", http.StatusAccepted, `"status":"DELETE_IN_PROGRESS"`)
		e.deletes(t, "left", 1)
	})
	t.Run("deleted without a schedule", func(t *testing.T) {
		seed(t, pgdoc.M{"_id": "old", "name": "n", "status": project.StatusDeleted})
		e.want(t, http.MethodDelete, "/projects/old", http.StatusAccepted, `"status":"DELETE_IN_PROGRESS"`)
	})
}

// A status that changes between the read and the write is a 409, and the change that won stays.
func TestAdminAPIProjectDeleteLosesToAConcurrentChange(t *testing.T) {
	e := newDeleteEnv(t)
	mustInsert(t, e.db, "project", pgdoc.M{"_id": "p1", "name": "n", "status": project.StatusEnabled})
	// Another request holds the row, its change not committed: the delete reads ENABLED and its write waits.
	tx, err := e.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `UPDATE project SET doc = doc || '{"status":"DISABLED"}' WHERE id='p1'`); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		code int
		body string
	}
	done := make(chan answer, 1)
	go func() {
		c, b := e.call(e.api, http.MethodDelete, "/projects/p1", "")
		done <- answer{c, b}
	}()
	waitBlocked(t, e.db, "transactionid")
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if a := <-done; a.code != http.StatusConflict || !strings.Contains(a.body, `"code":"CONFLICT","message":"The project changed meanwhile. Try again"`) {
		t.Fatalf("%+v", a)
	}
	if p := e.project(t, "p1"); p["status"] != project.StatusDisabled {
		t.Fatalf("%v", p)
	}
	e.deletes(t, "p1", 0)
}

// waitBlocked waits until a session of the test's database waits for a lock of that kind.
func waitBlocked(t *testing.T, db *pgdoc.DB, event string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		var n int
		if err := db.Pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock' AND wait_event=$1`, event).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
	}
	t.Fatalf("nothing waits for a %s lock", event)
}

// The Admin API delete end to end through the deletion job: charged, torn down, the document removed, 404 after, history
// kept. A document whose removal fails once is DELETED, and the next sweep removes it with no second charge or teardown;
// then the organization can be deleted.
func TestAdminAPIProjectDeleteThroughTheDeletionJob(t *testing.T) {
	ctx := t.Context()
	e := newDeleteEnv(t)
	mustInsert(t, e.db, "organization", pgdoc.M{"_id": "o1", "name": "Org"})
	mustInsert(t, e.db, "project", pgdoc.M{"_id": "p1", "name": "n", "status": project.StatusEnabled, "organizationId": "o1"})
	mustInsert(t, e.db, "bill", pgdoc.M{"_id": "b1", "items": []pgdoc.M{{"projectId": "p1"}}})
	mustInsert(t, e.db, "cloudResourceHistory", pgdoc.M{"_id": "h1", "projectId": "p1"})
	e.want(t, http.MethodDelete, "/projects/p1", http.StatusAccepted, `"id":"p1"`)

	// The teardown marks the project DELETED, as project.Handler.TeardownProject does, and then the document's delete fails.
	charges, teardowns := 0, 0
	if _, err := e.db.Pool.Exec(ctx, `CREATE FUNCTION no_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'down'; END $$;
		CREATE TRIGGER no_delete BEFORE DELETE ON project FOR EACH ROW EXECUTE FUNCTION no_delete()`); err != nil {
		t.Fatal(err)
	}
	job := project.NewDeletionJob(e.projects, deleterFunc(func(ctx context.Context, id string) error {
		teardowns++
		_, err := e.db.C("project").SetByID(ctx, id, pgdoc.M{"status": project.StatusDeleted}, nil)
		return err
	}), nil)
	job.SetFinalCharger(func(_ context.Context, p *project.Project) error {
		charges++
		if p.BillingStoppedAt == nil {
			t.Error("the final charge has no end")
		}
		return nil
	})
	if n, err := job.ExecuteAll(ctx); err != nil || n != 0 {
		t.Fatalf("failed removal: %d %v", n, err)
	}
	e.want(t, http.MethodGet, "/projects/p1", http.StatusOK, `"status":"DELETED"`)
	e.want(t, http.MethodDelete, "/organizations/o1", http.StatusConflict, "ORGANIZATION_HAS_PROJECTS")
	if _, err := e.db.Pool.Exec(ctx, `DROP TRIGGER no_delete ON project`); err != nil {
		t.Fatal(err)
	}

	// Resources on record: a DELETED project is not removed over them.
	mustInsert(t, e.db, "cloudResource", pgdoc.M{"_id": "r1", "projectId": "p1", "type": "BUCKET", "externalId": "b"})
	if n, err := job.ExecuteAll(ctx); err != nil || n != 0 {
		t.Fatalf("a project was removed over resources its teardown left: %d %v", n, err)
	}
	e.want(t, http.MethodGet, "/projects/p1", http.StatusOK, `"status":"DELETED"`)
	if _, err := e.db.C("cloudResource").DeleteByID(ctx, "r1"); err != nil {
		t.Fatal(err)
	}

	if n, err := job.ExecuteAll(ctx); err != nil || n != 1 || charges != 1 || teardowns != 1 {
		t.Fatalf("second sweep: removed %d err %v, %d charges, %d teardowns, want 1, 1 and 1", n, err, charges, teardowns)
	}
	e.want(t, http.MethodGet, "/projects/p1", http.StatusNotFound, "NOT_FOUND")
	e.want(t, http.MethodDelete, "/projects/p1", http.StatusNotFound, "NOT_FOUND")
	for _, table := range []string{"bill", "cloudResourceHistory"} {
		if n, err := e.db.C(table).Count(ctx, pgdoc.M{}); err != nil || n != 1 {
			t.Fatalf("%s: %d rows, %v: history is kept", table, n, err)
		}
	}
	e.want(t, http.MethodDelete, "/organizations/o1", http.StatusNoContent, "")
}

// A project on its way out takes no change of its name, members, owner organization, payer or settings, on either console.
func TestDeletingProjectRefusesWrites(t *testing.T) {
	ctx := t.Context()
	e := newDeleteEnv(t)
	for _, id := range []string{"o1", "o2"} {
		mustInsert(t, e.db, "organization", pgdoc.M{"_id": id, "name": id, "billingProfileId": "bp1"})
	}
	for _, sub := range []string{"owner", "mia", "new"} {
		mustInsert(t, e.db, "users", pgdoc.M{"_id": "u-" + sub, "sub": sub, "email": sub + "@example.invalid"})
		if _, err := e.orgs.AddMember(ctx, "o1", sub, "OWNER"); err != nil {
			t.Fatal(err)
		}
	}
	for _, status := range []string{project.StatusScheduledForDeletion, project.StatusDeleteInProgress, project.StatusDeleted} {
		if _, err := e.db.C("project").DeleteMany(ctx, pgdoc.M{}); err != nil {
			t.Fatal(err)
		}
		mustInsert(t, e.db, "project", pgdoc.M{"_id": "p1", "name": "before", "status": status, "organizationId": "o1",
			"memberships": []pgdoc.M{{"sub": "owner", "role": "OWNER"}, {"sub": "mia", "role": "MEMBER"}}})
		before := e.project(t, "p1")
		_, rename := e.svc.Rename(ctx, "owner", "p1", "after")
		_, add := e.svc.AddMember(ctx, "p1", "new", project.RoleMember)
		_, remove := e.svc.RemoveMember(ctx, "p1", "mia")
		_, role := e.svc.UpdateMemberRole(ctx, "p1", "mia", project.RoleOwner)
		for what, err := range map[string]error{"rename": rename, "add member": add, "remove member": remove, "member role": role} {
			if !errors.Is(err, project.ErrProjectDeleting) {
				t.Errorf("%s: %s = %v", status, what, err)
			}
		}
		for _, c := range []struct{ method, path, body string }{
			{http.MethodPut, "/admin/project/p1", `{"name":"after","organizationId":"o1"}`},
			{http.MethodPut, "/admin/project/p1", `{"name":"after","organizationId":"o2"}`},
			{http.MethodPut, "/admin/project/p1/public-networks", `{"publicNetworkIds":["n1"]}`},
			{http.MethodPut, "/admin/project/p1/quota", `{"gpu":{"*":1}}`},
			{http.MethodPut, "/admin/project/p1/function-quota", `{"functions":1}`},
			{http.MethodPut, "/admin/project/p1/gpu-capacity-visible", `{"gpuCapacityVisible":true}`},
			{http.MethodPost, "/admin/projects/manage", `{"projectId":"p1","userId":"u-new","role":"MEMBER"}`},
			{http.MethodPost, "/admin/projects/manage/remove", `{"projectId":"p1","sub":"mia"}`},
			{http.MethodPost, "/admin/projects/manage/invite", `{"projectId":"p1","newUser":true,"userIds":["x@example.invalid"]}`},
		} {
			if code, body := e.call(e.console, c.method, c.path, c.body); code != http.StatusConflict || !strings.Contains(body, "This project is being deleted") {
				t.Errorf("%s: %s %s = %d %s", status, c.method, c.path, code, body)
			}
		}
		after := e.project(t, "p1")
		for _, field := range []string{"name", "status", "organizationId", "updatedAt", "quota", "functionQuota", "publicNetworkIds"} {
			if s, was := after[field], before[field]; s != was {
				t.Errorf("%s: %s = %v, was %v", status, field, s, was)
			}
		}
		if ms, _ := after["memberships"].([]any); len(ms) != 2 {
			t.Errorf("%s: memberships = %v", status, after["memberships"])
		}
	}
}

// The customer's two changes of who pays for a project get the same answer, and leave its row as it was.
func TestDeletingProjectRefusesBillingAndOrganizationChange(t *testing.T) {
	f := newSuspendedFixture(t)
	for _, status := range []string{project.StatusScheduledForDeletion, project.StatusDeleteInProgress, project.StatusDeleted} {
		for _, c := range []struct{ name, method, path, body string }{
			{"billing profile", http.MethodPost, "/project/p1/billing/bp-active", ""},
			{"organization", http.MethodPut, "/project/p1/organization", `{"organizationId":"o2"}`},
		} {
			t.Run(c.name+" on "+status, func(t *testing.T) {
				f.seed(t, pgdoc.M{"status": status, "billingProfileId": "bp-cur"})
				if code, body := f.do(c.method, c.path, c.body); code != http.StatusConflict || !strings.Contains(body, "This project is being deleted") {
					t.Errorf("%d %s", code, body)
				}
				if p := f.stored(t); p.Status != status || p.OrganizationID != "o1" || p.BillingProfileID != "bp-cur" {
					t.Errorf("%+v", p)
				}
			})
		}
	}
}

// A write of the project from a read taken before a move does not move it back: the organization it was in may be deleted
// by then.
func TestStaleProjectWriteDoesNotUndoAMove(t *testing.T) {
	ctx := t.Context()
	e := newDeleteEnv(t)
	for _, id := range []string{"o1", "o2"} {
		mustInsert(t, e.db, "organization", pgdoc.M{"_id": id, "name": id})
		if _, err := e.orgs.AddMember(ctx, id, "owner", "OWNER"); err != nil {
			t.Fatal(err)
		}
	}
	mustInsert(t, e.db, "project", pgdoc.M{"_id": "p1", "name": "n", "status": project.StatusEnabled, "organizationId": "o1", "billingProfileId": "bp1"})
	stale, err := e.projects.FindByID(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := e.projects.FindByID(ctx, "p1")
	if _, err := e.svc.MoveToOrganization(ctx, p, "o2", "owner", project.StatusEnabled); err != nil {
		t.Fatal(err)
	}
	e.want(t, http.MethodDelete, "/organizations/o1", http.StatusNoContent, "")
	stale.Name = "renamed"
	if err := e.projects.Save(ctx, stale); err != nil {
		t.Fatal(err)
	}
	stale.Status = project.StatusDeleteInProgress
	if ok, err := e.projects.SaveIfStatus(ctx, stale, project.StatusEnabled); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if got := e.project(t, "p1"); got["organizationId"] != "o2" || got["billingProfileId"] != "" || got["name"] != "renamed" {
		t.Fatalf("%v", got)
	}
}

// A customer's billing-profile change decided before a move does not move the project back, nor attach the profile of the
// organization it left. It writes the profile alone: a rename made meanwhile stays.
func TestStaleBillingProfileChangeDoesNotUndoAMove(t *testing.T) {
	ctx := t.Context()
	f := newSuspendedFixture(t)
	orgs := org.NewRepo(f.db)
	var meanwhile func(p *project.Project) error
	// The mover runs between the handler's read and its write.
	f.h.SetBillingMover(func(ctx context.Context, id string, write func(context.Context) error) error {
		p, err := f.repo.FindByID(ctx, id)
		if err == nil {
			err = meanwhile(p)
		}
		if err != nil {
			t.Error(err)
			return err
		}
		return write(ctx)
	})
	seed := pgdoc.M{"status": project.StatusEnabled, "memberships": []pgdoc.M{
		{"sub": suspendedSub, "role": project.RoleOwner}, {"sub": "only-in-o1", "role": project.RoleMember}}}

	f.seed(t, seed)
	meanwhile = func(p *project.Project) error { p.Name = "renamed"; return f.repo.Save(ctx, p) }
	if code, body := f.do(http.MethodPost, "/project/p1/billing/bp-active", ""); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if p := f.stored(t); p.OrganizationID != "o1" || p.BillingProfileID != "bp-active" || p.Name != "renamed" || p.Status != project.StatusEnabled {
		t.Fatalf("%+v", p)
	}

	for _, deleted := range []bool{false, true} {
		f.seed(t, seed)
		meanwhile = func(p *project.Project) error {
			_, err := f.svc.MoveToOrganization(ctx, p, "o2", suspendedSub, project.StatusEnabled)
			if err == nil && deleted {
				_, err = orgs.DeleteOrganization(ctx, "o1")
			}
			return err
		}
		if code, body := f.do(http.MethodPost, "/project/p1/billing/bp-active", ""); code != http.StatusConflict ||
			!strings.Contains(body, "The project changed meanwhile. Try again") {
			t.Fatalf("o1 deleted %v: %d %s", deleted, code, body)
		}
		if p := f.stored(t); p.OrganizationID != "o2" || p.BillingProfileID != "" || len(p.Memberships) != 1 {
			t.Fatalf("o1 deleted %v: the billing change undid the move: %+v", deleted, p)
		}
	}
}

// What happens to the project between the console update's read and its write: a deletion or a move to another organization
// refuses the update, which would put back the organization or the billing profile of the read.
func TestConsoleProjectUpdateSeesWhatChangedMeanwhile(t *testing.T) {
	ctx := t.Context()
	e := newDeleteEnv(t)
	for _, id := range []string{"o1", "o2"} {
		mustInsert(t, e.db, "organization", pgdoc.M{"_id": id, "name": id})
	}
	mustInsert(t, e.db, "project", pgdoc.M{"_id": "p1", "name": "before", "status": project.StatusEnabled, "organizationId": "o1"})
	var meanwhile func() error
	h := admin.NewHandler(admin.NewRepo(e.db), nil, user.NewRepo(e.db), nil, nil, nil, nil, nil, nil, nil, "", "test-iss", "test-cid")
	h.SetProjectCloudOps(&admin.ProjectCloudOps{HoldForMove: func(context.Context, string, string, string) (bool, error) { return false, meanwhile() }})
	r := chi.NewRouter()
	h.Routes(r)
	e.console = r

	meanwhile = func() error {
		p, err := e.projects.FindByID(ctx, "p1")
		if err == nil {
			_, err = e.svc.MoveToOrganization(ctx, p, "o2", "owner", project.StatusEnabled)
		}
		if err == nil {
			_, err = e.orgs.DeleteOrganization(ctx, "o1")
		}
		return err
	}
	if code, body := e.call(e.console, http.MethodPut, "/admin/project/p1", `{"name":"renamed","organizationId":"o1","billingProfileId":"bp-of-o1"}`); code != http.StatusConflict ||
		!strings.Contains(body, "The project changed meanwhile. Try again") {
		t.Fatalf("%d %s", code, body)
	}
	if p := e.project(t, "p1"); p["organizationId"] != "o2" || p["billingProfileId"] != "" || p["name"] != "before" {
		t.Fatalf("the update undid the move: %v", p)
	}

	meanwhile = func() error { _, err := e.svc.DeleteNow(ctx, "p1"); return err }
	if code, body := e.call(e.console, http.MethodPut, "/admin/project/p1", `{"name":"late","organizationId":"o2"}`); code != http.StatusConflict ||
		!strings.Contains(body, "The project changed meanwhile. Try again") {
		t.Fatalf("%d %s", code, body)
	}
	if p := e.project(t, "p1"); p["name"] != "before" || p["status"] != project.StatusDeleteInProgress {
		t.Fatalf("%v", p)
	}
}
