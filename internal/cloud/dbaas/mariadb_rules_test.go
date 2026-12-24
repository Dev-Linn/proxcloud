package dbaas

import (
	"context"
	"errors"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

func httpStatus(err error) int {
	var refused *httpx.HTTPError
	if errors.As(err, &refused) {
		return refused.Status
	}
	return 0
}

// mariaDB is a synced MariaDB database on the platform's store, on a database chart, and the service it is reached with.
func mariaDB(t *testing.T, chart string, change func(cfg *Config)) (*Service, *fakeAPI, DatabaseSpec, func() map[string]any) {
	t.Helper()
	api, cfg, spec := newFakeAPI(), platformRetentionFixture(), testSpec(EngineMariaDB, "11.8")
	cfg.ChartVersion = chart
	cfg.BackupFiles = func(context.Context, string, string) ([]string, error) { return nil, nil }
	if change != nil {
		change(&cfg)
	}
	svc := NewWithAPI(copyReadAPI{api}, cfg, "svc")
	if _, err := svc.CreateDatabase(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	meta := api.apps[key(cfg.ArgoNamespace, spec.ID)]["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"] = "fixture-private", "opaque-rv"
	markApplied(api, spec.ID)
	app := api.apps[key(cfg.ArgoNamespace, spec.ID)]
	dig(app, "status", "sync", "comparedTo").(map[string]any)["destination"] = plainJSON(dig(app, "spec", "destination"))
	return svc, api, spec, func() map[string]any { return appValues(api.apps[key(cfg.ArgoNamespace, spec.ID)]) }
}

// The versions the portal keeps for existing databases are the chart's, no more and no fewer.
func TestChartVersionsAreTheCharts(t *testing.T) {
	helpers, err := os.ReadFile("../../../deploy/charts/database-cluster/templates/_helpers.tpl")
	if err != nil {
		t.Fatal(err)
	}
	for engine, want := range chartVersions {
		block := regexp.MustCompile(`(?s)"` + engine + `" \(dict(.*?)\)`).FindSubmatch(helpers)
		if block == nil {
			t.Fatalf("no image map for %s", engine)
		}
		var got []string
		for _, m := range regexp.MustCompile(`(?m)^\s*"([0-9.]+)" "`).FindAllSubmatch(block[1], -1) {
			got = append(got, string(m[1]))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: the chart runs %v, the portal knows %v", engine, got, want)
		}
	}
}

// The schedule is held on the charts that keep one backup object by a fixed name, and on no other.
func TestMariaDBBackupChartIsTheCharts(t *testing.T) {
	read := func(file string) string {
		raw, err := os.ReadFile("../../../deploy/charts/database-cluster/" + file)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	version := regexp.MustCompile(`(?m)^version: (\S+)$`).FindStringSubmatch(read("Chart.yaml"))[1]
	fixed := regexp.MustCompile(`(?m)^  name: \{\{ \$name \}\}-backup$`).MatchString(read("templates/mariadb/backup.yaml"))
	if held := !chartAtLeast(version, mariaDBBackupChart); held != fixed {
		t.Errorf("chart %s: the backup object has a fixed name: %t, the portal holds its schedule: %t (mariaDBBackupChart, and the version in mariaDBBackupHeld and the docs)", version, fixed, held)
	}
}

// A closed engine takes no new empty database, and everything else goes on.
func TestClosedEngineStopsACreateOnly(t *testing.T) {
	svc, _, spec, values := mariaDB(t, "0.7.0", nil)
	offer := svc.cfg.Engines[EngineMariaDB]
	offer.Closed = true
	svc.cfg.Engines[EngineMariaDB] = offer

	if block := syncedBackup(t, svc, spec); block["enabled"] != true {
		t.Fatalf("the backups of an existing database went off: %v", block)
	}
	next := testSpec(EngineMariaDB, "11.8")
	next.ID = "pc-d-0abc1234"
	if _, err := svc.CreateDatabase(t.Context(), next); err == nil || !strings.Contains(err.Error(), "not offered for new databases") {
		t.Fatalf("a new database of a closed engine: %v", err)
	}
	next.RestoreFrom = &RestoreSource{SourceID: spec.ID}
	if ok, err := svc.CheckRestoreSource(t.Context(), "svc", next, ""); !ok || err != nil {
		t.Fatalf("the restore source is refused: %t %v", ok, err)
	}
	if _, err := svc.CreateDatabase(t.Context(), next); err != nil {
		t.Fatalf("a restore: %v", err)
	}
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: "30 3 * * *"}); err != nil {
		t.Fatalf("a schedule: %v", err)
	}
	if err := svc.TriggerProjectBackup(t.Context(), spec.ProjectID, spec.ID, "20261224-120000"); err != nil {
		t.Fatalf("a backup: %v", err)
	}
	if err := svc.PatchDatabaseAction(t.Context(), spec.ID, "RESIZE", func(v map[string]any) error { v["resources"] = map[string]any{"cpu": 4}; return nil }); err != nil {
		t.Fatalf("a resize: %v", err)
	}
	if intAt(values()["resources"].(map[string]any), "cpu") != 4 {
		t.Fatalf("not resized: %v", values()["resources"])
	}
}

// 11.8 alone is on sale: a database made on another version the chart runs keeps its backups and is restored on its own
// version, a new one is refused, and a version no chart knows is none of it.
func TestMariaDBVersionsOffSale(t *testing.T) {
	for version, known := range map[string]bool{"10.6": true, "10.11": true, "11.4": true, "11.8": true, "12.3": false} {
		svc, api, spec, values := mariaDB(t, "0.7.0", nil)
		values()["engineVersion"] = version
		markApplied(api, spec.ID)
		if got := syncedBackup(t, svc, spec)["enabled"] == true; got != known {
			t.Errorf("%s: backups on %t, want %t", version, got, known)
		}
		if err := svc.TriggerProjectBackup(t.Context(), spec.ProjectID, spec.ID, "20261224-120000"); (err == nil) != known {
			t.Errorf("%s: a backup: %v", version, err)
		}
		next := testSpec(EngineMariaDB, version)
		next.ID = "pc-d-0abc1234"
		if err := next.Validate(svc.cfg); (err == nil) != (version == "11.8") || errors.Is(err, ErrVersionRetired) != (version == "10.6") {
			t.Errorf("%s: a new database: %v", version, err)
		}
		next.RestoreFrom = &RestoreSource{SourceID: spec.ID}
		if err := next.Validate(svc.cfg); (err == nil) != known {
			t.Errorf("%s: a restore: %v", version, err)
		}
	}
	if got := KeptVersions(EngineMariaDB, []string{"11.8"}); !slices.Equal(got, []string{"10.6", "10.11", "11.4"}) {
		t.Errorf("kept versions %v", got)
	}
	if got := KeptVersions(EnginePostgreSQL, []string{"17", "18"}); !slices.Equal(got, []string{"14"}) {
		t.Errorf("kept versions of PostgreSQL %v", got)
	}
}

// On the platform store a MariaDB database is backed up once a day at most and for 7 days at most, also when backups
// are turned on; a refusal writes nothing, not even the credentials. PostgreSQL and an operator's own store keep theirs.
func TestMariaDBBackupLimits(t *testing.T) {
	for _, tc := range []struct {
		schedule string
		days     int
		taken    bool
	}{
		{"0 2 * * *", 7, true}, {"15 23 * * 1,4", 1, true}, {"", 7, true}, {"0 2 * * 0", 0, true},
		{"0 * * * *", 7, false}, {"0 2,14 * * *", 7, false}, {"0 */12 * * *", 7, false}, {"0,30 2 * * *", 7, false},
		{"0 2-4 * * *", 7, false}, {"* 2 * * *", 7, false}, {"0 2 * * *", 8, false}, {"", 8, false},
	} {
		on := BackupSpec{Enabled: true, Schedule: tc.schedule, RetentionDays: tc.days}
		check := func(name string, api *fakeAPI, err error) {
			if (err == nil) != tc.taken || !tc.taken && (httpStatus(err) != 400 || len(api.ops) != 0) {
				t.Errorf("%s: %q for %d days: %v, written %v", name, tc.schedule, tc.days, err, api.ops)
			}
		}
		svc, api, spec, _ := mariaDB(t, "0.7.0", nil)
		api.ops = nil
		check("changed", api, svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, on))

		api = newFakeAPI()
		spec = testSpec(EngineMariaDB, "11.8")
		svc = olderDatabase(t, api, spec)
		api.ops = nil
		check("turned on", api, svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, on))

		pg := testSpec(EnginePostgreSQL, "17")
		if err := olderDatabase(t, newFakeAPI(), pg).SetBackup(t.Context(), pg.ProjectID, pg.ID, on); err != nil {
			t.Errorf("PostgreSQL: %q for %d days: %v", tc.schedule, tc.days, err)
		}
	}
	// A database that keeps more than 7 days goes on; its next change has to come down to them.
	svc, _, spec, values := mariaDB(t, "0.7.0", nil)
	values()["backup"].(map[string]any)["retentionDays"] = 30
	if block := syncedBackup(t, svc, spec); block["enabled"] != true || block["retentionDays"] != 30 {
		t.Errorf("30 days from before the limit: %v", block)
	}
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: "0 2 * * *"}); httpStatus(err) != 400 {
		t.Errorf("30 days kept with a change: %v", err)
	}
	// An operator's own store has no such limit.
	svc, _, spec, _ = mariaDB(t, "0.7.0", func(cfg *Config) { cfg.Backup.PlatformManaged = false })
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: "0 * * * *", RetentionDays: 90}); err != nil {
		t.Errorf("an operator's store: %v", err)
	}
}

