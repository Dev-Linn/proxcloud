package dbaas

import (
	"context"
	"encoding/pem"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// fakeStore is an S3 store that knows one call, ListObjectsV2, and notes who asked for what.
type fakeStore struct {
	*httptest.Server
	keys  []string // of the bucket
	code  int      // what it answers instead, when not 0
	hang  bool     // it takes the connection and never answers
	asked []string // "<access key> <bucket> <prefix>"
}

func newFakeStore(t *testing.T, start func(http.Handler) *httptest.Server) *fakeStore {
	s := &fakeStore{}
	s.Server = start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, credential, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
		access, _, _ := strings.Cut(credential, "/")
		prefix := r.URL.Query().Get("prefix")
		s.asked = append(s.asked, access+" "+strings.Trim(r.URL.Path, "/")+" "+prefix)
		if s.hang {
			<-r.Context().Done()
			return
		}
		if s.code != 0 {
			w.WriteHeader(s.code)
			return
		}
		type object struct {
			Key          string
			LastModified string
			Size         int
		}
		answer := struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []object
		}{}
		for _, k := range s.keys {
			if strings.HasPrefix(k, prefix) {
				answer.Contents = append(answer.Contents, object{k, "2026-12-24T02:01:30Z", 4096})
			}
		}
		_ = xml.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(s.Close)
	return s
}

const (
	fileMonday  = "physicalbackup-20261221020000.xb.gz"
	fileTuesday = "physicalbackup-20261222020000.xb.gz"
	runTuesday  = "2026-12-22T02:00:00Z"
)

