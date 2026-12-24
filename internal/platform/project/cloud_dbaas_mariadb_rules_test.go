package project

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// What a MariaDB database does not take is refused before anything is written, with the way that is there.
func TestDbaasMariaDBRefusals(t *testing.T) {
	remove := map[string]any{"databases": []any{}, "users": []any{}}
	for _, tc := range []struct {
		action string
		data   map[string]any
		text   string
	}{
		{"SCALE_REPLICAS", map[string]any{"replicas": float64(1)}, "copy the data into it with a dump"},
		{"UPGRADE", map[string]any{"version": "fixture"}, "stays on its version"},
		{"MANAGE_ACCESS", map[string]any{"databases": []any{}, "users": []any{}, "backupFirst": true}, "Make a dump first, or take a backup and wait until it is completed"},
	} {
		h, a, p, es, cr := readInvariantFixture(dbaas.EngineMariaDB, 3, false)
		markDatabaseApplied(a.app)
		if w := callReadInvariantAction(t, h, p, es, cr, tc.action, tc.data); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.text) || a.applies != 0 || a.secretWrites != 0 {
			t.Errorf("%s: %d %s, %d applies", tc.action, w.Code, w.Body, a.applies)
		}
	}
	// The engine that is there when the change is written decides, not the one read before it.
	h, a, p, es, cr := readInvariantFixture(dbaas.EnginePostgreSQL, 3, false)
	a.beforeSecondRead = func(app map[string]any) { readInvariantValues(app)["engine"] = dbaas.EngineMariaDB }
	if w := callReadInvariantAction(t, h, p, es, cr, "SCALE_REPLICAS", map[string]any{"replicas": float64(1)}); w.Code != http.StatusBadRequest || a.applies != 0 {
		t.Errorf("scaled on a stale engine: %d %s", w.Code, w.Body)
	}
	// Without the safety backup the change goes through, and another engine takes the two together.
	h, a, p, es, cr = readInvariantFixture(dbaas.EngineMariaDB, 3, false)
	if w := callReadInvariantAction(t, h, p, es, cr, "MANAGE_ACCESS", remove); w.Code != http.StatusOK || a.applies != 1 {
		t.Errorf("MANAGE_ACCESS: %d %s", w.Code, w.Body)
	}
	h, a, p, es, cr = readInvariantFixture(dbaas.EnginePostgreSQL, 3, false)
	readInvariantValues(a.app)["backup"] = map[string]any{"enabled": true}
	if w := callReadInvariantAction(t, h, p, es, cr, "MANAGE_ACCESS", map[string]any{"databases": []any{}, "users": []any{}, "backupFirst": true}); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"backupStarted":true`) {
		t.Errorf("PostgreSQL with a safety backup: %d %s", w.Code, w.Body)
	}
}

// Every retention a MariaDB database cannot have on the platform's store is refused with the limit it has there, also
// the ones that no engine takes.
func TestDbaasMariaDBRetention(t *testing.T) {
	h, a, p, es, cr := readInvariantFixture(dbaas.EngineMariaDB, 1, false)
	svc, _ := h.dbaasFor(es)
	cfg := svc.Config()
	cfg.Backup = dbaas.BackupConfig{PlatformManaged: true, Endpoint: "https://backup.invalid", Bucket: "cnpg-backups"}
	h.dbaasFor = func(*externalservice.ExternalService) (*dbaas.Service, error) {
		return dbaas.NewWithAPI(a, cfg, "service"), nil
	}
	for _, days := range []any{float64(0), float64(31), "7"} {
		w := callReadInvariantAction(t, h, p, es, cr, "SET_BACKUP", map[string]any{"schedule": "0 2 * * *", "retentionDays": days})
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "from 1 to 7") || !strings.Contains(w.Body.String(), `"mariadb_backup"`) || a.applies != 0 {
			t.Errorf("%v days: %d %s", days, w.Code, w.Body)
		}
	}
}

// A change over a stale read answers 409 on a provider without a backup store too, whatever the action.
func TestDbaasStaleChangeIsAConflict(t *testing.T) {
	h, base, p, es, cr := readInvariantFixture(dbaas.EngineValkey, 1, false)
	svc, _ := h.dbaasFor(es)
	a := &retentionAPI{readInvariantAPI: base, beforeApply: func(app map[string]any) { app["metadata"].(map[string]any)["resourceVersion"] = "18" }}
	h.dbaasFor = func(*externalservice.ExternalService) (*dbaas.Service, error) {
		return dbaas.NewWithAPI(a, svc.Config(), "service"), nil
	}
	w := callReadInvariantAction(t, h, p, es, cr, "RESIZE", map[string]any{"cpu": float64(4), "memoryGiB": float64(8)})
	if w.Code != http.StatusConflict || a.attempts != 1 || a.applies != 0 || strings.Contains(w.Body.String(), "private") {
		t.Errorf("a stale resize: %d %s, %d applies", w.Code, w.Body, a.applies)
	}
}

// An engine that is off sale stays in the service's catalog, marked, with every version an existing database can have.
func TestDbaasClosedEngine(t *testing.T) {
	h, a, p, _, _ := readInvariantFixture(dbaas.EngineMariaDB, 1, false)
	es := &externalservice.ExternalService{ID: "service", Config: map[string]any{"provider": "dbaas", "database": map[string]any{"mariadbStagingGi": float64(80),
		"engines": map[string]any{"mariadb": map[string]any{"versions": []any{"11.8"}, "default": "11.8", "replicas": []any{float64(1), float64(3)}, "closed": true}}}}}
	cfg := es.DbaasConfig()
	if !cfg.Engines[dbaas.EngineMariaDB].Closed || cfg.MariaDBStagingGi != 80 {
		t.Fatalf("not read off the provider: %+v, %d", cfg.Engines, cfg.MariaDBStagingGi)
	}
	entry := externalServiceDto(es)["databaseEngines"].(map[string]any)["mariadb"].(map[string]any)
	if entry["closed"] != true || strings.Join(entry["retiredVersions"].([]string), " ") != "10.6 10.11 11.4" || strings.Join(entry["versions"].([]string), " ") != "11.8" {
		t.Errorf("databaseEngines.mariadb = %v", entry)
	}
	h.dbaasFor = func(*externalservice.ExternalService) (*dbaas.Service, error) {
		return dbaas.NewWithAPI(a, cfg, "service"), nil
	}
	w := httptest.NewRecorder()
	h.dbaasCreate(w, httptest.NewRequest(http.MethodPost, "/fixture", nil), nil, p, es, providers.CreateRequest{Type: cloud.TypeDatabaseCluster, Data: map[string]any{
		"name": "fixture", "engine": "mariadb", "version": "11.8", "replicas": float64(1), "cpu": float64(2), "memoryGiB": float64(4), "storageGiB": float64(20)}})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "not offered for new databases") || a.applies != 0 || a.secretWrites != 0 {
		t.Errorf("a new database: %d %s", w.Code, w.Body)
	}
}