// No backup by hand while the store has three of the last 24 hours, whatever started them, or while the one asked for
// last is not completed. The time in the answer is the first at which the request passes.
func TestMariaDBBackupsByHand(t *testing.T) {
	const stamp = "20261224-120000"
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	file := func(ago time.Duration) string {
		return "proxcloud/pc-d-abc12345/physicalbackup-" + now.Add(-ago).Format("20060102150405") + ".xb.gz"
	}
	for name, tc := range map[string]struct {
		files  []string
		runAt  string
		err    error
		status int
		text   string
	}{
		"none yet":                       {},
		"two today":                      {files: []string{file(10 * time.Hour), file(time.Hour)}},
		"three, one of them a day old":   {files: []string{file(24 * time.Hour), file(10 * time.Hour), file(time.Hour)}},
		"three today":                    {files: []string{file(time.Hour), file(23 * time.Hour), file(10 * time.Hour)}, status: 409, text: "2026-12-24 13:00 UTC"},
		"three, not on the minute":       {files: []string{file(time.Hour), file(23*time.Hour - 45*time.Second), file(10 * time.Hour)}, status: 409, text: "2026-12-24 13:01 UTC"},
		"four today":                     {files: []string{file(20 * time.Hour), file(23 * time.Hour), file(10 * time.Hour), file(time.Hour)}, status: 409, text: "2026-12-24 16:00 UTC"},
		"three, and a failed one":        {files: []string{file(20 * time.Hour), file(10 * time.Hour), file(5 * time.Hour)}, runAt: "20261224-115500", status: 409, text: "2026-12-24 16:00 UTC"},
		"two, and one that still runs":   {files: []string{file(10 * time.Hour), file(5 * time.Hour)}, runAt: "20261224-110530", status: 409, text: "asked for at 11:05 UTC is not completed. Try again when it is, or from 2026-12-24 12:06 UTC"},
		"none, and one that still runs":  {runAt: "20261224-115500", status: 409, text: "2026-12-24 12:55 UTC"},
		"one that ended an hour ago":     {files: []string{file(10 * time.Hour)}, runAt: "20261224-110000"},
		"two, the last one by hand":      {files: []string{file(10 * time.Hour), file(5*time.Minute - 3*time.Second)}, runAt: "20261224-115500"},
		"two, and one that never landed": {files: []string{file(10 * time.Hour), file(5 * time.Hour)}, runAt: "20261224-105500"},
		"other names":                    {files: []string{"proxcloud/pc-d-abc12345/x", "proxcloud/pc-d-abc12345/physicalbackup-.xb.gz", file(1), file(2)}},
		"the store is away":              {err: errors.New("dial tcp 192.0.2.10:9000: refused"), status: 503, text: "does not answer"},
	} {
		svc, api, spec, values := mariaDB(t, "0.7.0", func(cfg *Config) {
			cfg.BackupFiles = func(_ context.Context, projectID, prefix string) ([]string, error) {
				if projectID != "p1" || prefix != "proxcloud/pc-d-abc12345/" {
					t.Errorf("listed %s of %s", prefix, projectID)
				}
				return tc.files, tc.err
			}
		})
		if tc.runAt != "" {
			values()["backup"].(map[string]any)["runAt"] = tc.runAt
		}
		api.ops = nil
		err := svc.TriggerProjectBackup(t.Context(), spec.ProjectID, spec.ID, stamp)
		if httpStatus(err) != tc.status || (err == nil) != (tc.status == 0) || (len(api.ops) == 0) != (err != nil) {
			t.Errorf("%s: %v, written %v", name, err, api.ops)
		} else if err != nil && (!strings.Contains(err.Error(), tc.text) || strings.Contains(err.Error(), "192.0.2.10")) {
			t.Errorf("%s: %v", name, err)
		}
		if ran := digStr(values(), "backup", "runAt") == stamp; ran != (err == nil) {
			t.Errorf("%s: runAt %v", name, values()["backup"])
		}
		// The time that was named: refused a minute before it, taken at it.
		if err == nil || tc.err != nil {
			continue
		}
		at, perr := time.Parse("2006-01-02 15:04", regexp.MustCompile(`from (\S+ \S+) UTC`).FindStringSubmatch(err.Error())[1])
		if perr != nil {
			t.Fatal(perr)
		}
		for ago, status := range map[time.Duration]int{time.Minute: 409, 0: 0} {
			if err := svc.mariaDBRunAllowed(t.Context(), spec.ProjectID, spec.ID, tc.runAt, at.Add(-ago)); httpStatus(err) != status {
				t.Errorf("%s: %s before the time named: %v", name, ago, err)
			}
		}
	}
	// On demand only, one after the other: the second waits for the first, and after three there is none.
	var files []string
	svc, _, spec, _ := mariaDB(t, "0.7.0", func(cfg *Config) {
		cfg.BackupFiles = func(context.Context, string, string) ([]string, error) { return files, nil }
	})
	ask := func(at time.Time) int {
		return httpStatus(svc.TriggerProjectBackup(t.Context(), spec.ProjectID, spec.ID, at.Format("20060102-150405")))
	}
	for i := range 3 {
		at := now.Add(time.Duration(i) * 10 * time.Minute)
		if first, second := ask(at), ask(at.Add(time.Minute)); first != 0 || second != 409 {
			t.Errorf("run %d: %d, and before it ended %d", i, first, second)
		}
		files = append(files, file(now.Sub(at.Add(2*time.Second))))
	}
	if got := ask(now.Add(2 * time.Hour)); got != 409 {
		t.Errorf("a fourth run: %d", got)
	}
	// No other engine asks the store.
	api, cfg, pg := newFakeAPI(), platformRetentionFixture(), testSpec(EnginePostgreSQL, "17")
	spec = pg
	cfg.BackupFiles = func(context.Context, string, string) ([]string, error) { return nil, errors.New("asked") }
	svc = NewWithAPI(copyReadAPI{api}, cfg, "svc")
	if _, err := svc.CreateDatabase(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	meta := api.apps[key(cfg.ArgoNamespace, spec.ID)]["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"] = "fixture-private", "opaque-rv"
	if err := svc.TriggerProjectBackup(t.Context(), spec.ProjectID, spec.ID, stamp); err != nil {
		t.Errorf("PostgreSQL: %v", err)
	}
}

// Before chart 0.6.4 the cluster refuses another schedule on the backup object that is there, and every later change
// waits behind it. So the portal refuses it first, on both kinds of store. What the cluster takes passes.
func TestMariaDBScheduleWaitsForTheChart(t *testing.T) {
	daily, later := "0 2 * * *", "0 3 * * *"
	for _, platform := range []bool{true, false} {
		store := func(cfg *Config) { cfg.Backup.PlatformManaged = platform }
		set := func(svc *Service, spec DatabaseSpec, schedule string, days int) error {
			return svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: schedule, RetentionDays: days})
		}
		svc, api, spec, values := mariaDB(t, "0.6.3", store)
		for _, schedule := range []string{later, ""} {
			api.ops = nil
			if err := set(svc, spec, schedule, 7); !isConflict(err) || !strings.Contains(err.Error(), "0.6.4") || digStr(values(), "backup", "schedule") != daily {
				t.Errorf("platform store %t: %q: %v, now %v", platform, schedule, err, values()["backup"])
			}
		}
		if err := set(svc, spec, daily, 5); err != nil || intAt(values()["backup"].(map[string]any), "retentionDays") != 5 {
			t.Errorf("platform store %t: another retention: %v", platform, err)
		}
		// One that was written before this rule and is refused in the cluster is taken back.
		values()["backup"].(map[string]any)["schedule"] = later
		if err := set(svc, spec, "0 4 * * *", 5); !isConflict(err) {
			t.Errorf("platform store %t: a third schedule: %v", platform, err)
		}
		if err := set(svc, spec, daily, 5); err != nil || digStr(values(), "backup", "schedule") != daily {
			t.Errorf("platform store %t: back: %v", platform, err)
		}
		svc, _, spec, values = mariaDB(t, "0.6.4", store)
		if err := set(svc, spec, later, 7); err != nil || digStr(values(), "backup", "schedule") != later {
			t.Errorf("platform store %t: chart 0.6.4: %v", platform, err)
		}
	}
	// An hourly schedule from before the limit stays as it is and can come down to fewer days; also a change that the
	// cluster refused goes back to it. No other hourly schedule is taken.
	const hourly = "0 * * * *"
	svc, api, spec, values := mariaDB(t, "0.6.3", nil)
	set := func(schedule string, days int) int {
		return httpStatus(svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: schedule, RetentionDays: days}))
	}
	backup := func() map[string]any { return values()["backup"].(map[string]any) }
	backup()["schedule"] = hourly
	markApplied(api, spec.ID)
	if got := set(hourly, 5); got != 0 || digStr(backup(), "schedule") != hourly || intAt(backup(), "retentionDays") != 5 {
		t.Errorf("fewer days beside the hourly schedule: %d, now %v", got, backup())
	}
	for schedule, want := range map[string]int{"30 * * * *": 400, daily: 409} {
		if got := set(schedule, 5); got != want {
			t.Errorf("from hourly to %q: %d", schedule, got)
		}
	}
	backup()["schedule"] = later
	if got := set(hourly, 5); got != 0 || digStr(backup(), "schedule") != hourly {
		t.Errorf("back to the hourly schedule the cluster has: %d, now %v", got, backup())
	}
	// A first sync that has not ended may have made the object already.
	delete(api.apps[key("argocd", spec.ID)], "status")
	if got := set(daily, 5); got != 409 || digStr(backup(), "schedule") != hourly {
		t.Errorf("another schedule before the first sync ended: %d, now %v", got, backup())
	}
	// The first settings make the object, on any chart.
	spec = testSpec(EngineMariaDB, "11.8")
	if err := olderDatabase(t, newFakeAPI(), spec).SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: later}); err != nil {
		t.Errorf("turned on: %v", err)
	}
}