// mariaFixture is a service with a MariaDB of project p1 on chart, whose store has the given files of it.
func mariaFixture(t *testing.T, managed bool, chart string, files ...string) (*Service, *fakeAPI, *fakeStore, DatabaseSpec) {
	t.Helper()
	storeAwaySince.Clear() // of the test before
	spec := testSpec(EngineMariaDB, "11.8")
	store := newFakeStore(t, httptest.NewServer)
	cfg := testConfig()
	cfg.Backup = BackupConfig{Endpoint: store.URL, Bucket: "backups", Prefix: "db", PathStyle: true, AccessKey: "operator", SecretKey: "s"}
	if managed {
		cfg = platformRetentionFixture()
		cfg.Backup.AdminEndpoint, cfg.Backup.AdminAccessKey, cfg.Backup.AdminSecretKey = store.URL, "root", "s"
		cfg.BackupFiles = func(context.Context, string, string) ([]string, error) { return nil, nil }
	}
	cfg.ChartVersion = chart
	for _, f := range files {
		store.keys = append(store.keys, mariaDBBackupFolder(cfg, spec.ProjectID, spec.ID)+f)
	}
	api := newFakeAPI()
	svc := NewWithAPI(api, cfg, "test")
	if _, err := svc.CreateDatabase(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	meta := api.apps[key(cfg.ArgoNamespace, spec.ID)]["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"] = "fixture-id", "opaque-rv"
	return svc, api, store, spec
}

// ran writes the PhysicalBackup of a database whose last run started at.
func (f *fakeAPI) ran(db, object, at string) {
	ns := NamespaceFor("p1")
	if f.crs["physicalbackups"] == nil {
		f.crs["physicalbackups"] = map[string]map[string]any{}
	}
	f.crs["physicalbackups"][key(ns, object)] = map[string]any{
		"metadata": map[string]any{"name": object}, "spec": map[string]any{"mariaDbRef": map[string]any{"name": db}},
		// What the operator says here stays Failed for as long as an old failed job is kept.
		"status": map[string]any{"lastScheduleTime": at, "conditions": []any{map[string]any{"type": "Complete", "status": "True", "reason": "JobFailed"}}},
	}
}

func TestMariaDBBackupsAreTheFilesInTheStore(t *testing.T) {
	for _, tc := range []struct {
		managed bool
		asked   string
	}{
		{true, "root cnpg-backups-p1 proxcloud/pc-d-abc12345/"},
		{false, "operator backups db/pc-d-abc12345/"},
	} {
		svc, api, store, spec := mariaFixture(t, tc.managed, "0.6.4", fileMonday, fileTuesday, "physicalbackup-20261223.tmp", "notes.txt")
		folder := mariaDBBackupFolder(svc.cfg, spec.ProjectID, spec.ID)
		store.keys = append(store.keys, strings.TrimSuffix(folder, "/")+"6/"+fileTuesday, strings.TrimSuffix(folder, "/")+"-binlog/"+fileTuesday)
		api.ran(spec.ID, spec.ID+"-b-00000001", runTuesday)

		got, err := svc.ListBackups(t.Context(), spec.ProjectID, spec.ID, EngineMariaDB)
		if err != nil || len(got) != 2 || got[0]["name"] != fileTuesday || got[1]["name"] != fileMonday {
			t.Fatalf("managed %t: %v (%v), want the two files of this database, the newest first", tc.managed, got, err)
		}
		if b := got[0]; b["phase"] != "completed" || b["createdAt"] != runTuesday || b["finishedAt"] != "2026-12-24T02:01:30Z" || b["sizeBytes"] != int64(4096) {
			t.Errorf("a file is listed as %v", b)
		}
		if !slices.Equal(store.asked, []string{tc.asked}) {
			t.Errorf("the store was asked %q, want %q", store.asked, tc.asked)
		}
	}
}

func TestMariaDBLastRun(t *testing.T) {
	status := func(phase string, more map[string]any) map[string]any {
		more["phase"] = phase
		return map[string]any{"status": more, "spec": map[string]any{"nodeName": "m1"}}
	}
	waiting := status("Pending", map[string]any{"conditions": []any{map[string]any{
		"type": "PodScheduled", "status": "False", "reason": "Unschedulable", "message": "0/3 nodes are available: 3 Insufficient ephemeral-storage."}}})
	waiting["spec"] = map[string]any{}
	evicted := status("Failed", map[string]any{"message": "Pod ephemeral local storage usage exceeds the total limit of containers 8Gi."})
	crashed := status("Failed", map[string]any{"initContainerStatuses": []any{map[string]any{"name": "mariadb",
		"state": map[string]any{"terminated": map[string]any{"exitCode": float64(1), "reason": "Error"}}}}})
	for name, tc := range map[string]struct {
		files []string
		at    string
		pods  []map[string]any
		phase string // of the run, "" when it is over and only the files are listed
		says  string
	}{
		"done, though the operator says failed": {[]string{fileMonday, fileTuesday}, runTuesday, nil, "", ""},
		"done while its pod is still there":     {[]string{fileTuesday}, runTuesday, []map[string]any{status("Running", map[string]any{})}, "", ""},
		"copying in an init container":          {[]string{fileMonday}, runTuesday, []map[string]any{status("Pending", map[string]any{})}, "running", ""},
		"uploading after a first try failed":    {[]string{fileMonday}, runTuesday, []map[string]any{evicted, status("Running", map[string]any{})}, "running", ""},
		"waiting for room":                      {[]string{fileMonday}, runTuesday, []map[string]any{waiting}, "pending", "Insufficient ephemeral-storage"},
		"failed, evicted":                       {[]string{fileMonday}, runTuesday, []map[string]any{evicted}, "failed", "ephemeral local storage"},
		"failed, a container":                   {nil, runTuesday, []map[string]any{crashed}, "failed", "mariadb ended with exit code 1 (Error)"},
		"failed, its pod is gone":               {[]string{fileMonday}, runTuesday, nil, "failed", ""},
		"just started, no pod yet":              {[]string{fileMonday}, time.Now().UTC().Format(time.RFC3339), nil, "running", ""},
		"nothing ran yet":                       {nil, "", nil, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			svc, api, _, spec := mariaFixture(t, true, "0.6.4", tc.files...)
			api.ran("pc-d-other000", "pc-d-other000-b-1", "2026-12-24T02:00:00Z") // a sibling's run is not this one's
			run := ""
			if tc.at != "" {
				api.ran(spec.ID, spec.ID+"-backup", "2026-12-20T02:00:00Z") // an older object, about to be pruned
				api.ran(spec.ID, spec.ID+"-b-00000001", tc.at)
				at, _ := time.Parse(time.RFC3339, tc.at)
				run = spec.ID + "-b-00000001-" + at.Format(mariaDBRunTime)
			}
			for i, p := range tc.pods {
				pod := run + "-" + string(rune('a'+i))
				p["metadata"] = map[string]any{"name": pod, "labels": map[string]any{"job-name": run}}
				api.pods[key(NamespaceFor("p1"), pod)] = p
			}
			got, err := svc.ListBackups(t.Context(), spec.ProjectID, spec.ID, EngineMariaDB)
			if err != nil {
				t.Fatal(err)
			}
			if tc.phase == "" {
				if len(got) != len(tc.files) || len(got) > 0 && got[0]["phase"] != "completed" {
					t.Fatalf("got %v, want the files only", got)
				}
				return
			}
			if len(got) != len(tc.files)+1 || got[0]["name"] != run || got[0]["phase"] != tc.phase || !strings.Contains(got[0]["error"].(string), tc.says) || tc.says == "" && got[0]["error"] != "" {
				t.Fatalf("got %v, want the run %s first, %s: %q", got, run, tc.phase, tc.says)
			}
		})
	}
}

