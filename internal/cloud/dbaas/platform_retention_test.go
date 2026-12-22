package dbaas

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
)

func platformRetentionFixture() Config {
	cfg := testConfig()
	cfg.Engines[EnginePostgreSQL] = EngineOffer{Versions: []string{"17", "18"}, Replicas: []int{1, 3}}
	cfg.Engines[EngineFerretDB] = EngineOffer{Versions: []string{"2.5", "2.7"}, Replicas: []int{1, 3}}
	cfg.Backup = BackupConfig{
		PlatformManaged: true, Endpoint: "https://backup.invalid", Bucket: "cnpg-backups",
		Prefix: "projects", Region: "us-east-1", PathStyle: true,
		InternalStoreNamespace: "platform-store-internal",
	}
	cfg.BackupKey = func(_ context.Context, projectID string) (string, string, error) {
		return "cnpg-backup-" + projectID, "fixture-only-" + projectID, nil
	}
	return cfg
}

func TestPlatformRetentionInputs(t *testing.T) {
	for raw, want := range map[any]int{1: 1, int64(7): 7, float64(30): 30, json.Number("17"): 17} {
		if days, err := PlatformRetentionDays(raw); err != nil || days != want {
			t.Errorf("invalid conversion: %v", raw)
		}
	}
	for _, raw := range []any{nil, 0, -1, 31, 3650, 7.5, 30.01, "7", false, math.Inf(1), math.NaN(), json.Number("7.9"), json.Number("9223372036854775808")} {
		if _, err := PlatformRetentionDays(raw); err == nil {
			t.Errorf("accepted %v", raw)
		}
	}
}

func TestPlatformRetentionProviderScope(t *testing.T) {
	cfg := platformRetentionFixture()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.Backup.Bucket = ""
	if cfg.Validate() == nil {
		t.Fatal("missing platform store accepted")
	}
	// The store serves every backup-capable engine a provider offers, alone or beside others. The catalog never
	// disables the provider: without such an engine there is no policy to offer.
	for engine, offer := range platformRetentionFixture().Engines {
		cfg = platformRetentionFixture()
		cfg.Engines = map[string]EngineOffer{engine: offer}
		want := backupUnavailable
		if Capabilities[engine]["BACKUP"] {
			want = platformBackupPolicy
		}
		if err := cfg.Validate(); err != nil || cfg.BackupPolicy() != want {
			t.Fatalf("%s-only provider: policy %q, want %q, err %v", engine, cfg.BackupPolicy(), want, err)
		}
	}
	for name, engines := range map[string]map[string]EngineOffer{"no catalog": nil, "no versions": {EngineMySQL: {}}} {
		cfg.Engines = engines
		if err := cfg.Validate(); err != nil || cfg.BackupPolicy() != backupUnavailable {
			t.Fatalf("%s: policy %q, err %v", name, cfg.BackupPolicy(), err)
		}
	}
	cfg.Backup.PlatformManaged = false
	if err := cfg.Validate(); err != nil {
		t.Fatal("legacy provider changed", err)
	}
	if err := json.Unmarshal([]byte(`{"platformManaged":true}`), &cfg.Backup); err != nil || cfg.Backup.PlatformManaged {
		t.Fatal("JSON enabled the policy")
	}
}

