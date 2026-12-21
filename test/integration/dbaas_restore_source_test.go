//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
)

// A project can have two providers with a matching engine, version and even
// an identical external ID. A physical recovery must not switch stores.
func TestDatabasePostgresRestoreLocation(t *testing.T) {
	call, kubes, rows := dbRigInRegions(t, map[string]string{"db2": "r2"}, "db", "db2")
	for _, id := range []string{"db", "db2"} {
		cfg := pgdoc.M{
			"engines": pgdoc.M{"postgresql": pgdoc.M{"versions": []any{"17", "18"}, "replicas": []any{1, 3}}},
			"backup":  pgdoc.M{"endpoint": "https://backup.invalid", "bucket": "store-" + id, "prefix": "fixture"},
		}
		if ok, err := rows.DB().C("externalService").SetByID(t.Context(), id, pgdoc.M{"config.database": cfg, "config.argocd.chartRepo": "registry.invalid/charts"}, nil); err != nil || !ok {
			t.Fatal("provider fixture", err)
		}
	}
	// Use the actual route to produce the initial cache row. The server fields
	// on the live Application are not known at that point.
	src := dbCreate(t, func(method, path, body string) (int, string) {
		return call(method, path, body, "r2")
	}, "db2", "orders")
	dbSeed(t, rows, "db", "p2", "pc-d-00112233", longAgo, map[string]any{"engine": "postgresql", "version": "17"})
	k := kubes["db2"]
	k.change(func() {
		app := k.apps[src.ExternalID]
		meta := app["metadata"].(map[string]any)
		meta["uid"], meta["resourceVersion"] = "fixture-uid", "opaque"
		spec := app["spec"].(map[string]any)
		app["status"] = map[string]any{"health": map[string]any{"status": "Degraded"}, "sync": map[string]any{
			"status": "Synced", "comparedTo": map[string]any{"source": spec["source"], "destination": spec["destination"]},
		}}
	})
	waitFor := func(t *testing.T, want int) {
		t.Helper()
		waitAudit(t, rows.DB(), func(events []pgdoc.M) bool {
			count := 0
			for _, e := range events {
				if e["action"] == "CLOUD_RESOURCE_CREATE" && e["resourceType"] == cloud.TypeDatabaseCluster && (e["outcome"] == audit.OutcomeSuccess || e["outcome"] == audit.OutcomeFailure) {
					count++
				}
			}
			return count == want
		})
	}
	requests := 1
	waitFor(t, requests)
	const targetTime = "2026-12-02T00:30:00.000Z"
	request := func(t *testing.T, project, service, region, version string) (int, string) {
		t.Helper()
		requests++
		body := fmt.Sprintf(`{"type":"DATABASE_CLUSTER","data":{"name":"recovered","engine":"postgresql","version":%q,"replicas":3,"cpu":2,"memoryGiB":4,"storageGiB":20,"restoreFrom":{"sourceDatabaseId":%q,"targetTime":%q,"backupName":"selected-copy"}}}`, version, src.ExternalID, targetTime)
		code, raw := call(http.MethodPost, "/project/"+project+"/cloud?serviceId="+service, body, region)
		waitFor(t, requests)
		return code, raw
	}
	type snapshot struct {
		writes, reads int
		apps          string
	}
	state := func(t *testing.T, kube *dbKube) snapshot {
		t.Helper()
		kube.mu.Lock()
		defer kube.mu.Unlock()
		apps, err := json.Marshal(kube.apps)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot{kube.createWrites, len(kube.appReads), string(apps)}
	}
	refuse := func(t *testing.T, project, service, region, version string, live bool, want int) {
		t.Helper()
		projectRows := func() map[string]cloud.CloudResource {
			t.Helper()
			byID := make(map[string]cloud.CloudResource)
			for _, projectID := range []string{"p1", "p2"} {
				result, err := rows.FindByProjectAndType(t.Context(), projectID, cloud.TypeDatabaseCluster)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range result {
					byID[row.ID] = row
				}
			}
			return byID
		}
		beforeRows := projectRows()
		before, other := state(t, k), state(t, kubes["db"])
		code, raw := request(t, project, service, region, version)
		if live {
			before.reads++
		}
		if code != want || strings.Contains(raw, "private fixture") || strings.Contains(raw, "backup.invalid") || strings.Contains(raw, "store-db") {
			t.Errorf("restore returned %d, want %d or returned provider details", code, want)
		}
		if state(t, k) != before || state(t, kubes["db"]) != other {
			t.Error("unexpected provider access or write before source verification")
		}
		if !reflect.DeepEqual(projectRows(), beforeRows) {
			t.Error("refused restore changed cached database rows")
		}
	}
	t.Run("wrong provider", func(t *testing.T) { refuse(t, "p1", "db", "r1", "18", false, 400) })
	t.Run("wrong region header", func(t *testing.T) { refuse(t, "p1", "db2", "r1", "18", false, 400) })
	t.Run("other project", func(t *testing.T) { refuse(t, "p2", "db2", "r2", "18", false, 400) })
	t.Run("cross major", func(t *testing.T) { refuse(t, "p1", "db2", "r2", "17", false, 400) })
	t.Run("lookup failure", func(t *testing.T) {
		k.change(func() { k.down = true })
		defer k.change(func() { k.down = false })
		refuse(t, "p1", "db2", "r2", "18", true, 503)
	})
	t.Run("stale enabled cache", func(t *testing.T) {
		var backup map[string]any
		k.change(func() {
			app := k.apps[src.ExternalID]
			values := app["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)
			backup = values["backup"].(map[string]any)
			backup["enabled"] = false
		})
		defer k.change(func() { backup["enabled"] = true })
		refuse(t, "p1", "db2", "r2", "18", true, 409)
	})
	t.Run("source gone", func(t *testing.T) {
		var app map[string]any
		k.change(func() { app = k.apps[src.ExternalID]; delete(k.apps, src.ExternalID) })
		defer k.change(func() { k.apps[src.ExternalID] = app })
		refuse(t, "p1", "db2", "r2", "18", true, 409)
	})
	t.Run("two matching ids", func(t *testing.T) {
		duplicate := dbSeed(t, rows, "db", "p1", src.ExternalID, longAgo, map[string]any{"engine": "postgresql", "version": "18", "backup": map[string]any{"enabled": true}})
		defer func() {
			if err := rows.DeleteAndArchive(t.Context(), duplicate, longAgo); err != nil {
				t.Fatal(err)
			}
		}()
		refuse(t, "p1", "db2", "r2", "18", false, 400)
	})
	t.Run("same provider new database", func(t *testing.T) {
		k.mu.Lock()
		before, _ := json.Marshal(k.apps[src.ExternalID])
		k.appReads = nil
		k.mu.Unlock()
		code, raw := request(t, "p1", "db2", "r2", "18")
		var resp struct {
			Data cloud.CloudResource `json:"data"`
		}
		if err := json.Unmarshal([]byte(raw), &resp); err != nil || code != 200 {
			t.Fatalf("restore: status=%d, decode=%v", code, err)
		}
		dest := resp.Data
		if dest.ID == "" || dest.ID == src.ID || dest.ExternalID == "" || dest.ExternalID == src.ExternalID || dest.ProjectID != "p1" || dest.ServiceID != "db2" || dest.Region != "r2" {
			t.Fatal("wrong restore destination")
		}
		k.mu.Lock()
		defer k.mu.Unlock()
		after, _ := json.Marshal(k.apps[src.ExternalID])
		if string(before) != string(after) || len(k.apps) != 2 || !reflect.DeepEqual(k.appReads, []string{"argocd/" + src.ExternalID}) {
			t.Fatal("did not leave the original database and provider intact")
		}
		values := k.apps[dest.ExternalID]["spec"].(map[string]any)["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)
		from := values["restore"].(map[string]any)
		if from["sourceId"] != src.ExternalID || from["targetTime"] != targetTime || from["credsSecret"] != dbaas.BackupSecretName(dest.ExternalID) || from["s3"].(map[string]any)["bucket"] != "store-db2" {
			t.Fatal("wrong recovery inputs")
		}
	})
}
