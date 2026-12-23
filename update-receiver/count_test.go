package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const month = "SELECT sum(new) FROM daily WHERE app = 'proxcloud'"

func TestAnIDCountsFromItsSecondDayOn(t *testing.T) {
	b := setup(t)
	b.daily(0, 20, T, ask{})
	b.hourlyAt(T + day)
	equal(t, "first day", []string{b.active("proxcloud", "24h"), b.active("proxcloud", "30d"), b.one(month)}, []string{"0", "0", "0"})
	b.daily(0, 8, T+day+1200, ask{})
	b.hourlyAt(T + 2*day)
	// New on the first day, and active; the twelve that never came back are nowhere.
	equal(t, "new", b.one("SELECT new FROM daily WHERE day = '2026-12-23' AND app = 'proxcloud'"), "8")
	equal(t, "active", []string{b.active("proxcloud", "24h"), b.active("proxcloud", "7d"), b.active("proxcloud", "30d")}, []string{"8", "8", "8"})
	equal(t, "last check", b.metric(`last_check_timestamp_seconds{app="proxcloud"}`), fmt.Sprint(T+day+1200))
}

func TestTheWindowsOfTheActiveInstallations(t *testing.T) {
	b := setup(t)
	for n, ago := range []int64{0, 26 * hour, 26*hour + 1, 7 * day, 7*day + 1, 30 * day, 30*day + 1} {
		b.exec("INSERT INTO installs VALUES ('proxcloud', ?, ?, ?, '1.0.0', '1.0.0')", n, T-60*day, T-ago)
	}
	equal(t, "active", []string{b.active("proxcloud", "24h"), b.active("proxcloud", "7d"), b.active("proxcloud", "30d")}, []string{"2", "4", "6"})
}

// decide starts the service again on the same file, with decisions about jumps in the configuration.
func (b *box) decide(jumps string) *box {
	b.t.Helper()
	b.db.Close()
	return setupWith(b.t, strings.Replace(twoApps, "      posthog: true", "      jumps: ["+jumps+"]\n      posthog: true", 1), b.path, b.at)
}

func TestAJumpIsNotCountedUntilTheConfigurationAcceptsIt(t *testing.T) {
	b := setup(t)
	on := func(d int) int64 { return T + int64(d)*day }
	// Three weeks with two new installations a day, all of which stay; then 60 of 0.17.1 and 40 of 0.16.4 on one day.
	for d := range 24 {
		if d > 0 {
			b.hourlyAt(on(d) - T%day + judgeAfter)
		}
		b.daily(0, 2*min(d+1, 21), on(d)+int64(d), ask{})
		if d >= 21 {
			b.daily(100, 160, on(d)+int64(d), ask{version: "0.17.1"})
			b.daily(200, 240, on(d)+int64(d)+hour, ask{version: "0.16.4"})
		}
	}
	b.hourlyAt(on(24))
	const labels = `jump_installations{app="proxcloud",day="2027-01-13",version="0.17.1",seen="%s"}`
	equal(t, "jump", b.rows("SELECT * FROM jumps"), []string{"proxcloud 2027-01-13 0.17.1 60 NULL"})
	equal(t, "gauges", []string{b.metric(fmt.Sprintf(labels, "again")), b.metric(fmt.Sprintf(labels, "once"))}, []string{"60", "0"})
	equal(t, "held", []string{b.active("proxcloud", "24h"), b.active("proxcloud", "30d"), b.one(month)}, []string{"82", "82", "82"})
	equal(t, "day", b.one("SELECT active_24h FROM daily WHERE app = 'proxcloud' AND day = '2027-01-15'"), "82")
	// An upgrade does not bring them in.
	b.daily(100, 160, on(24)+60, ask{version: "0.17.2"})
	equal(t, "upgraded", b.active("proxcloud", "30d"), "82")

	b = b.decide(`{day: "2027-01-13", version: 0.17.1, count: true}`)
	equal(t, "accepted", []string{b.active("proxcloud", "7d"), b.metric(fmt.Sprintf(labels, "again"))}, []string{"142", ""})
	b.hourlyAt(on(25))
	equal(t, "new", b.one(month), "142")

	// A group the rule did not find, and the first decision taken back. The next run takes both out of the days too.
	b = b.decide(`{day: "2027-01-13", version: 0.17.1, count: false}, {day: "2027-01-13", version: 0.16.4, count: false}`)
	b.hourlyAt(on(26))
	equal(t, "left out", []string{b.active("proxcloud", "30d"), b.one(month)}, []string{"42", "42"})
	equal(t, "an empty day", b.one("SELECT new FROM daily WHERE app = 'proxcloud' AND day = '2027-01-13'"), "0")
	// Removing the lines changes nothing.
	b = b.decide("")
	equal(t, "kept", b.active("proxcloud", "30d"), "42")
	equal(t, "nothing waits", b.metric(fmt.Sprintf(labels, "again")), "")
}