func TestMariaDBRestorePoint(t *testing.T) {
	files := []string{fileMonday, fileTuesday}
	for name, tc := range map[string]struct {
		files []string
		from  RestoreSource
		at    string
		code  int
		says  string
	}{
		"a time before every file, year 1":   {files, RestoreSource{TargetTime: "0001-01-01T00:00:00Z"}, "", http.StatusConflict, "The oldest one is from 2026-12-21T02:00:00Z"},
		"a chosen file, the folder is empty": {nil, RestoreSource{BackupName: fileMonday}, "", http.StatusConflict, "is not in the store any more. There is no older one"},
		"the newest":                         {files, RestoreSource{}, runTuesday, 0, ""},
		"a chosen file":                      {files, RestoreSource{BackupName: fileMonday}, "2026-12-21T02:00:00Z", 0, ""},
		"a time":                             {files, RestoreSource{TargetTime: "2026-12-22T01:59:59Z"}, "2026-12-21T02:00:00Z", 0, ""},
		"a time in another zone":             {files, RestoreSource{TargetTime: "2026-12-22T09:00:00+07:00"}, runTuesday, 0, ""},
		"no file at all":                     {nil, RestoreSource{}, "", http.StatusConflict, "Take a backup first"},
		"only files after the time":          {files, RestoreSource{TargetTime: "2026-12-20T00:00:00Z"}, "", http.StatusConflict, "The oldest one is from 2026-12-21T02:00:00Z"},
		"a chosen file that expired":         {[]string{fileMonday}, RestoreSource{BackupName: fileTuesday}, "", http.StatusConflict, "The next older one is " + fileMonday},
		"a chosen file, all older ones too":  {[]string{fileTuesday}, RestoreSource{BackupName: fileMonday}, "", http.StatusConflict, "There is no older one"},
	} {
		t.Run(name, func(t *testing.T) {
			svc, _, _, spec := mariaFixture(t, true, "0.6.4", tc.files...)
			tc.from.SourceID = spec.ID
			name, at, err := svc.MariaDBRestorePoint(t.Context(), spec.ProjectID, tc.from)
			var refused *httpx.HTTPError
			if tc.code == 0 {
				if of, _ := mariaDBFileTime(name); err != nil || at != tc.at || of.Format(time.RFC3339) != tc.at {
					t.Fatalf("got %s of %s (%v), want %s", at, name, err, tc.at)
				}
			} else if !errors.As(err, &refused) || refused.Status != tc.code || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("got %s (%v), want %d %q", at, err, tc.code, tc.says)
			}
		})
	}
}

