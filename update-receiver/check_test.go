package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func TestTheWorkedExampleIsCountedUnderTheHashOfItsID(t *testing.T) {
	b := setup(t)
	r := ask{}.request()
	equal(t, "token", r.Header.Get("X-Request-Token"), token)
	equal(t, "key", hex.EncodeToString(mac([]byte(master), "0.17.0")), "c144312423eed67980e1405f7b7544b00f58156297ba83dec63dc9e8b52909bb")
	w := b.send(r)
	equal(t, "answer", []any{w.Code, w.Body.String(), w.Header().Get("Cache-Control")}, []any{204, "", "no-store"})
	equal(t, "row", b.rows(installs), []string{fmt.Sprintf("proxcloud %s %d %d 0.17.0 0.17.0", idHash, T, T)})
	equal(t, "event", b.rows("SELECT * FROM events"), []string{fmt.Sprintf(
		`proxcloud %s %d {"$geoip_disable":true,"app":"proxcloud","channel":"stable","first":true,"method":"helm","version":"0.17.0"} 0`, idHash, T)})
}

func TestASecretWithATrailingNewlineWorks(t *testing.T) {
	set, err := load([]byte(twoApps), func(name string) string { return " " + env(name) + "\n" })
	if err != nil {
		t.Fatal(err)
	}
	b := setup(t)
	b.settings = set
	equal(t, "status", b.send(ask{}.request()).Code, 204)
	equal(t, "hash", b.one("SELECT id_hash FROM installs"), idHash)
}

func TestAMalformedFieldIsRefused(t *testing.T) {
	b := setup(t)
	for name, values := range map[string][]string{
		"X-Client-Session": {"", strings.ToUpper(theID), "3f2b8c1e-9d47-1a6b-8e21-5c0d7f9a1b34", theID + "0", "portal.example.org", theID + "\n"},
		"X-Request-Time":   {"", "179800000", "17980000000", "1798000000.5", "-798000000", "+798000000"},
		"X-Request-Id":     {"", nonce[1:], strings.ToUpper(nonce)},
		"X-Request-Token":  {"", token[1:], strings.ToUpper(token)},
		"X-Client-Version": {"", "v0.17.0", "0.17", "0.17.0-dev+8b26e08", "0.017.0", "0.17.0-rc.01", "0.17.10000", "0.17.0 portal.example.org"},
	} {
		for _, value := range values {
			equal(t, name+": "+value, b.send(with(ask{}.request(), name, value)).Code, 400)
		}
	}
	for _, query := range []string{"?", "?method=", "?method=docker", "?method=HELM", "?method=helm&channel=", "?method=helm&channel=beta"} {
		equal(t, query, b.send(ask{query: query}.request()).Code, 400)
	}
	for _, query := range []string{"?method=helm", "?os=linux", "?method=helm&os=beos", "?method=compose&os=linux"} {
		equal(t, "other"+query, b.send(ask{app: "other", query: query}.request()).Code, 400)
	}
	equal(t, "rows", b.rows(installs), []string{})
	equal(t, "another query field", b.send(ask{query: "?method=helm&x=1&channel=stable"}.request()).Code, 204)
}

func TestAWrongSignatureIsRefusedBeforeTheDatabaseIsAsked(t *testing.T) {
	b := setup(t)
	b.db.Close()
	key := mac([]byte(master), "0.17.0")
	message := fmt.Sprintf("%s:%d:%s", theID, T, nonce)
	for name, r := range map[string][2]string{
		"zeros": {"X-Request-Token", strings.Repeat("0", 64)},
		// The key is the 32 bytes, not their hexadecimal, and the master key itself signs nothing.
		"hexadecimal key": {"X-Request-Token", hex.EncodeToString(mac([]byte(hex.EncodeToString(key)), message))},
		"master key":      {"X-Request-Token", hex.EncodeToString(mac([]byte(master), message))},
		"time":            {"X-Request-Time", fmt.Sprint(T + 1)},
		"id":              {"X-Client-Session", install(1)},
		"nonce":           {"X-Request-Id", strings.Repeat("0", 64)},
		"version":         {"X-Client-Version", "0.17.1"},
	} {
		equal(t, name, b.send(with(ask{}.request(), r[0], r[1])).Code, 401)
	}
	w := b.send(ask{}.request())
	equal(t, "a good one needs the database", []any{w.Code, w.Body.String()}, []any{503, ""})
}

