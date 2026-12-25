//go:build integration

package integration

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/registry"
	"github.com/mutex-solutions/proxcloud/internal/mailoutbox"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/projectinvite"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// teardownEnv is the project handler with every per-project store cmd/api wires and no provider: a teardown touches the
// database alone.
type teardownEnv struct {
	db      *pgdoc.DB
	h       *project.Handler
	outbox  *mailoutbox.Store
	invites *projectinvite.Repo
	inviteH *projectinvite.Handler
}

// durableInvites queues an invitation's mail as cmd/api's adapter does.
type durableInvites struct{ store *mailoutbox.Store }

func (d durableInvites) EnqueueInviteTx(ctx context.Context, r projectinvite.InviteRequest) (mailoutbox.QueueResult, error) {
	return d.store.EnqueueInviteTx(ctx, mailoutbox.Invite{InviteID: r.InviteID, Date: r.Date, ExpiresAt: r.ExpiresAt,
		Recipient: mailoutbox.Recipient{Key: "recipient-00", Address: r.Email}, From: "sender@example.invalid", Subject: "Join", TextBody: r.JoinURL})
}

func newTeardownEnv(t *testing.T) *teardownEnv {
	t.Helper()
	db := freshPG(t)
	e := &teardownEnv{db: db, outbox: mailoutbox.New(db, mailKeys(t)), invites: projectinvite.NewRepo(db)}
	if err := e.outbox.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	orgs, users, bills := org.NewRepo(db), user.NewRepo(db), billing.NewRepo(db)
	svc := project.NewService(project.NewRepo(db), orgs, bills, users, nil)
	e.h = project.NewHandler(svc, nil, nil, users, nil, bills, cloud.NewRepo(db),
		externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key")), nil, nil, "r1")
	e.h.SetSandboxKeys(db.C("sandbox_api_keys"))
	e.h.SetRegistryTokens(db.C("registry_tokens"))
	e.h.SetSandboxSafety(db.C("sandbox_safety"), nil)
	e.h.SetDNSOwnership(db.C("dns_ownership"))
	e.h.SetIdempotency(db.C("cloudIdempotency"), "k")
	e.invites.SetInviteCanceler(e.outbox)
	e.h.SetInviteCleanup(e.invites.DeleteForProject)
	if err := e.invites.EnsureIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.inviteH = projectinvite.NewHandler(e.invites, users, svc, orgs, nil, nil, "https://console.example.invalid")
	e.inviteH.SetInviteOutbox(durableInvites{e.outbox})
	return e
}

func (e *teardownEnv) invite(t *testing.T, email, projectID string) string {
	t.Helper()
	if err := e.inviteH.InviteToProject(t.Context(), &user.User{Sub: "operator"}, email, projectID); err != nil {
		t.Fatal(err)
	}
	var inv struct {
		IDs []string `json:"outboxIds"`
	}
	if found, err := e.db.C("projectInvite").FindOne(t.Context(), pgdoc.M{"email": email, "projectId": projectID}, &inv); err != nil || !found || len(inv.IDs) != 1 {
		t.Fatalf("invite of %s: %v %v %v", email, found, err, inv.IDs)
	}
	return inv.IDs[0]
}

func (e *teardownEnv) mail(t *testing.T, id, state string) {
	t.Helper()
	if s, err := e.outbox.GetStatus(t.Context(), id); err != nil || s.State != state {
		t.Fatalf("queued mail is %q, want %q (%v)", s.State, state, err)
	}
}

func (e *teardownEnv) count(t *testing.T, table string, f pgdoc.M, want int64) {
	t.Helper()
	if n, err := e.db.C(table).Count(t.Context(), f); err != nil || n != want {
		t.Fatalf("%s %v: %d rows, want %d (%v)", table, f, n, want, err)
	}
}

func (e *teardownEnv) status(t *testing.T, id, want string) {
	t.Helper()
	var p pgdoc.M
	if _, err := e.db.C("project").Get(t.Context(), id, &p); err != nil || p["status"] != want {
		t.Fatalf("project is %v, want %s (%v)", p["status"], want, err)
	}
}

// A teardown takes the project's invitations with their queued mail, and once it is clean the rows kept per project. A pass
// that must be repeated keeps those rows. Another project's rows, the hosts ever issued and the image pins stay.
func TestTeardownRemovesTheProjectsRows(t *testing.T) {
	ctx := t.Context()
	e := newTeardownEnv(t)
	for _, id := range []string{"p1", "p2"} {
		mustInsert(t, e.db, "project", pgdoc.M{"_id": id, "name": id, "status": project.StatusEnabled})
		for _, table := range []string{"sandbox_api_keys", "server_egress_policies", "dns_ownership", "cloudIdempotency", "function_hosts", "sandbox_runtime_start"} {
			mustInsert(t, e.db, table, pgdoc.M{"_id": table + "-" + id, "projectId": id})
		}
		mustInsert(t, e.db, "sandbox_safety", pgdoc.M{"_id": "abuse:svc:" + id + ":sb1"})
	}
	// The provider's own state; and a key where the project's id stands in the sandbox's place.
	mustInsert(t, e.db, "sandbox_safety", pgdoc.M{"_id": "rotation:svc"})
	mustInsert(t, e.db, "sandbox_safety", pgdoc.M{"_id": "abuse:svc:p2:p1:x"})
	queued, sent, other := e.invite(t, "a@example.invalid", "p1"), e.invite(t, "b@example.invalid", "p1"), e.invite(t, "a@example.invalid", "p2")
	if _, err := e.db.Pool.Exec(ctx, `UPDATE mail_outbox SET state='accepted',reason='relay_accepted' WHERE id=$1`, sent); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, e.db, "projectInvite", pgdoc.M{"_id": "legacy", "email": "c@example.invalid", "projectId": "p1", "token": "tok", "deliveryMode": "legacy",
		"expiresAt": time.Now().UTC().Add(time.Hour)})
	if _, err := e.db.C("project").SetByID(ctx, "p1", pgdoc.M{"status": project.StatusDeleteInProgress}, nil); err != nil {
		t.Fatal(err)
	}
	perProject := []string{"sandbox_api_keys", "server_egress_policies", "dns_ownership", "cloudIdempotency"}

	// The mail of one invitation cannot be cancelled: no invitation goes, and the project stays for the next sweep.
	if _, err := e.db.Pool.Exec(ctx, `CREATE FUNCTION no_cancel() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'down'; END $$;
		CREATE TRIGGER no_cancel BEFORE UPDATE ON mail_outbox FOR EACH ROW EXECUTE FUNCTION no_cancel()`); err != nil {
		t.Fatal(err)
	}
	if err := e.h.TeardownProject(ctx, "p1"); err == nil {
		t.Fatal("a teardown that left the invitations says it is clean")
	}
	e.status(t, "p1", project.StatusDeleteInProgress)
	e.count(t, "projectInvite", pgdoc.M{"projectId": "p1"}, 3)
	e.mail(t, queued, mailoutbox.Pending)
	for _, table := range perProject {
		e.count(t, table, pgdoc.M{"projectId": "p1"}, 1)
	}
	e.count(t, "sandbox_safety", pgdoc.M{}, 4)
	if _, err := e.db.Pool.Exec(ctx, `DROP TRIGGER no_cancel ON mail_outbox`); err != nil {
		t.Fatal(err)
	}

	if err := e.h.TeardownProject(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	e.status(t, "p1", project.StatusDeleted)
	e.count(t, "projectInvite", pgdoc.M{"projectId": "p1"}, 0)
	e.mail(t, queued, mailoutbox.Expired)
	e.mail(t, sent, "accepted")
	for _, table := range perProject {
		e.count(t, table, pgdoc.M{"projectId": "p1"}, 0)
		e.count(t, table, pgdoc.M{"projectId": "p2"}, 1)
	}
	for id, want := range map[string]int64{"abuse:svc:p1:sb1": 0, "abuse:svc:p2:sb1": 1, "abuse:svc:p2:p1:x": 1, "rotation:svc": 1} {
		e.count(t, "sandbox_safety", pgdoc.M{"_id": id}, want)
	}
	e.count(t, "projectInvite", pgdoc.M{"projectId": "p2"}, 1)
	e.mail(t, other, mailoutbox.Pending)
	e.count(t, "function_hosts", pgdoc.M{"projectId": "p1"}, 1)
	e.count(t, "sandbox_runtime_start", pgdoc.M{"projectId": "p1"}, 1)
}

// The registry's tokens go before the project is DELETED: after that no sweep comes back for them. One that cannot delete
// them keeps the project, and the next sweep ends it. Another project's stay.
func TestTeardownRemovesTheRegistryTokens(t *testing.T) {
	ctx := t.Context()
	e := newTeardownEnv(t)
	for _, id := range []string{"p1", "p2"} {
		mustInsert(t, e.db, "project", pgdoc.M{"_id": id, "name": id, "status": project.StatusEnabled})
		for _, kind := range []string{registry.KindUser, registry.KindCluster, registry.KindBuild} {
			mustInsert(t, e.db, "registry_tokens", pgdoc.M{"_id": kind + "-" + id, "projectId": id, "kind": kind})
		}
	}
	if _, err := e.db.C("project").SetByID(ctx, "p1", pgdoc.M{"status": project.StatusScheduledForDeletion,
		"scheduledForDeletionAt": time.Now().UTC().Add(-time.Hour)}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Pool.Exec(ctx, `CREATE FUNCTION no_delete() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'down'; END $$;
		CREATE TRIGGER no_delete BEFORE DELETE ON registry_tokens FOR EACH ROW EXECUTE FUNCTION no_delete()`); err != nil {
		t.Fatal(err)
	}
	job := project.NewDeletionJob(project.NewRepo(e.db), teardownDeleter(e.h.TeardownProject), nil)
	if n, err := job.ExecuteAll(ctx); err != nil || n != 0 {
		t.Fatalf("a sweep that left the tokens deleted %d projects (%v)", n, err)
	}
	e.status(t, "p1", project.StatusDeleteInProgress)
	e.count(t, "registry_tokens", pgdoc.M{"projectId": "p1"}, 3)
	if _, err := e.db.Pool.Exec(ctx, `DROP TRIGGER no_delete ON registry_tokens`); err != nil {
		t.Fatal(err)
	}
	if n, err := job.ExecuteAll(ctx); err != nil || n != 1 {
		t.Fatalf("the next sweep deleted %d projects, want 1 (%v)", n, err)
	}
	e.count(t, "project", pgdoc.M{"_id": "p1"}, 0)
	e.count(t, "registry_tokens", pgdoc.M{"projectId": "p1"}, 0)
	e.count(t, "registry_tokens", pgdoc.M{"projectId": "p2"}, 3)
}

// No invitation gets into a project that is being deleted: refused when it is asked for, and when the deletion starts
// between that check and the insert, refused under the lock the teardown's cleanup takes. Both ways of storing one.
func TestInviteIntoADeletingProjectIsRefused(t *testing.T) {
	for _, durable := range []bool{true, false} {
		name := map[bool]string{true: "durable", false: "legacy"}[durable]
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			e := newTeardownEnv(t)
			if !durable {
				e.inviteH.SetInviteOutbox(nil)
			}
			refused := func(err error, status int) {
				t.Helper()
				var he *httpx.HTTPError
				if !errors.As(err, &he) || he.Status != status {
					t.Fatalf("invite = %v, want %d", err, status)
				}
				e.count(t, "projectInvite", pgdoc.M{}, 0)
				e.count(t, "mail_outbox", pgdoc.M{}, 0)
			}
			invite := func() error {
				return e.inviteH.InviteToProject(ctx, &user.User{Sub: "operator"}, "a@example.invalid", "p1")
			}
			mustInsert(t, e.db, "project", pgdoc.M{"_id": "p1", "name": "p1", "status": project.StatusEnabled})
			for _, change := range []struct {
				sql    string
				status int
			}{
				{`UPDATE project SET doc = doc || '{"status":"DELETE_IN_PROGRESS"}' WHERE id='p1'`, http.StatusConflict},
				{`DELETE FROM project WHERE id='p1'`, http.StatusNotFound},
			} {
				if _, err := e.db.C("project").SetByID(ctx, "p1", pgdoc.M{"status": project.StatusEnabled}, nil); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				if err := e.db.WithTx(ctx, func(tc context.Context) error {
					if err := e.db.LockXact(tc, "project-invite-decisions-v1"); err != nil {
						return err
					}
					go func() { done <- invite() }()
					waitBlocked(t, e.db, "advisory") // past its first read of the project, which was ENABLED
					tx, err := e.db.Tx(tc)
					if err != nil {
						return err
					}
					_, err = tx.Exec(tc, change.sql)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				refused(<-done, change.status)
				if change.status == http.StatusConflict {
					refused(invite(), http.StatusConflict)
				}
			}
		})
	}
}

// A provider that cannot be read may hold the project's machines, buckets or backups: the pass is not a clean one (the file
// share and DNS legs read every provider of the project).
func TestTeardownRetriesWhenAProviderCannotBeRead(t *testing.T) {
	ctx := t.Context()
	e := newTeardownEnv(t)
	mustInsert(t, e.db, "externalService", pgdoc.M{"_id": "svc", "status": 5}) // not a document the platform can decode
	mustInsert(t, e.db, "project", pgdoc.M{"_id": "p1", "name": "p1", "status": project.StatusDeleteInProgress,
		"services": []pgdoc.M{{"serviceId": "svc", "provider": "proxmox"}, {"serviceId": "removed", "provider": "proxmox"}}})
	if err := e.h.TeardownProject(ctx, "p1"); err == nil {
		t.Fatal("the teardown skipped a provider and says it is clean")
	}
	e.status(t, "p1", project.StatusDeleteInProgress)
	// One that was removed from the platform holds nobody up.
	if _, err := e.db.C("externalService").DeleteByID(ctx, "svc"); err != nil {
		t.Fatal(err)
	}
	if err := e.h.TeardownProject(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	e.status(t, "p1", project.StatusDeleted)
}
