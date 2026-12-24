// Package mcp serves the Model Context Protocol endpoint at /mcp (streamable
// HTTP, stateless — safe behind multiple api replicas; a request answers
// application/json, gzip-compressed for a client that accepts it, and only
// subscriptions/listen answers an event stream, never compressed).
//
// Auth (dual scheme):
//   - OIDC JWT (Keycloak) — the platform Enforce middleware already validates
//     any Bearer JWT on this (public-listed) path and populates the
//     RequestContext; we only map issuer → toolset. Clients realm → client
//     tools, admin realm → admin tools. MCP clients obtain the token via the
//     standard MCP OAuth flow: 401 → RFC 9728 resource metadata (the clients
//     realm only) → Keycloak (discovery, the public client proxcloud-mcp or
//     dynamic client registration, PKCE, loopback redirect). A customer's
//     token is bound to /mcp by the audience proxcloud-mcp; one without it is
//     refused only with SetRequireAudience, and logged otherwise.
//   - Key — `Authorization: Bearer <pk>.<sk>`. A client personal access token
//     (client_api_keys) is resolved by Enforce like a JWT of its user and gets the
//     client toolset; otherwise the pair is checked against hmac_keys with a
//     constant-time compare and grants the admin toolset.
//
// Tools are declarative rows (tools_client.go, tools_admin*.go): each maps
// to an existing REST endpoint and is executed by in-process dispatch through
// the full router, so org/project policy, DTO shapes and audit behave exactly
// like the public API. JWT and PAT principals dispatch with their own bearer
// (marked so the azp binding lets the /mcp client's token through); api-key
// principals dispatch with a SigV4 signature we mint from the validated pair.
package mcp

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mutex-solutions/proxcloud/pkg/auth"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

type Handler struct {
	log         *slog.Logger
	lookup      auth.HmacKeyLookup
	mainIssuer  string // clients realm → client toolset
	adminIssuer string // master realm → admin toolset
	baseURL     string // public api base URL (resource metadata)
	root        http.Handler

	requireAudience bool     // SetRequireAudience
	unbound         sync.Map // the clients whose unbound tokens were logged, by client id

	clientH http.Handler // streamable handler serving the client toolset
	adminH  http.Handler // streamable handler serving the admin toolset
}

// credential is what dispatch uses to re-authenticate the in-process request.
type credKey struct{}

type cred struct {
	jwt    string // raw bearer (JWT principals)
	pk, sk string // hmac pair (api-key principals)
}

func New(log *slog.Logger, lookup auth.HmacKeyLookup, mainIssuer, adminIssuer, baseURL string) *Handler {
	h := &Handler{log: log, lookup: lookup, mainIssuer: mainIssuer, adminIssuer: adminIssuer, baseURL: strings.TrimRight(baseURL, "/")}

	mk := func(name string, defs []toolDef) http.Handler {
		srv := sdk.NewServer(&sdk.Implementation{Name: name, Version: "1.0.0"}, nil)
		for _, d := range defs {
			h.register(srv, d)
		}
		// JSONResponse: a request answers with one application/json body, which no edge can hold back as it can an
		// event stream. subscriptions/listen keeps its stream: the library always answers it as text/event-stream.
		return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv },
			&sdk.StreamableHTTPOptions{Stateless: true, JSONResponse: true, Logger: log})
	}
	h.clientH = mk("proxcloud", clientTools)
	h.adminH = mk("proxcloud-admin", adminAllTools())
	return h
}

// adminAllTools is the full admin toolset: the Admin-API rows plus the internal-admin
// config surfaces (pricing, platform/provider config, project ops, billing ops).
func adminAllTools() []toolDef {
	return concatTools(adminTools, adminPricingTools, adminPlatformTools, adminCatalogTools, adminProjectOpsTools, adminBillingOpsTools)
}

// ToolRoute is one tool's REST call: the route test in internal/server checks each against the router.
type ToolRoute struct{ Name, Method, Path string }

// ToolRoutes lists the REST call of every tool in both toolsets (path with {param} placeholders).
func ToolRoutes() []ToolRoute {
	out := []ToolRoute{}
	for _, d := range append(adminAllTools(), clientTools...) {
		out = append(out, ToolRoute{Name: d.name, Method: d.method, Path: d.path})
	}
	return out
}

// SetRoot wires the full app router for in-process dispatch (set after the
// router is built — Handler is itself mounted on that router).
func (h *Handler) SetRoot(root http.Handler) { h.root = root }