func TestABlockedVersionIsNotCountedAndStillHearsOfTheNewestOne(t *testing.T) {
	b := setup(t)
	b.apps["proxcloud"].Count.BlockedVersions = []string{"0.16.4", "0.17.0"}
	b.published[channel{"proxcloud", "stable"}] = release{version: "0.17.1"}
	w := b.send(ask{}.request())
	equal(t, "answer", []any{w.Code, strings.Contains(w.Body.String(), `"0.17.1"`)}, []any{200, true})
	equal(t, "rows", b.rows(installs), []string{})
	equal(t, "metric", b.metric(`not_counted_total{app="proxcloud",reason="blocked_version"}`), "1")
	equal(t, "signature", b.send(with(ask{}.request(), "X-Request-Token", strings.Repeat("0", 64))).Code, 401)
	// The same installation after its upgrade, and a version that only starts like a blocked one.
	equal(t, "upgraded", b.clock(T+60).send(ask{at: T + 60, version: "0.17.1"}.request()).Code, 200)
	equal(t, "rc", b.send(ask{id: install(1), version: "0.17.0-rc.1"}.request()).Code, 200)
	equal(t, "rows", len(b.rows(installs)), 2)
}

func TestAReleaseCandidateAndEveryMethodAreAccepted(t *testing.T) {
	b := setup(t)
	for n, method := range []string{"compose", "helm", "unknown"} {
		equal(t, method, b.send(ask{id: install(n), version: "0.17.0-rc.1", query: "?method=" + method}.request()).Code, 204)
	}
	equal(t, "versions", b.one("SELECT DISTINCT version FROM installs"), "0.17.0-rc.1")
	equal(t, "methods", sorted(b.rows("SELECT props ->> 'method' FROM events")), []string{"compose", "helm", "unknown"})
}

func TestAClockMayBeOneHourOff(t *testing.T) {
	for off, want := range map[int64]int{hour: 204, -hour: 204, hour + 1: 401, -hour - 1: 401} {
		equal(t, fmt.Sprint(off), setup(t).clock(T+off).send(ask{}.request()).Code, want)
	}
}

func TestAReplayedOrAnOlderRequestChangesNothing(t *testing.T) {
	b := setup(t)
	equal(t, "first", b.send(ask{}.request()).Code, 204)
	before := append(b.rows(installs), b.rows("SELECT * FROM events")...)
	equal(t, "replay", b.clock(T+60).send(ask{}.request()).Code, 409)
	equal(t, "another method, which is not signed", b.send(ask{query: "?method=compose"}.request()).Code, 409)
	equal(t, "older", b.send(ask{at: T - 5}.request()).Code, 409)
	equal(t, "rows", append(b.rows(installs), b.rows("SELECT * FROM events")...), before)
	equal(t, "next day", b.clock(T+day).send(ask{at: T + day, version: "0.17.1"}.request()).Code, 204)
	equal(t, "row", b.rows(installs), []string{fmt.Sprintf("proxcloud %s %d %d 0.17.0 0.17.1", idHash, T, T+day)})
}

func TestAnIDIsWrittenOnceADayAtMost(t *testing.T) {
	b := setup(t)
	midnight := T - T%day + day
	b.clock(midnight)
	// The holder of a key signs both ends of the window: an hour ago is yesterday, in an hour is today.
	equal(t, "yesterday", b.send(ask{at: midnight - hour}.request()).Code, 204)
	before := append(b.rows(installs), b.rows("SELECT * FROM events")...)
	for _, at := range []int64{midnight - hour + 1, midnight, midnight + hour} {
		equal(t, "again", b.send(ask{at: at, version: "0.17.1"}.request()).Code, 204)
	}
	equal(t, "rows", append(b.rows(installs), b.rows("SELECT * FROM events")...), before)
	equal(t, "active", b.active("proxcloud", "24h"), "0")
	// Two portals on copies of one database both get their answer.
	equal(t, "one", b.clock(midnight+day).send(ask{at: midnight + day}.request()).Code, 204)
	equal(t, "two", b.clock(midnight+day+60).send(ask{at: midnight + day + 60}.request()).Code, 204)
	equal(t, "row", b.one("SELECT last_seen FROM installs"), fmt.Sprint(midnight+day))
	equal(t, "events", len(b.rows("SELECT 1 FROM events")), 2)
}