// The operator moved the provider to another store. A database whose chart cannot follow keeps the Application and the
// credentials of the store it has; one that can gets both.
func TestMariaDBKeepsItsStoreWithItsCredentials(t *testing.T) {
	for chart, moves := range map[string]bool{"0.6.3": false, "0.6.4": true} {
		svc, api, spec, values := mariaDB(t, chart, func(cfg *Config) {
			cfg.Backup.PlatformManaged, cfg.Backup.AccessKey, cfg.Backup.SecretKey = false, "key-a", "secret-a"
		})
		svc.cfg.Backup.Endpoint, svc.cfg.Backup.AccessKey, svc.cfg.Backup.SecretKey = "https://b.invalid", "key-b", "secret-b"
		api.ops = nil
		err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Schedule: "0 2 * * *", RetentionDays: 5})
		if moves != (err == nil) || !moves && (!isConflict(err) || !strings.Contains(err.Error(), "store") || len(api.ops) != 0) {
			t.Errorf("chart %s: %v, written %v", chart, err, api.ops)
		}
		endpoint, access := "https://backup.invalid", "key-a"
		if moves {
			endpoint, access = "https://b.invalid", "key-b"
		}
		stored := string(api.secretData[key(NamespaceFor(spec.ProjectID), BackupSecretName(spec.ID))][BackupCredKeys.AWSAccess])
		if got := digStr(values(), "backup", "s3", "endpoint"); got != endpoint || stored != access {
			t.Errorf("chart %s: the database backs up to %s with %s", chart, got, stored)
		}
	}
}

