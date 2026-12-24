package dbaas

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func syncedBackup(t *testing.T, svc *Service, spec DatabaseSpec) map[string]any {
	t.Helper()
	rows, err := svc.SyncProvider("fixture", spec.ProjectID).List(t.Context())
	if err != nil || len(rows) != 1 {
		t.Fatalf("sync: rows=%d, err=%v", len(rows), err)
	}
	assertBackupProjectionPrivate(t, rows[0].Data)
	block, _ := dig(rows[0].Data, "database", "backup").(map[string]any)
	return block
}

func assertBackupProjectionPrivate(t *testing.T, data map[string]any) {
	t.Helper()
	wire, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"backup.invalid", "cnpg-backups", "fixture-only", "fixture-private", "credsSecret", "backup-s3", "metadata", "proxcloud.io/", `"s3"`, "runAt", "resourceVersion"} {
		if strings.Contains(string(wire), private) {
			t.Fatal("private backup or Application data reached the resource")
		}
	}
}

// backupEngines are the engines with an object-store backup, each with a version the fixture offers.
var backupEngines = [][2]string{{EnginePostgreSQL, "17"}, {EnginePostgreSQL, "18"}, {EngineFerretDB, "2.7"}, {EngineMariaDB, "11.8"}, {EngineMySQL, "8.4"}}

