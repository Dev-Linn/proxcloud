package project

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// Read copies, not shared Go maps. The fake refuses stale preconditions just
// as the API server should; this is not evidence of a live cluster write.
type retentionAPI struct {
	*readInvariantAPI
	beforeApply func(map[string]any)
	attempts    int
}

func (a *retentionAPI) ApplySecret(context.Context, string, string, map[string]string, map[string]string, map[string]string) error {
	a.secretWrites++
	return nil
}

func (a *retentionAPI) ApplyApplication(ctx context.Context, app map[string]any) error {
	a.attempts++
	if a.beforeApply != nil {
		a.beforeApply(a.app)
	}
	meta := app["metadata"].(map[string]any)
	current := a.app["metadata"].(map[string]any)
	if meta["uid"] != current["uid"] || meta["resourceVersion"] != current["resourceVersion"] {
		return &kamajik8s.APIError{Status: http.StatusConflict, Message: "private test diagnostic"}
	}
	return a.readInvariantAPI.ApplyApplication(ctx, app)
}

func retentionAction() (*retentionAPI, func(string, map[string]any) *httptest.ResponseRecorder) {
	h, base, p, es, cr := readInvariantFixture(dbaas.EnginePostgreSQL, 3, false)
	api := &retentionAPI{readInvariantAPI: base}
	cfg := dbaas.Config{ArgoNamespace: "argocd", ArgoProject: "proxcloud-dbaas", ChartRepo: "registry.example/charts", ChartName: "database-cluster", ChartVersion: "0.5.9",
		Backup:  dbaas.BackupConfig{PlatformManaged: true, Endpoint: "https://backup.invalid", Bucket: "cnpg-backups", Prefix: "projects", PathStyle: true, InternalStoreNamespace: "objectstore-internal"},
		Engines: map[string]dbaas.EngineOffer{dbaas.EnginePostgreSQL: {Versions: []string{"17", "18"}}}}
	cfg.BackupKey = func(_ context.Context, projectID string) (string, string, error) {
		return "cnpg-backup-" + projectID, "fixture-secret-" + projectID, nil
	}
	values := readInvariantValues(api.app)
	api.app["metadata"].(map[string]any)["annotations"].(map[string]any)["proxcloud.io/backup-policy"] = "platform-postgresql-v1"
	values["engineVersion"] = "17"
	values["backup"] = map[string]any{"enabled": true, "schedule": "0 3 * * *", "retentionDays": float64(14), "keepBackups": float64(14), "runAt": "20261201-220500", "futureField": "preserve",
		"s3": map[string]any{"endpoint": "https://backup.invalid", "bucket": "cnpg-backups-p1", "pathStyle": true, "credsSecret": dbaas.BackupSecretName(cr.ExternalID)}}
	service := dbaas.NewWithAPI(api, cfg, es.ID)
	h.SetDbaas(func(*externalservice.ExternalService) (*dbaas.Service, error) { return service, nil })
	return api, func(action string, data map[string]any) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.dbaasAction(w, httptest.NewRequest(http.MethodPost, "/fixture", nil), p, es, cr, action, data)
		return w
	}
}

func TestPlatformRetentionWireNumbers(t *testing.T) {
	for _, n := range []string{"30.00000000000000001", "0.99999999999999999", "7.0000000000000000001", "0", "31", "null", "true", `"7"`, "7.5", "1e999", "1", "30"} {
		var req cloudActionRequest
		if err := decodeCloudAction(strings.NewReader(`{"data":{"schedule":"","retentionDays":`+n+`},"action":"SET_BACKUP"}`), cloud.TypeDatabaseCluster, &req); err != nil {
			if n == "1e999" {
				continue
			} // the ordinary decoder already rejects overflow
			t.Fatal(err)
		}
		a, call := retentionAction()
		w := call(req.Action, req.Data)
		if n == "1" || n == "30" {
			if w.Code != 200 || a.applies != 1 {
				t.Fatal("valid retention refused", n)
			}
		} else if w.Code != 400 || a.attempts != 0 || a.secretWrites != 0 {
			t.Fatal("invalid wire value accepted", n)
		}
	}
	for _, resource := range []string{cloud.TypeDatabaseCluster, cloud.TypeBucket} {
		var req cloudActionRequest
		if err := decodeCloudAction(strings.NewReader(`{"action":"SET_PARAMETERS","data":{"parameters":{"value":1.25}}}`), resource, &req); err != nil || req.Data["parameters"].(map[string]any)["value"] != float64(1.25) {
			t.Fatal("other action changed")
		}
	}
}

