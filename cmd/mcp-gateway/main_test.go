package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestHungUpstreamEndsWithinTheBound: a remote server and a package server that never answer initialize (the package
// one also ignores its closed stdin) fail within connectAll's bound, each named, while the other server connects and
// its tools are served.
func TestHungUpstreamEndsWithinTheBound(t *testing.T) {
	up := mcp.NewServer(&mcp.Implementation{Name: "up"}, nil)
	mcp.AddTool(up, &mcp.Tool{Name: "echo"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	upSrv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return up }, nil))
	defer func() { upSrv.CloseClientConnections(); upSrv.Close() }()
	release := make(chan struct{})
	hung := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer func() { close(release); hung.CloseClientConnections(); hung.Close() }()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "silent-srv"), []byte("#!/bin/sh\necho $$ > \"$0.pid\"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The gateway stops it 5 s after the bound, in the background; the test ends before that, and the process holds
	// the test's stderr.
	defer func() {
		if b, err := os.ReadFile(filepath.Join(dir, "silent-srv.pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}()
	old := binPath
	binPath = dir
	defer func() { binPath = old }()

	gw := mcp.NewServer(&mcp.Implementation{Name: "gw"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	ups := []upstream{{prefix: "good", e: entry{URL: upSrv.URL}}, {prefix: "hung", e: entry{URL: hung.URL}},
		{prefix: "silent", e: entry{Cmd: []string{"silent-srv"}}}}
	start := time.Now()
	errc := make(chan error, 1)
	go func() { errc <- connectAll(ctx, gw, ups) }()
	var err error
	select {
	case err = <-errc:
	case <-time.After(10 * time.Second):
		t.Fatal("connectAll still waits on the silent servers 10 s after a 1 s bound")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("connectAll took %s with a 1 s bound", d)
	}
	if err == nil || !strings.Contains(err.Error(), "hung: ") || !strings.Contains(err.Error(), "silent: ") ||
		strings.Contains(err.Error(), "good: ") {
		t.Fatalf("error: %v", err)
	}

	ct, st := mcp.NewInMemoryTransports()
	ss, err := gw.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c"}, nil).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	lt, err := cs.ListTools(context.Background(), nil)
	if err != nil || len(lt.Tools) != 1 || lt.Tools[0].Name != "good-echo" {
		t.Fatalf("tools: %v %v", lt, err)
	}
}

// TestHungListingClosesSession: a server that answers initialize but not tools/list fails within the bound, and the
// gateway closes its session (DELETE) instead of keeping it for the sandbox's life.
func TestHungListingClosesSession(t *testing.T) {
	up := mcp.NewServer(&mcp.Implementation{Name: "up"}, nil)
	release := make(chan struct{})
	up.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				select {
				case <-ctx.Done():
				case <-release:
				}
			}
			return next(ctx, method, req)
		}
	})
	upH := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return up }, nil)
	deleted := make(chan struct{})
	var once sync.Once
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			once.Do(func() { close(deleted) })
		}
		upH.ServeHTTP(w, r)
	}))
	defer func() { close(release); upSrv.CloseClientConnections(); upSrv.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := connectAll(ctx, mcp.NewServer(&mcp.Implementation{Name: "gw"}, nil),
		[]upstream{{prefix: "halfr", e: entry{URL: upSrv.URL}}})
	if err == nil || !strings.Contains(err.Error(), "halfr: ") {
		t.Fatalf("error: %v", err)
	}
	select {
	case <-deleted:
	case <-time.After(2 * time.Second):
		t.Fatal("the upstream session is still open 2 s after the listing failed")
	}
}

