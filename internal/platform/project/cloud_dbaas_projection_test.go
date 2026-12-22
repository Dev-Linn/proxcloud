package project

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

func TestDatabaseBackupPolicyServiceDTO(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*dbaas.Config)
		policy string
	}{
		{"pg17", func(c *dbaas.Config) {}, "platform-postgresql-v1"},
		{"pg18", func(c *dbaas.Config) {
			c.Engines[dbaas.EnginePostgreSQL] = dbaas.EngineOffer{Versions: []string{"18"}}
		}, "platform-postgresql-v1"},
		{"external", func(c *dbaas.Config) { c.Backup.PlatformManaged = false }, ""},
		{"no store", func(c *dbaas.Config) { c.Backup = dbaas.BackupConfig{} }, ""},
		{"incomplete store", func(c *dbaas.Config) { c.Backup.Bucket = "" }, "unavailable"},
		{"fenced managed", func(c *dbaas.Config) { c.EgressFence = true }, "platform-postgresql-v1"},
		{"fenced external", func(c *dbaas.Config) { c.EgressFence, c.Backup.PlatformManaged = true, false }, ""},
		{"no versions", func(c *dbaas.Config) { c.Engines[dbaas.EnginePostgreSQL] = dbaas.EngineOffer{} }, "unavailable"},
		{"mixed", func(c *dbaas.Config) { c.Engines[dbaas.EngineMariaDB] = dbaas.EngineOffer{Versions: []string{"11.8"}} }, "platform-postgresql-v1"},
		{"not postgres", func(c *dbaas.Config) {
			c.Engines = map[string]dbaas.EngineOffer{dbaas.EngineMySQL: {Versions: []string{"8.4"}}}
		}, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := dbaas.Config{
				Kubeconfig: "fixture", ChartRepo: "fixture.invalid/charts", ChartVersion: "1.0.0",
				Engines: map[string]dbaas.EngineOffer{dbaas.EnginePostgreSQL: {Versions: []string{"17"}}},
				Backup: dbaas.BackupConfig{PlatformManaged: true, Endpoint: "https://backup.invalid", Bucket: "private-bucket",
					Prefix: "projects", InternalStoreNamespace: "objectstore-internal", AccessKey: "fixture-access", SecretKey: "fixture-secret"},
			}
			tc.change(&cfg)
			dto := map[string]any{}
			projectDatabaseBackup(dto, cfg)
			want := map[string]any{"databaseBackupConfigured": cfg.Backup.Enabled()}
			if tc.policy != "" {
				want["databaseBackupPolicy"] = tc.policy
			}
			if !reflect.DeepEqual(dto, want) {
				t.Fatal("unexpected service backup contract or private field")
			}
		})
	}
}

// The actual service-list adapter does not opt in. Even a matching store,
// name and raw flags must still describe an ordinary external provider.
func TestDatabaseBackupPolicyNoRawOptIn(t *testing.T) {
	es := &externalservice.ExternalService{ID: "fixture", Type: "CLOUD", Name: "platform-postgresql-v1", Config: map[string]any{
		"provider": "dbaas", "databaseBackupPolicy": "platform-postgresql-v1",
		"database": map[string]any{
			"engines": map[string]any{"postgresql": map[string]any{"versions": []any{"17", "18"}}},
			"backup": map[string]any{
				"endpoint": "https://backup.invalid", "bucket": "private-bucket", "token": "private-token",
				"platformManaged": true, "policy": "platform-postgresql-v1",
			},
		},
	}}
	dto := externalServiceDto(es)
	if _, ok := dto["databaseBackupPolicy"]; ok || dto["databaseBackupConfigured"] != true {
		t.Fatal("raw configuration opted into the managed policy or disabled a legacy store")
	}
	wire, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"backup.invalid", "private-bucket", "private-token", "platformManaged"} {
		if strings.Contains(string(wire), private) {
			t.Fatal("provider details reached the service DTO")
		}
	}
}
