package dbaas

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// Only a single read is expected. All other API calls would panic.
type restoreReadAPI struct {
	K8sAPI
	backups []map[string]any
	app     map[string]any
	err     error
	reads   []string
}

func (api *restoreReadAPI) GetApplication(_ context.Context, ns, name string) (map[string]any, error) {
	api.reads = append(api.reads, ns+"/"+name)
	return api.app, api.err
}

func (api *restoreReadAPI) ListCRs(_ context.Context, group, _, plural, ns, _ string) ([]map[string]any, error) {
	api.reads = append(api.reads, ns+"/"+plural+"."+group)
	return api.backups, api.err
}

func mysqlBackup(name, cluster, state string) map[string]any {
	return map[string]any{"metadata": map[string]any{"name": name}, "spec": map[string]any{"clusterName": cluster}, "status": map[string]any{"state": state}}
}

func postgresSourceFixture(id, version string) (Config, DatabaseSpec, map[string]any) {
	cfg, target, app := postgresSourceFixtureWith(id, version, false)
	return cfg, target, app
}

func postgresSourceFixtureWith(id, version string, managed bool) (Config, DatabaseSpec, map[string]any) {
	return sourceFixture(EnginePostgreSQL, id, version, managed)
}

func sourceFixture(engine, id, version string, managed bool) (Config, DatabaseSpec, map[string]any) {
	cfg := testConfig()
	cfg.Engines[EnginePostgreSQL] = EngineOffer{Versions: []string{"17", "18"}, Replicas: []int{1, 3}}
	cfg.Backup = BackupConfig{Endpoint: "https://store.invalid", Bucket: "backups", Prefix: "db", Region: "store-region", PathStyle: true, CACertSecret: "test-ca"}
	if managed {
		cfg.Backup.PlatformManaged = true
		cfg.Backup.Prefix, cfg.Backup.InternalStoreNamespace = "projects", "platform-store-internal"
	}
	source := testSpec(engine, version)
	source.ID = id
	values := BuildValues(cfg, source)
	delete(values["backup"].(map[string]any), "schedule")
	app := BuildApplication(cfg, source, "svc", "older-pin", values)
	meta := app["metadata"].(map[string]any)
	meta["uid"], meta["resourceVersion"], meta["creationTimestamp"] = "fixture-uid", "opaque-rv", "2026-10-12T05:37:57Z"
	app["status"] = map[string]any{"health": map[string]any{"status": "Degraded"}, "sync": map[string]any{
		"status": "Synced", "comparedTo": map[string]any{"source": dig(app, "spec", "source"), "destination": dig(app, "spec", "destination")},
	}}
	target := testSpec(engine, version)
	target.Replicas = 3
	target.RestoreFrom = &RestoreSource{SourceID: id}
	return cfg, target, app
}

func TestPostgresRestoreSourceRead(t *testing.T) {
	for _, id := range []string{"pc-d-deadbeef", "std-0123aaaa"} {
		for _, version := range []string{"17", "18"} {
			t.Run(id+"/"+version, func(t *testing.T) {
				cfg, target, app := postgresSourceFixture(id, version)
				cfg.ArgoProject = "" // resolves to the same guarded default
				api := &restoreReadAPI{app: app}
				before, _ := json.Marshal(app)
				ok, err := NewWithAPI(api, cfg, "svc").CheckRestoreSource(t.Context(), "svc", target, "2026-10-12T05:37:57Z")
				after, _ := json.Marshal(app)
				if !ok || err != nil || len(api.reads) != 1 || api.reads[0] != "argocd/"+id || string(before) != string(after) {
					t.Fatal("the read did not preserve a valid source")
				}
			})
		}
	}
}

func TestPostgresRestoreSourcePolicy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		managed bool
		marker  string
		want    bool
	}{
		{"legacy", false, "", true},
		{"missing marker", true, "", false},
		{"unrecognized marker", true, "another-policy", false},
		{"matching marker", true, "platform-db-v1", true},
		{"first marker", true, "platform-postgresql-v1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, target, app := postgresSourceFixtureWith("pc-d-00000001", "17", tc.managed)
			ann := dig(app, "metadata", "annotations").(map[string]any)
			delete(ann, backupPolicyAnnotation)
			if tc.marker != "" {
				ann[backupPolicyAnnotation] = tc.marker
			}
			// A changed recovery window is not a change of store identity.
			dig(app, "spec", "source", "helm", "valuesObject", "backup").(map[string]any)["retentionDays"] = 0
			api := &restoreReadAPI{app: app}
			ok, err := NewWithAPI(api, cfg, "svc").CheckRestoreSource(t.Context(), "svc", target, "2026-10-12T05:37:57Z")
			if err != nil || ok != tc.want || len(api.reads) != 1 {
				t.Fatalf("restore permitted: %t, want %t; reads: %d, err: %v", ok, tc.want, len(api.reads), err)
			}
		})
	}
}

