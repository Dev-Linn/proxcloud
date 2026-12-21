//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/mcp"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Exercise MCP through real project routes and isolated PostgreSQL. No object
// storage client or provider endpoint exists in this fixture.
func bucketMCPFixture(t *testing.T) (*pgdoc.DB, http.Handler) {
	t.Helper()
	db := freshPG(t)
	const subject = "fixture-owner"
	const issuer = "https://id.example.test/realms/clients"
	mustInsert(t, db, "users", pgdoc.M{"sub": subject, "email": "owner@example.test"})
	mustInsert(t, db, "organization", pgdoc.M{"_id": "org1", "name": "Lab"})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": "org1", "sub": subject, "roles": []string{"OWNER"}})
	mustInsert(t, db, "users", pgdoc.M{"sub": "fixture-limited", "email": "limited@example.test"})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": "org1", "sub": "fixture-limited", "roles": []string{"BILLING"}})
	for _, pid := range []string{"p1", "p2"} {
		mustInsert(t, db, "project", pgdoc.M{"_id": pid, "status": project.StatusEnabled, "organizationId": "org1",
			"memberships": []pgdoc.M{{"sub": subject, "role": project.RoleOwner}, {"sub": "fixture-limited", "role": project.RoleMember}},
			"services":    []pgdoc.M{{"serviceId": "s3", "provider": "ceph-s3"}}})
	}
	for i := 1; i <= 51; i++ {
		id := fmt.Sprintf("bucket-%02d", i)
		mustInsert(t, db, "cloudResource", pgdoc.M{"_id": id, "projectId": "p1", "type": cloud.TypeBucket, "serviceId": "s3", "externalId": id, "data": pgdoc.M{"bucketName": id}})
	}
	mustInsert(t, db, "cloudResource", pgdoc.M{"_id": "other-store", "projectId": "p2", "type": cloud.TypeBucket})
	mustInsert(t, db, "cloudResource", pgdoc.M{"_id": "server", "projectId": "p1", "type": cloud.TypeServer})
	orgs, bills, users := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db)
	projects := project.NewService(project.NewRepo(db), orgs, bills, users, nil)
	services := externalservice.NewService(externalservice.NewRepo(db), nil)
	handler := project.NewHandler(projects, project.NewPolicy(org.NewPolicy(orgs)), org.NewService(orgs, bills, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), bills, cloud.NewRepo(db), services, nil, nil, "")
	router := chi.NewRouter()
	router.Route("/api/v1", handler.Routes)
	agent := mcp.New(slog.Default(), nil, issuer, "https://id.example.test/realms/master", "https://api.example.test")
	agent.SetRoot(router)
	agent.Routes(router)
	return db, router
}

func callBucketMCP(t *testing.T, router http.Handler, subject, tool string, args map[string]any, wantError bool) string {
	t.Helper()
	msg, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(msg))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Authorization", "Bearer fixture")
	request = request.WithContext(httpx.WithRC(request.Context(), &httpx.RequestContext{Sub: subject, Issuer: "https://id.example.test/realms/clients"}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, request)
	var response struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.Result.IsError != wantError || len(response.Result.Content) != 1 {
		t.Fatalf("%s: unexpected MCP envelope (HTTP %d, tool error=%t, content items=%d)", tool, w.Code, response.Result.IsError, len(response.Result.Content))
	}
	return response.Result.Content[0].Text
}

// The customer has two projects. Only the requested project's cached BUCKET
// rows should fill the pages, including the row immediately after the cursor.
func TestMCPBucketInventoryPages(t *testing.T) {
	_, router := bucketMCPFixture(t)
	args := map[string]any{"id": "p1"}
	for page, wantCount := range []int{50, 1} {
		text := callBucketMCP(t, router, "fixture-owner", "list_buckets", args, false)
		var rows struct {
			Data   []cloud.CloudResource `json:"data"`
			Paging struct {
				Next string `json:"nextMarker"`
			} `json:"paging"`
		}
		if err := json.Unmarshal([]byte(text), &rows); err != nil || len(rows.Data) != wantCount {
			t.Fatalf("page %d: %v rows=%d", page, err, len(rows.Data))
		}
		for i, row := range rows.Data {
			if row.ProjectID != "p1" || row.Type != cloud.TypeBucket || row.ID != fmt.Sprintf("bucket-%02d", 51-page*50-i) {
				t.Fatalf("page %d, row %d: %s", page, i, row.ID)
			}
		}
		if page == 0 {
			if rows.Paging.Next == "" {
				t.Fatal("missing cursor")
			}
			args["after"] = rows.Paging.Next
		} else if rows.Paging.Next != "" {
			t.Fatal("extra cursor on last page")
		}
	}
}

func TestMCPBucketWriteRefusals(t *testing.T) {
	db, router := bucketMCPFixture(t)
	for _, tc := range []struct {
		name, sub, tool string
		args            map[string]any
		want            string
	}{
		{"create without manage", "fixture-limited", "create_bucket", map[string]any{"id": "p1", "serviceId": "s3", "bucketName": "example"}, "HTTP 403:"},
		{"delete without manage", "fixture-limited", "delete_bucket", map[string]any{"id": "p1", "resourceId": "bucket-01"}, "HTTP 403:"},
		{"unattached service", "fixture-owner", "create_bucket", map[string]any{"id": "p1", "serviceId": "unattached", "bucketName": "example"}, "HTTP 400:"},
		{"wrong kind", "fixture-owner", "delete_bucket", map[string]any{"id": "p1", "resourceId": "server"}, "HTTP 409:"},
		{"other project", "fixture-owner", "delete_bucket", map[string]any{"id": "p1", "resourceId": "other-store"}, "HTTP 404:"},
		{"no force", "fixture-owner", "delete_bucket", map[string]any{"id": "p1", "resourceId": "bucket-01", "force": true}, "unknown argument"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := callBucketMCP(t, router, tc.sub, tc.tool, tc.args, true); !strings.HasPrefix(got, tc.want) {
				t.Fatalf("want %q, got %q", tc.want, got)
			}
		})
	}
	for _, id := range []string{"bucket-01", "server", "other-store"} {
		if row, err := cloud.NewRepo(db).FindByID(t.Context(), id); err != nil || row == nil {
			t.Fatalf("refused operation lost %s: %v", id, err)
		}
	}
	// The unattached store is refused after authorization. Wait for its async
	// failure event before the fixture's PostgreSQL pool closes.
	events := auditRows(t, db, audit.Filter{ProjectID: "p1", ResourceType: cloud.TypeBucket, Action: "CLOUD_RESOURCE_CREATE"}, 1)
	if events[0].Outcome != audit.OutcomeFailure || events[0].ResourceDisplayName != "example" {
		t.Fatal("expected a failed create audit for the requested bucket")
	}
}
