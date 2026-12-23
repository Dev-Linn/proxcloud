//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/lock"
	"github.com/mutex-solutions/proxcloud/internal/platform/platformconfig"
	"github.com/mutex-solutions/proxcloud/internal/platform/scheduler"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/internal/updatecheck"
	"github.com/mutex-solutions/proxcloud/internal/version"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// updateKey is the key of a release, as the receiver derives it from its master key and the version.
func updateKey(version string) func() []byte {
	m := hmac.New(sha256.New, []byte("the receiver's master key"))
	m.Write([]byte(version))
	return func() []byte { return m.Sum(nil) }
}

// updateSigned: the receiver accepts the request, under the key of the version it names.
func updateSigned(r *http.Request) bool {
	m := hmac.New(sha256.New, updateKey(r.Header.Get("X-Client-Version"))())
	m.Write([]byte(r.Header.Get("X-Client-Session") + ":" + r.Header.Get("X-Request-Time") + ":" + r.Header.Get("X-Request-Id")))
	return r.Header.Get("X-Request-Token") == hex.EncodeToString(m.Sum(nil))
}

// updateReceiver is a stand-in for the update service: it keeps every request and gives one answer.
type updateReceiver struct {
	*httptest.Server
	mu     sync.Mutex
	got    []*http.Request
	bodies []string
	answer http.HandlerFunc
}