func TestPostgresRestoreSourceDrift(t *testing.T) {
	for _, fault := range []string{"missing", "deleting", "label", "project", "service", "name", "namespace", "uid", "rv", "zero revision", "kind", "api version", "argo project", "destination", "server", "chart", "repository", "no pin", "values owner", "folder", "engine", "major", "version type", "missing backup", "disabled", "enabled type", "timestamp", "multi source", "parameters", "file parameters", "unsynced", "missing sync", "bucket", "prefix", "endpoint", "region", "pathStyle", "caCertSecret", "credsSecret"} {
		t.Run(fault, func(t *testing.T) {
			cfg, target, app := postgresSourceFixture("pc-d-00000001", "17")
			meta := app["metadata"].(map[string]any)
			labels := meta["labels"].(map[string]any)
			spec := app["spec"].(map[string]any)
			source := spec["source"].(map[string]any)
			helm := source["helm"].(map[string]any)
			values := helm["valuesObject"].(map[string]any)
			backup := values["backup"].(map[string]any)
			switch fault {
			case "missing":
				app = nil
			case "deleting":
				meta["deletionTimestamp"] = "2026-10-13T00:00:00Z"
			case "label":
				delete(labels, LabelManagedBy)
			case "project":
				labels[LabelProject] = "another"
			case "service":
				labels[LabelService] = "other"
			case "name":
				meta["name"] = "pc-d-00000002"
			case "namespace":
				meta["namespace"] = "another"
			case "uid":
				delete(meta, "uid")
			case "rv":
				delete(meta, "resourceVersion")
			case "zero revision":
				meta["resourceVersion"] = "0"
			case "kind":
				app["kind"] = "ApplicationSet"
			case "api version":
				delete(app, "apiVersion")
			case "argo project":
				spec["project"] = "default"
			case "destination":
				spec["destination"].(map[string]any)["namespace"] = "pc-db-p2"
			case "server":
				spec["destination"].(map[string]any)["server"] = "https://other.invalid"
			case "chart":
				source["chart"] = "other"
			case "repository":
				source["repoURL"] = "other"
			case "no pin":
				delete(source, "targetRevision")
			case "values owner":
				values["proxcloud"].(map[string]any)["projectId"] = "p2"
			case "folder":
				values["proxcloud"].(map[string]any)["resourceId"] = target.ID
			case "engine":
				values["engine"] = EngineFerretDB
			case "major":
				values["engineVersion"] = "18"
			case "version type":
				values["engineVersion"] = float64(17)
			case "missing backup":
				delete(values, "backup")
			case "disabled":
				backup["enabled"] = false
			case "enabled type":
				backup["enabled"] = "true"
			case "timestamp":
				meta["creationTimestamp"] = "2026-10-13T22:00:00Z"
			case "multi source":
				spec["sources"] = []any{source}
			case "parameters":
				helm["parameters"] = []any{map[string]any{"name": "engineVersion", "value": "18"}}
			case "file parameters":
				helm["fileParameters"] = []any{map[string]any{"name": "backup.s3.prefix", "path": "other"}}
			case "unsynced":
				dig(app, "status", "sync").(map[string]any)["status"] = "OutOfSync"
			case "missing sync":
				delete(app, "status")
			case "pathStyle":
				backup["s3"].(map[string]any)[fault] = false
			default:
				backup["s3"].(map[string]any)[fault] = "other"
			}
			api := &restoreReadAPI{app: app}
			ok, err := NewWithAPI(api, cfg, "svc").CheckRestoreSource(t.Context(), "svc", target, "2026-10-12T05:37:57Z")
			if ok || err != nil || len(api.reads) != 1 {
				t.Fatal("inconsistent source was not refused after one read")
			}
		})
	}
}

