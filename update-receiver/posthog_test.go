package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type batch struct {
	Header     http.Header `json:"-"`
	CreatedAt  string      `json:"created_at"`
	Historical bool        `json:"historical_migration"`
	Batch      []struct {
		Event, UUID, Timestamp string
		DistinctID             string `json:"distinct_id"`
		Options                map[string]bool
		Properties             map[string]any
	}
}

// fake is PostHog: it keeps every request, and the test sets what it says of the n-th event of a request.
type fake struct {
	mu      sync.Mutex
	got     []batch
	result  func(n int) string // JSON, "" for no result
	status  int
	header  http.Header
	address string
}

func (b *box) fakePostHog() *fake {
	f := &fake{status: 200, result: func(int) string { return `{"result":"ok"}` }}
	server := httptest.NewServer(f)
	b.t.Cleanup(server.Close)
	b.posthogURL, f.address = server.URL, server.URL
	return f
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	in := batch{Header: r.Header}
	_ = json.Unmarshal(raw, &in)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, in)
	for k := range f.header {
		w.Header().Set(k, f.header.Get(k))
	}
	w.WriteHeader(f.status)
	var results []string
	for n, e := range in.Batch {
		if r := f.result(n); r != "" {
			results = append(results, fmt.Sprintf("%q:%s", e.UUID, r))
		}
	}
	fmt.Fprintf(w, `{"results":{%s}}`, strings.Join(results, ","))
}

func (f *fake) take() []batch {
	f.mu.Lock()
	defer f.mu.Unlock()
	got := f.got
	f.got = nil
	return got
}

const sent = "SELECT coalesce(sent, 'NULL'), count(*) FROM events WHERE app = 'proxcloud' GROUP BY 1 ORDER BY 1"

func succeeded(b *box) bool {
	return b.metric(`task_last_success_timestamp_seconds{task="posthog"}`) == fmt.Sprint(b.now().Unix())
}

// waitingEvents: n installations with two events each, counted and judged; the clock is on the day after.
func (b *box) waitingEvents(n int) *box {
	b.daily(0, n, T, ask{})
	b.daily(0, n, T+day, ask{version: "0.17.1"})
	b.hourlyAt(T + day + 60)
	return b
}

func TestAnEventGoesToPostHogInItsFormat(t *testing.T) {
	b := setup(t).waitingEvents(1)
	f := b.fakePostHog()
	b.sendEvents(context.Background())
	got := f.take()
	equal(t, "requests", len(got), 1)
	h := got[0].Header
	equal(t, "headers", []string{h.Get("Authorization"), h.Get("Content-Type"), h.Get("User-Agent"), h.Get("PostHog-Sdk-Info"), h.Get("PostHog-Attempt"), h.Get("PostHog-Request-Timestamp")},
		[]string{"Bearer phc_test", "application/json", "app-updates/dev", "app-updates/dev", "1", "2026-12-24T04:27:40.000Z"})
	equal(t, "request id", uuid4.MatchString(h.Get("PostHog-Request-Id")), true)
	equal(t, "envelope", []any{got[0].CreatedAt, got[0].Historical, len(got[0].Batch)}, []any{"2026-12-24T04:27:40.000Z", false, 2})
	first, second := got[0].Batch[0], got[0].Batch[1]
	equal(t, "event", []any{first.Event, first.Timestamp, first.DistinctID, first.Options}, []any{"installation_checked", "2026-12-23T04:26:40.000Z",
		b.one("SELECT id_hash FROM installs"), map[string]bool{"process_person_profile": false, "disable_skew_correction": true}})
	equal(t, "properties", first.Properties, m{"$geoip_disable": true, "app": "proxcloud", "channel": "stable", "version": "0.17.0", "first": true, "method": "helm"})
	equal(t, "properties", second.Properties, m{"$geoip_disable": true, "app": "proxcloud", "channel": "stable", "version": "0.17.1", "previous_version": "0.17.0", "first": false, "method": "helm"})
	// The form of version 7, with the time of the event in front: 1798000000000 is 0x01a2a1a4bc00.
	equal(t, "uuid", []any{strings.HasPrefix(first.UUID, fmt.Sprintf("%08x-%04x-7", T*1000>>16, T*1000&0xffff)), strings.Contains("89ab", first.UUID[19:20]), first.UUID != second.UUID}, []any{true, true, true})
	equal(t, "sent", b.one(sent), "1 2")
	equal(t, "success", succeeded(b), true)
	b.sendEvents(context.Background())
	equal(t, "nothing twice", len(f.take()), 0)
}