func TestDatabaseBackupPolicyCreateAndSync(t *testing.T) {
	for _, item := range backupEngines {
		t.Run(item[0]+"/"+item[1], func(t *testing.T) {
			cfg, api := platformRetentionFixture(), newFakeAPI()
			svc := NewWithAPI(api, cfg, "svc")
			spec := testSpec(item[0], item[1])
			data, err := svc.CreateDatabase(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			assertBackupProjectionPrivate(t, data)
			want := map[string]any{"policy": "platform-db-v1", "enabled": true, "schedule": defaultBackupSchedule(item[0]), "retentionDays": 7}
			if !reflect.DeepEqual(dig(data, "database", "backup"), want) {
				t.Fatal("managed CREATE missing its backup policy or defaults")
			}
			app := api.apps[key(cfg.ArgoNamespace, spec.ID)]
			if dig(databaseData(app, nil), "database", "backup", "policy") != "unavailable" {
				t.Fatal("marker alone established managed policy")
			}
			meta := app["metadata"].(map[string]any)
			meta["uid"], meta["resourceVersion"] = "fixture-private", "opaque-rv"
			// Kubernetes returns JSON numbers rather than the generated Go ints.
			wire, err := json.Marshal(app)
			if err != nil {
				t.Fatal(err)
			}
			var live map[string]any
			if err := json.Unmarshal(wire, &live); err != nil {
				t.Fatal(err)
			}
			api.apps[key(cfg.ArgoNamespace, spec.ID)] = live
			if !reflect.DeepEqual(syncedBackup(t, svc, spec), want) {
				t.Fatal("sync changed the managed policy")
			}
			b := dig(live, "spec", "source", "helm", "valuesObject", "backup").(map[string]any)
			delete(b, "schedule") // on-demand only
			b["retentionDays"], b["runAt"] = float64(30), "20261213-012400"
			delete(want, "schedule")
			want["retentionDays"] = 30
			if !reflect.DeepEqual(syncedBackup(t, svc, spec), want) {
				t.Fatal("valid on-demand backup not projected")
			}
		})
	}
}

// An engine without an object-store backup gets neither a marker nor a policy, also beside a platform store. A policy
// there would read as a managed one that drifted.
func TestDatabaseBackupPolicyOtherEngine(t *testing.T) {
	for engine, version := range map[string]string{EngineKafka: "4.3.0", EngineValkey: "9", EngineOpenSearch: "3.3.0"} {
		t.Run(engine, func(t *testing.T) {
			cfg, api := platformRetentionFixture(), newFakeAPI()
			spec := testSpec(engine, version)
			spec.BetaAck = true
			svc := NewWithAPI(api, cfg, "svc")
			data, err := svc.CreateDatabase(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			app := api.apps[key(cfg.ArgoNamespace, spec.ID)]
			if dig(app, "metadata", "annotations", backupPolicyAnnotation) != nil || dig(app, "spec", "source", "helm", "valuesObject", "backup") != nil {
				t.Fatal("an engine without backups was stamped or wired to the store")
			}
			if block := dig(data, "database", "backup"); block != nil {
				t.Fatalf("create reports a backup policy: %v", block)
			}
			if block := syncedBackup(t, svc, spec); block != nil {
				t.Fatalf("sync reports a backup policy: %v", block)
			}
		})
	}
}

func TestDatabaseBackupPolicyLegacy(t *testing.T) {
	for _, store := range []bool{false, true} {
		cfg, api := platformRetentionFixture(), newFakeAPI()
		cfg.Backup.PlatformManaged = false
		var want map[string]any
		if store {
			want = map[string]any{"enabled": true, "schedule": DefaultBackupSchedule, "retentionDays": 30}
		} else {
			cfg.Backup = BackupConfig{}
		}
		svc := NewWithAPI(api, cfg, "svc")
		spec := testSpec(EnginePostgreSQL, "17")
		data, err := svc.CreateDatabase(t.Context(), spec)
		if err != nil {
			t.Fatal(err)
		}
		created, _ := dig(data, "database", "backup").(map[string]any)
		if !reflect.DeepEqual(created, want) || !reflect.DeepEqual(syncedBackup(t, svc, spec), want) {
			t.Fatal("legacy projection changed")
		}
		if store {
			app := api.apps[key(cfg.ArgoNamespace, spec.ID)]
			b := dig(app, "spec", "source", "helm", "valuesObject", "backup").(map[string]any)
			delete(b, "retentionDays")
			delete(want, "retentionDays")
			if !reflect.DeepEqual(syncedBackup(t, svc, spec), want) {
				t.Fatal("legacy unlimited retention changed")
			}
		}
	}
}

// Check the same Application as seen by the picker, a schedule write and the
// live restore preflight. A user must never acquire a managed source
// by matching S3 settings alone. None of these checks writes to the Application.
func TestDatabaseBackupPolicySourceIdentity(t *testing.T) {
	for _, item := range backupEngines {
		for _, fault := range []string{"none", "first marker", "missing marker", "wrong marker", "different store"} {
			t.Run(item[0]+"/"+item[1]+"/"+fault, func(t *testing.T) { checkSourceIdentity(t, item[0], item[1], fault) })
		}
	}
}

func checkSourceIdentity(t *testing.T, engine, version, fault string) {
	cfg, api := platformRetentionFixture(), newFakeAPI()
	source := testSpec(engine, version)
	values := BuildValues(cfg, source)
	backup := values["backup"].(map[string]any)
	backup["schedule"] = "" // on demand, not an instruction to disconnect storage
	app := BuildApplication(cfg, source, "svc", cfg.ChartVersion, values)
	meta := app["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"], meta["creationTimestamp"] = "fixture-private", "opaque", "2026-10-12T05:37:57Z"
	annotations := meta["annotations"].(map[string]any)
	switch fault {
	case "first marker":
		// What every PostgreSQL database created before the generic marker carries.
		annotations[backupPolicyAnnotation] = "platform-postgresql-v1"
	case "missing marker":
		delete(annotations, backupPolicyAnnotation)
	case "wrong marker":
		annotations[backupPolicyAnnotation] = "another-policy"
	case "different store":
		backup["s3"].(map[string]any)["bucket"] = "other-store"
	}
	app["status"] = map[string]any{
		"health": map[string]any{"status": "Degraded"},
		"sync": map[string]any{
			"status": "Synced", "comparedTo": map[string]any{"source": dig(app, "spec", "source"), "destination": dig(app, "spec", "destination")},
		},
	}
	api.apps[key(cfg.ArgoNamespace, source.ID)] = app
	svc := NewWithAPI(api, cfg, "svc")
	before, _ := json.Marshal(app)
	block := syncedBackup(t, svc, source)
	_, editErr := svc.platformBackupBlock(app, source.ProjectID, source.ID)
	target := testSpec(engine, version)
	target.ID = "pc-d-00112233"
	target.RestoreFrom = &RestoreSource{SourceID: source.ID}
	if engine == EngineMySQL {
		target.RestoreFrom.BackupName = "chosen"
		api.crs["perconaservermysqlbackups"] = map[string]map[string]any{key(NamespaceFor("p1"), "chosen"): mysqlBackup("chosen", source.ID, "Succeeded")}
	}
	canRestore, err := svc.CheckRestoreSource(t.Context(), "svc", target, "2026-10-12T05:37:57Z")
	// The first marker was only ever written on PostgreSQL databases.
	want := fault == "none" || fault == "first marker" && engine == EnginePostgreSQL
	if want && block["policy"] != "platform-db-v1" {
		t.Fatalf("policy %v does not match the service's", block["policy"])
	}
	if err != nil || canRestore != want || (editErr == nil) != want || block["enabled"] != want || block["schedule"] != nil {
		t.Fatalf("inconsistent source identity: picker=%v edit=%v restore=%v err=%v", block["enabled"], editErr == nil, canRestore, err)
	}
	after, _ := json.Marshal(app)
	if string(before) != string(after) || len(api.ops) != 0 {
		t.Fatal("checking the source changed the application")
	}
}

func TestDatabaseBackupPolicySyncDrift(t *testing.T) {
	for _, fault := range []string{"marker only", "unknown external", "null external", "missing marker", "unknown marker", "no backup engine", "fenced", "no store", "no uid", "no revision", "zero revision", "wrong namespace", "other resource", "other project", "other chart", "other engine", "other version", "no block", "no enabled", "disabled", "store drift", "invalid stamp", "bad schedule", "null schedule", "no days", "fraction", "string", "unlimited", "over limit"} {
		t.Run(fault, func(t *testing.T) {
			cfg, api := platformRetentionFixture(), newFakeAPI()
			spec := testSpec(EnginePostgreSQL, "17")
			values := BuildValues(cfg, spec)
			app := BuildApplication(cfg, spec, "svc", cfg.ChartVersion, values)
			meta := app["metadata"].(map[string]any)
			meta["uid"], meta["resourceVersion"] = "fixture-private", "opaque-rv"
			annotations := meta["annotations"].(map[string]any)
			b := values["backup"].(map[string]any)
			switch fault {
			case "marker only":
				cfg.Backup.PlatformManaged = false
			case "unknown external", "null external":
				cfg.Backup.PlatformManaged = false
				annotations[backupPolicyAnnotation] = nil
				if fault == "unknown external" {
					annotations[backupPolicyAnnotation] = "fixture-private"
				}
			case "missing marker":
				delete(annotations, backupPolicyAnnotation)
			case "unknown marker":
				annotations[backupPolicyAnnotation] = "fixture-private"
			case "no backup engine":
				cfg.Engines = map[string]EngineOffer{EngineValkey: {Versions: []string{"9"}}}
			case "fenced":
				// The fence admits a platform-managed store only: an operator-configured store behind it drifts.
				cfg.EgressFence, cfg.Backup.PlatformManaged = true, false
			case "no store":
				cfg.Backup.Bucket = ""
			case "no uid":
				delete(meta, "uid")
			case "no revision":
				delete(meta, "resourceVersion")
			case "zero revision":
				meta["resourceVersion"] = "0"
			case "wrong namespace":
				meta["namespace"] = "other"
			case "other resource":
				values["proxcloud"].(map[string]any)["resourceId"] = "other"
			case "other project":
				values["proxcloud"].(map[string]any)["projectId"] = "other"
			case "other chart":
				dig(app, "spec", "source").(map[string]any)["chart"] = "other"
			case "other engine":
				values["engine"] = EngineMariaDB
			case "other version":
				values["engineVersion"] = "unknown"
			case "no block":
				delete(values, "backup")
			case "no enabled":
				delete(b, "enabled")
			case "disabled":
				b["enabled"] = false
			case "store drift":
				b["s3"].(map[string]any)["bucket"] = "fixture-private"
			case "invalid stamp":
				b["runAt"] = "fixture-private"
			case "bad schedule":
				b["schedule"] = "99 99 * * *"
			case "null schedule":
				b["schedule"] = nil
			case "no days":
				delete(b, "retentionDays")
			case "fraction":
				b["retentionDays"] = 7.5
			case "string":
				b["retentionDays"] = "7"
			case "unlimited":
				b["retentionDays"] = 0
			case "over limit":
				b["retentionDays"] = 31
			}
			api.apps[key(cfg.ArgoNamespace, spec.ID)] = app
			before, _ := json.Marshal(app)
			got := syncedBackup(t, NewWithAPI(api, cfg, "svc"), spec)
			if got["policy"] != "unavailable" || got["enabled"] != false || got["schedule"] != nil {
				t.Fatal("ambiguous source not read-only or still offered for restore")
			}
			if days, ok := got["retentionDays"]; ok && (days != 7 || b["retentionDays"] != 7) {
				t.Fatal("coerced an invalid retention window")
			}
			after, _ := json.Marshal(app)
			if string(before) != string(after) || len(api.ops) != 0 {
				t.Fatal("projection rewrote source state")
			}
		})
	}
}