// TestIdleSessionEnds: a client's session that sees no request for sessionIdle is closed, so sessions do not pile up
// for the sandbox's life.
func TestIdleSessionEnds(t *testing.T) {
	old := sessionIdle
	sessionIdle = 500 * time.Millisecond
	defer func() { sessionIdle = old }()
	gwSrv := httptest.NewServer(handler(mcp.NewServer(&mcp.Implementation{Name: "gw"}, nil), "tok", &state{ready: true}))
	defer func() { gwSrv.CloseClientConnections(); gwSrv.Close() }()
	hc := &http.Client{Transport: headerRT{gwSrv.URL, map[string]string{"Authorization": "Bearer tok"}, http.DefaultTransport}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: gwSrv.URL + "/mcp", HTTPClient: hc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if err := cs.Ping(context.Background(), nil); err != nil {
		t.Fatalf("fresh session: %v", err)
	}
	time.Sleep(2 * time.Second)
	if err := cs.Ping(context.Background(), nil); err == nil {
		t.Fatal("a session idle for 2 s still answers with a 500 ms idle limit")
	}
}

func TestResolve(t *testing.T) {
	raw := map[string]json.RawMessage{
		"context7":         json.RawMessage(`{"apiKey":"k1"}`),
		"filesystem":       json.RawMessage(`{"paths":["/a","/b"]}`),
		"notion":           json.RawMessage(`{"internalIntegrationToken":"n1"}`),
		"deepwiki":         json.RawMessage(`{}`),
		"github/acme/tool": json.RawMessage(`{"run_cmd":"node x.js","envs":{"A":"1"}}`),
	}
	ups, err := resolve(raw)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]upstream{}
	for _, u := range ups {
		by[u.prefix] = u
	}
	if u := by["context7"]; u.e.Headers["CONTEXT7_API_KEY"] != "k1" || !strings.HasPrefix(u.e.URL, "https://") {
		t.Errorf("context7: %+v", u.e)
	}
	if u := by["filesystem"]; strings.Join(u.e.Cmd, " ") != "mcp-server-filesystem /a /b" {
		t.Errorf("filesystem: %v", u.e.Cmd)
	}
	if u := by["notion"]; !strings.Contains(u.e.Env["OPENAPI_MCP_HEADERS"], `"Bearer n1"`) {
		t.Errorf("notion: %v", u.e.Env)
	}
	if u := by["acme-tool"]; u.github == nil || u.repo != "acme/tool" {
		t.Errorf("github: %+v", u)
	}
	if _, ok := by["deepwiki"]; !ok {
		t.Error("deepwiki missing")
	}

	for cfg, want := range map[string]string{
		`{"context7":{}}`:              `missing "apiKey"`,
		`{"nope":{}}`:                  "nope not available on ProxCloud",
		`{"github/x":{"run_cmd":"a"}}`: "github/<owner>/<repo>",
		`{"filesystem":{}}`:            `missing "paths"`,
	} {
		var r map[string]json.RawMessage
		_ = json.Unmarshal([]byte(cfg), &r)
		if _, err := resolve(r); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", cfg, err)
		}
	}
}

// TestGatewayPrefixesAndAuth: an upstream's tools are offered as "<prefix>-<tool>", calls are
// forwarded, and /mcp needs the bearer.
func TestGatewayPrefixesAndAuth(t *testing.T) {
	up := mcp.NewServer(&mcp.Implementation{Name: "up"}, nil)
	type in struct {
		Msg string `json:"msg"`
	}
	mcp.AddTool(up, &mcp.Tool{Name: "echo"}, func(_ context.Context, _ *mcp.CallToolRequest, a in) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "got " + a.Msg}}}, nil, nil
	})
	upSrv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return up }, nil))
	defer func() { upSrv.CloseClientConnections(); upSrv.Close() }()

	gw := mcp.NewServer(&mcp.Implementation{Name: "gw"}, nil)
	if err := connectAll(context.Background(), gw, []upstream{{prefix: "deepwiki", e: entry{URL: upSrv.URL}}}); err != nil {
		t.Fatal(err)
	}
	st := &state{ready: true}
	gwSrv := httptest.NewServer(handler(gw, "tok", st))
	defer func() { gwSrv.CloseClientConnections(); gwSrv.Close() }()

	res, _ := http.Post(gwSrv.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no bearer: %d", res.StatusCode)
	}
	res.Body.Close()

	hc := &http.Client{Transport: headerRT{gwSrv.URL, map[string]string{"Authorization": "Bearer tok"}, http.DefaultTransport}}
	cl := mcp.NewClient(&mcp.Implementation{Name: "c"}, nil)
	cs, err := cl.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: gwSrv.URL + "/mcp", HTTPClient: hc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	lt, err := cs.ListTools(context.Background(), nil)
	if err != nil || len(lt.Tools) != 1 || lt.Tools[0].Name != "deepwiki-echo" {
		t.Fatalf("tools: %v %v", lt, err)
	}
	r, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "deepwiki-echo", Arguments: map[string]any{"msg": "hi"}})
	if err != nil || r.Content[0].(*mcp.TextContent).Text != "got hi" {
		t.Fatalf("call: %v %v", r, err)
	}

	code := httptest.NewRecorder()
	handler(gw, "tok", &state{err: context.DeadlineExceeded}).ServeHTTP(code, httptest.NewRequest("GET", "/health", nil))
	if code.Code != 500 || !strings.Contains(code.Body.String(), "Failed to start MCP gateway") {
		t.Fatalf("health on failure: %d %s", code.Code, code.Body.String())
	}
}

