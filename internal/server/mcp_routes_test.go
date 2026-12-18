package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/platform/account"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/adminapi"
	"github.com/mutex-solutions/proxcloud/internal/platform/affiliate"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/catalog"
	"github.com/mutex-solutions/proxcloud/internal/platform/feature"
	"github.com/mutex-solutions/proxcloud/internal/platform/job"
	"github.com/mutex-solutions/proxcloud/internal/platform/mcp"
	"github.com/mutex-solutions/proxcloud/internal/platform/order"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/platformconfig"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/projectinvite"
	"github.com/mutex-solutions/proxcloud/internal/platform/promotion"
	"github.com/mutex-solutions/proxcloud/internal/platform/sse"
	"github.com/mutex-solutions/proxcloud/internal/platform/sso"
	"github.com/mutex-solutions/proxcloud/pkg/auth"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// TestMCPToolRoutesExist checks every MCP tool's method and path against the real app router: a
// tool whose route was renamed or removed would otherwise only fail when an agent calls it. The
// handlers are zero values; only route registration runs.
func TestMCPToolRoutesExist(t *testing.T) {
	routes := appRoutes(t)
	// The matcher must be able to say no, or the loop below proves nothing.
	if routes.Match(chi.NewRouteContext(), "GET", "/api/v1/project/x1/no-such-route") ||
		routes.Match(chi.NewRouteContext(), "DELETE", "/api/v1/project/x1/service") {
		t.Fatal("router matched a route that does not exist")
	}
	placeholder := regexp.MustCompile(`\{[^}]+\}`)
	tools := mcp.ToolRoutes()
	if len(tools) < 179 {
		t.Fatalf("only %d tools listed", len(tools))
	}
	for _, tr := range tools {
		path, _, _ := strings.Cut(tr.Path, "?")
		path = placeholder.ReplaceAllString(path, "x1")
		if !routes.Match(chi.NewRouteContext(), tr.Method, path) {
			t.Errorf("%s: no route for %s %s", tr.Name, tr.Method, tr.Path)
		}
	}
}

// appRoutes is the real app router with zero-value handlers: only route registration runs.
func appRoutes(t *testing.T) chi.Routes {
	t.Helper()
	r := appRouter(&auth.Authenticator{}, mcp.New(slog.Default(), nil, "", "", ""))
	routes, ok := r.(chi.Routes)
	if !ok {
		t.Fatal("AppRouter is not a chi router")
	}
	return routes
}

// appRouter is AppRouter with every middleware it mounts and zero-value REST handlers.
func appRouter(authn *auth.Authenticator, mcpH *mcp.Handler) http.Handler {
	return AppRouter(slog.Default(), nil, authn, &account.Handler{}, &org.Handler{}, &org.RoleHandler{},
		&org.AuditHandler{}, &org.BillingHandler{}, &billing.ConfigHandler{}, &project.Handler{}, &platformconfig.Handler{},
		&feature.Handler{}, &promotion.Handler{}, &affiliate.Handler{}, &catalog.Handler{}, &order.Handler{},
		&projectinvite.Handler{}, &admin.Handler{}, &adminapi.Handler{}, &sse.Handler{}, &job.Handler{}, mcpH, &sso.Handler{})
}

