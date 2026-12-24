package server

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"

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
)

// signedToken is an access token of issuer for the client azp and the audience aud (a string or a list), as Keycloak
// signs one.
func signedToken(t *testing.T, key *rsa.PrivateKey, issuer, azp string, aud any) string {
	t.Helper()
	enc := base64.RawURLEncoding.EncodeToString
	claims, _ := json.Marshal(map[string]any{"iss": issuer, "sub": "u1", "aud": aud, "azp": azp,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()})
	signed := enc([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + enc(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + enc(sig)
}

// TestMCPTakesOnlyTokensIssuedForIt sends customers' sign-in tokens to /mcp through the real app router. Without
// SetRequireAudience a client that is not bound goes on working and is named in the log, once; with it, only a token
// for the audience proxcloud-mcp, or of the ready client of that name, is let in, and the answer says what to do. A
// personal access token is not a sign-in and passes both ways.
func TestMCPTakesOnlyTokensIssuedForIt(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://id.example.test/realms/main"
	pk, sk := "pk"+strings.Repeat("a", 32), "sk"+strings.Repeat("b", 40)
	bearers := []struct {
		name, bearer string
		bound        bool
	}{
		{"the ready client", signedToken(t, key, issuer, "proxcloud-mcp", []string{"proxcloud-mcp", "account"}), true},
		{"the ready client in a realm without the mapper", signedToken(t, key, issuer, "proxcloud-mcp", "account"), true},
		{"a client of the agent's own with the mapper", signedToken(t, key, issuer, "my-agent", []string{"account", "proxcloud-mcp"}), true},
		{"a personal access token", pk + "." + sk, true},
		{"a client of the agent's own", signedToken(t, key, issuer, "my-agent", "account"), false},
		{"the console", signedToken(t, key, issuer, "client-console", "account"), false},
	}
	for _, required := range []bool{false, true} {
		var logs bytes.Buffer
		authn := auth.New(slog.New(slog.DiscardHandler))
		authn.SetRealms([]auth.Realm{{Name: "main", ClientID: "client-console", IssuerURI: issuer, Verifier: oidc.NewVerifier(issuer,
			&oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &oidc.Config{SkipClientIDCheck: true})}})
		authn.SetClientKeyLookup(func(_ *http.Request, id string) (auth.ClientKey, bool) {
			return auth.ClientKey{Sub: "u1", SecretHash: auth.HashClientKeySecret(sk)}, id == pk
		})
		mcpH := mcp.New(slog.New(slog.NewTextHandler(&logs, nil)), nil, issuer, "https://id.example.test/realms/admin", "https://api.example.test")
		mcpH.SetRequireAudience(required)
		router := appRouter(authn, mcpH)
		for _, c := range bearers {
			for range 2 {
				req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
				req.Header.Set("Authorization", "Bearer "+c.bearer)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Accept", "application/json, text/event-stream")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				if c.bound || !required {
					if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "create_server") {
						t.Errorf("required %v, %s: %d %.200s, want the customer's tools", required, c.name, w.Code, w.Body)
					}
				} else if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "audience does not name proxcloud-mcp") ||
					w.Header().Get("WWW-Authenticate") != "Bearer" {
					t.Errorf("required %v, %s: %d %.200s, want 401 with the reason and no pointer to a sign-in", required, c.name, w.Code, w.Body)
				}
			}
		}
		for client, want := range map[string]int{"my-agent": 1, "client-console": 1, "proxcloud-mcp": 0} {
			if required {
				want = 0
			}
			if n := strings.Count(logs.String(), "client="+client+"\n"); n != want {
				t.Errorf("required %v: %s is logged %d times, want %d:\n%s", required, client, n, want, logs.String())
			}
		}
	}
}