// The room for the staging copy is written at create and again with each change of the backups and of the chart, beside
// the customer's parameters. Without the provider's figure, and for the other engines, there is no key.
func TestMariaDBStaging(t *testing.T) {
	room := func(n int) func(cfg *Config) { return func(cfg *Config) { cfg.MariaDBStagingGi = n } }
	svc, _, spec, values := mariaDB(t, "0.7.0", room(20))
	if got := intAt(values()["mariadb"].(map[string]any), "stagingGi"); got != 20 {
		t.Fatalf("at create: %d", got)
	}
	if err := svc.SetParameters(t.Context(), spec.ID, EngineMariaDB, map[string]string{"max_connections": "300"}); err != nil {
		t.Fatal(err)
	}
	for i, change := range []func() error{
		func() error {
			return svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: "0 5 * * *"})
		},
		func() error { return svc.TriggerProjectBackup(t.Context(), spec.ProjectID, spec.ID, "20261224-120000") },
		func() error { return svc.SetChartVersion(t.Context(), spec.ID, "0.7.1") },
	} {
		svc.cfg.MariaDBStagingGi = 80 + i
		if err := change(); err != nil {
			t.Fatal(err)
		}
		if got := values()["mariadb"]; !reflect.DeepEqual(plainJSON(got), plainJSON(map[string]any{"stagingGi": 80 + i, "parameters": map[string]any{"max_connections": "300"}})) {
			t.Errorf("change %d: %v", i, got)
		}
	}
	// On an operator's own store, and where backups are turned on.
	svc, _, spec, values = mariaDB(t, "0.7.0", func(cfg *Config) { cfg.Backup.PlatformManaged = false })
	for i, change := range []func() error{
		func() error {
			return svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: "0 5 * * *"})
		},
		func() error { return svc.TriggerProjectBackup(t.Context(), spec.ProjectID, spec.ID, "20261224-120000") },
	} {
		svc.cfg.MariaDBStagingGi = 30 + i
		if err := change(); err != nil || dig(values(), "mariadb", "stagingGi") != 30+i {
			t.Errorf("an operator's store, change %d: %v, %v", i, err, values()["mariadb"])
		}
	}
	api := newFakeAPI()
	svc = olderDatabase(t, api, spec)
	svc.cfg.MariaDBStagingGi = 40
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: "0 5 * * *"}); err != nil || dig(appValues(api.apps[key("argocd", spec.ID)]), "mariadb", "stagingGi") != 40 {
		t.Errorf("turned on: %v", err)
	}
	if _, _, _, values := mariaDB(t, "0.7.0", nil); values()["mariadb"] != nil {
		t.Errorf("without a figure: %v", values()["mariadb"])
	}
	cfg := testConfig()
	cfg.MariaDBStagingGi = 20
	if values := BuildValues(cfg, testSpec(EnginePostgreSQL, "17")); values["mariadb"] != nil {
		t.Errorf("PostgreSQL: %v", values["mariadb"])
	}
}