// clientID is the realm's ready OAuth client of MCP agents (files/keycloak-sso.json), and the audience that binds a
// customer's token to /mcp: the ready client's tokens carry it, and another client's do once it has an audience mapper.
const clientID = "proxcloud-mcp"

// SetRequireAudience refuses a customer's sign-in token that was not issued for /mcp. Without it such a token is let
// in and its client is named in the log once, so that an agent with a client of its own goes on until it is moved.
func (h *Handler) SetRequireAudience(on bool) { h.requireAudience = on }

// bound reports whether a customer's credential is meant for /mcp. A personal access token always is: it is made for
// scripts and agents, and its scope says what it may do.
func bound(rc *httpx.RequestContext) bool {
	return rc.PAT || rc.Azp == clientID || slices.Contains(rc.Audience, clientID)
}

func (h *Handler) Routes(r chi.Router) {
	r.Get("/.well-known/oauth-protected-resource", h.resourceMetadata)
	// RFC 9728 puts the resource's path after the well-known name: a client that builds the URL from /mcp asks here.
	r.Get("/.well-known/oauth-protected-resource/mcp", h.resourceMetadata)
	r.Handle("/mcp", h.gate())
	r.Handle("/mcp/*", h.gate())
}

// resourceMetadata is the RFC 9728 document MCP clients use to discover the authorization server after a 401. It names
// one per audience that signs in: customers, in the customer realm (its public client proxcloud-mcp). Operators use an
// Admin API key: the admin routes take an operator token only from the console clients, so a sign-in in their realm
// reaches no tool, and a client that is offered both realms takes the first.
func (h *Handler) resourceMetadata(w http.ResponseWriter, r *http.Request) {
	servers := []string{}
	if h.mainIssuer != "" {
		servers = append(servers, h.mainIssuer)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"resource":                 h.baseURL + "/mcp",
		"authorization_servers":    servers,
		"bearer_methods_supported": []string{"header"},
	})
}

var apiKeyRe = regexp.MustCompile(`^(pk[0-9a-f]{32})\.(sk[0-9a-f]{40})$`)

// gate authenticates the request and routes it to the toolset its principal
// is entitled to.
func (h *Handler) gate() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every answer is marked so that a proxy passes it on at once. A subscriptions/listen stream (protocol
		// 2026-07-28) stays open and silent after its first event: a proxy that buffers would hold that event, and
		// the client would wait out its own limit before it connects. Set here on the writer itself. The library
		// flushes each event and needs the real http.Flusher: serve's gzip writer passes the stream through as
		// written and flushes the real writer.
		w.Header().Set("X-Accel-Buffering", "no")
		w.Header().Set("Cache-Control", "no-cache, no-transform")
		rc := httpx.RC(r.Context())
		bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")

		// JWT already validated by the platform Enforce middleware.
		if rc != nil && rc.Sub != "" {
			ctx := context.WithValue(r.Context(), credKey{}, cred{jwt: bearer})
			switch rc.Issuer {
			case h.adminIssuer:
				serve(h.adminH, w, r.WithContext(ctx))
			case h.mainIssuer:
				if !bound(rc) {
					if h.requireAudience {
						w.Header().Set("X-Content-Type-Options", "nosniff")
						w.Header().Set("WWW-Authenticate", "Bearer")
						httpx.Err(w, http.StatusUnauthorized, http.StatusUnauthorized, refusedAudience)
						return
					}
					if _, logged := h.unbound.LoadOrStore(rc.Azp, true); !logged {
						h.log.Warn("mcp: a client signs customers in with tokens that are not issued for /mcp; give it the audience "+clientID+
							" (docs/auth.md, Tokens issued for /mcp)", "client", rc.Azp)
					}
				}
				serve(h.clientH, w, r.WithContext(ctx))
			default:
				httpForbidden(w)
			}
			return
		}

		// API key: Bearer pk.sk → admin toolset.
		if m := apiKeyRe.FindStringSubmatch(bearer); m != nil && h.lookup != nil {
			pk, sk := m[1], m[2]
			if secret, ok := h.lookup(r.Context(), pk); ok &&
				subtle.ConstantTimeCompare([]byte(secret), []byte(sk)) == 1 {
				ctx := context.WithValue(r.Context(), credKey{}, cred{pk: pk, sk: sk})
				ctx = httpx.WithRC(ctx, &httpx.RequestContext{SigV4KeyID: pk})
				serve(h.adminH, w, r.WithContext(ctx))
				return
			}
		}

		w.Header().Set("X-Content-Type-Options", "nosniff")
		// A credential was sent and refused: say why, and do not point to the sign-in. A sign-in does not mend a
		// wrong key, and a client that follows the pointer opens a browser instead of showing the reason.
		if why := refusedCredential(r); why != "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			httpx.Err(w, http.StatusUnauthorized, http.StatusUnauthorized, why)
			return
		}
		// No credential: the RFC 9728 challenge → MCP clients start the OAuth flow from this.
		w.Header().Set("WWW-Authenticate",
			fmt.Sprintf(`Bearer resource_metadata=%q`, h.baseURL+"/.well-known/oauth-protected-resource"))
		w.WriteHeader(http.StatusUnauthorized)
	})
}

