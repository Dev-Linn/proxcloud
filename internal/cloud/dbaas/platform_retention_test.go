package dbaas

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
)

func platformRetentionFixture() Config {
	cfg := testConfig()
	cfg.Engines = map[string]EngineOffer{EnginePostgreSQL: {Versions: []string{"17", "18"}, Replicas: []int{1, 3}}}
	cfg.Backup = BackupConfig{
		PlatformManaged: true, Endpoint: "https://backup.invalid", Bucket: "cnpg-backups",
		Prefix: "backups", Region: "us-east-1", PathStyle: true, AccessKey: "fixture-only", SecretKey: "fixture-only",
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
	cfg = platformRetentionFixture()
	cfg.Engines[EngineMariaDB] = testConfig().Engines[EngineMariaDB]
	if cfg.Validate() == nil {
		t.Fatal("mixed provider accepted")
	}
	delete(cfg.Engines, EnginePostgreSQL)
	if cfg.Validate() == nil {
		t.Fatal("non-PostgreSQL provider accepted")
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
	if err := cfg.Validate(); err == nil {
		t.Fatal("retention alone must not enable the fenced provider")
	}
	cfg.EgressFence = false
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
				if doc == nil || doc["kind"] != "ObjectStore" || digStr(doc, "spec", "configuration", "endpointURL") != cfg.Backup.Endpoint || digStr(doc, "spec", "configuration", "destinationPath") != "s3://cnpg-backups/backups/"+item.id || digStr(doc, "spec", "retentionPolicy") != item.policy {
					t.Fatalf("wrong backup/restore store %s", item.name)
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