func TestWhatPostHogSaysOfAnEvent(t *testing.T) {
	for _, c := range []struct {
		result, sent string
		success      bool
	}{
		{`{"result":"ok"}`, "1 2", true}, {`{"result":"warning","details":"person_processing_disabled"}`, "1 2", true}, {`{"result":"new_word"}`, "1 2", true},
		{`{"result":"drop","details":"events_over_quota"}`, "0 2", false}, {`{"result":"drop","details":"event_too_big"}`, "2 2", true},
		{`{"result":"drop"}`, "2 2", true}, {`{"result":"retry","details":"not_persisted"}`, "0 2", false}, {"", "0 2", false},
	} {
		out := logged(t)
		b := setup(t).waitingEvents(1)
		f := b.fakePostHog()
		f.result = func(int) string { return c.result }
		b.sendEvents(context.Background())
		equal(t, c.result, []any{b.one(sent), succeeded(b), out.String() == ""}, []any{c.sent, c.success, c.success})
		if c.sent == "2 2" {
			equal(t, "refused", b.metric(`posthog_refused{app="proxcloud"}`), "2")
		}
		equal(t, "one try", len(f.take()), 1)
	}
}

func TestAnyOtherAnswerKeepsEverythingAndWaitsLongerEachTime(t *testing.T) {
	out := logged(t)
	b := setup(t).waitingEvents(1)
	f := b.fakePostHog()
	b.sendEvents(context.Background()) // makes the task fresh
	b.exec("UPDATE events SET sent = 0")
	f.take()
	at := T + day + 60
	for i, status := range []int{500, 503, 429, 402, 400, 302} {
		f.status, f.header = status, http.Header{"Location": {b.posthogURL + "/elsewhere"}}
		b.clock(at).sendEvents(context.Background())
		equal(t, fmt.Sprint(status), []any{len(f.take()), b.one(sent)}, []any{1, "0 2"})
		pause := int64(min(5<<i, 60) * 60)
		at += pause
		b.clock(at - 1).sendEvents(context.Background())
		equal(t, "it waits", len(f.take()), 0)
	}
	equal(t, "not a success", b.metric(`task_last_success_timestamp_seconds{task="posthog"}`), fmt.Sprint(T+day+60))
	equal(t, "log", []int{strings.Count(out.String(), "\n"), strings.Count(out.String(), "phc_")}, []int{6, 0})
	// PostHog names a time.
	f.status, f.header = 429, http.Header{"Retry-After": {"3600"}}
	b.posthog = backoff{}
	b.clock(at).sendEvents(context.Background())
	b.clock(at + 3599).sendEvents(context.Background())
	equal(t, "it waits as long as asked", len(f.take()), 1)
	f.status = 200
	b.clock(at + 3600).sendEvents(context.Background())
	equal(t, "then it sends", []any{b.one(sent), b.posthog.pause}, []any{"1 2", time.Duration(0)})
}

func TestAPostHogThatHangsDelaysNoAnswerAndStopsWithTheProgram(t *testing.T) {
	out := logged(t)
	b := setup(t).waitingEvents(1)
	asked := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(asked)
		<-r.Context().Done()
	}))
	defer server.Close()
	b.posthogURL = server.URL
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { b.sendEvents(ctx); close(done) }()
	<-asked
	start := time.Now()
	b.daily(50, 60, T+day+61, ask{})
	b.hourlyAt(T + day + 62)
	equal(t, "ready", b.ready(context.Background()), true)
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the answers took %s", took)
	}
	stop()
	<-done
	equal(t, "kept", []string{b.one(sent), out.String()}, []string{"0 12", ""})
}

func TestAnEventThatIsSentAgainHasTheSameUUID(t *testing.T) {
	logged(t)
	b := setup(t).waitingEvents(3)
	f := b.fakePostHog()
	ids := func(list []batch) (out []string) {
		for _, one := range list {
			for _, e := range one.Batch {
				out = append(out, e.UUID)
			}
		}
		return sorted(out)
	}
	b.sendEvents(context.Background())
	first := ids(f.take())
	equal(t, "different ones", []int{len(first), len(b.rows("SELECT DISTINCT id_hash, at FROM events"))}, []int{6, 6})
	b.exec("UPDATE events SET sent = 0") // the program stopped before it could write the answer
	b.sendEvents(context.Background())
	equal(t, "again", ids(f.take()), first)
}