func newUpdateReceiver(t *testing.T) *updateReceiver {
	u := &updateReceiver{answer: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"version":"99.0.1","url":"https://github.com/mutex-solutions/proxcloud/releases/tag/v99.0.1"}`)
	}}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.got, u.bodies = append(u.got, r), append(u.bodies, string(body))
		u.mu.Unlock()
		u.answer(w, r)
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *updateReceiver) count() int { u.mu.Lock(); defer u.mu.Unlock(); return len(u.got) }

func newUpdateChecker(t *testing.T, db *pgdoc.DB, u *updateReceiver, mode string) *updatecheck.Checker {
	t.Helper()
	c := updatecheck.New(db, mode, "helm", slog.New(slog.DiscardHandler))
	c.Key, c.Endpoint = updateKey(c.Version), u.URL+"/v1/proxcloud/check"
	if err := c.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

func updateDue(t *testing.T, db *pgdoc.DB) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `UPDATE "updateCheck" SET next_at = clock_timestamp()`); err != nil {
		t.Fatal(err)
	}
}

func updateStatus(t *testing.T, c *updatecheck.Checker) updatecheck.Status {
	t.Helper()
	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// The first request waits a day, a restart does not start the day again, and what arrives is exactly the documented
// request: a header, a query or a body that is not in this list fails here.
func TestUpdateCheckSendsOnlyWhatIsDocumented(t *testing.T) {
	ctx, db, u := context.Background(), freshPG(t), newUpdateReceiver(t)
	c := newUpdateChecker(t, db, u, "on")
	first := updateStatus(t, c)
	if wait := time.Until(*first.NextAt); first.State != "on" || wait < 24*time.Hour-time.Minute || wait > 24*time.Hour+31*time.Minute {
		t.Fatalf("state %s, first request in %s", first.State, wait)
	}
	c.Check(ctx)
	second := newUpdateChecker(t, db, u, "on") // a restart
	second.Check(ctx)
	if st := updateStatus(t, second); !st.NextAt.Equal(*first.NextAt) || st.Headers["X-Client-Session"] != first.Headers["X-Client-Session"] {
		t.Errorf("a restart changed the row: %+v, was %+v", st, first)
	}
	if u.count() != 0 {
		t.Fatalf("%d requests in the first day", u.count())
	}

	updateDue(t, db)
	c.Check(ctx)
	if u.count() != 1 {
		t.Fatalf("%d requests when due", u.count())
	}
	r, body := u.got[0], u.bodies[0]
	want := []string{"Accept", "Connection", "User-Agent", "X-Client-Session", "X-Client-Version", "X-Request-Id", "X-Request-Time", "X-Request-Token"}
	if got := slices.Sorted(maps.Keys(r.Header)); !slices.Equal(got, want) {
		t.Errorf("headers %v, want %v", got, want)
	}
	for name, v := range map[string]string{"Accept": "application/json", "Connection": "close", "User-Agent": "ProxCloud",
		"X-Client-Session": first.Headers["X-Client-Session"], "X-Client-Version": version.String()} {
		if got := r.Header.Values(name); len(got) != 1 || got[0] != v {
			t.Errorf("%s: %q, want %q", name, got, v)
		}
	}
	if r.Method != http.MethodGet || r.URL.Path != "/v1/proxcloud/check" || r.URL.RawQuery != "method=helm" || body != "" || len(r.TransferEncoding) != 0 || r.ContentLength != 0 {
		t.Errorf("%s %s, body %q (%d)", r.Method, r.URL, body, r.ContentLength)
	}
	if !updateSigned(r) {
		t.Error("the signature does not match")
	}
	// What the console shows has the same names (net/http adds Connection by itself).
	st := updateStatus(t, c)
	shown := slices.DeleteFunc(slices.Clone(want), func(s string) bool { return s == "Connection" })
	if got := slices.Sorted(maps.Keys(st.Headers)); !slices.Equal(got, shown) {
		t.Errorf("the console shows %v, want %v", got, shown)
	}
	if st.LastResult != "ok" || st.LastAt == nil || time.Until(*st.NextAt) < 23*time.Hour || st.NewerVersion != "99.0.1" ||
		st.NewerURL != "https://github.com/mutex-solutions/proxcloud/releases/tag/v99.0.1" {
		t.Errorf("status after the answer: %+v", st)
	}
}

// Every replica asks at the same moment, many times over: one request.
func TestUpdateCheckOneRequestPerInstallation(t *testing.T) {
	ctx, db, u := context.Background(), freshPG(t), newUpdateReceiver(t)
	c := newUpdateChecker(t, db, u, "on")
	for round := 1; round <= 15; round++ {
		updateDue(t, db)
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() { c.Check(ctx) })
		}
		wg.Wait()
		if u.count() != round {
			t.Fatalf("round %d: %d requests", round, u.count())
		}
	}
}

// A replaced container, a pod on another node, an upgraded image and more replicas are one installation: the id is in the
// database. Only a new database makes a new one.
func TestUpdateCheckIDOutlivesProcessesAndReleases(t *testing.T) {
	ctx, db, u := context.Background(), freshPG(t), newUpdateReceiver(t)
	// start is a new process with its own connections, scheduler and lock, of one release with that release's key. It asks
	// as the API does, through Run, until stop.
	start := func(db *pgdoc.DB, release string) (stop func()) {
		t.Helper()
		own, err := pgdoc.Connect(ctx, db.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		c := updatecheck.New(own, "on", "helm", slog.New(slog.DiscardHandler))
		c.Version, c.Key, c.Endpoint = release, updateKey(release), u.URL+"/v1/proxcloud/check"
		if err := c.Ensure(ctx); err != nil {
			t.Fatal(err)
		}
		rctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		l := lock.New(own)
		go func() { defer close(done); c.Run(rctx, scheduler.New(l), l.Now) }()
		return func() { time.Sleep(500 * time.Millisecond); cancel(); <-done; own.Close(ctx) }
	}
	start(db, "0.17.0")() // the first start makes the id and sends nothing
	if u.count() != 0 {
		t.Fatalf("%d requests in the first day", u.count())
	}
	for i, release := range []string{"0.17.0", "0.17.0", "0.17.1", "0.18.0-rc.1"} { // a day each: a restart, two upgrades
		updateDue(t, db)
		var stops []func()
		for range 3 { // replicas
			stops = append(stops, start(db, release))
		}
		for _, stop := range stops {
			stop()
		}
		if u.count() != i+1 {
			t.Fatalf("day %d: %d requests in all", i+1, u.count())
		}
		got := u.got[i]
		if id := u.got[0].Header.Get("X-Client-Session"); len(id) != 36 || got.Header.Get("X-Client-Session") != id {
			t.Errorf("day %d, release %s: another id", i+1, release)
		}
		if got.Header.Get("X-Client-Version") != release || !updateSigned(got) {
			t.Errorf("day %d: version %s, signature valid: %v", i+1, got.Header.Get("X-Client-Version"), updateSigned(got))
		}
	}
	t.Run("a new database", func(t *testing.T) {
		db := freshPG(t)
		start(db, "0.18.0-rc.1")()
		updateDue(t, db)
		start(db, "0.18.0-rc.1")()
		if u.count() != 5 || u.got[4].Header.Get("X-Client-Session") == u.got[0].Header.Get("X-Client-Session") {
			t.Errorf("%d requests, the last one with the id of the first database", u.count())
		}
	})
}

func TestUpdateCheckOffSendsNothing(t *testing.T) {
	ctx, u := context.Background(), newUpdateReceiver(t)
	db := freshPG(t)
	c := newUpdateChecker(t, db, u, "on")
	sched := scheduler.New(lock.New(db))
	run := func(c *updatecheck.Checker) {
		t.Helper()
		updateDue(t, db)
		rctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		c.Run(rctx, sched, lock.New(db).Now)
		c.Check(ctx)
	}
	no, yes := false, true
	noKey := newUpdateChecker(t, db, u, "on")
	noKey.Key = nil
	var logged bytes.Buffer
	logMode := newUpdateChecker(t, db, u, "log")
	logMode.Log = slog.New(slog.NewTextHandler(&logged, nil))
	for name, x := range map[string]*updatecheck.Checker{"env_off": newUpdateChecker(t, db, u, "off"), "log": logMode, "no_key": noKey} {
		run(x)
		if st := updateStatus(t, x); st.State != name || u.count() != 0 {
			t.Errorf("%s: state %s, %d requests", name, st.State, u.count())
		}
		if err := x.Update(ctx, &yes, nil); err != updatecheck.ErrFixed {
			t.Errorf("%s: Update gave %v", name, err)
		}
	}
	if !strings.Contains(logged.String(), "X-Client-Session") || !strings.Contains(logged.String(), "not sent") {
		t.Errorf("log mode printed %q", logged.String())
	}
	id := updateStatus(t, c).Headers["X-Client-Session"]
	if err := c.Update(ctx, &no, nil); err != nil {
		t.Fatal(err)
	}
	run(c)
	if st := updateStatus(t, c); st.State != "off" || u.count() != 0 {
		t.Errorf("console off: %s, %d requests", st.State, u.count())
	}
	// The same setup does send once it is on, with the same id.
	if err := c.Update(ctx, &yes, nil); err != nil {
		t.Fatal(err)
	}
	run(c)
	if u.count() != 1 || u.got[0].Header.Get("X-Client-Session") != id {
		t.Errorf("on again: %d requests, id kept: %v", u.count(), u.count() == 1 && u.got[0].Header.Get("X-Client-Session") == id)
	}
}

// A site that is off from its first start gets no id, and its day of waiting starts when it is turned on.
func TestUpdateCheckOffFromTheStart(t *testing.T) {
	ctx, db, u := context.Background(), freshPG(t), newUpdateReceiver(t)
	newUpdateChecker(t, db, u, "off")
	var n int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM "updateCheck"`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d rows, %v", n, err)
	}
	c := newUpdateChecker(t, db, u, "on")
	if st := updateStatus(t, c); time.Until(*st.NextAt) < 24*time.Hour-time.Minute {
		t.Errorf("turned on: the first request is at %s", st.NextAt)
	}
	// The switch holds without a row too: an operator who deleted it for a new id and has not restarted yet.
	if _, err := db.Pool.Exec(ctx, `DELETE FROM "updateCheck"`); err != nil {
		t.Fatal(err)
	}
	no := false
	if err := c.Update(ctx, &no, nil); err != nil || updateStatus(t, c).State != "off" {
		t.Errorf("off without a row: %v, %s", err, updateStatus(t, c).State)
	}
}