func TestAnEventSaysWhatADashboardNeeds(t *testing.T) {
	b := setup(t)
	props := func() string {
		var p map[string]any
		_ = json.Unmarshal([]byte(b.rows("SELECT props FROM events ORDER BY at DESC")[0]), &p)
		return strings.TrimSpace(fmt.Sprintln(p["first"], p["version"], p["previous_version"], p["up_to_date"], p["channel"]))
	}
	for d, c := range []struct{ version, newest, want string }{
		{"0.17.0", "", "true 0.17.0 <nil> <nil> stable"}, {"0.17.0", "0.17.0", "false 0.17.0 <nil> true stable"},
		{"0.17.0", "0.17.1", "false 0.17.0 <nil> false stable"}, {"0.17.1", "0.17.1", "false 0.17.1 0.17.0 true stable"},
		{"0.18.0-rc.1", "0.17.1", "false 0.18.0-rc.1 0.17.1 true stable"},
	} {
		if c.newest != "" {
			b.published[channel{"proxcloud", "stable"}] = release{version: c.newest}
		}
		at := T + int64(d)*day
		b.clock(at).send(ask{at: at, version: c.version}.request())
		equal(t, fmt.Sprint("day ", d), props(), c.want)
	}
	// A channel is compared with its own version.
	b.published[channel{"other", "stable"}], b.published[channel{"other", "beta"}] = release{version: "1.0.0"}, release{version: "2.0.0-beta.1"}
	w := b.clock(T + 9*day).send(ask{app: "other", at: T + 9*day, version: "1.0.0", query: "?method=helm&os=macos&channel=beta"}.request())
	equal(t, "beta", []any{w.Code, w.Body.String()}, []any{200, `{"version":"2.0.0-beta.1","url":"https://dl.example.org/other/2.0.0-beta.1"}`})
	equal(t, "beta", props(), "true 1.0.0 <nil> false beta")
	// This app does not go to PostHog: its events are never sent.
	equal(t, "sent", b.one("SELECT DISTINCT app, sent FROM events ORDER BY app"), "other NULL|proxcloud 0")
	equal(t, "os", b.one("SELECT props ->> 'os' FROM events WHERE app = 'other'"), "macos")
}

func TestAFloodOfNewIDsStopsAtTheLimitOfTheHour(t *testing.T) {
	b := setup(t)
	b.daily(0, 50, T-day, ask{})
	// One captured request, 150 times: one row, no write, nothing of the limit of 100.
	equal(t, "captured", b.clock(T).send(ask{id: install(9000)}.request()).Code, 204)
	before := b.one("SELECT total_changes()")
	for i := range 150 {
		equal(t, "replay", b.clock(T+int64(i)).send(ask{id: install(9000)}.request()).Code, 409)
	}
	equal(t, "writes", b.one("SELECT total_changes()"), before)
	// Somebody with a key invents 150 installations: 100 rows in this hour with the one above.
	b.daily(1000, 1150, T, ask{})
	equal(t, "rows", len(b.rows(installs)), 150)
	equal(t, "metric", b.metric(`not_counted_total{app="proxcloud",reason="hour_limit"}`), "51")
	// The installations that are known are all counted, and the next hour takes new ones again.
	b.daily(0, 50, T, ask{})
	equal(t, "known", len(b.rows("SELECT 1 FROM installs WHERE first_seen = ? AND last_seen = ?", T-day, T)), 50)
	b.daily(2000, 2150, T+hour, ask{})
	equal(t, "rows", len(b.rows(installs)), 250)
	b.hourlyAt(T + 2*day)
	equal(t, "arrivals", b.rows("SELECT * FROM arrivals"), []string{})
}

func TestTheRequestsOfAnAppPerSecondAreLimited(t *testing.T) {
	b := setup(t)
	b.apps["proxcloud"].limiter = rate.NewLimiter(perSecond, burst)
	b.published[channel{"proxcloud", "stable"}] = release{version: "0.17.1"}
	b.daily(0, 1, T, ask{})
	for range 200 { // a replay uses none of it
		equal(t, "replay", b.send(ask{id: install(0)}.request()).Code, 409)
	}
	b.exec("DELETE FROM arrivals")
	b.daily(1, 160, T, ask{})
	equal(t, "rows", len(b.rows(installs)), burst)
	equal(t, "metric", b.metric(`not_counted_total{app="proxcloud",reason="rate_limit"}`), "60")
	b.exec("DELETE FROM arrivals")
	b.daily(200, 230, T+1, ask{})
	equal(t, "a second later", len(b.rows(installs)), burst+perSecond)
}