// TestMCPReachThroughTheAppRouter runs GET /api/v1/admin/mcp/reach on the real app router, against the router itself
// as the API's public URL: the real token gate, the real /mcp gate and tokens signed for both realms. The check opens
// the listen stream with the caller's own token, so it works only while /mcp takes the admin console's token: with
// that token every row must be ok, and the stream's first byte must come. Anybody else is refused, and the identity
// provider never gets a credential.
func TestMCPReachThroughTheAppRouter(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var idpGotCredential atomic.Int32
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			idpGotCredential.Add(1)
		}
		http.NotFound(w, r) // any answer passes
	}))
	defer idp.Close()
	const console = "admin-console"
	adminIssuer, mainIssuer := idp.URL+"/realms/admin", idp.URL+"/realms/main"
	realm := func(name, clientID, issuer string) auth.Realm {
		return auth.Realm{Name: name, ClientID: clientID, IssuerURI: issuer, Verifier: oidc.NewVerifier(issuer,
			&oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &oidc.Config{SkipClientIDCheck: true})}
	}
	token := func(issuer, azp string) string { return signedToken(t, key, issuer, azp, "account") }
	authn := auth.New(slog.Default())
	authn.SetRealms([]auth.Realm{realm("admin", console, adminIssuer), realm("main", "client-console", mainIssuer)})

	var router http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { router.ServeHTTP(w, r) }))
	defer srv.Close()
	adminH := admin.NewHandler(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, "", adminIssuer, console)
	adminH.SetAPIBaseURL(srv.URL)
	router = AppRouter(slog.Default(), nil, authn, &account.Handler{}, &org.Handler{}, &org.RoleHandler{},
		&org.AuditHandler{}, &org.BillingHandler{}, &billing.ConfigHandler{}, &project.Handler{}, &platformconfig.Handler{},
		&feature.Handler{}, &promotion.Handler{}, &affiliate.Handler{}, &catalog.Handler{}, &order.Handler{},
		&projectinvite.Handler{}, adminH, &adminapi.Handler{}, &sse.Handler{}, &job.Handler{},
		mcp.New(slog.Default(), nil, mainIssuer, adminIssuer, srv.URL), &sso.Handler{})

	type answer struct {
		Data struct {
			OK     bool
			Checks []struct{ ID, Status, Message string }
		}
	}
	get := func(bearer string) (int, answer) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/admin/mcp/reach", nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var a answer
		_ = json.NewDecoder(res.Body).Decode(&a)
		return res.StatusCode, a
	}

	code, a := get(token(adminIssuer, console))
	ids := []string{}
	for _, c := range a.Data.Checks {
		ids = append(ids, strings.TrimPrefix(c.ID, idp.URL))
		if c.Status != "ok" {
			t.Errorf("the console's token, row %s: %s (%s), want ok", c.ID, c.Status, c.Message)
		}
	}
	// The metadata names the customer realm only, so the identity provider rows are that realm's four URLs.
	want := "resource-metadata /.well-known/oauth-authorization-server/realms/main /.well-known/oauth-authorization-server " +
		"/.well-known/openid-configuration/realms/main /realms/main/.well-known/openid-configuration mcp-401 mcp-stream"
	if code != http.StatusOK || !a.Data.OK || strings.Join(ids, " ") != want {
		t.Errorf("the console's token: %d ok=%v rows %q, want 200, ok and rows %q", code, a.Data.OK, ids, want)
	}

	for name, bearer := range map[string]string{
		"no credential":                         "",
		"a customer's token":                    token(mainIssuer, "client-console"),
		"an operator's token of another client": token(adminIssuer, "another-client"),
	} {
		if code, a := get(bearer); code != http.StatusUnauthorized && code != http.StatusForbidden || len(a.Data.Checks) != 0 {
			t.Errorf("%s: %d with %d rows, want 401 or 403 and no check", name, code, len(a.Data.Checks))
		}
	}
	if n := idpGotCredential.Load(); n != 0 {
		t.Errorf("%d requests to the identity provider carried a credential", n)
	}

	// Without the API's public URL the answer is one failed row, and ok is false.
	adminH.SetAPIBaseURL("")
	if code, a := get(token(adminIssuer, console)); code != http.StatusOK || a.Data.OK || len(a.Data.Checks) != 1 {
		t.Errorf("no public URL: %d ok=%v %d rows, want 200, not ok, one row", code, a.Data.OK, len(a.Data.Checks))
	}
}