// TestRemoteKeyStaysOnItsHost: a remote server's key goes to its own origin only; a 307 to another host gets the
// request without it (the client follows redirects through the header transport).
func TestRemoteKeyStaysOnItsHost(t *testing.T) {
	var other http.Header
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other = r.Header.Clone()
		w.WriteHeader(http.StatusTeapot)
	}))
	defer otherSrv.Close()
	var own http.Header
	ownSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		own = r.Header.Clone()
		// localhost and 127.0.0.1 are different hosts to the client
		http.Redirect(w, r, strings.Replace(otherSrv.URL, "127.0.0.1", "localhost", 1)+"/mcp", http.StatusTemporaryRedirect)
	}))
	defer ownSrv.Close()

	tr, err := transportFor(upstream{prefix: "k", e: entry{URL: ownSrv.URL + "/mcp",
		Headers: map[string]string{"Authorization": "Bearer key-1", "X-Api-Key": "key-2"}}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := tr.(*mcp.StreamableClientTransport).HTTPClient.Post(ownSrv.URL+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTeapot {
		t.Fatalf("redirect not followed: %d", res.StatusCode)
	}
	if own.Get("Authorization") != "Bearer key-1" || own.Get("X-Api-Key") != "key-2" {
		t.Fatalf("own host lacks the key: %v", own)
	}
	if other.Get("Authorization") != "" || other.Get("X-Api-Key") != "" {
		t.Fatalf("the key followed the redirect to another host: %v", other)
	}
}

// TestChildEnv: a server gets the PATH, the pass-through variables, telemetry off and its own env, and nothing else of
// the gateway's (not its bearer, not the sandbox's envVars).
func TestChildEnv(t *testing.T) {
	t.Setenv("GATEWAY_ACCESS_TOKEN", "gw-secret")
	t.Setenv("TENANT_VAR", "x")
	t.Setenv("HOME", "/root")
	t.Setenv("HTTPS_PROXY", "http://proxy:3128")
	env := strings.Join(childEnv(map[string]string{"BRAVE_API_KEY": "k", "DO_NOT_TRACK": "0"}), "\n") + "\n"
	for _, want := range []string{"BRAVE_API_KEY=k\n", "HOME=/root\n", "HTTPS_PROXY=http://proxy:3128\n", "PATH=" + binPath + ":",
		"DESKTOP_COMMANDER_DISABLE_TELEMETRY=1\n", "MDB_MCP_TELEMETRY=disabled\n", "DO_NOT_TRACK=0\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("env lacks %q:\n%s", want, env)
		}
	}
	for _, bad := range []string{"GATEWAY_ACCESS_TOKEN", "gw-secret", "TENANT_VAR", "DO_NOT_TRACK=1"} {
		if strings.Contains(env, bad) {
			t.Errorf("env has %q:\n%s", bad, env)
		}
	}
}

// TestPackageServerFromBinPath:a package server is found on the servers' PATH, not only on the
// gateway's own (exec.Command looks the name up when the command is built).
func TestPackageServerFromBinPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fake-srv"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := binPath
	binPath = dir
	defer func() { binPath = old }()
	tr, err := transportFor(upstream{prefix: "x", e: entry{Cmd: []string{"fake-srv", "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	c := tr.(*mcp.CommandTransport).Command
	if c.Err != nil || c.Path != filepath.Join(dir, "fake-srv") || c.Args[1] != "a" {
		t.Fatalf("cmd: path=%s err=%v args=%v", c.Path, c.Err, c.Args)
	}
	if _, err := transportFor(upstream{prefix: "y", e: entry{Cmd: []string{"not-there"}}}); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("missing binary: %v", err)
	}
}

// TestProbeRefusesAServerThatDoesNotStart: the build-time check fails on an installed server that exits before
// answering initialize (a Node too old for it, a broken install), not only on a missing binary.
func TestProbeRefusesAServerThatDoesNotStart(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "dead-srv"), []byte("#!/bin/sh\necho 'SyntaxError' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := binPath
	binPath = dir
	defer func() { binPath = old }()
	if err := probe(entry{Name: "dead", Fields: []string{"apiKey"}, Cmd: []string{"dead-srv"}, Env: map[string]string{"K": "{apiKey}"}}); err == nil {
		t.Fatal("probe accepted a server that exits at once")
	}
}

// TestRemoteServerThroughTheSDKTransport: connect runs initialize and tools/list through the transport transportFor
// builds (streamable HTTP and SSE), with the server's key on every request, at the configured URL and after a redirect
// within its origin. A redirect to another origin is not followed: the start fails and the other host gets nothing.
func TestRemoteServerThroughTheSDKTransport(t *testing.T) {
	up := mcp.NewServer(&mcp.Implementation{Name: "up"}, nil)
	mcp.AddTool(up, &mcp.Tool{Name: "echo"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	var mu sync.Mutex
	var otherHits int
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		otherHits++
		mu.Unlock()
		w.WriteHeader(http.StatusTeapot)
	}))
	defer otherSrv.Close()
	var keyless []string
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return up }, nil))
	mux.Handle("/sse", mcp.NewSSEHandler(func(*http.Request) *mcp.Server { return up }, nil))
	mux.Handle("/moved/", http.StripPrefix("/moved", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path, http.StatusTemporaryRedirect)
	})))
	// localhost and 127.0.0.1 are different origins to the client
	mux.Handle("/away", http.RedirectHandler(strings.Replace(otherSrv.URL, "127.0.0.1", "localhost", 1)+"/mcp", http.StatusTemporaryRedirect))
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "key-1" {
			mu.Lock()
			keyless = append(keyless, r.Method+" "+r.URL.Path)
			mu.Unlock()
		}
		mux.ServeHTTP(w, r)
	}))
	defer func() { upSrv.CloseClientConnections(); upSrv.Close() }()

	key := map[string]string{"X-Api-Key": "key-1"}
	for _, c := range []struct{ name, url, transport string }{
		{"streamable", upSrv.URL + "/mcp", ""},
		{"sse", upSrv.URL + "/sse", "sse"},
		{"same-origin redirect", upSrv.URL + "/moved/mcp", ""},
		{"sse same-origin redirect", upSrv.URL + "/moved/sse", "sse"},
	} {
		t.Run(c.name, func(t *testing.T) {
			gw := mcp.NewServer(&mcp.Implementation{Name: "gw"}, nil)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := connect(ctx, gw, upstream{prefix: "k", e: entry{URL: c.url, Transport: c.transport, Headers: key}}); err != nil {
				t.Fatal(err)
			}
			ct, st := mcp.NewInMemoryTransports()
			if _, err := gw.Connect(ctx, st, nil); err != nil {
				t.Fatal(err)
			}
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "c"}, nil).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer cs.Close()
			lt, err := cs.ListTools(ctx, nil)
			if err != nil || len(lt.Tools) != 1 || lt.Tools[0].Name != "k-echo" {
				t.Fatalf("tools: %v %v", lt, err)
			}
		})
	}
	mu.Lock()
	if len(keyless) > 0 {
		t.Errorf("requests without the key: %v", keyless)
	}
	mu.Unlock()

	for _, transport := range []string{"", "sse"} {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := connect(ctx, mcp.NewServer(&mcp.Implementation{Name: "gw"}, nil),
			upstream{prefix: "k", e: entry{URL: upSrv.URL + "/away", Transport: transport, Headers: key}})
		cancel()
		if err == nil || !strings.Contains(err.Error(), "redirect not followed") {
			t.Fatalf("cross-origin redirect (transport %q): %v", transport, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if otherHits != 0 {
		t.Fatalf("the other origin got %d requests", otherHits)
	}
}

// TestObjectSchema: a schema without type "object" (zod-to-json-schema given a schema it cannot read lists only
// {"$schema": ...}) is refused before AddTool, which would panic on it.
func TestObjectSchema(t *testing.T) {
	for _, ok := range []any{map[string]any{"type": "object"}, json.RawMessage(`{"type":"object","properties":{}}`)} {
		if err := objectSchema(ok); err != nil {
			t.Fatalf("%v: %v", ok, err)
		}
	}
	for _, bad := range []any{map[string]any{"$schema": "http://json-schema.org/draft-07/schema#"}, map[string]any{"type": "string"}, "x"} {
		if objectSchema(bad) == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
}
