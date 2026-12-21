package templateupdates_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

func TestPGPublishAllHTTPPreviewAcknowledgement(t *testing.T) {
	svc, pkg := templateupdates.PreviewPublishHTTPFixture(t)
	providers := svc.DB.C("externalService")
	if err := providers.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	serviceID, err := providers.InsertOne(t.Context(), externalservice.ExternalService{
		Type: externalservice.TypeCloud, Config: map[string]any{"provider": "proxmox"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// An empty cluster isolates the HTTP-to-service gate. The catalog test
	// separately checks publication on a ready node and counts its tag writes.
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api2/json/nodes", "GET /api2/json/storage",
			"GET /api2/json/cluster/resources?type=storage", "GET /api2/json/cluster/resources?type=vm",
			"GET /api2/json/cluster/resources?type=node":
			fmt.Fprint(w, `{"data":[]}`)
		default:
			t.Errorf("unexpected provider request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(peer.Close)
	client, err := pve.New(pve.Config{APIURL: peer.URL, TokenID: "fixture", Secret: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	es := externalservice.NewService(externalservice.NewRepo(svc.DB), nil)
	h := admin.NewHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, es, "", "", "")
	h.SetProxmox(func(*externalservice.ExternalService) (*pve.Service, error) { return &pve.Service{C: client}, nil })
	h.SetTemplateUpdates(svc)
	router := chi.NewRouter()
	h.Routes(router)

	digest := "sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, acknowledgement string
		status                int
		code                  string
	}{
		{name: "omitted", status: http.StatusConflict, code: `"code":"preview_not_acknowledged"`},
		{name: "acknowledged", acknowledgement: `,"acknowledgePreview":true`, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"serviceId":%q,"package":%q,"digest":%q,"confirmDigest":%q%s}`, serviceID, pkg, digest, digest, tc.acknowledgement)
			r := httptest.NewRequest(http.MethodPost, "/admin/template-updates/publish-all", strings.NewReader(body))
			r = r.WithContext(httpx.WithRC(t.Context(), &httpx.RequestContext{SigV4KeyID: "fixture"}))
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != tc.status || (tc.code != "" && !strings.Contains(w.Body.String(), tc.code)) {
				t.Fatalf("publish-all: want status %d and code %q, got %d %s", tc.status, tc.code, w.Code, w.Body)
			}
		})
	}
}