func TestWhatIsAJumpFollowsTheUsualNumberOfNewInstallations(t *testing.T) {
	// 28 days with n new ones a day; 180 on the next day are a jump at 59 a day and none at 60. And 51, but not 50, after none.
	for _, c := range []struct{ usual, ids, jumps int }{{59, 180, 1}, {60, 180, 0}, {0, 51, 1}, {0, 50, 0}} {
		b := setup(t)
		for d := range 28 {
			b.exec("INSERT INTO daily (app, day, new, active_24h) VALUES ('proxcloud', date(?, 'unixepoch'), ?, 0)", T+int64(d)*day, c.usual)
		}
		for n := range c.ids {
			b.exec("INSERT INTO installs VALUES ('proxcloud', ?, ?, ?, '0.17.0', '0.17.0')", n, T+28*day, T+28*day)
		}
		b.hourlyAt(T + 29*day)
		equal(t, fmt.Sprint(c), len(b.rows("SELECT 1 FROM jumps")), c.jumps)
	}
}

func TestTheDailyCountRepairsAMissedDayAndOutlivesTheInstallations(t *testing.T) {
	b := setup(t)
	on := func(d string) string {
		return b.one("SELECT active_24h, active_7d, active_30d, new FROM daily WHERE app = 'proxcloud' AND day = ?", d)
	}
	b.daily(1, 2, T, ask{})
	b.daily(1, 3, T+day, ask{})
	// No run on 24 December: the run of the 25th counts the new installation of the 23rd too.
	b.hourlyAt(T + 2*day)
	equal(t, "days", []string{on("2026-12-23"), on("2026-12-24")}, []string{"NULL NULL NULL 1", "1 1 1 0"})
	b.hourlyAt(T + 2*day + hour)
	equal(t, "twice", []string{on("2026-12-23"), on("2026-12-24")}, []string{"NULL NULL NULL 1", "1 1 1 0"})
	// The hourly runs after it leave the day alone.
	b.daily(2, 3, T+2*day, ask{})
	b.hourlyAt(T + 2*day + 2*hour)
	equal(t, "later", on("2026-12-24"), "1 1 1 0")
	b.hourlyAt(T + 3*day)
	equal(t, "next day", on("2026-12-24"), "1 1 1 1")

	b.hourlyAt(T + 91*day) // exactly 90 days silent is kept
	equal(t, "kept", len(b.rows(installs)), 2)
	b.hourlyAt(T + 92*day) // the first one is now 91 days silent, the second one 90
	equal(t, "one left", b.one("SELECT first_seen FROM installs"), fmt.Sprint(T+day))
	b.hourlyAt(T + 200*day)
	equal(t, "none left", b.one("SELECT (SELECT count(*) FROM installs), (SELECT count(*) FROM events)"), "0 0")
	equal(t, "total", b.one(month), "2")
	equal(t, "active", b.active("proxcloud", "30d"), "0")
}

func TestADayIsNotJudgedBeforeItsLastRequestCanArrive(t *testing.T) {
	b := setup(t)
	midnight := T - T%day + day
	b.daily(0, 60, midnight-60, ask{})
	b.hourlyAt(midnight + judgeAfter - 1)
	equal(t, "early", b.one("SELECT count(*) FROM daily"), "0")
	b.hourlyAt(midnight + judgeAfter)
	equal(t, "judged", b.one("SELECT day, ids FROM jumps"), "2026-12-23 60")
}