// A store that does not answer is not a database without backups.
func TestMariaDBStoreAway(t *testing.T) {
	svc, api, store, spec := mariaFixture(t, true, "0.6.4", fileMonday)
	second := spec
	second.ID = "pc-d-abc12346"
	if _, err := svc.CreateDatabase(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	store.code = http.StatusNotImplemented // not tried again by the client, unlike a 503
	_, listed := svc.ListBackups(t.Context(), spec.ProjectID, spec.ID, EngineMariaDB)
	_, _, point := svc.MariaDBRestorePoint(t.Context(), spec.ProjectID, RestoreSource{SourceID: spec.ID})
	for name, err := range map[string]error{"the list": listed, "a restore": point} {
		var refused *httpx.HTTPError
		if !errors.As(err, &refused) || refused.Status != http.StatusServiceUnavailable {
			t.Errorf("%s answered %v, want 503", name, err)
		}
	}
	// The first page left while it waited. That says nothing about the store, so the next one asks.
	left, leave := context.WithCancel(t.Context())
	leave()
	s3 := wiredStore(api.apps[key(svc.cfg.ArgoNamespace, spec.ID)])
	svc.syncedMariaDBBackup(left, spec.ProjectID, spec.ID, s3, time.Now())
	store.asked = nil
	rows, err := svc.SyncProvider("r", spec.ProjectID).List(t.Context())
	if err != nil || len(rows) != 2 || len(store.asked) != 1 {
		t.Fatalf("%d rows (%v), the store was asked %d times, want 2 and once", len(rows), err, len(store.asked))
	}
	for _, r := range rows {
		if dig(r.Data, "database", "last_backup", "phase") != "unknown" {
			t.Errorf("last_backup is %v, want unknown", dig(r.Data, "database", "last_backup"))
		}
	}
	store.code = 0
	if last := svc.syncedMariaDBBackup(t.Context(), spec.ProjectID, spec.ID, s3, time.Now().Add(storeAwayFor)); last["phase"] != "completed" {
		t.Errorf("a minute after the store came back last_backup is %v", last)
	}
}

// A database whose keys the store refuses does not hide the backups of the others in the same store.
func TestMariaDBStoreRefusesOneDatabase(t *testing.T) {
	svc, api, store, spec := mariaFixture(t, true, "0.6.4", fileMonday)
	s3, now := wiredStore(api.apps[key(svc.cfg.ArgoNamespace, spec.ID)]), time.Now()
	store.code = http.StatusForbidden
	if last := svc.syncedMariaDBBackup(t.Context(), spec.ProjectID, "pc-d-abc12346", s3, now); last["phase"] != "unknown" {
		t.Errorf("the refused one has %v, want unknown", last)
	}
	var refused *httpx.HTTPError
	if _, err := svc.ListBackups(t.Context(), spec.ProjectID, spec.ID, EngineMariaDB); !errors.As(err, &refused) || refused.Status != http.StatusServiceUnavailable {
		t.Errorf("the list answered %v, want 503", err)
	}
	store.code = 0
	if last := svc.syncedMariaDBBackup(t.Context(), spec.ProjectID, spec.ID, s3, now); last["phase"] != "completed" {
		t.Errorf("the next one has %v, want completed", last)
	}
}

func TestMariaDBRowNamesItsBackups(t *testing.T) {
	svc, api, _, spec := mariaFixture(t, true, "0.6.4", fileMonday)
	api.ran(spec.ID, spec.ID+"-b-00000001", runTuesday)
	copied := spec
	copied.ID, copied.RestoreFrom = "pc-d-abc12346", &RestoreSource{SourceID: spec.ID, BackupName: fileMonday, TargetTime: "2026-12-21T02:00:00Z"}
	if _, err := svc.CreateDatabase(t.Context(), copied); err != nil {
		t.Fatal(err)
	}
	// Made before the portal named the file: 11:00 is what the customer asked for, not when a backup was.
	older := spec
	older.ID, older.RestoreFrom = "pc-d-abc12347", &RestoreSource{SourceID: spec.ID, TargetTime: "2026-12-21T11:00:00Z"}
	if _, err := svc.CreateDatabase(t.Context(), older); err != nil {
		t.Fatal(err)
	}
	off := spec
	off.ID = "pc-d-abc12348"
	if _, err := svc.CreateDatabase(t.Context(), off); err != nil {
		t.Fatal(err)
	}
	dig(api.apps[key(svc.cfg.ArgoNamespace, off.ID)], "spec", "source", "helm", "valuesObject").(map[string]any)["backup"] = map[string]any{"enabled": false}
	rows, err := svc.SyncProvider("r", spec.ProjectID).List(t.Context())
	if err != nil || len(rows) != 4 {
		t.Fatal(rows, err)
	}
	for _, r := range rows {
		d := r.Data["database"].(map[string]any)
		if r.ExternalID == off.ID {
			if d["last_backup"] != nil {
				t.Errorf("a database without backups has %v", d["last_backup"])
			}
			continue
		}
		last := d["last_backup"].(map[string]any)
		if r.ExternalID == older.ID {
			if from := d["restored_from"].(map[string]any); from["id"] != spec.ID || from["backup_at"] != nil {
				t.Errorf("a time that was asked for is shown as the time of a backup: %v", from)
			}
		} else if r.ExternalID == spec.ID {
			if last["phase"] != "failed" || last["started_at"] != runTuesday || last["completed_at"] != "2026-12-21T02:00:00Z" || d["restored_from"] != nil {
				t.Errorf("the source: %v, %v", last, d["restored_from"])
			}
		} else if last["phase"] != "none" || dig(d, "restored_from", "id") != spec.ID || dig(d, "restored_from", "backup_at") != "2026-12-21T02:00:00Z" {
			t.Errorf("the copy: %v, %v", last, d["restored_from"])
		}
	}
}

// The store of the object is held like its schedule: an operator who moved the backups to another bucket cannot have it
// applied by the owner's next change of the retention.
func TestMariaDBStoreOnAnOlderChart(t *testing.T) {
	svc, api, _, spec := mariaFixture(t, false, "0.6.2")
	keep := BackupSpec{Enabled: true, Schedule: DefaultMariaDBBackupSchedule, RetentionDays: 5}
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, keep); err != nil { // before the object is there
		t.Fatal(err)
	}
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true}); err == nil {
		t.Error("another schedule was taken before the object is there: it is about to get the first one")
	}
	svc.cfg.Backup.PathStyle = false // not a move: the operator is not told, and no file moves
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, keep); err != nil {
		t.Error(err)
	}
	// A refusal changes nothing: the old store goes on with its own keys.
	old := svc.cfg.Backup
	svc.cfg.Backup.Bucket, svc.cfg.Backup.AccessKey, svc.cfg.Backup.SecretKey = "moved", "other", "other"
	refused := func(what string, set BackupSpec, says string) {
		before := len(api.ops)
		err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, set)
		keys, _ := api.GetSecretData(t.Context(), NamespaceFor("p1"), BackupSecretName(spec.ID))
		if err == nil || !strings.Contains(err.Error(), says) || len(api.ops) != before || string(keys["AWS_ACCESS_KEY_ID"]) != "operator" {
			t.Errorf("%s: %v, wrote %q; want a refusal that says %q and no write", what, err, api.ops[before:], says)
		}
	}
	refused("another bucket on chart 0.6.2", keep, "store of this location has changed")
	svc.cfg.Backup.Bucket = old.Bucket
	refused("another schedule on chart 0.6.2", BackupSpec{Enabled: true, Schedule: DefaultBackupSchedule}, "backup schedule of this database cannot change")
	svc.cfg.Backup.Bucket = "moved"
	app := api.apps[key(svc.cfg.ArgoNamespace, spec.ID)]
	dig(app, "spec", "source").(map[string]any)["targetRevision"] = "0.6.4"
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, keep); err != nil {
		t.Error(err)
	}
}

