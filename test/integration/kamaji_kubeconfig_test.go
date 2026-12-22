//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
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

type kubeconfigAPI struct {
	kamaji.K8sAPI
	tcp               map[string]any
	secret            map[string][]byte
	tcpErr, secretErr error
}

func (k *kubeconfigAPI) GetTenantControlPlane(context.Context, string, string) (map[string]any, error) {
	return k.tcp, k.tcpErr
}
func (k *kubeconfigAPI) ListTenantControlPlanes(context.Context, string, string) ([]map[string]any, error) {
	return nil, nil
}
func (k *kubeconfigAPI) GetSecretData(context.Context, string, string) (map[string][]byte, error) {
	return k.secret, k.secretErr
}
func (k *kubeconfigAPI) AnnotateSecret(context.Context, string, string, map[string]string) error {
	if k.secretErr != nil {
		return k.secretErr
	}
	if k.secret == nil {
		return &kamajik8s.APIError{Status: 404, Message: "secret not found"}
	}
	return nil
}

func TestKubeconfigWhileCreating(t *testing.T) {
	db := freshPG(t)
	rows := cloud.NewRepo(db)
	kube := &kubeconfigAPI{}
	orgs, bills, users := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db)
	es := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key"))
	h := project.NewHandler(project.NewService(project.NewRepo(db), orgs, bills, users, nil), project.NewPolicy(org.NewPolicy(orgs)),
		org.NewService(orgs, bills, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), bills, rows, es, nil, nil, "r1")
	h.SetKamaji(func(es *externalservice.ExternalService) (*kamaji.Service, error) {
		return kamaji.NewWithAPI(kube, es.KamajiConfig(), es.ID), nil
	})
	router := chi.NewRouter()
	router.Route("/api/v1", h.Routes)
	tools := mcp.New(slog.Default(), nil, "clients", "admin", "")
	tools.Routes(router)
	tools.SetRoot(router)
	mustInsert(t, db, "users", pgdoc.M{"sub": "owner", "email": "owner@example.org"})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "k8s", "type": externalservice.TypeCloud, "status": externalservice.StatusPublic,
		"config": pgdoc.M{"provider": "kamaji", "region": "r1"}})
	mustInsert(t, db, "project", pgdoc.M{"_id": "p1", "status": project.StatusEnabled,
		"memberships": []pgdoc.M{{"sub": "owner", "role": project.RoleOwner}},
		"services":    []pgdoc.M{{"serviceId": "k8s", "provider": "kamaji", "region": "r1"}}})
	mustInsert(t, db, "cloudResource", pgdoc.M{"_id": "row", "serviceId": "k8s", "projectId": "p1", "type": cloud.TypeKubernetesCluster, "externalId": "pc-c-a"})
	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Authorization", "Bearer fake.jwt.token")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r.WithContext(httpx.WithRC(r.Context(), &httpx.RequestContext{Sub: "owner", Issuer: "clients"})))
		return w
	}
	const path = "/api/v1/project/p1/cloud/row/action"
	const action = `{"action":"GET_KUBECONFIG"}`
	const rotate = `{"action":"ROTATE_KUBECONFIG"}`
	const message = "The control plane is still being created. Try again in a moment."
	errorLog := func(t *testing.T) *bytes.Buffer {
		var logs bytes.Buffer
		previous := slog.Default()
		t.Cleanup(func() { slog.SetDefault(previous) })
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
		return &logs
	}
	checkRetry := func(t *testing.T, stage string) {
		t.Helper()
		logs := errorLog(t)
		for _, body := range []string{action, rotate} {
			w := post(path, body)
			var env struct{ Errors struct{ Message string } }
			if json.Unmarshal(w.Body.Bytes(), &env) != nil || w.Code != 409 || env.Errors.Message != message || w.Header().Get("Retry-After") != "10" {
				t.Errorf("%s: %s REST %d %s, Retry-After %q; want 409 and 10", stage, body, w.Code, w.Body, w.Header().Get("Retry-After"))
			}
		}
		w := post("/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_kubeconfig","arguments":{"id":"p1","resourceId":"row"}}}`)
		var rpc struct {
			Result struct {
				IsError bool
				Content []struct{ Text string }
			}
		}
		if json.Unmarshal(w.Body.Bytes(), &rpc) != nil || !rpc.Result.IsError || len(rpc.Result.Content) != 1 ||
			!strings.HasPrefix(rpc.Result.Content[0].Text, "HTTP 409: ") || !strings.Contains(rpc.Result.Content[0].Text, message) {
			t.Errorf("%s: MCP %s, want HTTP 409 with retry message", stage, w.Body)
		}
		if logs.Len() != 0 {
			t.Errorf("%s: expected wait logged as error: %s", stage, logs)
		}
	}
	t.Run("unknown age", func(t *testing.T) { checkRetry(t, "missing control plane") })
	if _, err := db.C("cloudResource").SetByID(context.Background(), "row", pgdoc.M{"createdAt": time.Now().Add(-time.Minute)}, nil); err != nil {
		t.Fatal(err)
	}
	t.Run("new cluster", func(t *testing.T) { checkRetry(t, "missing control plane") })
	kube.tcp = map[string]any{"metadata": map[string]any{"name": "tcp-a"}}
	t.Run("new cluster awaiting secret", func(t *testing.T) { checkRetry(t, "missing secret") })
	kube.secret = map[string][]byte{"admin.conf": []byte("example-config")}
	w := post(path, action)
	var env struct {
		Data struct{ Result struct{ Kubeconfig string } }
	}
	if json.Unmarshal(w.Body.Bytes(), &env) != nil || w.Code != 200 || env.Data.Result.Kubeconfig != "example-config" {
		t.Fatalf("ready: %d %s, want 200 with kubeconfig", w.Code, w.Body)
	}
	// Kamaji can accept the annotation before the control plane is Ready and again while rotation is pending.
	for _, stage := range []string{"still provisioning", "rotation already requested"} {
		w := post(path, rotate)
		var env struct{ Data struct{ Result string } }
		if json.Unmarshal(w.Body.Bytes(), &env) != nil || w.Code != 200 || env.Data.Result != "ROTATING" || w.Header().Get("Retry-After") != "" {
			t.Errorf("%s: %d %s, want 200 ROTATING", stage, w.Code, w.Body)
		}
	}

	checkFailure := func(path string, status int, bodies ...string) {
		t.Helper()
		for _, body := range bodies {
			w := post(path, body)
			if w.Code != status || w.Header().Get("Retry-After") != "" {
				t.Errorf("%s %s: %d %s, Retry-After %q; want %d without retry", path, body, w.Code, w.Body, w.Header().Get("Retry-After"), status)
			}
		}
	}
	kube.secret = map[string][]byte{}
	checkFailure(path, 500, action)
	kube.secret, kube.secretErr = nil, &kamajik8s.APIError{Status: 403, Message: "forbidden"}
	checkFailure(path, 500, action, rotate)
	kube.secretErr = kamajik8s.ErrUnreachable
	checkFailure(path, 500, rotate)
	kube.tcp, kube.tcpErr, kube.secretErr = nil, kamajik8s.ErrUnreachable, nil
	checkFailure(path, 500, action, rotate)
	kube.tcpErr = nil

	for _, tc := range []struct {
		name    string
		cluster pgdoc.M
		age     time.Duration
	}{
		{"old row without progress", nil, 16 * time.Minute},
		{"old application on a new row", pgdoc.M{"created_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, time.Minute},
		{"ready control plane missing secret", pgdoc.M{"cp_status": "Ready", "endpoint": "192.0.2.1:6443"}, time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := errorLog(t)
			cause := "missing control plane"
			kube.tcp = nil
			if tc.cluster["cp_status"] == "Ready" {
				cause = "missing secret"
				kube.tcp = map[string]any{"metadata": map[string]any{"name": "tcp-a"}}
			}
			if _, err := db.C("cloudResource").SetByID(context.Background(), "row", pgdoc.M{
				"createdAt": time.Now().Add(-tc.age), "data": pgdoc.M{"cluster": tc.cluster}}, nil); err != nil {
				t.Fatal(err)
			}
			for _, body := range []string{action, rotate} {
				logs.Reset()
				w := post(path, body)
				if strings.Count(logs.String(), "\n") != 1 || !strings.Contains(logs.String(), "pc-c-a") || !strings.Contains(logs.String(), cause) {
					t.Errorf("%s: want one operator log with cluster and cause, got %s", body, logs)
				}
				if w.Code != 409 || w.Header().Get("Retry-After") != "" || !strings.Contains(w.Body.String(), "The kubeconfig is unavailable. Contact the operator.") {
					t.Errorf("%s: %d %s, Retry-After %q; want 409 without retry", body, w.Code, w.Body, w.Header().Get("Retry-After"))
				}
			}
		})
	}

	mustInsert(t, db, "project", pgdoc.M{"_id": "p2", "status": project.StatusEnabled, "memberships": []pgdoc.M{{"sub": "other", "role": project.RoleOwner}}})
	mustInsert(t, db, "cloudResource", pgdoc.M{"_id": "foreign", "serviceId": "k8s", "projectId": "p2", "type": cloud.TypeKubernetesCluster, "externalId": "pc-c-b"})
	checkFailure("/api/v1/project/missing/cloud/row/action", 404, action, rotate)
	checkFailure("/api/v1/project/p2/cloud/foreign/action", 404, action, rotate)
	checkFailure("/api/v1/project/p1/cloud/missing/action", 404, action, rotate)
	checkFailure("/api/v1/project/p1/cloud/foreign/action", 404, action, rotate)

	// Kubernetes objects can still exist after the portal archives the cluster.
	row, err := rows.FindByID(t.Context(), "row")
	if err != nil || row == nil {
		t.Fatalf("cluster before deletion: %v, %v", row, err)
	}
	if err := rows.DeleteAndArchive(t.Context(), row, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	kube.tcp = map[string]any{"metadata": map[string]any{"name": "tcp-a"}}
	kube.secret = map[string][]byte{"admin.conf": []byte("example-config")}
	checkFailure(path, 404, action, rotate)
}
