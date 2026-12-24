package project

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

func TestPostgresRestoreLocation(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"same location", true}, {"implicit region", true}, {"no service map", true}, {"duplicate binding", false}, {"not attached", false},
		{"disabled service", false}, {"not dbaas", false}, {"other provider binding", false}, {"wrong region", false}, {"ambiguous header", false},
		{"disabled region", false}, {"provider moved", false}, {"no region", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/fixture", nil)
			r.Header.Set("x-region-id", "r1")
			binding := map[string]any{"serviceId": "db", "region": "r1", "provider": "dbaas"}
			p := &Project{ID: "p1", Services: []any{binding}}
			es := &externalservice.ExternalService{ID: "db", Config: map[string]any{"provider": "dbaas", "services": map[string]any{"database": map[string]any{"r1": true}}}}
			configured := "r1"
			switch tc.name {
			case "implicit region":
				r.Header.Del("x-region-id")
				configured = ""
			case "no service map":
				delete(es.Config, "services")
			case "duplicate binding":
				p.Services = append(p.Services, binding)
			case "not attached":
				p.Services = nil
			case "disabled service":
				es.Status = externalservice.StatusDisabled
			case "not dbaas":
				es.Config["provider"] = "other"
			case "other provider binding":
				binding["provider"] = "other"
			case "wrong region":
				r.Header.Set("x-region-id", "r2")
			case "ambiguous header":
				r.Header.Add("x-region-id", "r2")
			case "disabled region":
				es.Config["services"] = map[string]any{"database": map[string]any{"r1": false}}
			case "provider moved":
				configured = "r2"
			case "no region":
				binding["region"] = ""
			}
			if restoreLocation(r, p, es, p.ServiceRegion(es.ID), configured) != tc.want {
				t.Fatal("unexpected location result")
			}
		})
	}
}

func TestPostgresRestoreRow(t *testing.T) {
	for _, fault := range []string{"valid", "missing ID", "missing region", "other region", "other service", "other project", "other kind", "self", "missing data", "wrong ID", "other engine", "version missing", "other major", "wrong backup type", "disabled", "duplicate first", "duplicate last", "unknown creation time type"} {
		t.Run(fault, func(t *testing.T) {
			const source = "pc-d-deadbeef"
			spec := dbaas.DatabaseSpec{ProjectID: "p1", Engine: dbaas.EnginePostgreSQL, Version: "17", ID: "pc-d-00000002", RestoreFrom: &dbaas.RestoreSource{SourceID: source}}
			db := map[string]any{"id": source, "engine": "postgresql", "version": "17", "backup": map[string]any{"enabled": true, "policy": "platform-postgresql-v1"}}
			row := cloud.CloudResource{ID: "row", Type: cloud.TypeDatabaseCluster, ExternalID: source, ProjectID: "p1", ServiceID: "svc", Region: "r1", Data: map[string]any{"database": db}}
			other := row
			other.ExternalID = "pc-d-01234567"
			other.ServiceID = "elsewhere"
			switch fault {
			case "missing ID":
				row.ID = ""
			case "missing region":
				row.Region = ""
			case "other region":
				row.Region = "r2"
			case "other service":
				row.ServiceID = "two"
			case "other project":
				row.ProjectID = "p2"
			case "other kind":
				row.Type = cloud.TypeServer
			case "self":
				spec.ID = source
			case "missing data":
				row.Data = nil
			case "wrong ID":
				db["id"] = other.ExternalID
			case "other engine":
				db["engine"] = "ferretdb"
			case "version missing":
				delete(db, "version")
			case "other major":
				db["version"] = "18"
			case "wrong backup type":
				db["backup"] = true
			case "disabled":
				db["backup"] = map[string]any{"enabled": false}
			case "duplicate first":
				other.ExternalID = source
			case "duplicate last":
				other.ExternalID = source
				row, other = other, row
			case "unknown creation time type":
				db["created_at"] = true
			}
			if ok := restoreRow([]cloud.CloudResource{other, row}, "svc", "r1", spec) != nil; ok != (fault == "valid") {
				t.Fatal("unexpected restore selection")
			}
		})
	}
}

// The cached row must match the engine and its catalog version for every engine, not only PostgreSQL.
func TestRestoreRowEngines(t *testing.T) {
	const source = "pc-d-deadbeef"
	for engine, version := range map[string]string{"ferretdb": "2.5", "mariadb": "11.8", "mysql": "8.4"} {
		for _, row := range []struct {
			engine, version string
			want            bool
		}{{engine, version, true}, {engine, "2.7", false}, {"postgresql", version, false}} {
			spec := dbaas.DatabaseSpec{ProjectID: "p1", Engine: engine, Version: version, ID: "pc-d-00000002", RestoreFrom: &dbaas.RestoreSource{SourceID: source}}
			rows := []cloud.CloudResource{{ID: "row", Type: cloud.TypeDatabaseCluster, ExternalID: source, ProjectID: "p1", ServiceID: "svc", Region: "r1",
				Data: map[string]any{"database": map[string]any{"id": source, "engine": row.engine, "version": row.version, "backup": map[string]any{"enabled": true}}}}}
			if got := restoreRow(rows, "svc", "r1", spec) != nil; got != row.want {
				t.Errorf("%s %s from %s %s: %t, want %t", engine, version, row.engine, row.version, got, row.want)
			}
		}
	}
}

func TestRestoreTargetInput(t *testing.T) {
	for _, in := range [][3]string{{"postgresql", "17", "targetTime"}, {"mariadb", "11.8", "targetTime"}, {"mariadb", "11.8", "backupName"}} {
		for _, raw := range []any{nil, true, float64(12), " ", []any{}, map[string]any{}} {
			data := map[string]any{"name": "restore", "engine": in[0], "version": in[1], "replicas": float64(1), "cpu": float64(1), "memoryGiB": float64(1), "storageGiB": float64(10), "restoreFrom": map[string]any{"sourceDatabaseId": "pc-d-00000001", in[2]: raw}}
			if _, err := dbaasSpecFromData("p1", data); err == nil || !strings.Contains(err.Error(), in[2]) {
				t.Errorf("%s: %s %#v was treated as the latest (%v)", in[0], in[2], raw, err)
			}
		}
	}
}