// On a chart before 0.6.4 the operator refuses another schedule on the backup object, ArgoCD never gets past it, and
// the database shows PROGRESSING for good.
func TestMariaDBScheduleOnAnOlderChart(t *testing.T) {
	const applied, other = DefaultBackupSchedule, "0 2 * * *"
	for _, managed := range []bool{true, false} {
		for name, tc := range map[string]struct {
			chart, stored, schedule string
			held                    bool
		}{
			"another one":                       {"0.6.2", applied, other, true},
			"on demand only":                    {"0.6.3", applied, "", true},
			"only the retention":                {"0.6.2", applied, applied, false},
			"back to the one the cluster has":   {"0.6.2", other, applied, false},
			"the refused one again":             {"0.6.2", other, other, true},
			"another one on a chart that can":   {"0.6.4", applied, other, false},
			"another one on a prerelease of it": {"0.6.4-rc.1", applied, other, false},
		} {
			svc, api, _, spec := mariaFixture(t, managed, tc.chart)
			// No sync of it ever succeeded, as when the schedule was changed right after the create.
			api.ran(spec.ID, spec.ID+"-backup", runTuesday)
			api.crs["physicalbackups"][key(NamespaceFor("p1"), spec.ID+"-backup")]["spec"].(map[string]any)["schedule"] = map[string]any{"cron": applied}
			block := func() map[string]any {
				return dig(api.apps[key(svc.cfg.ArgoNamespace, spec.ID)], "spec", "source", "helm", "valuesObject", "backup").(map[string]any)
			}
			block()["schedule"] = tc.stored
			err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: tc.schedule, RetentionDays: 5})
			var refused *httpx.HTTPError
			if tc.held {
				if !errors.As(err, &refused) || refused.Status != http.StatusConflict || !strings.Contains(err.Error(), applied) || digStr(block(), "schedule") != tc.stored || block()["retentionDays"] == 5 {
					t.Errorf("managed %t, %s: %v, %v; want 409 that names %q and no change", managed, name, err, block(), applied)
				}
			} else if err != nil || digStr(block(), "schedule") != tc.schedule || block()["retentionDays"] != 5 {
				t.Errorf("managed %t, %s: %v, %v; want the change", managed, name, err, block())
			}
		}
	}
	// The object has an hourly schedule from before the limit of the platform's store, and no sync says so. It is the only
	// one that chart takes, so the limit must not refuse it.
	const hourly = "0 * * * *"
	svc, api, _, spec := mariaFixture(t, true, "0.6.2")
	api.ran(spec.ID, spec.ID+"-backup", runTuesday)
	api.crs["physicalbackups"][key(NamespaceFor("p1"), spec.ID+"-backup")]["spec"].(map[string]any)["schedule"] = map[string]any{"cron": hourly}
	if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: hourly, RetentionDays: 5}); err != nil {
		t.Errorf("back to the hourly schedule of the object: %v", err)
	}
}