// A failure costs a day: no retry, one log line, and the known version stays.
func TestUpdateCheckFailureIsNotRetried(t *testing.T) {
	ctx, db, u := context.Background(), freshPG(t), newUpdateReceiver(t)
	c := newUpdateChecker(t, db, u, "on")
	updateDue(t, db)
	c.Check(ctx)
	var logged bytes.Buffer
	c.Log = slog.New(slog.NewTextHandler(&logged, nil))
	u.answer = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	for range 2 { // two days
		updateDue(t, db)
		for range 5 {
			c.Check(ctx)
		}
	}
	st := updateStatus(t, c)
	if u.count() != 3 || st.LastResult != "http_500" || time.Until(*st.NextAt) < 23*time.Hour || st.NewerVersion != "99.0.1" {
		t.Errorf("%d requests, %+v", u.count(), st)
	}
	u.Close() // offline
	updateDue(t, db)
	c.Check(ctx)
	if st := updateStatus(t, c); st.LastResult != "unreachable" || time.Until(*st.NextAt) < 23*time.Hour {
		t.Errorf("offline: %+v", st)
	}
	if got := strings.Count(logged.String(), "\n"); got != 2 || strings.Contains(logged.String(), "127.0.0.1") {
		t.Errorf("want one line per new kind of failure, without the address: %s", logged.String())
	}
}

