package adminapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Routes must register without chi panics and every /admin-api/v1 path must match.
func TestRoutes_registerAndMatch(t *testing.T) {
	r := chi.NewRouter()
	(&Handler{}).Routes(r)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/users"}, {http.MethodPost, "/users"},
		{http.MethodGet, "/users/x"}, {http.MethodDelete, "/users/x"},
		{http.MethodGet, "/organizations"}, {http.MethodPost, "/organizations"},
		{http.MethodGet, "/organizations/x"}, {http.MethodPut, "/organizations/x"}, {http.MethodDelete, "/organizations/x"},
		{http.MethodGet, "/organizations/x/members"}, {http.MethodPost, "/organizations/x/members"},
		{http.MethodDelete, "/organizations/x/members/s"}, {http.MethodPut, "/organizations/x/members/s/role"},
		{http.MethodGet, "/billing_profiles"}, {http.MethodPost, "/billing_profiles"},
		{http.MethodGet, "/billing_profiles/x"}, {http.MethodPut, "/billing_profiles/x"},
		{http.MethodPost, "/billing_profiles/x/activate"},
		{http.MethodPost, "/billing_profiles/x/suspend"},
		{http.MethodPost, "/billing_profiles/x/resume"},
		{http.MethodGet, "/projects"}, {http.MethodPost, "/projects"},
		{http.MethodGet, "/projects/x"}, {http.MethodDelete, "/projects/x"}, {http.MethodPost, "/projects/x/provision"},
		{http.MethodGet, "/bills"}, {http.MethodGet, "/bills/x"},
		{http.MethodGet, "/account_credits"}, {http.MethodPost, "/account_credits"},
		{http.MethodGet, "/account_credits/x"}, {http.MethodDelete, "/account_credits/x"},
		{http.MethodGet, "/service_providers"}, {http.MethodGet, "/service_providers/x"},
	} {
		rctx := chi.NewRouteContext()
		if !r.Match(rctx, tc.method, tc.path) {
			t.Errorf("no route for %s %s", tc.method, tc.path)
		}
	}
}

// gate: SigV4 or the admin-api realm passes; anything else 403.
func TestGate(t *testing.T) {
	h := &Handler{apiIssuer: "https://auth/realms/master", apiClientID: "proxcloud-admin-api"}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	run := func(rc *httpx.RequestContext) int {
		req := httptest.NewRequest("GET", "/users", nil)
		if rc != nil {
			req = req.WithContext(httpx.WithRC(req.Context(), rc))
		}
		rec := httptest.NewRecorder()
		h.gate(next).ServeHTTP(rec, req)
		return rec.Code
	}
	if got := run(nil); got != 403 {
		t.Errorf("no rc: want 403, got %d", got)
	}
	if got := run(&httpx.RequestContext{SigV4KeyID: "pkX"}); got != 200 {
		t.Errorf("sigv4: want 200, got %d", got)
	}
	if got := run(&httpx.RequestContext{Issuer: "https://auth/realms/master", Azp: "proxcloud-admin-api"}); got != 200 {
		t.Errorf("admin-api bearer: want 200, got %d", got)
	}
	if got := run(&httpx.RequestContext{Issuer: "https://auth/realms/clients", Azp: "proxcloud-ui", Sub: "u1"}); got != 403 {
		t.Errorf("client bearer: want 403, got %d", got)
	}
	// A provider key is filtered out of hmacLookup (purpose != "admin-api"), so it never sets
	// SigV4KeyID — it resolves to an empty credential, which must be denied (finding [3]).
	if got := run(&httpx.RequestContext{}); got != 403 {
		t.Errorf("empty/non-admin credential (filtered provider key): want 403, got %d", got)
	}
}

// A path or method the Admin API does not serve answers in its own error shape, not in that of the router it is
// mounted on; a path beside the mount keeps that router's answer.
func TestUnknownRouteAnswersTheErrorEnvelope(t *testing.T) {
	r := signedMountedRouter()
	const notFound = `{"error":{"code":"NOT_FOUND","message":"Not Found"}}` + "\n"
	const notAllowed = `{"error":{"code":"METHOD_NOT_ALLOWED","message":"Method Not Allowed"}}` + "\n"
	for _, c := range []struct {
		method, path string
		status       int
		body, allow  string
	}{
		{"GET", "/admin-api/v1/no-such-resource", 404, notFound, ""},
		{"GET", "/admin-api/v1/users/", 404, notFound, ""},
		{"GET", "/admin-api/v1/users/x/y", 404, notFound, ""},
		{"GET", "/admin-api/v1", 404, notFound, ""},
		{"PATCH", "/admin-api/v1/users", 405, notAllowed, "GET, POST"},
		{"HEAD", "/admin-api/v1/users", 405, notAllowed, "GET, POST"},
		{"PATCH", "/admin-api/v1/organizations/x", 405, notAllowed, "GET, PUT, DELETE"},
		{"PUT", "/admin-api/v1/projects/x", 405, notAllowed, "GET, DELETE"},
		{"GET", "/admin-api/users", 404, `{"errors":{"code":404,"message":"not_found"}}` + "\n", ""},
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		allow := strings.Join(rec.Header().Values("Allow"), ", ")
		if rec.Code != c.status || rec.Body.String() != c.body || allow != c.allow {
			t.Errorf("%s %s: %d %q Allow %q, want %d %q Allow %q", c.method, c.path, rec.Code, rec.Body, allow, c.status, c.body, c.allow)
		}
	}
}