func TestPostgresRestoreSourceRefusals(t *testing.T) {
	cfg, target, app := postgresSourceFixture("pc-d-00000001", "17")
	api := &restoreReadAPI{app: app}
	svc := NewWithAPI(api, cfg, "svc")
	for _, id := range []string{"", target.ID, "pc-d-", "pc-d-ABCDEF01", "pc-d-00000001/other", "std-123"} {
		target.RestoreFrom.SourceID = id
		if ok, err := svc.CheckRestoreSource(t.Context(), "svc", target, ""); ok || err != nil {
			t.Fatal("invalid source accepted")
		}
	}
	target.RestoreFrom.SourceID = "pc-d-00000001"
	if ok, err := svc.CheckRestoreSource(t.Context(), "other", target, ""); ok || err != nil || len(api.reads) != 0 {
		t.Fatal("read the wrong provider")
	}
	api.err = errors.New("fixture offline")
	if ok, err := svc.CheckRestoreSource(t.Context(), "svc", target, ""); ok || !errors.Is(err, api.err) {
		t.Fatal("failed read not reported")
	}
}

func TestPostgresRestoreRequiresCurrentSync(t *testing.T) {
	for _, fault := range []string{"old source", "old destination", "missing comparison", "operation pending", "sync running", "sync failed", "same pin old folder"} {
		t.Run(fault, func(t *testing.T) {
			cfg, target, app := postgresSourceFixture("pc-d-00000001", "18")
			status := app["status"].(map[string]any)
			comparison := dig(status, "sync", "comparedTo").(map[string]any)
			switch fault {
			case "old source":
				comparison["source"] = map[string]any{"targetRevision": "previous"}
			case "old destination":
				comparison["destination"] = map[string]any{"namespace": "other"}
			case "same pin old folder":
				// An independent Argo comparison with just one stale nested field.
				raw, err := json.Marshal(app)
				if err != nil {
					t.Fatal(err)
				}
				app = nil
				if err := json.Unmarshal(raw, &app); err != nil {
					t.Fatal(err)
				}
				s3 := dig(app, "status", "sync", "comparedTo", "source", "helm", "valuesObject", "backup", "s3").(map[string]any)
				s3["prefix"] = "other"
			case "missing comparison":
				delete(status["sync"].(map[string]any), "comparedTo")
			case "operation pending":
				app["operation"] = map[string]any{}
			case "sync running":
				status["operationState"] = map[string]any{"phase": "Running"}
			case "sync failed":
				status["operationState"] = map[string]any{"phase": "Failed"}
			}
			api := &restoreReadAPI{app: app}
			if ok, err := NewWithAPI(api, cfg, "svc").CheckRestoreSource(t.Context(), "svc", target, ""); ok || err != nil {
				t.Fatal("stale comparison accepted")
			}
		})
	}
}

func TestPostgresRestoreInlineStore(t *testing.T) {
	for _, input := range []string{"inline only", "valueFiles", "values"} {
		t.Run(input, func(t *testing.T) {
			cfg, target, app := postgresSourceFixture("pc-d-00000001", "17")
			// No explicit prefix: a secondary values file could supply one
			// without changing a single field in the inline S3 map.
			cfg.Backup.Prefix = ""
			helm := dig(app, "spec", "source", "helm").(map[string]any)
			delete(dig(helm, "valuesObject", "backup", "s3").(map[string]any), "prefix")
			switch input {
			case "valueFiles":
				helm["valueFiles"] = []any{"examples/values-postgresql.yaml"}
			case "values":
				helm["values"] = "backup:\n  s3:\n    prefix: backups\n"
			}
			api := &restoreReadAPI{app: app}
			ok, err := NewWithAPI(api, cfg, "svc").CheckRestoreSource(t.Context(), "svc", target, "")
			if err != nil || ok != (input == "inline only") || len(api.reads) != 1 {
				t.Fatal("unexpected decision for an implicit prefix")
			}
		})
	}
}