func TestOperatorRetentionWireCompatibility(t *testing.T) {
	for _, input := range []string{
		`{"action":"SET_BACKUP","data":{"schedule":"","retentionDays":[1e999]}}`,
		`{"action":"SET_BACKUP","data":{"schedule":"","retentionDays":14,"unrelated":{"n":1e999}}}`,
		`{"action":"SET_BACKUP","data":{"retentionDays":1e999},"data":{"schedule":""}}`,
	} {
		var req cloudActionRequest
		if err := decodeCloudAction(strings.NewReader(input), cloud.TypeDatabaseCluster, &req); err == nil {
			t.Error("legacy overflow no longer rejected before dispatch")
		}
	}
	for _, tc := range []struct {
		raw  string
		want any
	}{
		{`{"schedule":""}`, nil}, {`{"schedule":"","retentionDays":0}`, nil}, {`{"retentionDays":30.0}`, float64(30)},
		{`{"retentionDays":3e1}`, float64(30)}, {`{"retentionDays":14.9}`, float64(14)}, {`{"retentionDays":3650}`, float64(3650)},
		{`{"retentionDays":14},"data":{"schedule":""}`, float64(14)},
	} {
		h, base, p, es, cr := readInvariantFixture(dbaas.EnginePostgreSQL, 3, false)
		api := &retentionAPI{readInvariantAPI: base}
		delete(api.app["metadata"].(map[string]any), "uid")
		delete(api.app["metadata"].(map[string]any), "resourceVersion")
		cfg := dbaas.Config{ArgoNamespace: "argocd", Backup: dbaas.BackupConfig{Endpoint: "https://backup.invalid", Bucket: "existing"}}
		h.SetDbaas(func(*externalservice.ExternalService) (*dbaas.Service, error) {
			return dbaas.NewWithAPI(api, cfg, es.ID), nil
		})
		var req cloudActionRequest
		if err := decodeCloudAction(strings.NewReader(`{"action":"SET_BACKUP","data":`+tc.raw+`}`), cloud.TypeDatabaseCluster, &req); err != nil {
			t.Fatal(err)
		}
		w := callReadInvariantAction(t, h, p, es, cr, req.Action, req.Data)
		if w.Code != 200 || api.secretWrites != 1 || api.applies != 1 || readInvariantValues(api.app)["backup"].(map[string]any)["retentionDays"] != tc.want {
			t.Errorf("operator contract changed: %s, status %d", tc.raw, w.Code)
		}
	}
}

func TestPlatformRetentionActionInputs(t *testing.T) {
	for _, raw := range []any{nil, false, "7", 0, -2, 7.5, 31, 3650, json.Number("7.0000000000000000001")} {
		a, call := retentionAction()
		before := copyReadInvariantApp(a.app)
		w := call("SET_BACKUP", map[string]any{"schedule": "", "retentionDays": raw})
		if w.Code != 400 || a.attempts != 0 || a.secretWrites != 0 {
			t.Fatalf("invalid days %v: %d writes=%d/%d", raw, w.Code, a.attempts, a.secretWrites)
		}
		assertReadInvariantAppEqual(t, before, a.app)
	}
	for _, data := range []map[string]any{{}, {"retentionDays": 1}, {"schedule": nil}, {"schedule": false}, {"schedule": "99 99 * * *"}, {"schedule": "", "enabled": nil}} {
		a, call := retentionAction()
		if w := call("SET_BACKUP", data); w.Code != 400 || a.attempts != 0 || a.secretWrites != 0 {
			t.Errorf("invalid schedule cleared or rewrote backup: code=%d writes=%d/%d", w.Code, a.attempts, a.secretWrites)
		}
	}
}