// together starts n requests at the same moment and returns how many got each status.
func (b *box) together(n int, a func(int) ask) map[int]int {
	var wait sync.WaitGroup
	var mu sync.Mutex
	got, start := map[int]int{}, make(chan struct{})
	for i := range n {
		wait.Go(func() {
			r := a(i).request()
			<-start
			code := b.send(r).Code
			mu.Lock()
			defer mu.Unlock()
			got[code]++
		})
	}
	close(start)
	wait.Wait()
	return got
}

func TestConcurrentFirstChecksOfOneIDAreOneInstallation(t *testing.T) {
	b := setup(t)
	equal(t, "the same request", b.together(40, func(int) ask { return ask{} }), map[int]int{204: 1, 409: 39})
	// Two portals on copies of one database, each with its own time.
	b.together(40, func(i int) ask { return ask{id: install(1), at: T + int64(i)} })
	equal(t, "installations, events, limit", b.one("SELECT (SELECT count(*) FROM installs), (SELECT count(*) FROM events), (SELECT ids FROM arrivals)"), "2 2 2")
}

func TestTheLimitOfTheHourHoldsForRequestsAtOnce(t *testing.T) {
	b := setup(t)
	b.daily(0, newPerHour-1, T, ask{})
	equal(t, "two for the last free id", b.together(2, func(i int) ask { return ask{id: install(500 + i)} }), map[int]int{204: 2})
	equal(t, "rows", len(b.rows(installs)), newPerHour)
	b.clock(T + hour)
	equal(t, "a crowd", b.together(300, func(i int) ask { return ask{id: install(1000 + i), at: T + hour} }), map[int]int{204: 300})
	equal(t, "rows", len(b.rows(installs)), 2*newPerHour)
	equal(t, "events", len(b.rows("SELECT 1 FROM events")), 2*newPerHour)
}

func TestOneAppUnderFloodDoesNotHoldBackAnother(t *testing.T) {
	b := setup(t)
	b.published[channel{"other", "stable"}] = release{version: "1.0.0"}
	ctx, stop := context.WithCancel(context.Background())
	var wait sync.WaitGroup
	for worker := range 16 {
		wait.Go(func() {
			for n := worker * 1_000_000; ctx.Err() == nil; n++ {
				b.send(ask{id: install(n)}.request())
			}
		})
	}
	var slowest time.Duration
	for n := range 50 {
		start := time.Now()
		equal(t, "check", b.send(ask{app: "other", id: install(n)}.request()).Code, 200)
		equal(t, "latest", b.get("/v1/other/latest").Code, 200)
		slowest = max(slowest, time.Since(start))
	}
	stop()
	wait.Wait()
	t.Logf("slowest answer of the other app: %s", slowest)
	if slowest > 2*time.Second {
		t.Fatal("the other app waited")
	}
	equal(t, "rows", b.one("SELECT app, count(*) FROM installs GROUP BY app"), "other 50|proxcloud 100")
	equal(t, "limits", b.metric(`not_counted_total{app="other",reason="hour_limit"}`), "")
}

func TestAnotherPathOrMethodIs404(t *testing.T) {
	b := setup(t)
	for _, c := range [][2]string{{"GET", "/"}, {"GET", "/v1/check?method=helm"}, {"GET", "/v1/proxcloud/check/"}, {"POST", "/v1/proxcloud/check?method=helm"},
		{"POST", "/v1/proxcloud/latest"}, {"HEAD", "/v1/proxcloud/latest"}, {"GET", "/v1/nobody/check"}, {"GET", "/v1/nobody/latest"}, {"PUT", "/v1/nobody/release"},
		{"GET", "/v1/stats"}, {"GET", "/v1/installs"}, {"GET", "/metrics"}, {"GET", "/backup"}, {"GET", "//v1/proxcloud/latest"}, {"GET", "/v1/x/../proxcloud/latest"},
		{"GET", "/v1/proxcloud%2Flatest"}, {"GET", "/v1/pushed/check?method=helm"}, {"PUT", "/v1/healthz"}, {"PUT", "/v1/proxcloud/latest"}, {"GET", "/v1/pushed/release"}, {"POST", "/v1/pushed/release"}} {
		w := b.send(httptest.NewRequest(c[0], c[1], nil))
		equal(t, c[0]+" "+c[1], []any{w.Code, w.Body.String(), w.Header().Get("Cache-Control"), w.Header().Get("Location")}, []any{404, "", "no-store", ""})
	}
	equal(t, "unknown app", b.metric(`requests_total{app="none",path="latest",status="404"}`), "1")
	equal(t, "unknown path", b.metric(`requests_total{app="none",path="other",status="404"}`), "10")
}