// Why a credential that was sent is refused. The gate sees only its shape: Enforce makes a refused credential
// anonymous and does not say why, so a reason names every cause of its kind. No character JSON escapes (< > &).
const (
	refusedKey = "The key is not accepted: it is mistyped, deleted, expired or from another site, it is a " +
		"personal access token with read scope, which /mcp refuses because its tools can write, an organization's " +
		"sign-in rules refuse it, or the API has not reached the identity provider yet."
	refusedToken = "The token is not accepted: it has expired, it was issued for another site or realm, an " +
		"organization's sign-in rules refuse it, or the API has not reached the identity provider yet."
	refusedAudience = "The token was not issued for this server: its audience does not name " + clientID + ". Use " + clientID +
		" as the OAuth client id, or ask your operator to give your client that audience. A personal access token works too."
	refusedHeader = "Send the credential in the Authorization header, as Bearer followed by the key or token."
)

var keyInHeader = regexp.MustCompile(`pk[0-9a-f]{32}\.sk[0-9a-f]{40}`)

// refusedCredential says why the credential of a refused request is not accepted; "" when it sent none.
func refusedCredential(r *http.Request) string {
	authz := r.Header.Get("Authorization")
	bearer, isBearer := strings.CutPrefix(authz, "Bearer ")
	switch {
	case isBearer && strings.HasPrefix(bearer, "pk"): // also a mistyped key, which no longer has the pk.sk shape
		return refusedKey
	case isBearer:
		return refusedToken
	case authz != "":
		return refusedHeader
	}
	for _, values := range r.Header { // a key in another header
		for _, v := range values {
			if keyInHeader.MatchString(v) {
				return refusedHeader
			}
		}
	}
	return ""
}

// serve runs a toolset's handler. A client that accepts gzip gets its application/json answers compressed: the tool
// list is about 60 KB of JSON and about 12 KB compressed. Every other answer passes through as written, the event
// stream of subscriptions/listen above all: compressed, an event would wait in the compressor for the next one.
func serve(next http.Handler, w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Accept-Encoding")
	if !acceptsGzip(r.Header.Get("Accept-Encoding")) {
		next.ServeHTTP(w, r)
		return
	}
	g := &gzipJSON{ResponseWriter: w}
	defer g.close()
	next.ServeHTTP(g, r)
}

// acceptsGzip reads an Accept-Encoding header: gzip is accepted when it is named without q=0. The weight name is
// case-insensitive (RFC 9110 12.4.2), so Q=0 refuses it too.
func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		k, q, ok := strings.Cut(strings.TrimSpace(params), "=")
		if !ok || !strings.EqualFold(k, "q") {
			return true
		}
		v, err := strconv.ParseFloat(q, 64)
		return err == nil && v > 0
	}
	return false
}

// gzipJSON compresses the answer when its Content-Type, set before the first write, is application/json. It decides
// once, at the first WriteHeader or Write. Flush and Unwrap reach the real writer, which the event stream flushes.
type gzipJSON struct {
	http.ResponseWriter
	gz      *gzip.Writer
	decided bool
}

func (g *gzipJSON) decide() {
	if g.decided {
		return
	}
	g.decided = true
	h := g.Header()
	if strings.HasPrefix(h.Get("Content-Type"), "application/json") && h.Get("Content-Encoding") == "" {
		h.Set("Content-Encoding", "gzip")
		h.Del("Content-Length")
		g.gz = gzip.NewWriter(g.ResponseWriter)
	}
}

func (g *gzipJSON) WriteHeader(code int) {
	g.decide()
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipJSON) Write(p []byte) (int, error) {
	g.decide()
	if g.gz != nil {
		return g.gz.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipJSON) Flush() {
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	_ = http.NewResponseController(g.ResponseWriter).Flush()
}

func (g *gzipJSON) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipJSON) close() {
	if g.gz != nil {
		_ = g.gz.Close()
	}
}