func TestPlatformRetentionReadback(t *testing.T) {
	for _, tc := range []struct {
		name       string
		data       map[string]any
		days, keep float64
	}{
		{"omit", map[string]any{"schedule": ""}, 21, 21},
		{"minimum", map[string]any{"schedule": "0 2 * * 0", "retentionDays": float64(1)}, 1, 1},
		{"maximum", map[string]any{"schedule": "0 2 * * 0", "retentionDays": json.Number("30")}, 30, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, call := retentionAction()
			var want map[string]any
			a.beforeSecondRead = func(app map[string]any) {
				block := readInvariantValues(app)["backup"].(map[string]any)
				block["retentionDays"] = float64(21)
				block["runAt"] = "20261202-223300"
				want = copyReadInvariantApp(app)
			}
			w := call("SET_BACKUP", tc.data)
			if w.Code != 200 || a.applies != 1 || a.secretWrites != 0 || a.reads != 2 {
				t.Fatalf("status=%d applies=%d secret=%d reads=%d", w.Code, a.applies, a.secretWrites, a.reads)
			}
			block := readInvariantValues(want)["backup"].(map[string]any)
			block["retentionDays"], block["keepBackups"] = tc.days, tc.keep
			if tc.data["schedule"] == "" {
				delete(block, "schedule")
			} else {
				block["schedule"] = tc.data["schedule"]
			}
			assertReadInvariantAppEqual(t, want, a.app)
		})
	}
}

func TestPlatformRetentionRefusesDrift(t *testing.T) {
	for _, fault := range []string{"project", "service", "namespace", "resource", "engine", "deleted", "no UID", "no revision", "store", "absent block", "disabled", "invalid stamp", "no days", "old unlimited", "out of range", "legacy string", "stored fraction", "legacy store", "other chart", "other version", "other argo project"} {
		t.Run(fault, func(t *testing.T) {
			a, call := retentionAction()
			var before map[string]any
			a.beforeSecondRead = func(app map[string]any) {
				meta := app["metadata"].(map[string]any)
				values := readInvariantValues(app)
				block := values["backup"].(map[string]any)
				switch fault {
				case "legacy store":
					delete(meta["annotations"].(map[string]any), "proxcloud.io/backup-policy")
				case "other chart":
					app["spec"].(map[string]any)["source"].(map[string]any)["chart"] = "other"
				case "other version":
					values["engineVersion"] = "unknown"
				case "other argo project":
					app["spec"].(map[string]any)["project"] = "default"
				case "project":
					meta["labels"].(map[string]any)[dbaas.LabelProject] = "p2"
				case "service":
					meta["labels"].(map[string]any)[dbaas.LabelService] = "other"
				case "namespace":
					app["spec"].(map[string]any)["destination"].(map[string]any)["namespace"] = "pc-db-other"
				case "resource":
					values["proxcloud"].(map[string]any)["resourceId"] = "other"
				case "engine":
					values["engine"] = dbaas.EngineMariaDB
				case "deleted":
					meta["deletionTimestamp"] = "2026-12-11T00:00:00Z"
				case "no UID":
					delete(meta, "uid")
				case "no revision":
					delete(meta, "resourceVersion")
				case "store":
					block["s3"].(map[string]any)["bucket"] = "external"
				case "absent block":
					delete(values, "backup")
				case "disabled":
					block["enabled"] = false
				case "invalid stamp":
					block["runAt"] = true
				case "no days":
					delete(block, "retentionDays")
				case "old unlimited":
					block["retentionDays"] = float64(0)
				case "out of range":
					block["retentionDays"] = float64(31)
				case "legacy string":
					block["retentionDays"] = "30"
				case "stored fraction":
					block["retentionDays"] = 3.5
				}
				before = copyReadInvariantApp(app)
			}
			w := call("SET_BACKUP", map[string]any{"schedule": ""})
			if w.Code != 409 || a.attempts != 0 || a.secretWrites != 0 {
				t.Fatalf("status=%d writes=%d/%d", w.Code, a.attempts, a.secretWrites)
			}
			assertReadInvariantAppEqual(t, before, a.app)
		})
	}
}