func TestOnlyWhatIsCountedIsSent(t *testing.T) {
	b := setup(t)
	f := b.fakePostHog()
	midnight := T - T%day + day
	send := func(at int64) (n int) {
		b.clock(at).sendEvents(context.Background())
		for _, one := range f.take() {
			n += len(one.Batch)
		}
		return n
	}
	b.daily(0, 60, T, ask{version: "0.17.1"}) // a jump
	b.daily(100, 110, T, ask{})
	equal(t, "first day", send(T+60), 0)
	b.daily(0, 60, midnight+1800, ask{version: "0.17.1"}) // half past midnight: too early to be a second visit
	b.daily(100, 110, T+20*hour, ask{})
	equal(t, "before yesterday is judged", send(midnight+1800), 0)
	b.hourlyAt(T + 21*hour)
	equal(t, "judged", send(T+21*hour), 20)
	b.daily(0, 60, T+22*hour, ask{version: "0.17.1"})
	equal(t, "a jump waits", send(T+22*hour), 0)
	b = b.decide(`{day: "2026-12-23", version: 0.17.1, count: true}`)
	b.posthogURL = f.address
	equal(t, "accepted", send(T+22*hour), 120)
}

func TestAFastClockDoesNotSendAJumpBeforeItIsJudged(t *testing.T) {
	b := setup(t)
	f := b.fakePostHog()
	midnight := T - T%day + day
	b.hourlyAt(midnight - hour)
	// Signed an hour ahead: first seen "tomorrow", and on the day after it 20 hours and more later, an hour before midnight.
	b.clock(midnight - hour + 60)
	for n := range 60 {
		b.send(ask{id: install(n), at: midnight + 60}.request())
	}
	b.hourlyAt(midnight + judgeAfter)
	b.clock(midnight + day - hour + 60)
	for n := range 60 {
		b.send(ask{id: install(n), at: midnight + day + 60}.request())
	}
	equal(t, "they look counted", b.active("proxcloud", "24h"), "60")
	b.sendEvents(context.Background())
	equal(t, "not sent", len(f.take()), 0)
	b.hourlyAt(midnight + day + judgeAfter)
	b.sendEvents(context.Background())
	equal(t, "a jump", []any{len(f.take()), b.one("SELECT ids FROM jumps")}, []any{0, "60"})
}

func TestAnOutageOfWeeksLosesNothing(t *testing.T) {
	logged(t)
	b := setup(t)
	f := b.fakePostHog()
	f.status = 503
	const days = 10
	for d := range int64(days) {
		b.daily(0, 60, T+d*day, ask{query: "?method=compose"})
		b.daily(60, 100, T+d*day+hour, ask{version: "0.17.1"})
		if d == 1 {
			b.exec("DELETE FROM jumps") // the crowd is here for the number of events
			b.exec("INSERT INTO jumps VALUES ('proxcloud', '2026-12-23', '0.17.0', 60, 1)")
		}
		b.hourlyAt(T + d*day + 2*hour)
		b.sendEvents(context.Background())
	}
	f.take()
	f.status = 200
	// One event is never taken: it holds back no other.
	poison := b.one("SELECT app, id_hash, at FROM events ORDER BY at, id_hash LIMIT 1")
	f.result = func(n int) string {
		if n == 0 && len(f.got) == 1 {
			return `{"result":"retry"}`
		}
		return `{"result":"ok"}`
	}
	now := T + days*day
	b.clock(now + 3*hour).hourlyAt(now + 3*hour)
	b.sendEvents(context.Background())
	got := f.take()
	recent, historical := 0, 0
	for _, one := range got {
		if len(one.Batch) > pageSize {
			t.Fatalf("%d events in one request", len(one.Batch))
		}
		for _, e := range one.Batch {
			at, err := time.Parse(time.RFC3339, e.Timestamp)
			if err != nil {
				t.Fatal(err)
			}
			equal(t, "the old ones go as a migration", one.Historical, at.Unix() < now+3*hour-old)
		}
		if one.Historical {
			historical += len(one.Batch)
		} else {
			recent += len(one.Batch)
		}
	}
	equal(t, "events", []any{historical, recent, b.one(sent)}, []any{900, 100, "0 1|1 999"})
	equal(t, "the one", b.one("SELECT app, id_hash, at FROM events WHERE sent = 0"), poison)
	f.result = func(int) string { return `{"result":"ok"}` }
	b.clock(now + 4*hour).sendEvents(context.Background())
	equal(t, "later", []any{len(f.take()), b.one(sent), succeeded(b)}, []any{1, "1 1000", true})
}