func httpForbidden(w http.ResponseWriter) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
}

// ---------------------------------------------------------------------------
// Declarative tools → in-process REST dispatch
// ---------------------------------------------------------------------------

type param struct {
	name     string
	typ      string // "string" | "integer" | "boolean" | "object" | "array"
	desc     string
	required bool
	// in: "path" | "query" | "body" | "data" | "rawbody". "body" params are wrapped into one JSON
	// object keyed by param name; "data" params go inside that object's data field.
	// A "rawbody" param is sent VERBATIM as the whole request body (for endpoints that
	// decode a bare array or a passthrough document). A tool uses either named body
	// and/or data params or a single rawbody param, never both.
	in string
	// fixed, when set, is always sent as this param's value and the param is left out of the
	// input schema: an action tool cannot be talked into another action than its name says.
	fixed any
	// enum, when set, lists the only values the param takes (schema "enum", refused at dispatch otherwise): a tool
	// that takes one of several actions cannot be sent one that has its own destructive tool.
	enum []string
	// nulls names a body field this boolean param sends as null when it is true, instead of itself: for a route
	// where a null field means "remove". A null argument cannot say that: it is left out like any argument that is
	// not set (clients send null for those).
	nulls string
}

type toolDef struct {
	name   string
	desc   string
	method string
	path   string // REST path with {param} placeholders
	params []param
	// destructive forces destructiveHint for a write whose name does not say it (a restore, a replace).
	destructive bool
	// idempotent sets idempotentHint for a write whose method and name do not say it (a delete whose repeat is accepted).
	idempotent bool
	// strict refuses an argument the tool does not declare (schema "additionalProperties": false, and at dispatch:
	// the library does not check arguments against the schema). Without it such an argument is dropped, so a tool
	// whose API refuses what is not offered would deploy as if nothing had been asked.
	strict bool
	// validate checks tool-specific input constraints before dispatch.
	validate func(toolDef, map[string]any) error
}

func (h *Handler) register(srv *sdk.Server, d toolDef) {
	props := map[string]any{}
	var required []string
	for _, p := range d.params {
		if p.fixed != nil {
			continue
		}
		prop := map[string]any{"type": p.typ, "description": p.desc}
		if len(p.enum) > 0 {
			prop["enum"] = p.enum
		}
		props[p.name] = prop
		if p.required {
			required = append(required, p.name)
		}
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	if d.strict {
		schema["additionalProperties"] = false
	}
	srv.AddTool(&sdk.Tool{Name: d.name, Description: d.desc, InputSchema: schema, Annotations: toolAnnotations(d)},
		func(ctx context.Context, req *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			var args map[string]any
			if len(req.Params.Arguments) > 0 {
				if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
					return errResult(fmt.Sprintf("bad arguments: %v", err)), nil
				}
			}
			status, body, err := h.dispatch(ctx, d, args)
			if err != nil {
				return errResult(err.Error()), nil
			}
			text := strings.TrimSpace(string(body))
			if text == "" {
				text = fmt.Sprintf(`{"status":%d}`, status)
			}
			res := &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}
			if status >= 400 {
				res.IsError = true
				res.Content = []sdk.Content{&sdk.TextContent{Text: fmt.Sprintf("HTTP %d: %s", status, text)}}
			}
			return res, nil
		})
}

// toolAnnotations derives the MCP behavioural hints (readOnly / destructive / idempotent) from the
// tool's verb + HTTP method, so an agent can tell a read from a write without calling it. Reads are
// a GET or a list_/get_/search_/test_ tool — note the resource-list tools are POST (/resource?type=…)
// yet pure reads, so the name is the reliable signal, not the method (a test_ tool probes a
// connection and stores nothing). For writes the MCP spec defaults destructiveHint to true, so we
// state it explicitly: a DELETE, a delete_/remove_/reject_ tool or a row marked destructive is
// destructive. A tool that replaces a whole stored document (fields left out of the body are
// removed), like the customer whole-set tools, is marked destructive too; only a create/update
// that leaves stored fields in place is additive (destructive=false). A PUT or set_/update_ tool
// is idempotent. (Verified in tools_registry_test.go: no read-named tool mutates, no write-named
// GET, and every replace-whole-document tool is destructive.)
func toolAnnotations(d toolDef) *sdk.ToolAnnotations {
	if d.method == "GET" || hasAnyPrefix(d.name, "list_", "get_", "search_", "test_") {
		return &sdk.ToolAnnotations{ReadOnlyHint: true}
	}
	destructive := d.destructive || d.method == "DELETE" || hasAnyPrefix(d.name, "delete_", "remove_", "reject_")
	return &sdk.ToolAnnotations{
		DestructiveHint: &destructive,
		IdempotentHint:  d.idempotent || d.method == "PUT" || hasAnyPrefix(d.name, "set_", "update_"),
	}
}

