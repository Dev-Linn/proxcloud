//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

func mariaRestoreRig(t *testing.T) (func(string, string, string) (int, string), *dbKube, *cloud.Repo) {
	t.Helper()
	call, kubes, rows := dbRig(t, "db")
	cfg := pgdoc.M{
		"engines": pgdoc.M{"mariadb": pgdoc.M{"versions": []any{"11.8"}, "replicas": []any{1, 3}}},
		"backup":  pgdoc.M{"bucket": "fixture-backups", "endpoint": "https://s3.example.org", "prefix": "project"},
	}
	if ok, err := rows.DB().C("externalService").SetByID(t.Context(), "db", pgdoc.M{"config.database": cfg}, nil); err != nil || !ok {
		t.Fatalf("set provider fixture: %v", err)
	}
	return call, kubes["db"], rows
}

func mariaRequest(t *testing.T, name string, replicas int, restore map[string]any) string {
	t.Helper()
	data := map[string]any{"name": name, "engine": "mariadb", "version": "11.8", "replicas": replicas, "cpu": 2, "memoryGiB": 4, "storageGiB": 20}
	if restore != nil {
		data["restoreFrom"] = restore
	}
	request, err := json.Marshal(map[string]any{"type": cloud.TypeDatabaseCluster, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	return string(request)
}

// Exercise both creates through the project routes. The restore must use the
// source as recorded by the first create in PostgreSQL, never a PITR flag
// supplied in the second request: no source archives binlogs, so a replay would
// never finish, whatever the topology. The fake cluster captures Applications,
// not database contents or backup objects.
func TestDatabaseMariaDBRestoreTopology(t *testing.T) {
	const instant = "2026-11-01T09:30:00Z"
	for _, tc := range []struct {
		name           string
		source, target int
		at             string
	}{
		{"physical source to replicated", 1, 3, instant},
		{"physical source to single", 1, 1, instant},
		{"replicated source to single", 3, 1, instant},
		{"replicated source to replicated", 3, 3, instant},
		{"latest from replicated", 3, 1, ""},
		{"latest from single", 1, 1, ""},
		{"latest from replicated to replicated", 3, 3, ""},
		{"latest from single to replicated", 1, 3, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, k, rows := mariaRestoreRig(t)
			create := func(name string, n int, restore map[string]any) dbResource {
				t.Helper()
				code, raw := call(http.MethodPost, "/project/p1/cloud?serviceId=db", mariaRequest(t, name, n, restore))
				var got struct {
					Data dbResource `json:"data"`
				}
				if err := json.Unmarshal([]byte(raw), &got); err != nil || code != http.StatusOK || got.Data.ID == "" || got.Data.ExternalID == "" {
					t.Fatalf("%s create returned %d (%v)", name, code, err)
				}
				id := got.Data.ExternalID
				// The audit writer is asynchronous. Await the event for the
				// returned resource before freshPG tears down the test database.
				waitAudit(t, rows.DB(), func(events []pgdoc.M) bool {
					for _, e := range events {
						if e["projectId"] == "p1" && e["resourceId"] == id && e["resourceType"] == cloud.TypeDatabaseCluster && e["action"] == "CLOUD_RESOURCE_CREATE" && e["outcome"] == audit.OutcomeSuccess {
							return true
						}
					}
					return false
				})
				if d := got.Data.Data.Database; d["replicas"] != float64(n) || d["engine"] != dbaas.EngineMariaDB || d["id"] != id {
					t.Fatal("wrong database in response")
				}
				return got.Data
			}
			source := create("source", tc.source, nil)
			k.synced(source.ExternalID)
			restore := map[string]any{"sourceDatabaseId": source.ExternalID, "pitr": true}
			if tc.at != "" {
				restore["targetTime"] = tc.at
			}
			dest := create("restored", tc.target, restore)
			if dest.ID == source.ID || dest.ExternalID == source.ExternalID {
				t.Fatal("restore must create a separate database")
			}
			k.mu.Lock()
			defer k.mu.Unlock()
			if len(k.apps) != 2 {
				t.Fatalf("expected two Applications, got %d", len(k.apps))
			}
			for _, r := range []dbResource{source, dest} {
				app := k.apps[r.ExternalID]
				if app == nil {
					t.Fatal("missing Application")
				}
				values := app["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)
				if values["proxcloud"].(map[string]any)["resourceId"] != r.ExternalID || values["instances"] != int(r.Data.Database["replicas"].(float64)) {
					t.Fatal("Application does not match the create response")
				}
				if r.ID == source.ID {
					if _, present := values["restore"]; present {
						t.Fatal("restore settings on the source")
					}
					continue
				}
				from := values["restore"].(map[string]any)
				if from["sourceId"] != source.ExternalID || from["credsSecret"] != dbaas.BackupSecretName(dest.ExternalID) {
					t.Fatal("wrong restore source or backup Secret reference")
				}
				if v, ok := from["targetTime"]; ok != (tc.at != "") || ok && v != tc.at {
					t.Error("wrong target time")
				}
				if _, ok := from["pitr"]; ok {
					t.Errorf("binlog replay requested for source=%d target=%d", tc.source, tc.target)
				}
			}
		})
	}
}

// A refused request must not create a destination Application or change the
// source record. Use an actual cached row but no running operator or archive.
func TestDatabaseMariaDBRestoreRefusals(t *testing.T) {
	const instant = "2026-11-01T09:30:00Z"
	const source = "pc-d-0abc1234"
	for _, tc := range []struct {
		name, project, engine string
		backup                bool
		at, reason            string
	}{
		{"no source", "", "mariadb", true, instant, "select one mariadb source"},
		{"other project", "p2", "mariadb", true, instant, "select one mariadb source"},
		{"different engine", "p1", "postgresql", true, instant, "select one mariadb source"},
		{"disabled backups", "p1", "mariadb", false, instant, "select one mariadb source"},
		{"invalid time", "p1", "mariadb", true, "not-a-time", "RFC3339"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, k, rows := mariaRestoreRig(t)
			if tc.project != "" {
				dbSeed(t, rows, "db", tc.project, source, longAgo, map[string]any{
					"engine": tc.engine, "version": "11.8", "replicas": 3, "backup": map[string]any{"enabled": tc.backup},
				})
			}
			snapshot := func() []cloud.CloudResource {
				t.Helper()
				got, err := rows.FindByServiceAndType(t.Context(), "db", cloud.TypeDatabaseCluster)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			before := snapshot()
			body := mariaRequest(t, "restored", 3, map[string]any{"sourceDatabaseId": source, "targetTime": tc.at, "pitr": true})
			code, raw := call(http.MethodPost, "/project/p1/cloud?serviceId=db", body)
			if code != http.StatusBadRequest || !strings.Contains(raw, tc.reason) {
				t.Fatalf("restore returned %d; expected 400 for %q", code, tc.reason)
			}
			waitAudit(t, rows.DB(), func(events []pgdoc.M) bool {
				for _, e := range events {
					if e["projectId"] == "p1" && e["action"] == "CLOUD_RESOURCE_CREATE" && e["resourceType"] == cloud.TypeDatabaseCluster {
						meta, _ := e["resourceMetadata"].(map[string]any)
						message, _ := e["errorMessage"].(string)
						return e["outcome"] == audit.OutcomeFailure && meta["httpStatus"] == float64(code) && strings.Contains(message, tc.reason)
					}
				}
				return false
			})
			if !reflect.DeepEqual(before, snapshot()) {
				t.Fatal("refused restore changed database rows")
			}
			k.mu.Lock()
			defer k.mu.Unlock()
			if k.createWrites != 0 || len(k.apps) != 0 {
				t.Fatal("refused restore wrote to the destination cluster")
			}
		})
	}
}