func TestPlatformRetentionConflict(t *testing.T) {
	for _, action := range []string{"SET_BACKUP", "CREATE_BACKUP"} {
		t.Run(action, func(t *testing.T) {
			a, call := retentionAction()
			if action == "CREATE_BACKUP" {
				delete(readInvariantValues(a.app)["backup"].(map[string]any), "runAt")
			}
			var want map[string]any
			a.beforeApply = func(app map[string]any) {
				app["metadata"].(map[string]any)["resourceVersion"] = "18"
				block := readInvariantValues(app)["backup"].(map[string]any)
				if action == "SET_BACKUP" {
					block["runAt"] = "20261202-223300"
				} else {
					block["retentionDays"] = float64(20)
				}
				want = copyReadInvariantApp(app)
			}
			w := call(action, map[string]any{"schedule": ""})
			if w.Code != 409 || a.attempts != 1 || a.applies != 0 || a.secretWrites != 0 || strings.Contains(w.Body.String(), "private") {
				t.Fatalf("unexpected conflict result: status=%d, attempts=%d, writes=%d/%d", w.Code, a.attempts, a.applies, a.secretWrites)
			}
			assertReadInvariantAppEqual(t, want, a.app)
		})
	}
}

func (a *retentionAPI) EnsureNamespace(context.Context, string, map[string]string, map[string]string) error {
	return nil
}

func (a *retentionAPI) ApplyNetworkPolicy(context.Context, map[string]any) error { return nil }

// A database made before its platform had object storage: the API says to turn
// backups on, does so on request, and never without one.
func TestPlatformBackupTurnOnActions(t *testing.T) {
	a, call := retentionAction()
	delete(readInvariantValues(a.app), "backup")
	delete(a.app["metadata"].(map[string]any)["annotations"].(map[string]any), "proxcloud.io/backup-policy")
	before := copyReadInvariantApp(a.app)
	for action, data := range map[string]map[string]any{
		"CREATE_BACKUP": {}, "SET_BACKUP": {"schedule": "0 2 * * 0"}, "SET_BACKUP ": {"schedule": "0 2 * * 0", "enabled": false},
	} {
		w := call(strings.TrimSpace(action), data)
		if w.Code != 409 || !strings.Contains(w.Body.String(), "turn them on first") || a.attempts != 0 || a.secretWrites != 0 {
			t.Fatalf("%s: status=%d writes=%d/%d %s", action, w.Code, a.attempts, a.secretWrites, w.Body)
		}
	}
	assertReadInvariantAppEqual(t, before, a.app)
	if w := call("SET_BACKUP", map[string]any{"schedule": "0 2 * * 0", "enabled": true, "retentionDays": json.Number("9")}); w.Code != 200 || a.applies != 1 || a.secretWrites != 1 {
		t.Fatalf("turning backups on: status=%d applies=%d secrets=%d %s", w.Code, a.applies, a.secretWrites, w.Body)
	}
	if block := readInvariantValues(a.app)["backup"].(map[string]any); block["enabled"] != true || block["retentionDays"] != float64(9) || block["schedule"] != "0 2 * * 0" {
		t.Fatalf("wrong block %v", block)
	}
	if w := call("CREATE_BACKUP", nil); w.Code != 200 || a.secretWrites != 1 {
		t.Fatalf("a manual backup after turning backups on: status=%d", w.Code)
	}
}

// Another engine of a provider with the platform's store is told that the store does not take it.
func TestPlatformBackupActionsOtherEngine(t *testing.T) {
	a, call := retentionAction()
	values := readInvariantValues(a.app)
	values["engine"] = dbaas.EngineMariaDB
	delete(values, "backup")
	for _, action := range []string{"SET_BACKUP", "CREATE_BACKUP"} {
		if w := call(action, map[string]any{"schedule": "", "enabled": true}); w.Code != 400 || !strings.Contains(w.Body.String(), "does not take mariadb databases") || a.attempts+a.secretWrites != 0 {
			t.Fatalf("%s: status=%d %s", action, w.Code, w.Body)
		}
	}
	if w := call("LIST_BACKUPS", nil); w.Code != 200 {
		t.Fatalf("LIST_BACKUPS: status=%d", w.Code)
	}
}