// The other engines restore through the same check: the source must run the same engine at the same catalog version,
// on this provider's store. For FerretDB the version names a matched frontend and DocumentDB image pair, so 2.5
// backups never start under 2.7.
func TestRestoreSourceEngines(t *testing.T) {
	const id = "pc-d-00000001"
	for _, managed := range []bool{false, true} {
		for engine, version := range map[string]string{EngineFerretDB: "2.5", EngineMariaDB: "11.8", EngineMySQL: "8.4"} {
			for _, fault := range []string{"none", "other version", "other engine", "other store", "unsynced", "deleted", "upgrade on its way"} {
				t.Run(engine+"/"+fault, func(t *testing.T) {
					cfg, target, app := sourceFixture(engine, id, version, managed)
					target.RestoreFrom.BackupName = "chosen"
					values := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
					switch fault {
					case "other version":
						values["engineVersion"] = "2.7"
					case "other engine":
						values["engine"] = EnginePostgreSQL
					case "other store":
						dig(values, "backup", "s3").(map[string]any)["bucket"] = "other"
					case "unsynced":
						dig(app, "status", "sync").(map[string]any)["status"] = "OutOfSync"
					case "deleted":
						app = nil
					case "upgrade on its way": // the last sync that succeeded ran the version before
						dig(app, "status", "sync").(map[string]any)["status"] = "OutOfSync"
						app["status"].(map[string]any)["history"] = []any{map[string]any{"source": map[string]any{"helm": map[string]any{"valuesObject": map[string]any{"engineVersion": "1.0"}}}}}
					}
					api := &restoreReadAPI{app: app, backups: []map[string]any{mysqlBackup("chosen", id, "Succeeded")}}
					ok, err := NewWithAPI(api, cfg, "svc").CheckRestoreSource(t.Context(), "svc", target, "")
					// MariaDB reads its files from the store next: a change on its way, a new schedule say, is not in the way.
					if err != nil || ok != (fault == "none" || fault == "unsynced" && engine == EngineMariaDB) {
						t.Fatalf("restore permitted: %t, err: %v", ok, err)
					}
				})
			}
		}
	}
	// No engine without a restore reaches the cluster.
	cfg, target, app := postgresSourceFixture(id, "17")
	target.Engine = EngineKafka
	api := &restoreReadAPI{app: app}
	if ok, err := NewWithAPI(api, cfg, "svc").CheckRestoreSource(t.Context(), "svc", target, ""); ok || err != nil || len(api.reads) != 0 {
		t.Fatal("kafka restore accepted")
	}
}

// The Percona operator restores the backup object by name in the project namespace, where the backups of every
// database of the project live: it must be the source's own and finished.
func TestMySQLRestoreBackup(t *testing.T) {
	const id = "pc-d-00000001"
	deleting := mysqlBackup("deleting", id, "Succeeded")
	deleting["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-01T00:00:00Z"
	backups := []map[string]any{
		mysqlBackup("cron-"+id+"-proxcloud-20261220020000-abcde", id, "Succeeded"), mysqlBackup(id+"-ondemand-1", id, "Succeeded"),
		mysqlBackup("other", "pc-d-00000002", "Succeeded"), mysqlBackup("running", id, "Running"), mysqlBackup("failed", id, "Failed"), deleting,
	}
	for name, want := range map[string]bool{"cron-" + id + "-proxcloud-20261220020000-abcde": true, id + "-ondemand-1": true,
		"other": false, "running": false, "failed": false, "deleting": false, "missing": false, "": false} {
		cfg, target, app := sourceFixture(EngineMySQL, id, "8.4", true)
		target.RestoreFrom.BackupName = name
		api := &restoreReadAPI{app: app, backups: backups}
		ok, err := NewWithAPI(api, cfg, "svc").CheckRestoreSource(t.Context(), "svc", target, "")
		if err != nil || ok != want || len(api.reads) != 2 || api.reads[1] != "pc-db-p1/perconaservermysqlbackups.ps.percona.com" {
			t.Errorf("backup %q permitted = %t, want %t (reads %v, err %v)", name, ok, want, api.reads, err)
		}
	}
	// A time needs a binlog server the chart does not render: refused, not half restored.
	cfg, target, _ := sourceFixture(EngineMySQL, id, "8.4", true)
	target.RestoreFrom.BackupName = "chosen"
	if err := target.Validate(cfg); err != nil {
		t.Fatal(err)
	}
	target.RestoreFrom.TargetTime = "2026-12-20T09:30:00Z"
	if err := target.Validate(cfg); err == nil {
		t.Fatal("mysql restore to a time accepted")
	}
}
