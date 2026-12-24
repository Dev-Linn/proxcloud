//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// mariaStore answers every listing with the given backup times below the prefix it is asked for, or with 403.
type mariaStore struct {
	mu    sync.Mutex
	times []string
	down  bool
}

func (s *mariaStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.down {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	fmt.Fprint(w, "<ListBucketResult>")
	for _, at := range s.times {
		fmt.Fprintf(w, "<Contents><Key>%sphysicalbackup-%s.xb.gz</Key><Size>1</Size></Contents>", r.URL.Query().Get("prefix"), at)
	}
	fmt.Fprint(w, "</ListBucketResult>")
}

func mariaRestoreRig(t *testing.T) (func(string, string, string) (int, string), *dbKube, *cloud.Repo, *mariaStore) {
	t.Helper()
	files := &mariaStore{times: []string{"20261101020000", "20261108020000"}}
	store := httptest.NewServer(files)
	t.Cleanup(store.Close)
	call, kubes, rows := dbRig(t, "db")
	enc := textcrypt.New("test-key")
	cfg := pgdoc.M{
		"engines": pgdoc.M{"mariadb": pgdoc.M{"versions": []any{"11.8"}, "replicas": []any{1, 3}}},
		"backup":  pgdoc.M{"bucket": "fixture-backups", "endpoint": store.URL, "prefix": "project"},
	}
	if ok, err := rows.DB().C("externalService").SetByID(t.Context(), "db", pgdoc.M{"config.database": cfg, "secret": pgdoc.M{"backupAccessKey": enc.Encrypt("AK"), "backupSecretKey": enc.Encrypt("SK")}}, nil); err != nil || !ok {
		t.Fatalf("set provider fixture: %v", err)
	}
	return call, kubes["db"], rows, files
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
// source as recorded by the first create in PostgreSQL, name the backup in the
// store that it will read, and never take a PITR flag
// supplied in the second request: no source archives binlogs, so a replay would
// never finish, whatever the topology. The fake cluster captures Applications,
// not database contents or backup objects.
func TestDatabaseMariaDBRestoreTopology(t *testing.T) {
	const instant = "2026-11-01T09:30:00Z"
	for _, tc := range []struct {
		name           string
		source, target int
		at, backup     string
		want           string
	}{
		{"physical source to replicated", 1, 3, instant, "", "2026-11-01T02:00:00Z"},
		{"physical source to single", 1, 1, instant, "", "2026-11-01T02:00:00Z"},
		{"replicated source to single", 3, 1, instant, "", "2026-11-01T02:00:00Z"},
		{"replicated source to replicated", 3, 3, instant, "", "2026-11-01T02:00:00Z"},
		{"latest from replicated", 3, 1, "", "", "2026-11-08T02:00:00Z"},
		{"latest from single", 1, 1, "", "", "2026-11-08T02:00:00Z"},
		{"latest from replicated to replicated", 3, 3, "", "", "2026-11-08T02:00:00Z"},
		{"latest from single to replicated", 1, 3, "", "", "2026-11-08T02:00:00Z"},
		{"a chosen file", 1, 1, "", "physicalbackup-20261101020000.xb.gz", "2026-11-01T02:00:00Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, k, rows, _ := mariaRestoreRig(t)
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
			if tc.backup != "" {
				restore["backupName"] = tc.backup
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
				file := "physicalbackup-" + strings.NewReplacer("-", "", "T", "", ":", "", "Z", "").Replace(tc.want) + ".xb.gz"
				if from["targetTime"] != tc.want || from["backupName"] != file {
					t.Errorf("the operator is told %v, want the time of one file, %s, and its name", from, tc.want)
				}
				if origin, _ := r.Data.Database["restored_from"].(map[string]any); origin["id"] != source.ExternalID || origin["backup_at"] != tc.want {
					t.Errorf("the new database says it is from %v", origin)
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
		at                    any
		reason                string
	}{
		{"no source", "", "mariadb", true, instant, "select one mariadb source"},
		{"other project", "p2", "mariadb", true, instant, "select one mariadb source"},
		{"different engine", "p1", "postgresql", true, instant, "select one mariadb source"},
		{"disabled backups", "p1", "mariadb", false, instant, "select one mariadb source"},
		{"invalid time", "p1", "mariadb", true, "not-a-time", "RFC3339"},
		{"a number as the time", "p1", "mariadb", true, 20261101, "RFC3339"},
		{"a blank time", "p1", "mariadb", true, "  ", "RFC3339"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call, k, rows, _ := mariaRestoreRig(t)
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

// What the store has decides, before anything is written: no file, a file that expired and a store that does not answer
// are three different answers. A schedule change that is not applied yet does not stand in the way.
func TestDatabaseMariaDBRestoreAsksTheStore(t *testing.T) {
	call, k, rows, store := mariaRestoreRig(t)
	code, raw := call(http.MethodPost, "/project/p1/cloud?serviceId=db", mariaRequest(t, "source", 1, nil))
	var made struct {
		Data dbResource `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &made); err != nil || code != http.StatusOK {
		t.Fatalf("create answered %d (%v)", code, err)
	}
	source := made.Data.ExternalID
	k.synced(source)
	code, raw = call(http.MethodPost, "/project/p1/cloud/"+made.Data.ID+"/action", `{"action":"SET_BACKUP","data":{"schedule":"0 3 * * 0","retentionDays":5}}`)
	if code != http.StatusConflict || !strings.Contains(raw, "0.6.4") {
		t.Fatalf("another schedule on chart 0.1.0 answered %d %s, want 409", code, raw)
	}
	k.change(func() {
		k.apps[source]["spec"].(map[string]any)["source"].(map[string]any)["targetRevision"] = "0.6.4"
	})
	if code, raw = call(http.MethodPost, "/project/p1/cloud/"+made.Data.ID+"/action", `{"action":"SET_BACKUP","data":{"schedule":"0 3 * * 0","retentionDays":5}}`); code != http.StatusOK {
		t.Fatalf("another schedule on chart 0.6.4 answered %d %s", code, raw)
	}
	k.synced(source)
	k.change(func() { // the portal wrote it, ArgoCD has not applied it yet
		k.apps[source]["status"].(map[string]any)["sync"] = map[string]any{"status": "OutOfSync"}
	})
	for _, tc := range []struct {
		name, says string
		times      []string
		down       bool
		restore    map[string]any
		code       int
	}{
		{"no file", "Take a backup first", nil, false, map[string]any{}, http.StatusConflict},
		{"an expired file", "is not in the store any more", []string{"20261101020000"}, false, map[string]any{"backupName": "physicalbackup-20261108020000.xb.gz"}, http.StatusConflict},
		{"a file that expired, the last one", "There is no older one", nil, false, map[string]any{"backupName": "physicalbackup-20261108020000.xb.gz"}, http.StatusConflict},
		{"a time before every file", "The oldest one is from 2026-11-01T02:00:00Z", []string{"20261101020000"}, false, map[string]any{"targetTime": "0001-01-01T00:00:00Z"}, http.StatusConflict},
		{"a list as the file", "backupName must be", []string{"20261101020000"}, false, map[string]any{"backupName": []any{"physicalbackup-20261101020000.xb.gz"}}, http.StatusBadRequest},
		{"no answer", "nothing was created", []string{"20261101020000"}, true, map[string]any{}, http.StatusServiceUnavailable},
		{"right after another schedule", "", []string{"20261101020000"}, false, map[string]any{}, http.StatusOK},
	} {
		store.mu.Lock()
		store.times, store.down = tc.times, tc.down
		store.mu.Unlock()
		k.mu.Lock()
		writes := k.createWrites
		k.mu.Unlock()
		tc.restore["sourceDatabaseId"] = source
		code, raw := call(http.MethodPost, "/project/p1/cloud?serviceId=db", mariaRequest(t, "copy", 1, tc.restore))
		if code != tc.code || !strings.Contains(raw, tc.says) {
			t.Errorf("%s: %d %s, want %d %q", tc.name, code, raw, tc.code, tc.says)
		}
		k.mu.Lock()
		wrote := k.createWrites != writes
		k.mu.Unlock()
		if wrote != (tc.code == http.StatusOK) {
			t.Errorf("%s: wrote to the cluster: %t", tc.name, wrote)
		}
	}
	waitAudit(t, rows.DB(), func(events []pgdoc.M) bool {
		done := 0
		for _, e := range events {
			if e["action"] == "CLOUD_RESOURCE_CREATE" {
				done++
			}
		}
		return done == 8
	})
}