func TestAnAppThatFailsDoesNotHoldBackTheOtherNorTheDelete(t *testing.T) {
	out := logged(t)
	b := setup(t)
	b.exec("INSERT INTO installs VALUES ('gone', 'x', 0, 0, '1.0.0', '1.0.0')")
	b.exec("CREATE TRIGGER broken BEFORE INSERT ON daily WHEN NEW.app = 'proxcloud' BEGIN SELECT RAISE(ABORT, 'broken'); END")
	b.clock(T + 3*hour).hourly(context.Background())
	equal(t, "the other", b.one("SELECT DISTINCT app FROM daily"), "other")
	equal(t, "delete", b.rows(installs), []string{})
	equal(t, "tasks", []string{b.metric(`task_last_success_timestamp_seconds{task="count"}`), b.metric(`task_last_success_timestamp_seconds{task="delete"}`)},
		[]string{fmt.Sprint(T), fmt.Sprint(T + 3*hour)})
	equal(t, "log", strings.Contains(out.String(), "task count: proxcloud: "), true)
	equal(t, "healthz", b.get("/v1/healthz").Code, 503)
	b.exec("DROP TRIGGER broken")
	b.hourly(context.Background())
	equal(t, "healthz again", b.get("/v1/healthz").Code, 200)
}

func TestHealthzAndReadyz(t *testing.T) {
	b := setup(t)
	get := func(path string) []int {
		return []int{b.get("/v1/healthz").Code, status(b, "/readyz"), status(b, "/livez")}
	}
	equal(t, "start", get(""), []int{200, 200, 200})
	b.clock(T + 2*hour)
	equal(t, "two hours", get(""), []int{200, 200, 200})
	b.clock(T + 2*hour + 1)
	equal(t, "later", get(""), []int{503, 200, 200})
	b.hourlyAt(T + 2*hour + 1)
	equal(t, "after a run", get(""), []int{200, 200, 200})
	b.db.Close()
	equal(t, "no database", get(""), []int{503, 503, 200})
	equal(t, "the metrics in memory stay", b.metric(`backup_last_success_timestamp_seconds`), fmt.Sprint(T))
	equal(t, "backup", status(b, "/backup"), 204)
	equal(t, "backup", b.metric(`backup_last_success_timestamp_seconds`), fmt.Sprint(T+2*hour+1))
	equal(t, "the database's are gone", b.active("proxcloud", "24h"), "")
}

func TestADatabaseThatTakesNoWriteIsLoggedAndSeenByHealthz(t *testing.T) {
	out := logged(t)
	b := setup(t)
	b.exec("PRAGMA query_only = ON") // as with a full disk: it can be read
	equal(t, "checks", b.together(20, func(i int) ask { return ask{id: install(i)} }), map[int]int{503: 20})
	equal(t, "one line", []int{strings.Count(out.String(), "\n"), strings.Count(out.String(), "check: ")}, []int{1, 1})
	b.clock(T + 2*hour + 1).hourly(context.Background())
	equal(t, "healthz", []any{b.get("/v1/healthz").Code, strings.Contains(out.String(), "task delete: ")}, []any{503, true})
	b.exec("PRAGMA query_only = OFF")
	b.hourly(context.Background())
	equal(t, "healthz again", b.get("/v1/healthz").Code, 200)
	// There was nothing to count or to delete, and it wrote all the same: a database that takes no write is seen within the hour.
	equal(t, "swept", b.one("SELECT value FROM meta WHERE key = 'swept'"), fmt.Sprint(T+2*hour+1))
}

func TestTheNumbersOfAnAppAreTheSameWithACrowdInTheOtherOne(t *testing.T) {
	life := func(crowd bool) []string {
		b := setup(t)
		all := func(app string) (out []string) {
			for _, table := range []string{"installs", "arrivals", "jumps", "daily"} {
				out = append(out, b.rows("SELECT * FROM "+table+" WHERE app = ?", app)...)
			}
			return out
		}
		b.apps["other"].Count = nil // its days are not counted here, so its rows must not change
		if crowd {
			for d := range 28 {
				b.exec("INSERT INTO daily (app, day, new) VALUES ('other', date(?, 'unixepoch'), 1000)", T-int64(d+1)*day)
			}
			for n := range 160 {
				b.exec("INSERT INTO installs VALUES ('other', ?, ?, ?, '0.17.0', '0.17.0')", n, T+int64(n%2)*day, T+2*day)
			}
			b.exec("INSERT INTO jumps (app, day, version, ids) VALUES ('other', '2026-12-24', '0.17.0', 80)")
		}
		before := all("other")
		// 60 new ones on the first day are a jump, 10 on the second day are not; all of them stay.
		for d, n := range []int{60, 70, 70} {
			b.daily(0, n, T+int64(d)*day, ask{})
			b.hourlyAt(T + int64(d+1)*day)
		}
		equal(t, "the other", all("other"), before)
		return append(all("proxcloud"), b.active("proxcloud", "7d"))
	}
	alone := life(false)
	equal(t, "active", alone[len(alone)-1], "10")
	equal(t, "with a crowd", life(true), alone)
}