func hasAnyPrefix(s string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// dispatch runs the tool's REST call through the full router in-process, so
// auth, policy, DTOs and audit are identical to the public API.
func (h *Handler) dispatch(ctx context.Context, d toolDef, args map[string]any) (int, []byte, error) {
	if h.root == nil {
		return 0, nil, fmt.Errorf("mcp dispatch not wired")
	}
	c, _ := ctx.Value(credKey{}).(cred)
	if c.jwt == "" && c.pk == "" {
		return 0, nil, fmt.Errorf("no credential in context")
	}

	if d.strict {
		for _, name := range slices.Sorted(maps.Keys(args)) {
			// A null is an argument that is not set, as below.
			if args[name] != nil && !slices.ContainsFunc(d.params, func(p param) bool { return p.name == name }) {
				return 0, nil, fmt.Errorf("unknown argument %q: %s does not take it", name, d.name)
			}
		}
	}

	if d.validate != nil {
		if err := d.validate(d, args); err != nil {
			return 0, nil, err
		}
	}

	path := d.path
	q := url.Values{}
	body := map[string]any{}
	var rawBody any
	hasRaw := false
	for _, p := range d.params {
		v, ok := args[p.name]
		if p.fixed != nil {
			v, ok = p.fixed, true
		}
		if !ok || v == nil {
			if p.required {
				return 0, nil, fmt.Errorf("missing required argument %q", p.name)
			}
			continue
		}
		if len(p.enum) > 0 && !slices.Contains(p.enum, fmt.Sprint(v)) {
			return 0, nil, fmt.Errorf("argument %q must be one of %s", p.name, strings.Join(p.enum, ", "))
		}
		switch p.in {
		case "path":
			path = strings.ReplaceAll(path, "{"+p.name+"}", url.PathEscape(fmt.Sprintf("%v", v)))
		case "query":
			q.Set(p.name, fmt.Sprintf("%v", v))
		case "body":
			if p.nulls == "" {
				body[p.name] = v
			} else if v == true {
				if _, both := body[p.nulls]; both {
					return 0, nil, fmt.Errorf("give either %s or %s, not both", p.nulls, p.name)
				}
				body[p.nulls] = nil
			}
		case "data":
			data, _ := body["data"].(map[string]any)
			if data == nil {
				data = map[string]any{}
				body["data"] = data
			}
			data[p.name] = v
		case "rawbody":
			rawBody, hasRaw = v, true
		}
	}
	if strings.Contains(path, "{") {
		return 0, nil, fmt.Errorf("unresolved path parameter in %s", path)
	}

	var payload []byte
	// http.NoBody (never nil): verifySigV4 and handlers read the body
	// unconditionally, and a hand-built request with a nil reader would give
	// them r.Body == nil.
	var rd io.Reader = http.NoBody
	if hasRaw {
		payload, _ = json.Marshal(rawBody)
		rd = bytes.NewReader(payload)
	} else if len(body) > 0 {
		payload, _ = json.Marshal(body)
		rd = bytes.NewReader(payload)
	}
	u := path
	if enc := q.Encode(); enc != "" {
		u += "?" + enc
	}
	// The tool ctx descends from the POST /mcp request and still carries chi's
	// RouteContext (RouteMethod=POST). chi reuses an inherited RouteContext, so
	// without stripping it every dispatched GET/PUT/DELETE would be routed as
	// POST (live-caught: GET list tools 400/405'd). Shadow the key with nil.
	ctx = context.WithValue(ctx, chi.RouteCtxKey, nil)
	// The bearer passed the /mcp gate, which also accepts tokens of other clients than the consoles'; mark the
	// call so the API's azp binding does not refuse that same token on every tool.
	ctx = auth.WithMCPDispatch(ctx)
	req, err := http.NewRequestWithContext(ctx, d.method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Host = "mcp.internal"
	req.RemoteAddr = "127.0.0.1:0"
	if len(payload) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.jwt != "" {
		req.Header.Set("Authorization", "Bearer "+c.jwt)
	} else {
		auth.SignSigV4(req, c.pk, c.sk, payload, time.Now())
	}

	rec := httptest.NewRecorder()
	h.root.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes(), nil
}

func errResult(msg string) *sdk.CallToolResult {
	return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: msg}}}
}