func TestAnOldEventThatIsNeverTakenHoldsBackNoOther(t *testing.T) {
	logged(t)
	b := setup(t).waitingEvents(1)
	f := b.fakePostHog()
	f.result = func(int) string { return `{"result":"retry"}` }
	b.exec("UPDATE events SET sent = 1 WHERE at > ?", T)
	at := T + 3*day
	b.daily(0, 1, at, ask{version: "0.17.1"})
	b.hourlyAt(at + hour)
	b.sendEvents(context.Background())
	got := f.take()
	equal(t, "requests", []any{len(got), got[0].Historical, got[1].Historical, len(got[1].Batch)}, []any{2, true, false, 1})
	equal(t, "not a success", []any{b.one(sent), succeeded(b)}, []any{"0 2|1 1", false})
}

func TestAnotherKeyGetsTheLast90Days(t *testing.T) {
	b := setup(t).waitingEvents(2)
	f := b.fakePostHog()
	f.result = func(n int) string { return []string{`{"result":"ok"}`, `{"result":"drop"}`}[min(n, 1)] }
	b.sendEvents(context.Background())
	equal(t, "sent", b.one(sent), "1 1|2 3")
	restart := func(key string) {
		b.posthogKey = key
		if err := b.prepare(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	restart("phc_test")
	equal(t, "the same key", b.one(sent), "1 1|2 3")
	restart("phc_new")
	equal(t, "the key is not stored", strings.Contains(b.one("SELECT value FROM meta"), "phc_"), false)
	f.take()
	b.sendEvents(context.Background())
	equal(t, "another key", []any{len(f.take()[0].Batch), b.one(sent)}, []any{1, "1 1|2 3"})
	b.sendEvents(context.Background())
	equal(t, "nothing twice", len(f.take()), 0)
}

// Litestream needs the time between two runs: a change of every event at once filled the disk of the pod.
func TestARunChangesALimitedNumberOfEvents(t *testing.T) {
	b := setup(t).waitingEvents(1)
	f := b.fakePostHog()
	const more = 2*perRun + 100
	b.exec(`WITH RECURSIVE i(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM i WHERE n < ?)
		INSERT INTO events SELECT 'proxcloud', (SELECT id_hash FROM installs), ? - n / 2, '{}', 1 FROM i GROUP BY n / 2`, 2*more, T-2*day)
	all := b.one("SELECT count(*) FROM events WHERE at < ?", T-day)
	run := func() (old, recent int) {
		b.sendEvents(context.Background())
		for _, one := range f.take() {
			if one.Historical {
				old += len(one.Batch)
			} else {
				recent += len(one.Batch)
			}
		}
		return old, recent
	}
	old, recent := run()
	equal(t, "the events of now", []any{old, recent, b.one(sent)}, []any{0, 2, fmt.Sprintf("1 %d", more+3)})

	// Another key. The start changes no event.
	b.posthogKey = "phc_new"
	if err := b.prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	equal(t, "at the start", b.one(sent), fmt.Sprintf("1 %d", more+3))
	total := 0
	for i := 0; b.one("SELECT count(*) FROM meta WHERE key = 'send_again'") == "1"; i++ {
		old, recent = run()
		if total += old; old > perRun || i > 3 {
			t.Fatalf("run %d sent %d old events", i, old)
		}
		equal(t, "the newest go first", []any{recent, succeeded(b)}, []any{map[bool]int{true: 2}[i == 0], true})
	}
	equal(t, "every old event once", fmt.Sprint(total), all)

	// The end of a long outage: the old ones do not hold back those of the last two days.
	b.exec("UPDATE events SET sent = 0")
	old, recent = run()
	equal(t, "the first run after an outage", []any{old, recent, succeeded(b)}, []any{perRun, 2, true})
	old2, _ := run()
	old3, _ := run()
	equal(t, "all of them", []any{fmt.Sprint(old + old2 + old3), b.one(sent)}, []any{all, fmt.Sprintf("1 %d", more+3)})
}

func TestAnAppWithoutPostHogSendsNothing(t *testing.T) {
	b := setup(t).waitingEvents(1)
	f := b.fakePostHog()
	b.daily(0, 5, T, ask{app: "other"})
	b.daily(0, 5, T+day, ask{app: "other"})
	b.apps["proxcloud"].Count.PostHog = false // switched off while events wait
	b.sendEvents(context.Background())
	equal(t, "requests", []any{len(f.take()), succeeded(b)}, []any{0, true})
	b.apps["proxcloud"].Count.PostHog = true
	b.sendEvents(context.Background())
	equal(t, "only this app", []any{len(f.take()[0].Batch), b.one("SELECT DISTINCT sent FROM events WHERE app = 'other'")}, []any{2, "NULL"})
}

// There is one connection: whoever reads for long makes the checks answer 503.
func TestManyEventsThatMayNotBeSentAreReadInPages(t *testing.T) {
	b := setup(t).waitingEvents(1)
	f := b.fakePostHog()
	// A jump that was left out: its installations came back every day, and their events wait for another decision.
	b.exec("INSERT INTO jumps VALUES ('proxcloud', '2026-12-23', '0.16.0', 3, 0)")
	for n := range 3 {
		b.exec("INSERT INTO installs VALUES ('proxcloud', ?, ?, ?, '0.16.0', '0.16.0')", n, T-T%day, T+day)
		b.exec(`WITH RECURSIVE i(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM i WHERE n < 400)
			INSERT INTO events SELECT 'proxcloud', ?, ? - n, '{}', 0 FROM i`, n, T)
	}
	now := b.now().Unix()
	page, last, more, err := b.waiting(context.Background(), []string{"proxcloud"}, event{}, now, now)
	equal(t, "a page", []any{len(page), more, err, b.one("SELECT count(*) FROM events WHERE (at, app, id_hash) <= (?, ?, ?)", last.at, last.app, last.hash)},
		[]any{0, true, nil, fmt.Sprint(pageSize)})
	b.sendEvents(context.Background())
	equal(t, "sent", []any{len(f.take()), b.one(sent), succeeded(b)}, []any{1, "0 1200|1 2", true})
}

func TestOneOldEventThatIsKeptHoldsBackNoLaterPage(t *testing.T) {
	logged(t)
	b := setup(t).waitingEvents(2)
	f := b.fakePostHog()
	f.result = func(int) string {
		return map[bool]string{true: `{"result":"retry"}`, false: `{"result":"ok"}`}[len(f.got) == 1]
	}
	// Between the first installation's events and the second's there is a page that may not be sent.
	b.exec("DELETE FROM events WHERE at > ?", T)
	b.exec("UPDATE events SET at = at - 1000 WHERE id_hash = (SELECT min(id_hash) FROM events)")
	b.exec(`WITH RECURSIVE i(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM i WHERE n < 600)
		INSERT INTO events SELECT 'proxcloud', 'seen once', ? - n, '{}', 0 FROM i`, T)
	b.exec("INSERT INTO daily (app, day, active_24h) VALUES ('proxcloud', '2026-12-26', 0)")
	b.clock(T + 4*day).sendEvents(context.Background())
	equal(t, "requests", []any{len(f.take()), b.one("SELECT sent, count(*) FROM events WHERE id_hash <> 'seen once' GROUP BY 1")}, []any{2, "0 1|1 1"})
}

func TestWaitingForTheCountIsNoSuccess(t *testing.T) {
	logged(t)
	b := setup(t).waitingEvents(1)
	f := b.fakePostHog()
	f.status = 503
	midnight := T - T%day + 2*day
	b.clock(midnight - 60).sendEvents(context.Background())
	was := b.posthog
	b.clock(midnight + 10*60).sendEvents(context.Background())
	equal(t, "asked once", len(f.take()), 1)
	equal(t, "nothing changed", []any{b.posthog, succeeded(b)}, []any{was, false})
	b.hourlyAt(midnight + judgeAfter)
	f.status = 200
	b.sendEvents(context.Background())
	equal(t, "counted", []any{b.one(sent), succeeded(b)}, []any{"1 2", true})
}