func TestTheRowsOfAnAppThatLeftAreDeletedOnTimeToo(t *testing.T) {
	const pushes = "apps: {%s: {url: 'https://a.example/{version}', publish: {repository_id: 1, workflow_ref: w}}}"
	for name, config := range map[string]string{"it only publishes": fmt.Sprintf(pushes, "proxcloud"), "another app": fmt.Sprintf(pushes, "another")} {
		b := setup(t)
		b.daily(1, 2, T, ask{})
		b.db.Close()
		b = setupWith(t, config, b.path, T+2*day)
		b.hourlyAt(T + 2*day)
		equal(t, name, b.one("SELECT count(*) FROM arrivals"), "0")
		b.hourlyAt(T + 90*day) // exactly 90 days silent is kept
		equal(t, name, b.one("SELECT (SELECT count(*) FROM installs), (SELECT count(*) FROM events)"), "1 1")
		b.hourlyAt(T + 91*day)
		equal(t, name, b.one("SELECT (SELECT count(*) FROM installs), (SELECT count(*) FROM events)"), "0 0")
	}
}

func TestTheFrequentStatementsReadNoWholeTable(t *testing.T) {
	b := setup(t)
	for _, c := range [][2]string{{"DELETE FROM installs WHERE last_seen < 1", "installs_last_seen"}, {"DELETE FROM events WHERE at < 1", "events_at"},
		{"SELECT count(*) FROM events WHERE app = 'a' AND sent = 2", "events_refused"},
		{waitingPage, "events USING COVERING INDEX events_waiting ((at,app,id_hash)>(?,?,?)"}} {
		plan := b.one("EXPLAIN QUERY PLAN "+c[0], make([]any, strings.Count(c[0], "?"))...)
		if !strings.Contains(plan, "SEARCH") || !strings.Contains(plan, c[1]) || strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("%s: %s", c[0], plan)
		}
	}
}

func TestAnEmptyDatabaseIsRefused(t *testing.T) {
	now := time.Unix(T, 0)
	dir := t.TempDir()
	for name, first := range map[string]string{"not set": "", "yesterday": "2026-12-22", "true": "true"} {
		path := filepath.Join(dir, "none.db")
		if _, err := openStore(path, first, now); err == nil || !strings.Contains(err.Error(), "FIRST_START") || strings.Contains(err.Error(), "\n") {
			t.Fatalf("%s: %v", name, err)
		}
		if files, _ := os.ReadDir(dir); len(files) != 0 {
			t.Fatalf("%s: a file was made, which Litestream would copy: %v", name, files)
		}
	}
	// A file without any table is no database either.
	path := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(path, "", now); err == nil {
		t.Fatal("an empty file was taken")
	}
	bare := filepath.Join(dir, "bare.db")
	db, err := openStore(bare, "2026-12-23", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := openStore(bare, "", now); err == nil {
		t.Fatal("a database without our tables was taken")
	}
	// The day of the first start, and every start after it without the switch.
	good := filepath.Join(dir, "good.db")
	for _, first := range []string{"2026-12-23", "", "2026-12-23"} {
		if db, err = openStore(good, first, now); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO meta VALUES (?, '')", time.Now().String()); err != nil {
			t.Fatal(err)
		}
		if first != "" {
			var mode string
			var sync, checkpoint, secure int
			_ = db.QueryRow("PRAGMA journal_mode").Scan(&mode)
			_ = db.QueryRow("PRAGMA synchronous").Scan(&sync)
			_ = db.QueryRow("PRAGMA wal_autocheckpoint").Scan(&checkpoint)
			_ = db.QueryRow("PRAGMA secure_delete").Scan(&secure)
			equal(t, "settings", []any{mode, sync, checkpoint, secure}, []any{"wal", 1, 0, 1})
		}
		db.Close()
	}
	db, err = openStore(good, "", now)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	_ = db.QueryRow("SELECT count(*) FROM meta").Scan(&n)
	equal(t, "nothing was lost", n, 3)
	if _, err := db.Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := openStore(good, "2026-12-23", now); err == nil || !strings.Contains(err.Error(), "schema 2") {
		t.Fatalf("a newer schema: %v", err)
	}
}
