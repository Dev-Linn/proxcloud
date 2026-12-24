//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/cephcred"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/mcp"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// s3KeyMCPFixture is the real project handler with a ceph-s3 store behind a fake RGW Admin API, mounted with the
// real MCP endpoint. The project owner may create keys; fixture-limited is a member without API access.
type rgwCalls struct {
	mu   sync.Mutex
	uids []string
}

func (c *rgwCalls) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.uids
	c.uids = nil
	return out
}

func s3KeyMCPFixture(t *testing.T) (*pgdoc.DB, http.Handler, *rgwCalls) {
	t.Helper()
	ctx := t.Context()
	db := freshPG(t)
	enc := textcrypt.New("test-key")
	rgwSaw := &rgwCalls{}
	rgw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method != http.MethodPut && r.Method != http.MethodDelete) || r.URL.Path != "/admin/user" {
			http.Error(w, `{"Code":"MethodNotAllowed"}`, http.StatusMethodNotAllowed)
			return
		}
		uid := r.URL.Query().Get("uid")
		rgwSaw.mu.Lock()
		rgwSaw.uids = append(rgwSaw.uids, uid)
		rgwSaw.mu.Unlock()
		if uid == "pc-p1-backup-app" {
			fmt.Fprintf(w, `{"user_id":%q,"keys":[{"user":%q,"access_key":"AKNEW","secret_key":"SKNEW"}]}`, uid, uid)
			return
		}
		http.Error(w, `{"Code":"InvalidArgument"}`, http.StatusBadRequest)
	}))
	t.Cleanup(rgw.Close)

	const subject = "fixture-owner"
	const issuer = "https://id.example.test/realms/clients"
	mustInsert(t, db, "users", pgdoc.M{"sub": subject, "email": "owner@example.test"})
	mustInsert(t, db, "organization", pgdoc.M{"_id": "org1", "name": "Lab"})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": "org1", "sub": subject, "roles": []string{"OWNER"}})
	mustInsert(t, db, "users", pgdoc.M{"sub": "fixture-limited", "email": "limited@example.test"})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": "org1", "sub": "fixture-limited", "roles": []string{"BILLING"}})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "s3", "name": "s3", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "ceph-s3", "s3Endpoint": rgw.URL, "adminApiUrl": rgw.URL + "/admin", "region": "r1"},
		"secret": pgdoc.M{"adminAccessKey": enc.Encrypt("AKADMIN"), "adminSecretKey": enc.Encrypt("SKADMIN")}})
	mustInsert(t, db, "project", pgdoc.M{"_id": "p1", "name": "p1", "status": project.StatusEnabled, "organizationId": "org1",
		"memberships": []pgdoc.M{{"sub": subject, "role": project.RoleOwner}, {"sub": "fixture-limited", "role": project.RoleMember}},
		"services":    []pgdoc.M{{"serviceId": "s3", "provider": "ceph-s3", "region": "r1"}}})
	creds := cephcred.New(db, enc)
	if err := creds.Save(ctx, &cephcred.Credential{ProjectID: "p1", ServiceID: "s3", RGWUID: "pc-p1", AccessKey: "AKP", SecretKey: "SKP"}); err != nil {
		t.Fatal(err)
	}

	orgs, bills, users := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db)
	projects := project.NewService(project.NewRepo(db), orgs, bills, users, nil)
	services := externalservice.NewService(externalservice.NewRepo(db), enc)
	handler := project.NewHandler(projects, project.NewPolicy(org.NewPolicy(orgs)), org.NewService(orgs, bills, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), bills, cloud.NewRepo(db), services, nil, nil, "")
	handler.SetCephCreds(creds, cephcred.NewKeyRepo(db, enc))
	router := chi.NewRouter()
	router.Route("/api/v1", handler.Routes)
	agent := mcp.New(slog.Default(), nil, issuer, "https://id.example.test/realms/master", "https://api.example.test")
	agent.SetRoot(router)
	agent.Routes(router)
	return db, router, rgwSaw
}

