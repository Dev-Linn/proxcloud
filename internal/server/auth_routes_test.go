package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/platform/mcp"
	"github.com/mutex-solutions/proxcloud/pkg/auth"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// TestNoCredentialProtectedRoutesAnd404 sends every route of the real app router without a credential: each one
// that is not public answers 401 with the bearer challenge, so none reaches its handler. A path no route serves
// answers 404 with the envelope, as it does with a credential, so a client probing for a discovery document is told
// it is not here instead of being asked to sign in.
func TestNoCredentialProtectedRoutesAnd404(t *testing.T) {
	h := appRouter(&auth.Authenticator{}, mcp.New(slog.Default(), nil, "", "", ""))
	send := func(method, target, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	challenged := func(w *httptest.ResponseRecorder) bool {
		return w.Code == http.StatusUnauthorized && w.Header().Get("WWW-Authenticate") == "Bearer" && w.Body.Len() == 0
	}

	placeholder := regexp.MustCompile(`\{[^}]+\}`)
	protected := 0
	err := chi.Walk(h.(chi.Routes), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		path := placeholder.ReplaceAllString(strings.ReplaceAll(route, "*", "x1"), "x1")
		if auth.IsPublic(path) || method == "CONNECT" {
			return nil
		}
		protected++
		if w := send(method, path, ""); !challenged(w) {
			t.Errorf("%s %s without a credential: %d %q, want 401 with the challenge", method, path, w.Code, w.Body)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if protected < 300 {
		t.Fatalf("only %d protected routes walked", protected)
	}

	// The registry's token service takes no session: its own refusal names the login it wants, before it reads anything
	// (this router's handlers have no database). A client that asks with a POST is sent to the GET.
	w := send("GET", "/api/v1/internal/registry/token?service=registry.example.org&scope=repository:p/app:pull", "")
	if w.Code != 401 || !strings.HasPrefix(w.Header().Get("WWW-Authenticate"), "Basic ") || !strings.Contains(w.Body.String(), `"UNAUTHORIZED"`) {
		t.Errorf("the registry's token service without a login: %d %v %s", w.Code, w.Header(), w.Body)
	}
	if w := send("POST", "/api/v1/internal/registry/token", ""); w.Code != 405 {
		t.Errorf("POST to the registry's token service: %d, want 405", w.Code)
	}
	if auth.IsPublic("/api/v1/internal/registry/tokens") || auth.IsPublic("/api/v1/internal/registry/token/x") {
		t.Error("more than the one route of the token service is open")
	}

	for _, c := range []struct {
		method, target, bearer string
		want                   int
	}{
		// paths no route serves: a discovering MCP client probes these
		{"GET", "/.well-known/oauth-authorization-server", "", 404},
		{"GET", "/.well-known/openid-configuration", "", 404},
		{"GET", "/.well-known/oauth-authorization-server/mcp", "", 404},
		{"POST", "/register", "", 404},
		{"GET", "/authorize", "", 404},
		{"GET", "/sse", "", 404},
		{"POST", "/messages", "", 404},
		{"GET", "/", "", 404},
		{"GET", "/api/v1/no-such-route", "", 404},
		{"GET", "/api/v1/project/x1/no-such-route", "", 404},
		{"GET", "/api/v1/no-such-route", "not-a-token", 404}, // a refused credential is no credential
		// a path a route serves under another method still asks for a credential; proxcloud-up.sh's probe is one
		{"DELETE", "/api/v1/project/x1/service", "", 401},
		{"GET", "/api/v1/user", "", 401},
		// chi routes on the escaped path: %2F stays inside the one segment, so this is a project route
		{"GET", "/api/v1/project/a%2Fb/service", "", 401},
		{"GET", "/api/v1/project/x1/service", "not-a-token", 401},
	} {
		w := send(c.method, c.target, c.bearer)
		switch {
		case c.want == 401 && !challenged(w):
			t.Errorf("%s %s: %d %q, want 401 with the challenge", c.method, c.target, w.Code, w.Body)
		case c.want == 404 && (w.Code != 404 || !strings.Contains(w.Body.String(), `"not_found"`)):
			t.Errorf("%s %s: %d %q, want the 404 envelope", c.method, c.target, w.Code, w.Body)
		}
	}
}

// TestAdminAPIUnknownRouteAnswersItsEnvelope sends paths and methods the Admin API does not serve to the real app
// router, with and without a signature. Each answers in the Admin API's error shape, in the same order as before: a
// path no route serves answers 404 with or without a signature, a path a route serves asks for one. Paths beside
// /admin-api/v1 keep the customer API's envelope.
func TestAdminAPIUnknownRouteAnswersItsEnvelope(t *testing.T) {
	pk, sk := "pk"+strings.Repeat("e", 32), "sk"+strings.Repeat("f", 40)
	authn := auth.New(slog.Default())
	authn.SetHmacLookup(func(_ context.Context, id string) (string, bool) { return sk, id == pk })
	h := appRouter(authn, mcp.New(slog.Default(), nil, "", "", ""))
	const (
		adminNotFound   = `{"error":{"code":"NOT_FOUND","message":"Not Found"}}` + "\n"
		adminNotAllowed = `{"error":{"code":"METHOD_NOT_ALLOWED","message":"Method Not Allowed"}}` + "\n"
		notFound        = `{"errors":{"code":404,"message":"not_found"}}` + "\n"
	)
	for _, c := range []struct {
		signed       bool
		method, path string
		status       int
		body, allow  string
	}{
		{false, "GET", "/admin-api/v1/no-such-resource", 404, adminNotFound, ""},
		{true, "GET", "/admin-api/v1/no-such-resource", 404, adminNotFound, ""},
		{false, "GET", "/admin-api/v1/users/x/y", 404, adminNotFound, ""},
		{true, "GET", "/admin-api/v1/users/x/y", 404, adminNotFound, ""},
		{true, "GET", "/admin-api/v1/users/", 404, adminNotFound, ""},
		{false, "PATCH", "/admin-api/v1/users", 401, "", ""},
		{true, "PATCH", "/admin-api/v1/users", 405, adminNotAllowed, "GET, POST"},
		{true, "HEAD", "/admin-api/v1/users", 405, adminNotAllowed, "GET, POST"},
		{false, "OPTIONS", "/admin-api/v1/users", 204, "", ""}, // the CORS preflight answers before any of this
		{false, "GET", "/admin-api/users", 404, notFound, ""},
		{true, "GET", "/admin-api/users", 404, notFound, ""},
		{false, "GET", "/api/v1/no-such-route", 404, notFound, ""},
	} {
		req := httptest.NewRequest(c.method, c.path, nil)
		if c.signed {
			auth.SignSigV4(req, pk, sk, nil, time.Now())
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		allow := strings.Join(w.Header().Values("Allow"), ", ")
		if w.Code != c.status || w.Body.String() != c.body || allow != c.allow || w.Header().Get(httpx.RequestIDHeader) == "" {
			t.Errorf("%s %s signed=%v: %d %q Allow %q request id %q, want %d %q Allow %q", c.method, c.path, c.signed,
				w.Code, w.Body, allow, w.Header().Get(httpx.RequestIDHeader), c.status, c.body, c.allow)
		}
	}
}