func TestUpdateCheckAdminRoutes(t *testing.T) {
	ctx, db, u := context.Background(), freshPG(t), newUpdateReceiver(t)
	c := newUpdateChecker(t, db, u, "on")
	events := audit.NewRepo(db)
	newRouter := func(iss, cid string, c *updatecheck.Checker) http.Handler {
		cfgs := platformconfig.NewRepo(db)
		h := admin.NewHandler(admin.NewRepo(db), nil, user.NewRepo(db), nil, nil, nil, nil, cfgs, audit.NewService(events, slog.Default()), nil, "", iss, cid)
		if c != nil {
			h.SetUpdateCheck(c)
		}
		r := chi.NewRouter()
		h.Routes(r)
		platformconfig.NewHandler(cfgs, "REMOTE_OIDC", "").Routes(r)
		return r
	}
	do := func(h http.Handler, rc *httpx.RequestContext, method, path, body string) (int, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), rc)))
		return w.Code, w.Body.String()
	}
	const path = "/admin/update-check"
	oidc, local := newRouter("iss", "cid", c), newRouter("", "", c)
	operator := &httpx.RequestContext{Sub: "op", Issuer: "iss", Azp: "cid"}
	customer := &httpx.RequestContext{Sub: "customer", Issuer: "customers", Azp: "proxcloud-ui"}
	id := updateStatus(t, c).Headers["X-Client-Session"]

	if code, body := do(oidc, operator, "GET", path, ""); code != 200 || !strings.Contains(body, id) || !strings.Contains(body, `"state":"on"`) {
		t.Errorf("GET: %d %s", code, body)
	}
	for _, m := range []string{"GET", "PUT"} {
		if code, body := do(oidc, customer, m, path, `{"enabled":false}`); code != 403 || strings.Contains(body, id) {
			t.Errorf("%s as a customer: %d %s", m, code, body)
		}
	}
	// A role that reads the platform configuration and does not change it.
	mustInsert(t, db, "adminPermission", pgdoc.M{"_id": "reader", "role": "SUPPORT"})
	reader := &httpx.RequestContext{Sub: "reader"}
	if code, body := do(local, reader, "GET", path, ""); code != 200 {
		t.Errorf("GET as a reader: %d %s", code, body)
	}
	if code, body := do(local, reader, "PUT", path, `{"enabled":false}`); code != 403 || updateStatus(t, c).State != "on" {
		t.Errorf("PUT as a reader: %d %s", code, body)
	}
	for _, bad := range []string{`{}`, `{"enabled":null}`, `{"enabled":"no"}`, `{"enabled":false,"installId":"x"}`, `nonsense`} {
		if code, body := do(oidc, operator, "PUT", path, bad); code != 400 || updateStatus(t, c).State != "on" {
			t.Errorf("PUT %s: %d %s", bad, code, body)
		}
	}
	if code, body := do(oidc, operator, "PUT", path, `{"noticeDismissed":true}`); code != 200 || !strings.Contains(body, `"noticeDismissed":true`) || !strings.Contains(body, `"state":"on"`) {
		t.Errorf("dismiss: %d %s", code, body)
	}
	if code, body := do(oidc, operator, "PUT", path, `{"enabled":false}`); code != 200 || !strings.Contains(body, `"state":"off"`) || !strings.Contains(body, `"noticeDismissed":true`) {
		t.Errorf("off: %d %s", code, body)
	}

	var evs []audit.AuditEvent
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && len(evs) < 2; time.Sleep(50 * time.Millisecond) {
		var err error
		if evs, err = events.QueryAll(ctx, audit.Filter{}, 100); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := json.Marshal(evs)
	if len(evs) != 2 || strings.Count(string(raw), `"UPDATE_CHECK"`) != 2 || !strings.Contains(string(raw), "enabled") || strings.Contains(string(raw), id) {
		t.Errorf("audit events: %s", raw)
	}

	off := newRouter("iss", "cid", newUpdateChecker(t, db, u, "off"))
	if code, body := do(off, operator, "GET", path, ""); code != 200 || !strings.Contains(body, `"state":"env_off"`) || strings.Contains(body, id) {
		t.Errorf("env_off GET: %d %s", code, body)
	}
	if code, body := do(off, operator, "PUT", path, `{"enabled":true}`); code != 409 || !strings.Contains(body, "PROXCLOUD_UPDATE_CHECK") {
		t.Errorf("env_off PUT: %d %s", code, body)
	}
	if code, _ := do(newRouter("iss", "cid", nil), operator, "GET", path, ""); code != 503 {
		t.Errorf("not wired: %d", code)
	}
	// Nothing of this in what customers and visitors read.
	for _, rc := range []*httpx.RequestContext{{}, customer} {
		if _, body := do(oidc, rc, "GET", "/platform-configuration/default", ""); strings.Contains(strings.ToLower(body), "update") || strings.Contains(body, id) {
			t.Errorf("the public platform configuration: %s", body)
		}
	}
}