// The fourth object-store MCP tool creates an additional S3 access key through the project's own route:
// project:cloud_resource:api_access is the gate (a member without it is refused), the name rules apply, the new
// key of the RGW user is returned once with its secret, the stored document keeps the secret encrypted and the
// create is audited. list_s3_keys finds the key's id without its secret, and delete_s3_key deletes the key.
func TestMCPS3Keys(t *testing.T) {
	ctx := t.Context()
	db, router, rgwSaw := s3KeyMCPFixture(t)

	text := callBucketMCP(t, router, "fixture-owner", "create_s3_key", map[string]any{"id": "p1", "name": "backup-app"}, false)
	var res struct {
		Data struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			RGWUID    string `json:"rgwUid"`
			AccessKey string `json:"accessKey"`
			SecretKey string `json:"secretKey"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(text), &res); err != nil || res.Data.ID != "p1_s3_backup-app" || res.Data.Name != "backup-app" ||
		res.Data.RGWUID != "pc-p1-backup-app" || res.Data.AccessKey != "AKNEW" || res.Data.SecretKey != "SKNEW" {
		t.Fatal("create_s3_key did not return the expected key metadata and fixture secret")
	}
	if seen := rgwSaw.take(); len(seen) != 1 || seen[0] != "pc-p1-backup-app" {
		t.Fatalf("RGW users asked for = %v, want the project-prefixed child uid once", seen)
	}
	// The stored key keeps the secret encrypted at rest.
	keys, err := cephcred.NewKeyRepo(db, textcrypt.New("test-key")).List(ctx, "p1", "s3")
	if err != nil || len(keys) != 1 || keys[0].SecretKey != "SKNEW" || keys[0].AccessKey != "AKNEW" {
		t.Fatal("stored key did not round-trip through the encrypted repository")
	}
	var raw pgdoc.M
	if found, err := db.C("cephS3Key").Get(ctx, "p1_s3_backup-app", &raw); err != nil || !found {
		t.Fatalf("raw key document: found=%v err=%v", found, err)
	}
	if rawSecret, _ := raw["secretKey"].(string); rawSecret == "" || rawSecret == "SKNEW" {
		t.Error("the stored secret key is not encrypted at rest")
	}
	// The create is audited (project-scoped CLOUD_RESOURCE_CREATE, like the console's create).
	auditRows(t, db, audit.Filter{ProjectID: "p1", Action: "CLOUD_RESOURCE_CREATE"}, 1)

	// list_s3_keys finds the id and never the secret, which the console's own read of the same route still has.
	list := callBucketMCP(t, router, "fixture-owner", "list_s3_keys", map[string]any{"id": "p1"}, false)
	if !strings.Contains(list, `"id":"p1_s3_backup-app"`) || !strings.Contains(list, "AKNEW") || strings.Contains(list, "SKNEW") || strings.Contains(list, "secretKey") {
		t.Fatalf("list_s3_keys = %s, want the key's id and access key without its secret", list)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/project/p1/s3-keys", nil)
	req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "fixture-owner", Issuer: "https://id.example.test/realms/clients"}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"secretKey":"SKNEW"`) {
		t.Fatalf("the console's list: %d", w.Code)
	}

	// A member without project:cloud_resource:api_access is refused by the route, and nothing reaches RGW.
	if got := callBucketMCP(t, router, "fixture-limited", "create_s3_key", map[string]any{"id": "p1", "name": "backup-app"}, true); !strings.HasPrefix(got, "HTTP 403:") {
		t.Fatal("member without API access did not receive HTTP 403")
	}
	if seen := rgwSaw.take(); len(seen) != 0 {
		t.Fatalf("a refused create reached RGW: %v", seen)
	}
	// The delete takes the id the list gave, for a member with API access, and only a key of this project.
	key := map[string]any{"id": "p1", "keyId": "p1_s3_backup-app"}
	for _, c := range []struct {
		who, want string
		args      map[string]any
	}{
		{"fixture-limited", "HTTP 403:", key},
		{"fixture-owner", "HTTP 404:", map[string]any{"id": "p1", "keyId": "p2_s3_backup-app"}},
	} {
		if got := callBucketMCP(t, router, c.who, "delete_s3_key", c.args, true); !strings.HasPrefix(got, c.want) {
			t.Fatalf("delete_s3_key %v as %s = %s, want %s", c.args, c.who, got, c.want)
		}
	}
	if seen := rgwSaw.take(); len(seen) != 0 {
		t.Fatalf("a refused delete reached RGW: %v", seen)
	}
	callBucketMCP(t, router, "fixture-owner", "delete_s3_key", key, false)
	if seen := rgwSaw.take(); len(seen) == 0 || seen[len(seen)-1] != "pc-p1-backup-app" {
		t.Fatalf("RGW users deleted = %v, want the key's", seen)
	}
	if list := callBucketMCP(t, router, "fixture-owner", "list_s3_keys", map[string]any{"id": "p1"}, false); strings.Contains(list, "backup-app") {
		t.Fatalf("after the delete: %s", list)
	}
	auditRows(t, db, audit.Filter{ProjectID: "p1", Action: "CLOUD_RESOURCE_DELETE"}, 1)

	// Invalid names are refused before the route; an undeclared argument is refused by name.
	for _, c := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"bad name", map[string]any{"id": "p1", "name": "Backup App"}, "valid S3 access key name"},
		{"missing name", map[string]any{"id": "p1"}, "missing required argument"},
		{"force", map[string]any{"id": "p1", "name": "backup-app", "force": true}, "unknown argument"},
		{"unattached service", map[string]any{"id": "p1", "name": "backup-app", "serviceId": "nope"}, "HTTP 400:"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := callBucketMCP(t, router, "fixture-owner", "create_s3_key", c.args, true); !strings.Contains(got, c.want) {
				t.Fatalf("key creation refusal did not contain %q", c.want)
			}
		})
	}
}

