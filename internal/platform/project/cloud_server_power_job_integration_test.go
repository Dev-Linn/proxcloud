//go:build integration

package project

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// powerServerRow is a server row in project p1 on provider svc with VM 101.
func powerServerRow(t *testing.T, ctx context.Context, h *Handler, name string) *cloud.CloudResource {
	t.Helper()
	row := &cloud.CloudResource{ServiceID: "svc", ProjectID: "p1", Region: "r1", Type: cloud.TypeServer, ExternalID: "101",
		Data: map[string]any{"server": map[string]any{"name": name, "status": "ACTIVE", "host": "pve1"}}}
	saved, err := h.cloud.Insert(ctx, row)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

// powerReadHandler wires a server-job handler for tenant reads: alice is set as p1's owner and the user/policy/billing
// services cloudGet needs. The project has no organization, so ownership alone grants the read.
func powerReadHandler(t *testing.T, ctx context.Context, db *pgdoc.DB, h *Handler) {
	t.Helper()
	if _, err := db.C("project").SetFieldsOne(ctx, pgdoc.M{"_id": "p1"},
		pgdoc.M{"memberships": []Membership{{Sub: "alice", Role: RoleOwner}}}, nil); err != nil {
		t.Fatal(err)
	}
	users := user.NewRepo(db)
	h.users = users
	h.billing = billing.NewRepo(db)
	h.svc = NewService(NewRepo(db), org.NewRepo(db), nil, users, nil)
	h.policy = NewPolicy(org.NewPolicy(org.NewRepo(db)))
}

// powerGet is GET /project/{id}/cloud/{resourceId} as alice: the tenant's read of the row.
func powerGet(t *testing.T, h *Handler, id string) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/project/p1/cloud/"+id, nil)
	r = r.WithContext(httpx.WithRC(r.Context(), &httpx.RequestContext{Sub: "alice"}))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "p1")
	rctx.URLParams.Add("resourceId", id)
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	h.cloudGet(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET of the row answered %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// powerList is GET /project/{id}/resource?type=SERVER as alice.
func powerList(t *testing.T, h *Handler) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/project/p1/resource?type=SERVER", nil)
	r = r.WithContext(httpx.WithRC(r.Context(), &httpx.RequestContext{Sub: "alice"}))
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "p1")
	r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
	w := httptest.NewRecorder()
	h.cloudResourceList(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("list answered %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

// A power action answers once Proxmox accepts the task, without waiting for the task to end (a soft stop can take
// about 65 s). The job the request queues follows the task: a task that ends failed writes its reason on the server's
// row (data.server.fault.message), where a refresh and a sync keep it, and a later accepted power action clears it.
// The tenant's JSON (the action's answer, a GET of the row, the list) carries the task's digest, never its UPID.
func TestServerPowerActionAnswersAtAcceptanceAndJobShowsFailure(t *testing.T) {
	ctx := context.Background()
	db, jobs := serverJobDB(ctx, t, map[string]int{"p1": 5})
	fake := &buildFake{vms: map[int]*buildFakeVM{101: {name: "web", pool: "pc-p1", status: "running", tags: "proxcloud"}},
		tasks: map[string]int{}, exits: map[string]string{}, holdPower: true}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	h := serverJobHandler(ctx, t, db, jobs, srv.URL)
	h.SetServerPowerJobs(jobs)
	powerReadHandler(t, ctx, db, h)
	row := powerServerRow(t, ctx, h, "web")
	es, err := h.esSvc.Get(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	act := func(action string) (int, string) {
		t.Helper()
		cur, err := h.cloud.FindByID(ctx, row.ID)
		if err != nil || cur == nil {
			t.Fatalf("row: %v %v", cur, err)
		}
		req := httptest.NewRequest(http.MethodPost, "/cloud/"+row.ID+"/action", strings.NewReader(`{"action":"`+action+`"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		start := time.Now()
		if !h.pveAction(w, req, &user.User{Sub: "alice"}, &Project{ID: "p1"}, es, cur, action, map[string]any{}) {
			t.Fatalf("pveAction did not handle %s", action)
		}
		if took := time.Since(start); took > time.Second {
			t.Fatalf("%s took %s: the answer must not wait for the task", action, took)
		}
		return w.Code, w.Body.String()
	}
	// The reboot task runs until the test ends it: the request answers before it does (and without polling the task).
	code, actionBody := act("REBOOT")
	if code != http.StatusOK {
		t.Fatalf("REBOOT answered %d %s, want 200 at acceptance", code, actionBody)
	}
	if polls := fake.polls(); polls != 0 {
		t.Fatalf("the request polled the task %d times: it must answer at acceptance", polls)
	}
	var upid, state string
	if err := db.Pool.QueryRow(ctx, `SELECT key, state FROM durable_job WHERE kind=$1`, durablejobs.ServerPower).Scan(&upid, &state); err != nil {
		t.Fatalf("no power job queued: %v", err)
	}
	if got := fake.lastPower(); upid != got {
		t.Fatalf("job key = %q, want the task %q", upid, got)
	}
	// The tenant never sees the task UPID (it names the node and the PVE account): neither in the action's answer nor
	// in a read of the row nor in the list. The row carries the task's digest (powerTask) instead, and echoes it.
	stored, err := h.cloud.FindByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.PowerTask == "" || strings.HasPrefix(stored.PowerTask, "UPID:") || len(stored.PowerTask) != 64 {
		t.Fatalf("powerTask = %q, want a sha256 digest, not the UPID", stored.PowerTask)
	}
	for name, body := range map[string]string{"action": actionBody, "get": powerGet(t, h, row.ID), "list": powerList(t, h)} {
		if strings.Contains(body, "UPID:") || strings.Contains(body, "root@pam") {
			t.Fatalf("the %s JSON carries the task UPID: %s", name, body)
		}
		if !strings.Contains(body, stored.PowerTask) {
			t.Fatalf("the %s JSON does not carry the task digest %q: %s", name, stored.PowerTask, body)
		}
	}
	// A runner follows the task in the background, one worker like one API process.
	runCtx, stop := context.WithCancel(ctx)
	runner := &ServerPowerRunner{Jobs: jobs, Handler: h, Workers: 1, Poll: 10 * time.Millisecond, Log: slog.Default()}
	var wg sync.WaitGroup
	wg.Go(func() { runner.Run(runCtx) })
	t.Cleanup(func() { stop(); wg.Wait() })
	// Wait until the runner has claimed the job (it then waits for the task to end).
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var msg string
		if err := db.Pool.QueryRow(ctx, `SELECT state FROM durable_job WHERE kind=$1 AND key=$2`, durablejobs.ServerPower, upid).Scan(&msg); err != nil {
			t.Fatal(err)
		}
		if msg == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the runner never claimed the task (state %q)", msg)
		}
	}
	// The task failed: the timeout answer keeps the words the request gave before, now on the row.
	fake.finish(upid, "got timeout")
	var faultMsg string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		got, err := h.cloud.FindByID(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if f, ok := got.Data["server"].(map[string]any)["fault"].(map[string]any); ok {
			faultMsg, _ = f["message"].(string)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the failed power task's fault never reached the row: %v", got.Data["server"])
		}
	}
	if !strings.Contains(faultMsg, "did not respond in time") {
		t.Fatalf("fault = %q, want the timeout reason", faultMsg)
	}
	if got := powerGet(t, h, row.ID); strings.Contains(got, "UPID:") {
		t.Fatalf("GET after the fault carries a UPID: %s", got)
	}
	// A refresh keeps the fault over (KeepRowIdentity carries it): the row still shows it.
	ps, err := h.pveFor(es)
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := h.cloud.FindByID(ctx, row.ID)
	h.pveRefreshServerRow(ctx, ps, &Project{ID: "p1"}, cur)
	cur, _ = h.cloud.FindByID(ctx, row.ID)
	if _, has := cur.Data["server"].(map[string]any)["fault"]; !has {
		t.Fatalf("a refresh dropped the power fault: %v", cur.Data["server"])
	}
	// A later accepted action clears the fault on the row.
	fake.set(func(f *buildFake) { f.holdPower = false })
	if code, body := act("STOP"); code != http.StatusOK {
		t.Fatalf("STOP answered %d %s, want 200 at acceptance", code, body)
	}
	cur, _ = h.cloud.FindByID(ctx, row.ID)
	if _, has := cur.Data["server"].(map[string]any)["fault"]; has {
		t.Fatalf("the fault survived an accepted power action: %v", cur.Data["server"])
	}
}

// Without the job store (tools, tests) the request waits for the task itself: a task ended on a timeout answers 409
// "did not respond in time", as it did before power actions answered at acceptance.
func TestServerPowerActionWithoutJobsKeepsTheTimeout409(t *testing.T) {
	ctx := context.Background()
	db, jobs := serverJobDB(ctx, t, map[string]int{"p1": 5})
	fake := &buildFake{vms: map[int]*buildFakeVM{101: {name: "web", pool: "pc-p1", status: "running", tags: "proxcloud"}},
		tasks: map[string]int{}, exits: map[string]string{"UPID:pve1:00000001:00000000:00000000:qmreboot:101:root@pam:": "got timeout"}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	h := serverJobHandler(ctx, t, db, jobs, srv.URL)
	row := powerServerRow(t, ctx, h, "web")
	es, err := h.esSvc.Get(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/cloud/"+row.ID+"/action", strings.NewReader(`{"action":"REBOOT"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if !h.pveAction(w, req, &user.User{Sub: "alice"}, &Project{ID: "p1"}, es, row, "REBOOT", map[string]any{}) {
		t.Fatal("pveAction did not handle REBOOT")
	}
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "did not respond in time") {
		t.Fatalf("REBOOT answered %d %s, want 409 did not respond in time", w.Code, w.Body.String())
	}
}

// When the row cannot take the accepted task (SetPowerTask fails: the database away), the request does not leave the
// task to a job (the job's fault would be dropped as stale against an older task on the row): it follows the task in
// the request, and a failed task still surfaces as the 409 it answered before.
func TestServerPowerActionTaskWriteFailureFallsBackToTheRequest(t *testing.T) {
	ctx := context.Background()
	db, jobs := serverJobDB(ctx, t, map[string]int{"p1": 5})
	fake := &buildFake{vms: map[int]*buildFakeVM{101: {name: "web", pool: "pc-p1", status: "running", tags: "proxcloud"}},
		tasks: map[string]int{}, exits: map[string]string{}, powerExit: "got timeout"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	h := serverJobHandler(ctx, t, db, jobs, srv.URL)
	h.SetServerPowerJobs(jobs)
	row := powerServerRow(t, ctx, h, "web")
	es, err := h.esSvc.Get(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	// Refuse every change of powerTask on the table: SetPowerTask fails while the rest of the database works.
	if _, err := db.Pool.Exec(ctx, `CREATE OR REPLACE FUNCTION pc_refuse_power_task() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.doc->>'powerTask' IS DISTINCT FROM OLD.doc->>'powerTask' THEN RAISE EXCEPTION 'power task write refused'; END IF; RETURN NEW; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `CREATE TRIGGER pc_refuse_power_task BEFORE UPDATE ON "cloudResource" FOR EACH ROW EXECUTE FUNCTION pc_refuse_power_task()`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/cloud/"+row.ID+"/action", strings.NewReader(`{"action":"REBOOT"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if !h.pveAction(w, req, &user.User{Sub: "alice"}, &Project{ID: "p1"}, es, row, "REBOOT", map[string]any{}) {
		t.Fatal("pveAction did not handle REBOOT")
	}
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "did not respond in time") {
		t.Fatalf("REBOOT answered %d %s, want 409 did not respond in time from the request's own follow", w.Code, w.Body.String())
	}
	var n int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM durable_job WHERE kind=$1`, durablejobs.ServerPower).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d power jobs queued after the task write failed: the request must follow the task itself", n)
	}
	cur, _ := h.cloud.FindByID(ctx, row.ID)
	if cur.PowerTask != "" {
		t.Fatalf("powerTask = %q, want it unchanged when the write was refused", cur.PowerTask)
	}
}

// A power task an older action left behind cannot write its failure over a newer accepted action: the row carries the
// last accepted task's digest (powerTask), and a job writes its fault and refreshes the row only while it still does.
// A task whose end cannot be read past 20 minutes writes the outcome-unknown fault on the row, when it is still that
// task the row carries.
func TestServerPowerActionStaleFaultIsIgnored(t *testing.T) {
	ctx := context.Background()
	db, jobs := serverJobDB(ctx, t, map[string]int{"p1": 5})
	fake := &buildFake{vms: map[int]*buildFakeVM{101: {name: "web", pool: "pc-p1", status: "running", tags: "proxcloud"}},
		tasks: map[string]int{}, exits: map[string]string{}, holdPower: true}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	h := serverJobHandler(ctx, t, db, jobs, srv.URL)
	h.SetServerPowerJobs(jobs)
	row := powerServerRow(t, ctx, h, "web")
	es, err := h.esSvc.Get(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	act := func() (upid, task string) {
		t.Helper()
		cur, err := h.cloud.FindByID(ctx, row.ID)
		if err != nil || cur == nil {
			t.Fatalf("row: %v %v", cur, err)
		}
		req := httptest.NewRequest(http.MethodPost, "/cloud/"+row.ID+"/action", strings.NewReader(`{"action":"REBOOT"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if !h.pveAction(w, req, &user.User{Sub: "alice"}, &Project{ID: "p1"}, es, cur, "REBOOT", map[string]any{}) {
			t.Fatal("pveAction did not handle REBOOT")
		}
		if w.Code != http.StatusOK {
			t.Fatalf("REBOOT answered %d %s", w.Code, w.Body.String())
		}
		got, err := h.cloud.FindByID(ctx, row.ID)
		if err != nil || got == nil {
			t.Fatalf("row: %v %v", got, err)
		}
		return fake.lastPower(), got.PowerTask
	}
	upA, digestA := act()
	upB, digestB := act()
	if upA == "" || upB == "" || upA == upB || digestA == digestB {
		t.Fatalf("accepted tasks = %q, %q (digests %q, %q)", upA, upB, digestA, digestB)
	}
	cur, _ := h.cloud.FindByID(ctx, row.ID)
	if cur.PowerTask != digestB {
		t.Fatalf("powerTask = %q, want the last accepted task's digest %q", cur.PowerTask, digestB)
	}
	runner := &ServerPowerRunner{Jobs: jobs, Handler: h, Workers: 1, Log: slog.Default()}
	// Task A (the older action) ends failed: its job must not put the fault on the row.
	fake.finish(upA, "got timeout")
	if did, err := runner.RunOnce(ctx); !did || err != nil {
		t.Fatalf("RunOnce A: did=%v err=%v", did, err)
	}
	cur, _ = h.cloud.FindByID(ctx, row.ID)
	if _, has := cur.Data["server"].(map[string]any)["fault"]; has {
		t.Fatalf("the stale task's fault landed on the row after a newer action: %v", cur.Data["server"])
	}
	if cur.PowerTask != digestB {
		t.Fatalf("powerTask = %q, want %q", cur.PowerTask, digestB)
	}
	// Task B (the last accepted action) ends failed: its fault lands on the row.
	fake.finish(upB, "can't lock file '/var/lock/x' - got timeout")
	if did, err := runner.RunOnce(ctx); !did || err != nil {
		t.Fatalf("RunOnce B: did=%v err=%v", did, err)
	}
	cur, _ = h.cloud.FindByID(ctx, row.ID)
	fault, _ := cur.Data["server"].(map[string]any)["fault"].(map[string]any)
	if msg, _ := fault["message"].(string); !strings.Contains(msg, "busy with another operation") {
		t.Fatalf("fault = %v, want the busy reason of the last accepted task", cur.Data["server"])
	}

	// A superseded task that ends OK must not refresh the row: task C accepted, task D accepted after it, then C ends
	// OK while the row carries D. A late refresh of C would overwrite the row's state with C's read.
	upC, _ := act()
	_, digestD := act()
	fake.finish(upC, "OK")
	// The VM now reads stopped, and the row (as D's refresh last saw it) says ACTIVE; C's refresh would make it SHUTOFF.
	fake.set(func(f *buildFake) { f.vms[101].status = "stopped" })
	if did, err := runner.RunOnce(ctx); !did || err != nil {
		t.Fatalf("RunOnce C: did=%v err=%v", did, err)
	}
	cur, _ = h.cloud.FindByID(ctx, row.ID)
	if got := cur.Data["server"].(map[string]any)["status"]; got != "ACTIVE" {
		t.Fatalf("row status = %v after the superseded task's OK: it must not have been refreshed", got)
	}
	if cur.PowerTask != digestD {
		t.Fatalf("powerTask = %q, want %q", cur.PowerTask, digestD)
	}

	// The outcome-unknown fault, on the provider-unavailable path: a task whose end cannot be read past 20 minutes
	// marks the row, when the row still carries that task.
	fake.set(func(f *buildFake) { f.vms[101].status = "running" }) // a REBOOT needs the VM running
	upE, digestE := act()
	// Drop the older pending jobs (D's) so E is the one claimed, and back-date it past the 20-minute lifetime.
	if _, err := db.Pool.Exec(ctx, `DELETE FROM durable_job WHERE kind=$1 AND key<>$2`, durablejobs.ServerPower, upE); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET created_at = clock_timestamp() - interval '21 minutes' WHERE kind=$1 AND key=$2`, durablejobs.ServerPower, upE); err != nil {
		t.Fatal(err)
	}
	h.pveFor = nil // the provider cannot be reached: the look is retried until the lifetime runs out
	if did, err := runner.RunOnce(ctx); !did || err != nil {
		t.Fatalf("RunOnce E: did=%v err=%v", did, err)
	}
	cur, _ = h.cloud.FindByID(ctx, row.ID)
	fault, _ = cur.Data["server"].(map[string]any)["fault"].(map[string]any)
	if msg, _ := fault["message"].(string); !strings.Contains(msg, "outcome of the power action is not known") {
		t.Fatalf("fault = %v, want the outcome-unknown message (digest %s)", cur.Data["server"], digestE)
	}
}

// A task whose end cannot be read (the task status answer is an error, not a transient one) past 20 minutes also
// writes the outcome-unknown fault on the row: the task_unreadable path, not only provider_unavailable.
func TestServerPowerActionUnreadableTaskPastLifetimeWritesOutcomeUnknown(t *testing.T) {
	ctx := context.Background()
	db, jobs := serverJobDB(ctx, t, map[string]int{"p1": 5})
	fake := &buildFake{vms: map[int]*buildFakeVM{101: {name: "web", pool: "pc-p1", status: "running", tags: "proxcloud"}},
		tasks: map[string]int{}, exits: map[string]string{}, holdPower: true}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	h := serverJobHandler(ctx, t, db, jobs, srv.URL)
	h.SetServerPowerJobs(jobs)
	row := powerServerRow(t, ctx, h, "web")
	es, err := h.esSvc.Get(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := h.cloud.FindByID(ctx, row.ID)
	req := httptest.NewRequest(http.MethodPost, "/cloud/"+row.ID+"/action", strings.NewReader(`{"action":"REBOOT"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if !h.pveAction(w, req, &user.User{Sub: "alice"}, &Project{ID: "p1"}, es, cur, "REBOOT", map[string]any{}) {
		t.Fatal("pveAction did not handle REBOOT")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("REBOOT answered %d %s", w.Code, w.Body.String())
	}
	// Past 20 minutes, and the task status answer is a plain 500 (a final answer, not a transient poll): FollowPowerTask
	// reports task_unreadable, and the lifetime write marks the row.
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET created_at = clock_timestamp() - interval '21 minutes' WHERE kind=$1`, durablejobs.ServerPower); err != nil {
		t.Fatal(err)
	}
	fake.set(func(f *buildFake) {
		f.gate = func(r *http.Request) bool { return fakeTaskPath.FindStringSubmatch(r.URL.Path) == nil }
	})
	runner := &ServerPowerRunner{Jobs: jobs, Handler: h, Workers: 1, Log: slog.Default()}
	if did, err := runner.RunOnce(ctx); !did || err != nil {
		t.Fatalf("RunOnce: did=%v err=%v", did, err)
	}
	cur, _ = h.cloud.FindByID(ctx, row.ID)
	fault, _ := cur.Data["server"].(map[string]any)["fault"].(map[string]any)
	if msg, _ := fault["message"].(string); !strings.Contains(msg, "outcome of the power action is not known") {
		t.Fatalf("fault = %v, want the outcome-unknown message after an unreadable task", cur.Data["server"])
	}
	var lastError string
	if err := db.Pool.QueryRow(ctx, `SELECT last_error FROM durable_job WHERE kind=$1`, durablejobs.ServerPower).Scan(&lastError); err != nil {
		t.Fatal(err)
	}
	if lastError != "task_unreadable" {
		t.Fatalf("job last_error = %q, want task_unreadable", lastError)
	}
}

// Last accepted action wins (docs/api.md): a server has two power actions in flight (A accepted, then B accepted),
// and A's task fails while the row carries B's digest. A's failure is not written on the row (its outcome is ignored),
// and B's outcome still applies: B's task ending refreshes the row to the server's live state.
func TestServerPowerActionSupersededTaskFailureIsIgnored(t *testing.T) {
	ctx := context.Background()
	db, jobs := serverJobDB(ctx, t, map[string]int{"p1": 5})
	fake := &buildFake{vms: map[int]*buildFakeVM{101: {name: "web", pool: "pc-p1", status: "running", tags: "proxcloud"}},
		tasks: map[string]int{}, exits: map[string]string{}, holdPower: true}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	h := serverJobHandler(ctx, t, db, jobs, srv.URL)
	h.SetServerPowerJobs(jobs)
	row := powerServerRow(t, ctx, h, "web")
	es, err := h.esSvc.Get(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	act := func() (upid, task string) {
		t.Helper()
		cur, err := h.cloud.FindByID(ctx, row.ID)
		if err != nil || cur == nil {
			t.Fatalf("row: %v %v", cur, err)
		}
		req := httptest.NewRequest(http.MethodPost, "/cloud/"+row.ID+"/action", strings.NewReader(`{"action":"REBOOT"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if !h.pveAction(w, req, &user.User{Sub: "alice"}, &Project{ID: "p1"}, es, cur, "REBOOT", map[string]any{}) {
			t.Fatal("pveAction did not handle REBOOT")
		}
		if w.Code != http.StatusOK {
			t.Fatalf("REBOOT answered %d %s", w.Code, w.Body.String())
		}
		got, err := h.cloud.FindByID(ctx, row.ID)
		if err != nil || got == nil {
			t.Fatalf("row: %v %v", got, err)
		}
		return fake.lastPower(), got.PowerTask
	}
	upA, digestA := act()
	upB, digestB := act()
	if upA == "" || upB == "" || upA == upB || digestA == digestB {
		t.Fatalf("accepted tasks = %q, %q (digests %q, %q)", upA, upB, digestA, digestB)
	}
	runner := &ServerPowerRunner{Jobs: jobs, Handler: h, Workers: 1, Log: slog.Default()}
	// Hold B's job back so the runner claims A's first; A's task ends failed while the row carries B.
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET next_at = clock_timestamp() + interval '1 minute' WHERE kind=$1 AND key=$2`, durablejobs.ServerPower, upB); err != nil {
		t.Fatal(err)
	}
	fake.finish(upA, "got timeout")
	if did, err := runner.RunOnce(ctx); !did || err != nil {
		t.Fatalf("RunOnce A: did=%v err=%v", did, err)
	}
	cur, err := h.cloud.FindByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := cur.Data["server"].(map[string]any)["fault"]; has {
		t.Fatalf("superseded task A's failure landed on the row: %v", cur.Data["server"])
	}
	if cur.PowerTask != digestB {
		t.Fatalf("powerTask = %q, want %q (the last accepted action's digest)", cur.PowerTask, digestB)
	}
	// Release B's job; B's task ends OK: its late refresh applies to the row.
	if _, err := db.Pool.Exec(ctx, `UPDATE durable_job SET next_at = clock_timestamp() WHERE kind=$1 AND key=$2`, durablejobs.ServerPower, upB); err != nil {
		t.Fatal(err)
	}
	fake.finish(upB, "OK")
	fake.set(func(f *buildFake) { f.vms[101].status = "stopped" })
	if did, err := runner.RunOnce(ctx); !did || err != nil {
		t.Fatalf("RunOnce B: did=%v err=%v", did, err)
	}
	cur, err = h.cloud.FindByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := cur.Data["server"].(map[string]any)["status"]; got != "SHUTOFF" {
		t.Fatalf("row status = %v after B ended OK, want SHUTOFF from B's refresh", got)
	}
	if _, has := cur.Data["server"].(map[string]any)["fault"]; has {
		t.Fatalf("a fault is on the row after B ended OK: %v", cur.Data["server"])
	}
}

// A failure of the latest accepted task (the row still carries its digest) does set the row's fault.
func TestServerPowerActionLatestTaskFailureSetsFault(t *testing.T) {
	ctx := context.Background()
	db, jobs := serverJobDB(ctx, t, map[string]int{"p1": 5})
	fake := &buildFake{vms: map[int]*buildFakeVM{101: {name: "web", pool: "pc-p1", status: "running", tags: "proxcloud"}},
		tasks: map[string]int{}, exits: map[string]string{}, holdPower: true}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	h := serverJobHandler(ctx, t, db, jobs, srv.URL)
	h.SetServerPowerJobs(jobs)
	row := powerServerRow(t, ctx, h, "web")
	es, err := h.esSvc.Get(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	cur, _ := h.cloud.FindByID(ctx, row.ID)
	req := httptest.NewRequest(http.MethodPost, "/cloud/"+row.ID+"/action", strings.NewReader(`{"action":"REBOOT"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	if !h.pveAction(w, req, &user.User{Sub: "alice"}, &Project{ID: "p1"}, es, cur, "REBOOT", map[string]any{}) {
		t.Fatal("pveAction did not handle REBOOT")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("REBOOT answered %d %s", w.Code, w.Body.String())
	}
	upid := fake.lastPower()
	runner := &ServerPowerRunner{Jobs: jobs, Handler: h, Workers: 1, Log: slog.Default()}
	fake.finish(upid, "got timeout")
	if did, err := runner.RunOnce(ctx); !did || err != nil {
		t.Fatalf("RunOnce: did=%v err=%v", did, err)
	}
	cur, err = h.cloud.FindByID(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	fault, _ := cur.Data["server"].(map[string]any)["fault"].(map[string]any)
	if msg, _ := fault["message"].(string); !strings.Contains(msg, "did not respond in time") {
		t.Fatalf("fault = %v, want the timeout reason of the latest accepted task", cur.Data["server"])
	}
}