// The operator's webhook refuses a change of spec.schedule.cron and spec.storage. An object with another one must have
// another name, and nothing else may change it: each new object takes a full backup.
func TestChartMariaDBBackupObject(t *testing.T) {
	spec := chartSpec(EngineMariaDB, 3)
	render := func(change func(backup map[string]any)) (name, held, prefix string) {
		cfg := testConfig()
		cfg.Backup = BackupConfig{Endpoint: "https://s3.example.com", Bucket: "backups", Prefix: "db"}
		values := BuildValues(cfg, spec)
		change(values["backup"].(map[string]any))
		for _, doc := range renderChart(t, values) {
			switch doc["kind"] {
			case "PhysicalBackup":
				name, prefix = digStr(doc, "metadata", "name"), digStr(doc, "spec", "storage", "s3", "prefix")
				held = asJSON(t, []any{dig(doc, "spec", "schedule", "cron"), dig(doc, "spec", "storage")})
			case "PointInTimeRecovery":
				if ref := digStr(doc, "spec", "physicalBackupRef", "name"); ref != name && name != "" {
					t.Errorf("the recovery names the backup %q, not %q", ref, name)
				}
			}
		}
		return name, held, prefix
	}
	name, held, prefix := render(func(map[string]any) {})
	if !strings.HasPrefix(name, spec.ID+"-b-") || len(name) != len(spec.ID)+11 {
		t.Fatalf("the backup object is named %q", name)
	}
	if want := mariaDBBackupFolder(Config{Backup: BackupConfig{Prefix: "db"}}, "p1", spec.ID); prefix+"/" != want {
		t.Errorf("the chart writes to %q, the portal reads %q", prefix, want)
	}
	for what, change := range map[string]func(map[string]any){
		"schedule":        func(b map[string]any) { b["schedule"] = "0 2 * * *" },
		"no schedule":     func(b map[string]any) { delete(b, "schedule") },
		"endpoint":        func(b map[string]any) { b["s3"].(map[string]any)["endpoint"] = "http://s3.example.com" },
		"bucket":          func(b map[string]any) { b["s3"].(map[string]any)["bucket"] = "other" },
		"region":          func(b map[string]any) { b["s3"].(map[string]any)["region"] = "r2" },
		"ca":              func(b map[string]any) { b["s3"].(map[string]any)["caCertSecret"] = "ca" },
		"retention":       func(b map[string]any) { b["retentionDays"] = 3 },
		"a run by hand":   func(b map[string]any) { b["runAt"] = "20261224-020000" },
		"path addressing": func(b map[string]any) { b["s3"].(map[string]any)["pathStyle"] = false },
	} {
		n, h, _ := render(change)
		if (n == name) != (h == held) {
			t.Errorf("%s: the object is named %s then %s, the fields the webhook holds are %s then %s", what, name, n, held, h)
		}
	}
	// Without a prefix, as on the platform's own store, both sides use the same folder.
	_, _, prefix = render(func(b map[string]any) { delete(b["s3"].(map[string]any), "prefix") })
	if prefix+"/" != mariaDBBackupFolder(Config{}, "p1", spec.ID) {
		t.Errorf("without a prefix the chart writes to %q", prefix)
	}
}