// TestMCPAnswersAreNotHeldByAProxy sends the requests of a connect to the real app router on a real listener. Every
// answer of /mcp must tell a proxy not to buffer it, a request must answer with one application/json body, and the
// first event of a subscriptions/listen stream (protocol
// 2026-07-28) must reach the client while the handler still holds the stream open: the server sends nothing after
// it, so an event that waits in a buffer, a proxy's or a middleware's that hides http.Flusher, is an event the client
// waits its whole connect limit for (60 s measured behind nginx with buffering on and HTTP/1.0 to the API).
func TestMCPAnswersAreNotHeldByAProxy(t *testing.T) {
	adminPK, adminSK := "pk"+strings.Repeat("c", 32), "sk"+strings.Repeat("d", 40)
	hmacKeys := func(_ context.Context, id string) (string, bool) { return adminSK, id == adminPK }
	authn := auth.New(slog.Default())
	authn.SetHmacLookup(hmacKeys)
	router := appRouter(authn, mcp.New(slog.Default(), hmacKeys, "", "", "https://api.example.com"))
	listenReturned := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, r)
		if r.Header.Get("Mcp-Method") == "subscriptions/listen" {
			close(listenReturned)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	post := func(bearer, protocol, method, params string) *http.Response {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", protocol)
		req.Header.Set("Mcp-Method", method)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /mcp %s: %v", method, err)
		}
		t.Cleanup(func() { res.Body.Close() })
		if got := res.Header.Values("X-Accel-Buffering"); !slices.Equal(got, []string{"no"}) {
			t.Errorf("%s (%d): X-Accel-Buffering = %q, want one \"no\"", method, res.StatusCode, got)
		}
		if got := res.Header.Values("Cache-Control"); !slices.Equal(got, []string{"no-cache, no-transform"}) {
			t.Errorf("%s (%d): Cache-Control = %q, want one \"no-cache, no-transform\"", method, res.StatusCode, got)
		}
		return res
	}
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
		`"io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
	key := adminPK + "." + adminSK
	for _, c := range []struct {
		bearer, protocol, method, params string
		status                           int
	}{
		{"", "2025-06-18", "initialize", `{}`, 401}, // a refused request is an answer of the route too
		{key, "2025-06-18", "initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}`, 200},
		{key, "2025-06-18", "tools/list", `{}`, 200},
		{key, "2026-07-28", "tools/list", `{` + meta + `}`, 200},
	} {
		res := post(c.bearer, c.protocol, c.method, c.params)
		if res.StatusCode != c.status {
			t.Errorf("%s with protocol %s: status %d, want %d", c.method, c.protocol, res.StatusCode, c.status)
		}
		if c.status != 200 {
			continue
		}
		// A request answers with one JSON body, not an event stream an edge could hold back.
		var answer struct {
			ID     int
			Result json.RawMessage
		}
		if ct := res.Header.Get("Content-Type"); ct != "application/json" ||
			json.NewDecoder(res.Body).Decode(&answer) != nil || answer.ID != 1 || len(answer.Result) == 0 {
			t.Errorf("%s with protocol %s: content type %q, answer %+v, want one application/json answer to id 1",
				c.method, c.protocol, ct, answer)
		}
	}

	res := post(key, "2026-07-28", "subscriptions/listen", `{`+meta+`,"notifications":{"toolsListChanged":true}}`)
	if ct := res.Header.Get("Content-Type"); res.StatusCode != 200 || ct != "text/event-stream" {
		t.Fatalf("subscriptions/listen: status %d, content type %q", res.StatusCode, ct)
	}
	// The read ends with the request's 10 s when the event stays in a buffer on the server.
	event, err := bufio.NewReader(res.Body).ReadString('}')
	if err != nil || !strings.Contains(event, "notifications/subscriptions/acknowledged") {
		t.Fatalf("first event of the listen stream: %q, %v", event, err)
	}
	select {
	case <-listenReturned:
		t.Fatal("the listen stream ended after its first event: the test did not read from an open stream")
	default:
	}
	cancel() // the client goes away: the handler must return
	select {
	case <-listenReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("the listen handler did not return after the client left")
	}
}