func TestTwoAppsShareNoKeyNoHashAndNoLimit(t *testing.T) {
	b := setup(t)
	equal(t, "key of the other", []int{b.send(ask{app: "other", master: master}.request()).Code, b.send(ask{master: otherMaster}.request()).Code}, []int{401, 401})
	// The same id in both: two rows, and the hashes do not show that it is one id.
	equal(t, "same id", []int{b.send(ask{}.request()).Code, b.send(ask{app: "other"}.request()).Code}, []int{204, 204})
	equal(t, "hashes", len(b.rows("SELECT DISTINCT id_hash FROM installs")), 2)
	mine := func() []string { return b.rows("SELECT * FROM installs WHERE app = 'proxcloud'") }
	before := mine()
	b.daily(0, 150, T, ask{app: "other"})
	equal(t, "rows", len(b.rows(installs)), 101)
	equal(t, "mine", mine(), before)
	b.daily(1, 2, T, ask{})
	equal(t, "mine", len(mine()), 2)
	b.hourlyAt(T + day)
	equal(t, "jumps", b.rows("SELECT app, ids FROM jumps"), []string{"other 100"})
	// Each path has the values and the blocked versions of its app.
	b.apps["proxcloud"].Count.BlockedVersions = []string{"0.17.1"}
	b.daily(700, 701, T+day, ask{version: "0.17.1"})
	b.daily(700, 701, T+day, ask{app: "other", version: "0.17.1"})
	equal(t, "blocked", b.rows("SELECT app FROM installs WHERE version = '0.17.1'"), []string{"other"})
}

func TestALockedDatabaseFileIs503InTimeAndThenWorksAgain(t *testing.T) {
	b := setup(t)
	b.published[channel{"proxcloud", "stable"}] = release{version: "0.17.1"}
	other, err := openStore(b.path, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.Begin() // takes the write lock
	if err != nil {
		t.Fatal(err)
	}
	// A short lock, as for a checkpoint: the request waits.
	time.AfterFunc(300*time.Millisecond, func() { _ = tx.Rollback() })
	equal(t, "short", b.send(ask{}.request()).Code, 200)
	if tx, err = other.Begin(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	equal(t, "long", b.together(5, func(i int) ask { return ask{id: install(i)} }), map[int]int{503: 5})
	if took := time.Since(start); took > 9500*time.Millisecond {
		t.Fatalf("%s is over the time for an answer", took)
	}
	equal(t, "latest needs no database", b.get("/v1/proxcloud/latest").Code, 200)
	equal(t, "a read is not blocked", b.get("/v1/healthz").Code, 200)
	_ = tx.Rollback()
	equal(t, "after", b.together(5, func(i int) ask { return ask{id: install(i)} }), map[int]int{200: 5})
	equal(t, "rows", len(b.rows(installs)), 6)
}

func TestNoIDIsKeptAndTheCodeTouchesNoAddress(t *testing.T) {
	out := logged(t)
	b := setup(t)
	b.send(ask{}.request())
	b.send(with(ask{id: install(1)}.request(), "X-Client-Version", "portal.example.org"))
	b.hourlyAt(T + day)
	w := httptest.NewRecorder()
	b.internal().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	equal(t, "log", out.String(), "")
	b.db.Close() // the file has everything
	file, err := os.ReadFile(b.path)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "the hash is there", strings.Contains(string(file), idHash), true)
	for _, secret := range []string{theID, nonce, token, "192.0.2.1"} {
		equal(t, secret, []bool{strings.Contains(string(file), secret), strings.Contains(w.Body.String(), secret)}, []bool{false, false})
	}
	equal(t, "no hash in the metrics", strings.Contains(w.Body.String(), idHash), false)
	files, _ := filepath.Glob("*.go")
	for _, name := range files {
		code, _ := os.ReadFile(name)
		for _, word := range []string{"RemoteAddr", "Forwarded-For", "Connecting-Ip", "X-Real", `Get("User-Agent")`} {
			if !strings.HasSuffix(name, "_test.go") && strings.Contains(strings.ToLower(string(code)), strings.ToLower(word)) {
				t.Errorf("%s: %s", name, word)
			}
		}
	}
}