func TestMariaDBRestoreInputs(t *testing.T) {
	cfg := testConfig()
	cfg.Backup = BackupConfig{Endpoint: "https://s3.example.com", Bucket: "backups"}
	for name, tc := range map[string]struct {
		from RestoreSource
		ok   bool
	}{
		"newest":          {RestoreSource{}, true},
		"file":            {RestoreSource{BackupName: fileMonday}, true},
		"object":          {RestoreSource{BackupName: "pc-d-0abc1234-backup"}, false},
		"no such day":     {RestoreSource{BackupName: "physicalbackup-20261340020000.xb.gz"}, false},
		"file and a time": {RestoreSource{BackupName: fileMonday, TargetTime: runTuesday}, false},
		"file as chosen":  {RestoreSource{BackupName: fileMonday, TargetTime: "2026-12-21T02:00:00Z"}, true},
	} {
		spec := testSpec(EngineMariaDB, "11.8")
		tc.from.SourceID = "pc-d-0abc1234"
		spec.RestoreFrom = &tc.from
		if err := spec.Validate(cfg); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The provider was given another store. A database on a chart that cannot follow keeps its backups in the first one, and
// that is where they are listed, with the keys it has.
func TestMariaDBBackupsOfAStoreTheProviderLeft(t *testing.T) {
	for name, move := range map[string]func(b *BackupConfig, other string){
		"another prefix": func(b *BackupConfig, _ string) { b.Prefix = "new" },
		"another store": func(b *BackupConfig, other string) {
			b.Endpoint, b.Bucket, b.AccessKey, b.SecretKey = other, "new", "other", "other"
		},
		"the platform's own": func(b *BackupConfig, other string) {
			*b = BackupConfig{PlatformManaged: true, Endpoint: "https://store.invalid", Bucket: "cnpg-backups", AdminEndpoint: other, AdminAccessKey: "root", AdminSecretKey: "s"}
		},
	} {
		svc, api, store, spec := mariaFixture(t, false, "0.6.2", fileTuesday)
		other := newFakeStore(t, httptest.NewServer)
		api.ran(spec.ID, spec.ID+"-backup", runTuesday)
		app := api.apps[key(svc.cfg.ArgoNamespace, spec.ID)]
		move(&svc.cfg.Backup, other.URL)
		if name == "another store" { // written by an earlier version of the portal, and refused by the cluster
			before := plainJSON(dig(app, "spec", "source"))
			app["status"] = map[string]any{"history": []any{map[string]any{"source": before}}}
			appValues(app)["backup"].(map[string]any)["s3"] = svc.providerStore(spec.ProjectID)
		}
		got, err := svc.ListBackups(t.Context(), spec.ProjectID, spec.ID, EngineMariaDB)
		if err != nil || len(got) != 1 || got[0]["name"] != fileTuesday || got[0]["phase"] != "completed" {
			t.Errorf("%s: the list is %v (%v), want the one file", name, got, err)
		}
		rows, err := svc.SyncProvider("r", spec.ProjectID).List(t.Context())
		if err != nil || len(rows) != 1 || dig(rows[0].Data, "database", "last_backup", "phase") != "completed" {
			t.Errorf("%s: the row is %v (%v), want a completed backup", name, rows, err)
		}
		if len(other.asked) != 0 || !slices.Equal(slices.Compact(store.asked), []string{"operator backups db/" + spec.ID + "/"}) {
			t.Errorf("%s: asked %q and %q, want the first store with the database's own keys", name, store.asked, other.asked)
		}
	}
}

// The CA of an operator's store and how it is addressed reach the request.
func TestMariaDBStoreConnection(t *testing.T) {
	svc, api, _, spec := mariaFixture(t, false, "0.6.4")
	store := newFakeStore(t, httptest.NewTLSServer)
	store.keys = []string{mariaDBBackupFolder(svc.cfg, spec.ProjectID, spec.ID) + fileMonday}
	svc.cfg.Backup.Endpoint, svc.cfg.Backup.CACertSecret = store.URL, "store-ca"
	if _, err := svc.mariaDBFiles(t.Context(), spec.ProjectID, spec.ID, nil); err == nil {
		t.Error("a certificate of an unknown CA was taken")
	}
	api.secretData[key(NamespaceFor("p1"), "store-ca")] = map[string][]byte{"ca.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: store.Certificate().Raw})}
	if files, err := svc.mariaDBFiles(t.Context(), spec.ProjectID, spec.ID, nil); err != nil || len(files) != 1 {
		t.Errorf("with the CA of the Secret: %v (%v)", files, err)
	}

	// The platform's own store has no name for each bucket, whatever the provider's row says.
	svc, _, store, spec = mariaFixture(t, true, "0.6.4", fileMonday)
	svc.cfg.Backup.PathStyle = false
	svc.cfg.Backup.AdminEndpoint = strings.Replace(store.URL, "127.0.0.1", "localhost", 1) // an address is always asked by path
	if files, err := svc.mariaDBFiles(t.Context(), spec.ProjectID, spec.ID, nil); err != nil || len(files) != 1 || !strings.Contains(store.asked[0], " cnpg-backups-p1 ") {
		t.Errorf("the platform's store: %v (%v), asked %q", files, err, store.asked)
	}
}

// A store that takes the connection and never answers holds a request for a bounded time, and the sync for a shorter one.
func TestMariaDBStoreNeverAnswers(t *testing.T) {
	svc, api, store, spec := mariaFixture(t, true, "0.6.4", fileMonday)
	store.hang = true
	list, sync := storeWait, syncStoreWait
	t.Cleanup(func() { storeWait, syncStoreWait = list, sync })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	storeWait, syncStoreWait = 50*time.Millisecond, time.Hour
	if _, err := svc.ListBackups(ctx, spec.ProjectID, spec.ID, EngineMariaDB); err == nil || ctx.Err() != nil {
		t.Fatalf("the list ended with %v, the caller with %v", err, ctx.Err())
	}
	storeWait, syncStoreWait = time.Hour, 50*time.Millisecond
	last := svc.syncedMariaDBBackup(ctx, spec.ProjectID, spec.ID, wiredStore(api.apps[key(svc.cfg.ArgoNamespace, spec.ID)]), time.Now())
	if last["phase"] != "unknown" || ctx.Err() != nil {
		t.Fatalf("the sync ended with %v, the caller with %v", last, ctx.Err())
	}
}

// The operator takes a time, not a file. A file that leaves the store after it was chosen is not replaced by an older one
// without a word.
func TestMariaDBRestoreFileLeft(t *testing.T) {
	for name, tc := range map[string]struct {
		left        []string
		initialized string
		ready       bool
		want        bool
	}{
		"the file is there":                {[]string{fileMonday, fileTuesday}, "False", false, false},
		"gone, an older one is there":      {[]string{fileMonday}, "False", false, true},
		"gone, and every older one":        {nil, "False", false, true},
		"gone after it was read":           {nil, "True", false, false},
		"gone, the database is long ready": {nil, "False", true, false},
	} {
		svc, api, store, spec := mariaFixture(t, true, "0.6.4", fileMonday, fileTuesday)
		file, at, err := svc.MariaDBRestorePoint(t.Context(), spec.ProjectID, RestoreSource{SourceID: spec.ID, BackupName: fileTuesday})
		if err != nil {
			t.Fatal(err)
		}
		copied := spec
		copied.ID, copied.RestoreFrom = "pc-d-abc12346", &RestoreSource{SourceID: spec.ID, BackupName: file, TargetTime: at}
		if _, err := svc.CreateDatabase(t.Context(), copied); err != nil {
			t.Fatal(err)
		}
		store.keys = nil
		for _, f := range tc.left {
			store.keys = append(store.keys, mariaDBBackupFolder(svc.cfg, spec.ProjectID, spec.ID)+f)
		}
		api.crs["mariadbs"] = map[string]map[string]any{key(NamespaceFor("p1"), copied.ID): {
			"metadata": map[string]any{"name": copied.ID}, "status": map[string]any{"conditions": []any{map[string]any{"type": "Initialized", "status": tc.initialized}}}}}
		if tc.ready {
			api.apps[key(svc.cfg.ArgoNamespace, copied.ID)]["status"] = map[string]any{"health": map[string]any{"status": "Healthy"}}
		}
		rows, err := svc.SyncProvider("r", spec.ProjectID).List(t.Context())
		if err != nil || len(rows) != 2 {
			t.Fatal(rows, err)
		}
		for _, r := range rows {
			msg, _ := dig(r.Data, "database", "status_message").(string)
			if want := tc.want && r.ExternalID == copied.ID; want != strings.Contains(msg, fileTuesday) || !want && msg != "" {
				t.Errorf("%s: %s says %q, want the lost file named: %t", name, r.ExternalID, msg, want)
			}
		}
	}
}

// versionedAPI is fakeAPI with the API server's rule: an apply that names a resourceVersion is refused once it is old.
type versionedAPI struct {
	*fakeAPI
	version int
	read    func() // runs once, after the next read
}

func (v *versionedAPI) GetApplication(_ context.Context, ns, name string) (map[string]any, error) {
	app, _ := plainJSON(v.apps[key(ns, name)]).(map[string]any)
	meta := app["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"] = "fixture-id", fmt.Sprint(v.version)
	if read := v.read; read != nil {
		v.read = nil
		read()
	}
	return app, nil
}

func (v *versionedAPI) ApplyApplication(ctx context.Context, app map[string]any) error {
	if rv := digStr(app, "metadata", "resourceVersion"); rv != "" && rv != fmt.Sprint(v.version) {
		return &kamajik8s.APIError{Status: http.StatusConflict, Message: "the object has been modified"}
	}
	v.version++
	return v.fakeAPI.ApplyApplication(ctx, app)
}

// A schedule and a run by hand at the same moment, from two replicas of the portal: the later write is refused, on an
// operator's store as on the platform's, so neither undoes the other.
func TestMariaDBBackupChangesDoNotUndoEachOther(t *testing.T) {
	for _, managed := range []bool{true, false} {
		for _, scheduleFirst := range []bool{true, false} {
			svc, fake, _, spec := mariaFixture(t, managed, "0.6.4")
			api := &versionedAPI{fakeAPI: fake, version: 1}
			svc.api = api
			schedule := func() error {
				return svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Enabled: true, Schedule: "0 5 * * *", RetentionDays: 7})
			}
			run := func() error {
				return svc.TriggerProjectBackup(t.Context(), spec.ProjectID, spec.ID, "20261224-120000")
			}
			first, second := run, schedule
			if scheduleFirst {
				first, second = schedule, run
			}
			var inner error
			api.read = func() { inner = first() }
			outer := second()
			if inner != nil || !errors.Is(outer, ErrBackupConflict) {
				t.Errorf("managed %t, schedule first %t: %v and %v, want the second refused", managed, scheduleFirst, inner, outer)
			}
			block := dig(fake.apps[key(svc.cfg.ArgoNamespace, spec.ID)], "spec", "source", "helm", "valuesObject", "backup").(map[string]any)
			if (digStr(block, "schedule") == "0 5 * * *") != scheduleFirst || (digStr(block, "runAt") != "") == scheduleFirst {
				t.Errorf("managed %t, schedule first %t: the database has %v", managed, scheduleFirst, block)
			}
		}
	}
	var answer *httpx.HTTPError
	if !errors.As(error(ErrBackupConflict), &answer) || answer.Status != http.StatusConflict {
		t.Error("a change that lost against another one is not answered with 409")
	}
}

// The store went away between the listing and the credentials: nothing is left in the cluster.
func TestMariaDBRestoreWithoutCredentials(t *testing.T) {
	svc, api, _, spec := mariaFixture(t, true, "0.6.4", fileMonday)
	file, at, err := svc.MariaDBRestorePoint(t.Context(), spec.ProjectID, RestoreSource{SourceID: spec.ID})
	if err != nil {
		t.Fatal(err)
	}
	svc.cfg.BackupKey = func(context.Context, string) (string, string, error) {
		return "", "", errors.New("connection refused")
	}
	before := len(api.ops)
	spec.ID, spec.RestoreFrom = "pc-d-abc12346", &RestoreSource{SourceID: spec.ID, BackupName: file, TargetTime: at}
	_, err = svc.CreateDatabase(t.Context(), spec)
	var refused *httpx.HTTPError
	if !errors.As(err, &refused) || refused.Status != http.StatusServiceUnavailable || len(api.ops) != before {
		t.Errorf("answered %v and wrote %q, want 503 and nothing", err, api.ops[before:])
	}
}