// dbaasNoStoreMCPFixture is a database service without a backup object store, behind the real MCP endpoint, with
// one managed PostgreSQL database seeded as the create leaves it.
func dbaasNoStoreMCPFixture(t *testing.T) (*pgdoc.DB, http.Handler) {
	t.Helper()
	db := freshPG(t)
	enc := textcrypt.New("test-key")
	const subject = "fixture-owner"
	const issuer = "https://id.example.test/realms/clients"
	mustInsert(t, db, "users", pgdoc.M{"sub": subject, "email": "owner@example.test"})
	mustInsert(t, db, "organization", pgdoc.M{"_id": "org1", "name": "Lab"})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": "org1", "sub": subject, "roles": []string{"OWNER"}})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "db", "name": "db", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "dbaas", "region": "r1", "argocd": pgdoc.M{"namespace": "argocd", "chartVersion": "0.1.0"},
			"database": pgdoc.M{"engines": pgdoc.M{"postgresql": pgdoc.M{"versions": []any{"18"}, "replicas": []any{1}}}}}})
	mustInsert(t, db, "project", pgdoc.M{"_id": "p1", "name": "p1", "status": project.StatusEnabled, "organizationId": "org1",
		"memberships": []pgdoc.M{{"sub": subject, "role": project.RoleOwner}},
		"services":    []pgdoc.M{{"serviceId": "db", "provider": "dbaas", "region": "r1"}}})

	kube := &dbKube{apps: map[string]map[string]any{}}
	const id = "pc-d-00000001"
	cfg := dbaas.Config{ArgoNamespace: "argocd", Engines: map[string]dbaas.EngineOffer{dbaas.EnginePostgreSQL: {Versions: []string{"18"}, Replicas: []int{1}}}}
	spec := dbaas.DatabaseSpec{ID: id, ProjectID: "p1", DisplayName: "orders", Engine: dbaas.EnginePostgreSQL, Version: "18",
		Replicas: 1, CPU: 1, MemoryGiB: 2, StorageGiB: 10}
	kube.apps[id] = dbaas.BuildApplication(cfg, spec, "db", "0.1.0", dbaas.BuildValues(cfg, spec))
	dbSeed(t, cloud.NewRepo(db), "db", "p1", id, longAgo, map[string]any{"name": "orders", "engine": dbaas.EnginePostgreSQL, "status": "READY",
		"endpoint": "", "parameters": map[string]any{}})

	orgs, bills, users := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db)
	projects := project.NewService(project.NewRepo(db), orgs, bills, users, nil)
	services := externalservice.NewService(externalservice.NewRepo(db), enc)
	handler := project.NewHandler(projects, project.NewPolicy(org.NewPolicy(orgs)), org.NewService(orgs, bills, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), bills, cloud.NewRepo(db), services, nil, nil, "r1")
	handler.SetDbaas(func(es *externalservice.ExternalService) (*dbaas.Service, error) {
		return dbaas.NewWithAPI(kube, es.DbaasConfig(), es.ID), nil
	})
	router := chi.NewRouter()
	router.Route("/api/v1", handler.Routes)
	agent := mcp.New(slog.Default(), nil, issuer, "https://id.example.test/realms/master", "https://api.example.test")
	agent.SetRoot(router)
	agent.Routes(router)
	return db, router
}

// Issue #661: on a database service without a backup object store, list_backups answers an empty list instead of
// an error, while create_backup keeps its 400. Verified through the MCP endpoint against the real routes (#670).
func TestMCPListBackupsWithoutStore(t *testing.T) {
	_, router := dbaasNoStoreMCPFixture(t)
	dbRow := dbRowID(t, router)
	got := callBucketMCP(t, router, "fixture-owner", "list_backups", map[string]any{"id": "p1", "resourceId": dbRow}, false)
	if !strings.Contains(got, `"result":[]`) {
		t.Fatalf("list_backups without a backup store = %s, want an empty list", got)
	}
	if got := callBucketMCP(t, router, "fixture-owner", "create_backup", map[string]any{"id": "p1", "resourceId": dbRow}, true); !strings.HasPrefix(got, "HTTP 400:") {
		t.Fatalf("create_backup without a backup store = %s, want HTTP 400", got)
	}
}

// dbRowID reads the seeded database resource id from the project's database list.
func dbRowID(t *testing.T, router http.Handler) string {
	t.Helper()
	msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "list_databases", "arguments": map[string]any{"id": "p1"}}})
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(string(msg)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer fixture")
	req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "fixture-owner", Issuer: "https://id.example.test/realms/clients"}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	var response struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || len(response.Result.Content) != 1 {
		t.Fatalf("list_databases: HTTP %d, %s", w.Code, w.Body.String())
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(response.Result.Content[0].Text), &list); err != nil || len(list.Data) != 1 || list.Data[0].ID == "" {
		t.Fatalf("list_databases answer = %s", response.Result.Content[0].Text)
	}
	return list.Data[0].ID
}