// TestMCPToolListIsCompressedNotTheStream asks the real app router on a real listener for the tool list with and
// without gzip. A client that accepts gzip gets the same JSON in under a quarter of the bytes; one that does not, or
// refuses gzip with q=0, gets it as before. The subscriptions/listen stream is never compressed: its first event would
// wait in the compressor, and the client would wait out its connect limit.
func TestMCPToolListIsCompressedNotTheStream(t *testing.T) {
	adminPK, adminSK := "pk"+strings.Repeat("c", 32), "sk"+strings.Repeat("d", 40)
	hmacKeys := func(_ context.Context, id string) (string, bool) { return adminSK, id == adminPK }
	authn := auth.New(slog.Default())
	authn.SetHmacLookup(hmacKeys)
	srv := httptest.NewServer(appRouter(authn, mcp.New(slog.Default(), hmacKeys, "", "", "https://api.example.com")))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// An Accept-Encoding set by hand turns off the transport's own gzip handling: the body is read as it was sent.
	post := func(encoding, protocol, method, params string) *http.Response {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`
		req, _ := http.NewRequestWithContext(ctx, "POST", srv.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Accept-Encoding", encoding)
		req.Header.Set("Mcp-Protocol-Version", protocol)
		req.Header.Set("Mcp-Method", method)
		req.Header.Set("Authorization", "Bearer "+adminPK+"."+adminSK)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /mcp %s: %v", method, err)
		}
		t.Cleanup(func() { res.Body.Close() })
		if res.StatusCode != 200 || !slices.Contains(res.Header.Values("Vary"), "Accept-Encoding") {
			t.Errorf("%s with %q: status %d, Vary %q", method, encoding, res.StatusCode, res.Header.Values("Vary"))
		}
		return res
	}
	read := func(r io.Reader) []byte {
		t.Helper()
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	const meta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28",` +
		`"io.modelcontextprotocol/clientInfo":{"name":"t","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}`
	for _, c := range []struct{ protocol, params string }{{"2025-06-18", `{}`}, {"2026-07-28", `{` + meta + `}`}} {
		plain := post("identity", c.protocol, "tools/list", c.params)
		want := read(plain.Body)
		var answer struct {
			Result struct{ Tools []json.RawMessage }
		}
		if err := json.Unmarshal(want, &answer); err != nil || len(answer.Result.Tools) < 100 ||
			plain.Header.Get("Content-Encoding") != "" {
			t.Fatalf("%s without gzip: Content-Encoding %q, %d tools, %v", c.protocol, plain.Header.Get("Content-Encoding"),
				len(answer.Result.Tools), err)
		}
		for _, enc := range []string{"gzip;q=0, identity", "gzip;Q=0"} {
			refused := post(enc, c.protocol, "tools/list", c.params)
			if ce := refused.Header.Get("Content-Encoding"); ce != "" || !bytes.Equal(read(refused.Body), want) {
				t.Errorf("%s with %q: Content-Encoding %q or another body", c.protocol, enc, ce)
			}
		}

		res := post("br, gzip", c.protocol, "tools/list", c.params)
		if ce, ct := res.Header.Get("Content-Encoding"), res.Header.Get("Content-Type"); ce != "gzip" || ct != "application/json" {
			t.Errorf("%s with gzip: Content-Encoding %q, Content-Type %q, want gzip, application/json", c.protocol, ce, ct)
			continue
		}
		zipped := read(res.Body)
		zr, err := gzip.NewReader(bytes.NewReader(zipped))
		if err != nil {
			t.Fatalf("%s: %v", c.protocol, err)
		}
		if got := read(zr); !bytes.Equal(got, want) {
			t.Errorf("%s: the gzip body is not the plain answer (%d bytes, want %d)", c.protocol, len(got), len(want))
		}
		if len(zipped)*4 > len(want) {
			t.Errorf("%s: %d bytes compressed of %d", c.protocol, len(zipped), len(want))
		}
		t.Logf("%s tools/list: %d tools, %d bytes, %d with gzip", c.protocol, len(answer.Result.Tools), len(want), len(zipped))
	}

	res := post("gzip", "2026-07-28", "subscriptions/listen", `{`+meta+`,"notifications":{"toolsListChanged":true}}`)
	if ct, ce := res.Header.Get("Content-Type"), res.Header.Get("Content-Encoding"); ct != "text/event-stream" || ce != "" {
		t.Fatalf("subscriptions/listen with gzip: Content-Type %q, Content-Encoding %q", ct, ce)
	}
	// The read ends with the request's 10 s when the event waits in a compressor or a buffer.
	event, err := bufio.NewReader(res.Body).ReadString('}')
	if err != nil || !strings.Contains(event, "notifications/subscriptions/acknowledged") {
		t.Fatalf("first event of the listen stream: %q, %v", event, err)
	}
}

// TestMCPResourceMetadataInBothForms asks for the RFC 9728 document without a credential, through the gate: the form
// with the resource's path (/mcp) after the well-known name answers what the root form answers.
func TestMCPResourceMetadataInBothForms(t *testing.T) {
	router := appRouter(auth.New(slog.Default()), mcp.New(slog.Default(), nil, "https://auth.example.com/realms/main",
		"https://auth.example.com/realms/admin", "https://api.example.com"))
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	root, withPath := get("/.well-known/oauth-protected-resource"), get("/.well-known/oauth-protected-resource/mcp")
	if root.Code != 200 || !strings.Contains(root.Body.String(), `"resource":"https://api.example.com/mcp"`) {
		t.Fatalf("root form: %d %s", root.Code, root.Body)
	}
	if withPath.Code != 200 || withPath.Body.String() != root.Body.String() ||
		withPath.Header().Get("Content-Type") != root.Header().Get("Content-Type") {
		t.Errorf("path form: %d %q %s\nwant the root form's: %s", withPath.Code, withPath.Header().Get("Content-Type"),
			withPath.Body, root.Body)
	}
	// No other path under the name is opened by it: no route serves one, so it answers 404.
	if w := get("/.well-known/oauth-protected-resource/other"); w.Code != 404 {
		t.Errorf("another path under the well-known name: %d, want 404", w.Code)
	}
}

// TestMCPRefusedCredentialSaysWhy sends initialize through the real app router (Enforce, then the MCP gate) with
// credentials the server refuses. Each gets 401 with a reason in the error body and no resource_metadata pointer, so
// a client that sends a key and runs no sign-in of its own shows the reason, and none reaches a toolset. Only a
// request without a credential gets the RFC 9728 challenge.
func TestMCPRefusedCredentialSaysWhy(t *testing.T) {
	const mainIssuer = "https://auth.example.com/realms/main"
	readPK, fullPK, sk := "pk"+strings.Repeat("a", 32), "pk"+strings.Repeat("e", 32), "sk"+strings.Repeat("b", 40)
	adminPK, adminSK := "pk"+strings.Repeat("c", 32), "sk"+strings.Repeat("d", 40)
	hmacKeys := func(_ context.Context, id string) (string, bool) { return adminSK, id == adminPK }
	authn := auth.New(slog.Default())
	authn.SetRealms([]auth.Realm{{Name: "main", IssuerURI: mainIssuer}})
	authn.SetHmacLookup(hmacKeys)
	authn.SetClientKeyLookup(func(_ *http.Request, id string) (auth.ClientKey, bool) {
		key := auth.ClientKey{Sub: "user-1", SecretHash: auth.HashClientKeySecret(sk)}
		switch id {
		case readPK:
			key.Scope = auth.PATScopeRead
		case fullPK:
		default:
			return auth.ClientKey{}, false
		}
		return key, true
	})
	router := appRouter(authn, mcp.New(slog.Default(), hmacKeys, mainIssuer, "https://auth.example.com/realms/admin",
		"https://api.example.com"))
	send := func(header, value string) *httptest.ResponseRecorder {
		body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18",` +
			`"capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
		req := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if header != "" {
			req.Header.Set(header, value)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// The controls: the same personal access token with full scope, and the admin key, reach their toolsets.
	if w := send("Authorization", "Bearer "+fullPK+"."+sk); w.Code != 200 || !strings.Contains(w.Body.String(), `"proxcloud"`) {
		t.Fatalf("full-scope token: %d %s", w.Code, w.Body)
	}
	if w := send("Authorization", "Bearer "+adminPK+"."+adminSK); w.Code != 200 || !strings.Contains(w.Body.String(), "proxcloud-admin") {
		t.Fatalf("admin key: %d %s", w.Code, w.Body)
	}

	// The words each kind of reason must hold.
	key := []string{"key is not accepted", "another site", "read scope"}
	token := []string{"token is not accepted", "expired", "another site"}
	header := []string{"Authorization header", "Bearer"}
	mistyped := []string{"key is not accepted", "mistyped"}
	for _, c := range []struct {
		name, header, value string
		want                []string
	}{
		{"a read-scope token", "Authorization", "Bearer " + readPK + "." + sk, key},
		{"another site's key", "Authorization", "Bearer pk" + strings.Repeat("f", 32) + ".sk" + strings.Repeat("0", 40), key},
		{"a wrong secret of the admin key", "Authorization", "Bearer " + adminPK + "." + sk, key},
		{"a key with a character lost", "Authorization", "Bearer " + adminPK[:33] + "." + adminSK, mistyped},
		{"a key in upper-case hex", "Authorization", "Bearer pk" + strings.Repeat("C", 32) + "." + adminSK, mistyped},
		{"a token that does not verify", "Authorization", "Bearer eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.c2ln", token},
		{"the key in another header", "X-Api-Key", adminPK + "." + adminSK, header},
		{"the key without the Bearer scheme", "Authorization", "Token " + adminPK + "." + adminSK, header},
		{"a scheme the endpoint does not take", "Authorization", "Basic dXNlcjpwYXNz", header},
	} {
		checkRefused(t, c.name, send(c.header, c.value), c.want)
	}

	// A valid full-scope token is refused too while an organization's sign-in rules refuse it, and while the main
	// realm is not discovered yet (the first seconds after a restart). The key reason names both.
	authn.SetGuard(func(context.Context, *httpx.RequestContext) string { return sso.RefusedRequired })
	checkRefused(t, "a token the sign-in rules refuse", send("Authorization", "Bearer "+fullPK+"."+sk),
		[]string{"key is not accepted", "sign-in rules"})
	authn.SetGuard(nil)
	authn.SetRealms(nil)
	checkRefused(t, "a token before the realm is discovered", send("Authorization", "Bearer "+fullPK+"."+sk),
		[]string{"key is not accepted", "identity provider"})

	// No credential: the challenge MCP clients start the OAuth flow from, as before.
	w := send("", "")
	if w.Code != 401 || w.Header().Get("WWW-Authenticate") !=
		`Bearer resource_metadata="https://api.example.com/.well-known/oauth-protected-resource"` {
		t.Errorf("no credential: %d %q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
}

// checkRefused fails unless w is 401 with an error body whose reason holds every word of want, and exactly
// WWW-Authenticate: Bearer (no resource_metadata pointer).
func checkRefused(t *testing.T, name string, w *httptest.ResponseRecorder, want []string) {
	t.Helper()
	var answer struct {
		Errors struct {
			Code    int
			Message string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != 401 || answer.Errors.Code != 401 {
		t.Errorf("%s: %d %s, want 401 with an error body", name, w.Code, w.Body)
		return
	}
	if got := w.Header().Values("WWW-Authenticate"); !slices.Equal(got, []string{"Bearer"}) {
		t.Errorf("%s: WWW-Authenticate = %q, want one plain Bearer (no resource_metadata)", name, got)
	}
	for _, word := range want {
		if !strings.Contains(answer.Errors.Message, word) {
			t.Errorf("%s: reason %q does not say %q", name, answer.Errors.Message, word)
		}
	}
}

// TestWritesTheLimitDoesNotCount walks the real app router: of all its routes for a mutating method, the write limit
// leaves out the MCP endpoint and the resource list, and no other. The list is matched by the token gate's pattern
// (auth.ReadOnlyPost), so a route added there for a read-only token leaves the limit too: this test then fails
// until the route is named here, by somebody who looked at what it costs.
func TestWritesTheLimitDoesNotCount(t *testing.T) {
	placeholder := regexp.MustCompile(`\{[^}]+\}|\*`)
	var uncounted []string
	counted := 0
	err := chi.Walk(appRoutes(t), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		switch method {
		case "POST", "PUT", "PATCH", "DELETE":
			if countedWrite(httptest.NewRequest(method, placeholder.ReplaceAllString(route, "x1"), nil)) {
				counted++
			} else {
				uncounted = append(uncounted, method+" "+route)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(uncounted)
	want := []string{"DELETE /mcp", "DELETE /mcp/*", "PATCH /mcp", "PATCH /mcp/*",
		"POST /api/v1/project/{id}/resource", "POST /mcp", "POST /mcp/*", "PUT /mcp", "PUT /mcp/*"}
	if !slices.Equal(uncounted, want) {
		t.Errorf("mutating routes the write limit does not count:\n got %q\nwant %q", uncounted, want)
	}
	if counted < 300 {
		t.Errorf("only %d mutating routes walked: the walk proves too little", counted)
	}
}

// TestMCPToolCallsPassTheWriteLimit calls every tool of both toolsets twice through POST /mcp with a bucket of one
// token. The chain is the one AppRouter builds (the gate, then the write limiter, then the MCP endpoint with the
// router as its dispatch root); a stub stands for the REST handlers, which need a database. A tool that runs a
// mutating request must take the token of the principal the REST API would count, so its second call answers 429;
// a tool that reads must never be limited. The MCP call itself takes no token, or nothing here would pass twice.
// A tool that tools/list marks read-only and that runs a POST other than the resource list is counted like a write:
// countedReads names them, and docs/configuration.md (the write rate) names the same tools.
func TestMCPToolCallsPassTheWriteLimit(t *testing.T) {
	const mainIssuer, adminIssuer = "https://auth.example.com/realms/main", "https://auth.example.com/realms/admin"
	userPK, userSK := "pk"+strings.Repeat("a", 32), "sk"+strings.Repeat("b", 40)   // a customer's personal access token
	adminPK, adminSK := "pk"+strings.Repeat("c", 32), "sk"+strings.Repeat("d", 40) // an operator's admin key
	hmacKeys := func(_ context.Context, id string) (string, bool) { return adminSK, id == adminPK }
	authn := auth.New(slog.Default())
	authn.SetRealms([]auth.Realm{{Name: "main", IssuerURI: mainIssuer}})
	authn.SetHmacLookup(hmacKeys)
	authn.SetClientKeyLookup(func(_ *http.Request, id string) (auth.ClientKey, bool) {
		return auth.ClientKey{Sub: "user-1", SecretHash: auth.HashClientKeySecret(userSK)}, id == userPK
	})
	mcpH := mcp.New(slog.Default(), hmacKeys, mainIssuer, adminIssuer, "https://api.example.com")

	now := time.Unix(1764554400, 0)
	l := newWriteLimiter(60, 1) // one a second, one at once
	l.now = func() time.Time { return now }
	type hit struct{ method, path, principal string }
	var mu sync.Mutex
	var reached []hit // the REST requests that got past the gate and the limiter
	r := chi.NewRouter()
	r.Use(authn.Enforce)
	r.Use(writeRateLimit(l))
	r.HandleFunc("/*", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reached = append(reached, hit{r.Method, r.URL.Path, principalKey(r)})
	})
	mcpH.Routes(r)
	mcpH.SetRoot(r)

	// rpc sends one JSON-RPC request to /mcp and decodes the result out of its application/json answer.
	rpc := func(t *testing.T, bearer, method string, params, result any) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var msg struct{ Result json.RawMessage }
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" ||
			json.Unmarshal(w.Body.Bytes(), &msg) != nil || json.Unmarshal(msg.Result, result) != nil {
			t.Fatalf("POST /mcp %s: %d %s", method, w.Code, w.Body)
		}
	}
	listRoute := regexp.MustCompile(`^/api/v1/project/[^/]+/resource$`)
	sample := map[string]any{"string": "x1", "integer": 1, "boolean": true, "object": map[string]any{}, "array": []any{}}
	total := 0
	for _, c := range []struct{ name, bearer, principal, countedReads string }{
		{"a customer's token", userPK + "." + userSK, "u:" + mainIssuer + "|user-1", "get_database_connection get_kubeconfig get_sandbox_access " +
			"get_sandbox_logs get_server_protection list_backups list_dns_records list_flavors list_public_images list_server_snapshots"},
		{"an admin key", adminPK + "." + adminSK, "k:" + adminPK,
			"get_sandbox_release_gates test_metrics_config test_object_store test_proxmox_connection"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var list struct {
				Tools []struct {
					Name        string
					Annotations struct{ ReadOnlyHint bool }
					InputSchema struct {
						Required   []string
						Properties map[string]struct {
							Type string
							Enum []any
						}
					}
				}
			}
			rpc(t, c.bearer, "tools/list", map[string]any{}, &list)
			total += len(list.Tools)
			reads, writes := 0, 0
			var countedReads []string
			for _, tool := range list.Tools {
				args := map[string]any{}
				for _, name := range tool.InputSchema.Required {
					p := tool.InputSchema.Properties[name]
					if args[name] = sample[p.Type]; len(p.Enum) > 0 {
						args[name] = p.Enum[0]
					}
					if tool.Name == "create_bucket" && name == "bucketName" {
						args[name] = "test-bucket" // The two-character string sample is not a valid bucket name.
					}
					if tool.Name == "create_s3_key" && name == "name" {
						args[name] = "test-key" // The two-character string sample is not a valid S3 key name.
					}
				}
				call := func() string {
					var res struct{ Content []struct{ Text string } }
					rpc(t, c.bearer, "tools/call", map[string]any{"name": tool.Name, "arguments": args}, &res)
					if len(res.Content) != 1 {
						t.Fatalf("%s: %d content items", tool.Name, len(res.Content))
					}
					return res.Content[0].Text
				}
				now = now.Add(time.Minute) // a full bucket again: one token
				reached = nil
				first := call()
				if len(reached) != 1 || reached[0].principal != c.principal {
					t.Errorf("%s: the first call did not reach the API once as %s: %v, %s", tool.Name, c.principal, reached, first)
					continue
				}
				req := reached[0]
				second := call()
				if req.method == "GET" || req.method == "POST" && listRoute.MatchString(req.path) {
					if reads++; len(reached) != 2 {
						t.Errorf("%s (%s %s): a read was limited: %s", tool.Name, req.method, req.path, second)
					}
				} else if writes++; len(reached) != 1 || !strings.Contains(second, "HTTP 429") || !strings.Contains(second, "try again in 1 s") {
					t.Errorf("%s (%s %s): a second write got past the limit: %v, %s", tool.Name, req.method, req.path, reached, second)
				} else if tool.Annotations.ReadOnlyHint {
					countedReads = append(countedReads, tool.Name)
				}
			}
			slices.Sort(countedReads)
			if got := strings.Join(countedReads, " "); got != c.countedReads {
				t.Errorf("read-only tools that take a request of the bucket:\n got %s\nwant %s", got, c.countedReads)
			}
			if reads < 20 || writes < 20 {
				t.Errorf("%d tools that read and %d that write: the loop proves too little", reads, writes)
			}
		})
	}
	if want := len(mcp.ToolRoutes()); total != want {
		t.Errorf("%d tools called, %d registered", total, want)
	}
}