func TestPlatformRetentionScheduleChanges(t *testing.T) {
	cfg := platformRetentionFixture()
	api := newFakeAPI()
	svc := NewWithAPI(api, cfg, "test")
	spec := testSpec(EnginePostgreSQL, "17")
	ctx := t.Context()
	data, err := svc.CreateDatabase(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if dig(data, "database", "backup", "retentionDays") != 7 || dig(data, "database", "backup", "s3") != nil {
		t.Fatal("wrong initial backup projection")
	}
	meta := api.apps[key(cfg.ArgoNamespace, spec.ID)]["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"] = "fixture-id", "opaque-rv"
	block := func() map[string]any {
		t.Helper()
		app, err := api.GetApplication(ctx, cfg.ArgoNamespace, spec.ID)
		if err != nil {
			t.Fatal(err)
		}
		return dig(app, "spec", "source", "helm", "valuesObject", "backup").(map[string]any)
	}
	if block()["retentionDays"] != 7 || block()["schedule"] != DefaultBackupSchedule {
		t.Fatal("wrong managed defaults")
	}
	if err := svc.TriggerProjectBackup(ctx, spec.ProjectID, spec.ID, "20261213-012400"); err != nil {
		t.Fatal(err)
	}
	for _, stamp := range []string{"", "20261213-012400", "20261213-012359"} {
		before := len(api.ops)
		if err := svc.TriggerProjectBackup(ctx, spec.ProjectID, spec.ID, stamp); !errors.Is(err, ErrBackupConflict) || len(api.ops) != before {
			t.Fatal("ambiguous stamp accepted")
		}
	}
	for _, days := range []int{-1, 31, 3650, 3651} {
		before := len(api.ops)
		if err := svc.SetBackup(ctx, spec.ProjectID, spec.ID, BackupSpec{RetentionDays: days}); err == nil || len(api.ops) != before {
			t.Fatalf("invalid retention %d touched provider", days)
		}
	}
	for _, days := range []int{1, 30, 14} {
		if err := svc.SetBackup(ctx, spec.ProjectID, spec.ID, BackupSpec{RetentionDays: days, Schedule: "0 3 * * *"}); err != nil {
			t.Fatal(err)
		}
		if err := svc.SetBackup(ctx, spec.ProjectID, spec.ID, BackupSpec{}); err != nil {
			t.Fatal(err)
		}
		current := block()
		if current["retentionDays"] != days || current["runAt"] != "20261213-012400" || current["schedule"] != nil || current["enabled"] != true {
			t.Fatalf("schedule edit reset %d-day retention or on-demand backup", days)
		}
		app := api.apps[key(cfg.ArgoNamespace, spec.ID)]
		if dig(databaseData(app, nil), "database", "backup", "retentionDays") != days {
			t.Fatal("cache lost retention")
		}
		t.Run("helm-"+strconv.Itoa(days), func(t *testing.T) {
			objects := map[string]map[string]any{}
			for _, doc := range renderChart(t, dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)) {
				objects[digStr(doc, "kind")] = doc
			}
			if objects["ScheduledBackup"] != nil || digStr(objects["ObjectStore"], "spec", "retentionPolicy") != strconv.Itoa(days)+"d" ||
				digStr(objects["Backup"], "metadata", "name") != spec.ID+"-ondemand-20261213-012400" || !strings.Contains(asJSON(t, objects["Cluster"]), `"isWALArchiver":true`) {
				t.Fatalf("wrong rendered policy for %d days with no schedule", days)
			}
		})
	}
	// A legacy store with unlimited retention must not silently become seven days.
	if err := svc.PatchDatabaseValues(ctx, spec.ID, func(values map[string]any) error {
		delete(values["backup"].(map[string]any), "retentionDays")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := len(api.ops)
	if err := svc.SetBackup(ctx, spec.ProjectID, spec.ID, BackupSpec{}); err == nil || block()["retentionDays"] != nil || len(api.ops) != before {
		t.Fatal("legacy recovery window changed implicitly")
	}
}

func TestPlatformRetentionChart(t *testing.T) {
	cfg := platformRetentionFixture()
	cfg.EgressFence = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("the platform-managed store is admitted behind the fence: %v", err)
	}
	cfg.Backup.PlatformManaged = false
	if err := cfg.Validate(); err == nil {
		t.Fatal("an operator-configured store behind the fence was accepted")
	}
	cfg = platformRetentionFixture()
	for _, version := range []string{"17", "18"} {
		for _, count := range []int{1, 3} {
			spec := testSpec(EnginePostgreSQL, version)
			spec.Replicas = count
			spec.RestoreFrom = &RestoreSource{SourceID: "pc-d-0abc1234", TargetTime: "2026-12-11T03:00:00Z"}
			values := BuildValues(cfg, spec)
			if strings.Contains(asJSON(t, values), "fixture-only") {
				t.Fatal("unexpected credential in values")
			}
			objects := map[string]map[string]any{}
			for _, doc := range renderChart(t, values) {
				if doc["kind"] == "Cluster" || doc["kind"] == "ObjectStore" || doc["kind"] == "ScheduledBackup" {
					objects[digStr(doc, "metadata", "name")] = doc
				}
			}
			for _, item := range []struct{ name, id, policy string }{{spec.ID + "-store", spec.ID, "7d"}, {spec.ID + "-restore-store", spec.RestoreFrom.SourceID, ""}} {
				doc := objects[item.name]
				if doc == nil || doc["kind"] != "ObjectStore" || digStr(doc, "spec", "configuration", "endpointURL") != cfg.Backup.Endpoint || digStr(doc, "spec", "configuration", "destinationPath") != "s3://cnpg-backups-"+spec.ProjectID+"/"+item.id || digStr(doc, "spec", "retentionPolicy") != item.policy {
					t.Fatalf("wrong backup/restore store %s", item.name)
				}
				for _, selector := range []string{"accessKeyId", "secretAccessKey"} {
					if secret := digStr(doc, "spec", "configuration", "s3Credentials", selector, "name"); secret != BackupSecretName(spec.ID) {
						t.Errorf("%s: %s does not use the destination backup Secret", item.name, selector)
					}
				}
				if _, ok := doc["spec"].(map[string]any)["retentionPolicy"]; ok != (item.policy != "") {
					t.Fatalf("unexpected retention policy presence on %s", item.name)
				}
			}
			if digStr(objects[spec.ID+"-schedule"], "spec", "schedule") != "0 "+DefaultBackupSchedule {
				t.Fatal("weekly backup missing")
			}
			cluster := objects[spec.ID]
			if cluster["kind"] != "Cluster" {
				t.Fatal("missing PostgreSQL cluster")
			}
			text := asJSON(t, cluster)
			for _, s := range []string{`"isWALArchiver":true`, `"targetTime":"2026-12-11T03:00:00Z"`} {
				if !strings.Contains(text, s) {
					t.Fatal("missing WAL archiver or restore target")
				}
			}
		}
	}
}

// Each project's databases get a backup Secret holding only that project's own limited backup-user keys and land in
// that project's own bucket (base name + project id, no project prefix); two projects never share a key pair or a
// bucket.
func TestPlatformRetentionProjectBackupKeys(t *testing.T) {
	cfg := platformRetentionFixture()
	api := newFakeAPI()
	svc := NewWithAPI(api, cfg, "svc")
	ctx := t.Context()
	specs := map[string]DatabaseSpec{}
	for _, project := range []string{"p1", "p2"} {
		spec := testSpec(EnginePostgreSQL, "17")
		spec.ProjectID = project
		spec.ID = "pc-d-" + project + "000000"
		if _, err := svc.CreateDatabase(ctx, spec); err != nil {
			t.Fatal(err)
		}
		specs[project] = spec
	}
	var keys [2][2]string
	i := 0
	for _, project := range []string{"p1", "p2"} {
		spec := specs[project]
		data, err := api.GetSecretData(ctx, NamespaceFor(project), BackupSecretName(spec.ID))
		if err != nil {
			t.Fatal(err)
		}
		access, secret := string(data[BackupCredKeys.CNPGAccess]), string(data[BackupCredKeys.CNPGSecret])
		if access != "cnpg-backup-"+project || secret != "fixture-only-"+project || string(data[BackupCredKeys.AWSAccess]) != access || string(data[BackupCredKeys.AWSSecret]) != secret {
			t.Fatalf("project %s backup Secret holds foreign keys: %q/%q", project, access, secret)
		}
		// The other project's keys never appear in this project's Secret.
		other := "p2"
		if project == "p2" {
			other = "p1"
		}
		if strings.Contains(access+secret, other) {
			t.Fatal("foreign project key in a project's backup Secret")
		}
		keys[i] = [2]string{access, secret}
		i++
		app := api.apps[key(cfg.ArgoNamespace, spec.ID)]
		s3 := dig(app, "spec", "source", "helm", "valuesObject", "backup", "s3").(map[string]any)
		if got := s3["bucket"]; got != "cnpg-backups-"+project {
			t.Fatalf("project %s bucket = %v", project, got)
		}
		if _, has := s3["prefix"]; has {
			t.Fatalf("project %s carries a prefix: %v", project, s3)
		}
	}
	if keys[0] == keys[1] {
		t.Fatal("two projects got the same backup user keys")
	}
	// A platform-managed provider without per-project keys refuses to write one.
	cfg = platformRetentionFixture()
	cfg.BackupKey = nil
	api2 := newFakeAPI()
	svc2 := NewWithAPI(api2, cfg, "svc")
	spec := testSpec(EnginePostgreSQL, "17")
	if _, err := svc2.CreateDatabase(ctx, spec); err == nil {
		t.Fatal("platform-managed backup without per-project keys was accepted")
	}
	if data, _ := api2.GetSecretData(ctx, NamespaceFor(spec.ProjectID), BackupSecretName(spec.ID)); len(data) != 0 {
		t.Fatal("a backup Secret was written without per-project keys")
	}
}

// An operator-configured store keeps its bucket and prefix exactly as configured: no per-project derivation and no
// project concatenation. Covers both the backup block and the restore source.
func TestOperatorBackupConfigKeepsBucketAndPrefix(t *testing.T) {
	cfg := testConfig()
	cfg.Backup = BackupConfig{Endpoint: "https://store.invalid", Bucket: "operator-bucket", Prefix: "operator/prefix", PathStyle: true}
	spec := testSpec(EnginePostgreSQL, "17")
	values := BuildValues(cfg, spec)
	s3 := dig(values, "backup", "s3").(map[string]any)
	if s3["bucket"] != "operator-bucket" || s3["prefix"] != "operator/prefix" {
		t.Fatalf("operator backup s3 = %v", s3)
	}
	spec.RestoreFrom = &RestoreSource{SourceID: "pc-d-0abc1234"}
	values = BuildValues(cfg, spec)
	rs3 := dig(values, "restore", "s3").(map[string]any)
	if rs3["bucket"] != "operator-bucket" || rs3["prefix"] != "operator/prefix" {
		t.Fatalf("operator restore s3 = %v", rs3)
	}
	if cfg.Backup.BucketFor("p1") != "operator-bucket" || cfg.Backup.PrefixFor("p1") != "operator/prefix" {
		t.Fatal("operator config was rewritten")
	}
	// A platform-managed config derives the project bucket from the base and drops any configured prefix.
	managed := platformRetentionFixture()
	managed.Backup.Bucket, managed.Backup.Prefix = "cnpg-backups", "projects"
	if managed.Backup.BucketFor("p1") != "cnpg-backups-p1" || managed.Backup.PrefixFor("p1") != "" {
		t.Fatalf("managed bucket=%q prefix=%q", managed.Backup.BucketFor("p1"), managed.Backup.PrefixFor("p1"))
	}
	// The base bucket must be a valid S3 bucket name: the derived name carries its validation.
	managed.Backup.Bucket = "CNPG_backups"
	if managed.Validate() == nil {
		t.Fatal("invalid managed base bucket accepted")
	}
}

// A platform-managed restore reads the SOURCE database in the same project's bucket; the restore values carry the
// project's bucket and no project prefix.
func TestPlatformRestoreUsesProjectBucket(t *testing.T) {
	cfg := platformRetentionFixture()
	spec := testSpec(EnginePostgreSQL, "17")
	spec.ProjectID = "665f0123456789abcdef0123"
	spec.RestoreFrom = &RestoreSource{SourceID: "pc-d-0abc1234", TargetTime: "2026-12-11T03:00:00Z"}
	values := BuildValues(cfg, spec)
	s3 := dig(values, "restore", "s3").(map[string]any)
	if s3["bucket"] != "cnpg-backups-665f0123456789abcdef0123" || s3["prefix"] != nil {
		t.Fatalf("platform restore s3 = %v", s3)
	}
}

// A mysql schedule carries its incremental runs with it: a policy change moves or drops both.
func TestPlatformRetentionMySQLIncrements(t *testing.T) {
	cfg, api := platformRetentionFixture(), newFakeAPI()
	svc, spec := NewWithAPI(api, cfg, "svc"), testSpec(EngineMySQL, "8.4")
	if _, err := svc.CreateDatabase(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	app := api.apps[key(cfg.ArgoNamespace, spec.ID)]
	meta := app["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"] = "fixture-id", "opaque-rv"
	for _, tc := range []struct{ schedule, incremental any }{
		{"0 3 * * 1", "0 3 * * 0,2,3,4,5,6"}, {"0 3 * * *", nil}, {"0 2 * * 0", "0 2 * * 1,2,3,4,5,6"}, {nil, nil},
	} {
		schedule, _ := tc.schedule.(string)
		if err := svc.SetBackup(t.Context(), spec.ProjectID, spec.ID, BackupSpec{Schedule: schedule}); err != nil {
			t.Fatal(err)
		}
		block := dig(api.apps[key(cfg.ArgoNamespace, spec.ID)], "spec", "source", "helm", "valuesObject", "backup").(map[string]any)
		if block["schedule"] != tc.schedule || block["incrementalSchedule"] != tc.incremental {
			t.Fatalf("schedule %v renders %v / %v", tc.schedule, block["schedule"], block["incrementalSchedule"])
		}
	}
}

// Every engine's operator is pointed at the project's own bucket with the project's own key, and every object it is
// given lands in the project namespace: that is where the operators run their backup Jobs, and the only place the
// egress fence and the store's ingress fence admit.
func TestPlatformStoreChartEngines(t *testing.T) {
	const project = "665f0123456789abcdef0123"
	cfg := platformRetentionFixture()
	cfg.Backup.Endpoint = "http://objectstore-internal-svc.platform-store-internal.svc.cluster.local:9000"
	for engine, tc := range map[string]struct {
		kinds  []string
		s3     []string
		bucket string
	}{
		EnginePostgreSQL: {[]string{"ObjectStore"}, []string{"spec", "configuration"}, ""},
		EngineFerretDB:   {[]string{"ObjectStore"}, []string{"spec", "configuration"}, ""},
		EngineMariaDB:    {[]string{"PhysicalBackup", "PointInTimeRecovery"}, []string{"spec", "storage", "s3"}, "bucket"},
		EngineMySQL:      {[]string{"PerconaServerMySQL"}, []string{"spec", "backup", "storages", "proxcloud", "s3"}, "bucket"},
	} {
		t.Run(engine, func(t *testing.T) {
			spec := chartSpec(engine, 3)
			spec.ProjectID = project
			found := map[string]bool{}
			for _, doc := range renderChart(t, BuildValues(cfg, spec)) {
				if ns := digStr(doc, "metadata", "namespace"); ns != "" {
					t.Errorf("%v is rendered into namespace %q", doc["kind"], ns)
				}
				for _, kind := range tc.kinds {
					if doc["kind"] != kind {
						continue
					}
					found[kind] = true
					s3, _ := dig(doc, tc.s3...).(map[string]any)
					where := digStr(s3, "destinationPath")
					if tc.bucket != "" {
						where = "s3://" + digStr(s3, "bucket") + "/" + strings.TrimPrefix(digStr(s3, "prefix"), "proxcloud/")
					}
					if !strings.HasPrefix(where, "s3://cnpg-backups-"+project+"/"+spec.ID) {
						t.Errorf("%s backs up to %q", kind, where)
					}
					if text := asJSON(t, s3); !strings.Contains(text, "objectstore-internal-svc.platform-store-internal.svc.cluster.local:9000") || !strings.Contains(text, BackupSecretName(spec.ID)) {
						t.Errorf("%s does not use the internal store with the database's own Secret: %s", kind, text)
					}
				}
			}
			if len(found) != len(tc.kinds) {
				t.Fatalf("rendered %v, want %v", found, tc.kinds)
			}
		})
	}
}