// The row of a MariaDB database says how many instances are ready and, while it is not ready, what its operator says.
func TestMariaDBRowFromItsOperator(t *testing.T) {
	svc, api, spec, _ := mariaDB(t, "0.7.0", nil)
	row := func(health string, status map[string]any) map[string]any {
		t.Helper()
		api.crs = map[string]map[string]map[string]any{"mariadbs": {}}
		if status != nil {
			api.crs["mariadbs"][key(NamespaceFor(spec.ProjectID), spec.ID)] = map[string]any{"metadata": map[string]any{"name": spec.ID, "namespace": NamespaceFor(spec.ProjectID)}, "status": status}
		}
		api.apps[key("argocd", spec.ID)]["status"].(map[string]any)["health"] = map[string]any{"status": health}
		rows, err := svc.SyncProvider("fixture", spec.ProjectID).List(t.Context())
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows %v, %v", rows, err)
		}
		return rows[0].Data["database"].(map[string]any)
	}
	ready := func(status, message string) map[string]any {
		return map[string]any{"replicas": float64(2), "conditions": []any{map[string]any{"type": "PrimarySwitched", "status": "False", "message": "no"},
			map[string]any{"type": "Ready", "status": status, "message": message}}}
	}
	if d := row("Progressing", ready("False", "Switching primary to 'x-1'")); d["replicas_ready"] != float64(2) || d["status_message"] != "The database operator says: Switching primary to 'x-1'" {
		t.Errorf("a switchover: %v %v", d["replicas_ready"], d["status_message"])
	}
	if d := row("Healthy", ready("True", "Running")); d["replicas_ready"] != float64(2) || d["status_message"] != nil {
		t.Errorf("ready: %v %v", d["replicas_ready"], d["status_message"])
	}
	if d := row("Healthy", ready("False", "Restarting")); d["status"] != "READY" || d["status_message"] != nil {
		t.Errorf("ready for ArgoCD, the operator is behind: %v %v", d["status"], d["status_message"])
	}
	if d := row("Progressing", ready("False", strings.Repeat("a", 299)+"\u00e9 and more")); d["status_message"] != "The database operator says: "+strings.Repeat("a", 299) {
		t.Errorf("a long sentence: %v", d["status_message"])
	}
	pod := key(NamespaceFor(spec.ProjectID), spec.ID+"-0")
	api.pods[pod] = map[string]any{"metadata": map[string]any{"name": spec.ID + "-0", "namespace": NamespaceFor(spec.ProjectID)}, "status": map[string]any{"phase": "Pending",
		"conditions": []any{map[string]any{"type": "PodScheduled", "status": "False", "reason": "Unschedulable", "message": "0/1 nodes are available"}}}}
	if d := row("Progressing", ready("False", "Not ready")); !strings.HasPrefix(digStr(d, "status_message"), "Waiting for room") {
		t.Errorf("the scheduler says more: %v", d["status_message"])
	}
	delete(api.pods, pod)
	if d := row("Progressing", ready("True", "Running")); d["status_message"] != nil { // its endpoint is still missing, say
		t.Errorf("the operator is content: %v", d["status_message"])
	}
	if d := row("Progressing", map[string]any{}); d["replicas_ready"] != float64(0) || d["status_message"] != nil {
		t.Errorf("no instance yet: %v %v", d["replicas_ready"], d["status_message"])
	}
	if d := row("Progressing", nil); d["replicas_ready"] != nil {
		t.Errorf("not read: %v", d["replicas_ready"])
	}
}