// signedMountedRouter mounts the Admin API as the app router does, under its handlers, for a signed caller.
func signedMountedRouter() chi.Router {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{SigV4KeyID: "pkX"})))
		})
	})
	r.NotFound(httpx.NotFoundHandler())
	r.MethodNotAllowed(httpx.MethodNotAllowedHandler())
	r.Route("/admin-api/v1", (&Handler{}).Routes)
	return r
}

// Every Admin API path answers a method it lacks with 405 and an Allow naming exactly the methods the route table has.
func TestMethodNotAllowedNamesTheRouteTablesMethods(t *testing.T) {
	r := signedMountedRouter()
	table := map[string][]string{}
	placeholder := regexp.MustCompile(`\{[^}]+\}`)
	_ = chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		p := placeholder.ReplaceAllString(route, "x1")
		table[p] = append(table[p], method)
		return nil
	})
	if len(table) < 20 {
		t.Fatalf("only %d paths", len(table))
	}
	all := []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE", "CONNECT", "QUERY"}
	for p, ms := range table {
		slices.Sort(ms)
		for _, m := range all {
			if slices.Contains(ms, m) {
				continue
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(m, p, nil))
			got := slices.Clone(rec.Header().Values("Allow"))
			slices.Sort(got)
			if rec.Code != 405 || !strings.Contains(rec.Body.String(), "METHOD_NOT_ALLOWED") || !slices.Equal(got, ms) {
				t.Errorf("%s %s: %d %q Allow %v, want 405 Allow %v", m, p, rec.Code, rec.Body, got, ms)
			}
		}
	}
}

// Envelopes are snake_case, null fields omitted: list carries next_marker only when a page
// overflows; error is {"error":{"code","message"}}.
func TestEnvelopesAndPaging(t *testing.T) {
	rec := httptest.NewRecorder()
	items, next := pageOut(listReq{Limit: 2}, []apiUser{{ID: "1"}, {ID: "2"}, {ID: "3"}}, func(u apiUser) string { return u.ID })
	writeList(rec, items, next)
	var lst struct {
		Data       []map[string]any `json:"data"`
		NextMarker string           `json:"next_marker"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &lst); err != nil {
		t.Fatal(err)
	}
	if len(lst.Data) != 2 || lst.NextMarker != "3" {
		t.Fatalf("page: %+v", lst)
	}
	// Under-full page → no next_marker key at all.
	rec2 := httptest.NewRecorder()
	items2, next2 := pageOut(listReq{Limit: 2}, []apiUser{{ID: "1"}}, func(u apiUser) string { return u.ID })
	writeList(rec2, items2, next2)
	if strings.Contains(rec2.Body.String(), "next_marker") {
		t.Fatalf("unexpected next_marker: %s", rec2.Body.String())
	}
	rec3 := httptest.NewRecorder()
	apiNotFound(rec3)
	if rec3.Code != 404 || rec3.Body.String() != `{"error":{"code":"NOT_FOUND","message":"Not Found"}}`+"\n" {
		t.Fatalf("error envelope: %d %s", rec3.Code, rec3.Body.String())
	}
}

// service_providers reports the real provider kind; only proxmox carries a proxmox block.
func TestMapServiceProvider(t *testing.T) {
	for kind, want := range map[string]string{"proxmox": "PROXMOX", "ceph-s3": "CEPH_S3", "kamaji": "KAMAJI", "dbaas": "DBAAS"} {
		es := &externalservice.ExternalService{ID: "s", Type: externalservice.TypeCloud, Config: map[string]any{"provider": kind}}
		got := mapServiceProvider(es).Configuration.Cloud
		if got.Provider != want {
			t.Errorf("%s: provider = %q, want %q", kind, got.Provider, want)
		}
		if (got.Proxmox != nil) != (kind == "proxmox") {
			t.Errorf("%s: proxmox block = %+v", kind, got.Proxmox)
		}
	}
	b, _ := json.Marshal(mapServiceProvider(&externalservice.ExternalService{Config: map[string]any{"provider": "proxmox", "poolPrefix": "t-"}}))
	if want := `{"configuration":{"cloud":{"provider":"PROXMOX","proxmox":{"pool_prefix":"t-"}}}}`; string(b) != want {
		t.Errorf("service provider JSON = %s, want %s", b, want)
	}
}

// provisioned_services carry provider/region/pool off the binding.
func TestMapProjectProvisionedServices(t *testing.T) {
	p := &project.Project{Services: []any{map[string]any{"serviceId": "svc-1", "provider": "proxmox", "region": "r1", "pool": "pc-p1"}}}
	got := provisionedServices(p)
	want := apiProvisionedService{ServiceID: "svc-1", Provider: "PROXMOX", Region: "r1", Pool: "pc-p1"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("provisioned_services = %+v, want [%+v]", got, want)
	}
	if b, _ := json.Marshal(got); string(b) != `[{"service_id":"svc-1","provider":"PROXMOX","region":"r1","pool":"pc-p1"}]` {
		t.Errorf("provisioned_services JSON = %s", b)
	}
}

// A partial provision answers 200, so what failed has to be in the answer.
func TestProvisionFailuresOnTheWire(t *testing.T) {
	at := time.Date(2026, 11, 7, 1, 2, 3, 0, time.UTC)
	got := provisionFailures(&project.Project{ProvisionFailures: map[string]project.ProvisionFailure{
		"b": {Message: "down", At: at}, "a": {Message: "refused", At: at},
	}})
	if len(got) != 2 || got[0].ServiceID != "a" || got[0].Message != "refused" || got[1].ServiceID != "b" || !got[1].At.Equal(at) {
		t.Fatalf("%+v", got)
	}
	if provisionFailures(&project.Project{}) != nil {
		t.Fatal("none must stay out of the answer")
	}
}
