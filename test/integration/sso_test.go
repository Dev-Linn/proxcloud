//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/sso"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

const ssoIssuer = "https://id.test/realms/customers"

// fakeKeycloak answers the small part of the Admin API the service uses and remembers instances,
// the realm's settings and flows, and the accounts with their links and credentials.
type fakeKeycloak struct {
	*httptest.Server
	mu        sync.Mutex
	instances map[string]map[string]any
	realm     map[string]any // nil: Keycloak answers 404
	flows     []string
	flowsDeny bool // the flows answer 403 (no view-realm)
	realmDeny bool // a write of the realm's settings answers 403 (no manage-realm)
	realmPuts int  // writes of the realm's settings
	users     map[string]*fakeKCUser
	puts      int // instance writes
}

type fakeKCUser struct {
	email string
	links []string // provider aliases
	creds int
}

func newFakeKeycloak(t *testing.T) *fakeKeycloak {
	f := &fakeKeycloak{instances: map[string]map[string]any{}, users: map[string]*fakeKCUser{}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		const realm = "/admin/realms/customers"
		const prefix = realm + "/identity-provider/instances"
		switch {
		case r.URL.Path == realm && r.Method == http.MethodGet:
			if f.realm == nil {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			out := maps.Clone(f.realm)
			if smtp, ok := out["smtpServer"].(map[string]any); ok && smtp["password"] != nil { // masked, as Keycloak does
				out["smtpServer"] = maps.Clone(smtp)
				out["smtpServer"].(map[string]any)["password"] = "**********"
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.URL.Path == realm && r.Method == http.MethodPut:
			if f.realmDeny {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var set map[string]any
			_ = json.NewDecoder(r.Body).Decode(&set)
			f.realmPuts++
			// The settings not named stay, but for these, which Keycloak puts back to its defaults.
			if attrs, ok := f.realm["attributes"].(map[string]any); ok && set["attributes"] == nil {
				maps.Copy(attrs, map[string]any{"parRequestUriLifespan": "60",
					"cibaBackchannelTokenDeliveryMode": "poll", "cibaExpiresIn": "120", "cibaInterval": "5"})
			}
			for k, v := range map[string]any{"oauth2DeviceCodeLifespan": 600.0, "oauth2DevicePollingInterval": 5.0} {
				if set[k] == nil {
					set[k] = v
				}
			}
			maps.Copy(f.realm, set)
		case r.URL.Path == realm+"/authentication/flows":
			if f.flowsDeny {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			out := []map[string]any{}
			for _, alias := range f.flows {
				out = append(out, map[string]any{"alias": alias})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.URL.Path == prefix && r.Method == http.MethodGet:
			out := []map[string]any{}
			for _, rep := range f.instances {
				out = append(out, rep)
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.URL.Path == realm+"/users" && r.Method == http.MethodGet && r.URL.Query().Get("idpAlias") != "":
			// Sorted (Keycloak sorts by username), the page first, max.
			out := []map[string]any{}
			for id, u := range f.users {
				if slices.Contains(u.links, r.URL.Query().Get("idpAlias")) {
					out = append(out, map[string]any{"id": id, "email": u.email})
				}
			}
			slices.SortFunc(out, func(a, b map[string]any) int { return strings.Compare(a["email"].(string), b["email"].(string)) })
			first, _ := strconv.Atoi(r.URL.Query().Get("first"))
			out = out[min(first, len(out)):]
			if n, err := strconv.Atoi(r.URL.Query().Get("max")); err == nil && n < len(out) {
				out = out[:n]
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(r.URL.Path, realm+"/users/") && f.users[strings.Split(strings.TrimPrefix(r.URL.Path, realm+"/users/"), "/")[0]] != nil:
			id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, realm+"/users/"), "/")
			u := f.users[id]
			switch {
			case r.Method == http.MethodDelete && rest == "":
				delete(f.users, id)
			case rest == "federated-identity":
				out := []map[string]any{}
				for _, l := range u.links {
					out = append(out, map[string]any{"identityProvider": l})
				}
				_ = json.NewEncoder(w).Encode(out)
			case rest == "credentials":
				out := []map[string]any{}
				for range u.creds {
					out = append(out, map[string]any{"type": "password"})
				}
				_ = json.NewEncoder(w).Encode(out)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		case strings.HasSuffix(r.URL.Path, "/protocol/openid-connect/token"):
			_, _ = w.Write([]byte(`{"access_token":"t","expires_in":300}`))
		case strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration"):
			_, _ = w.Write([]byte(`{"issuer":"https://customer.test","authorization_endpoint":"https://customer.test/a","token_endpoint":"https://customer.test/t"}`))
		case strings.HasSuffix(r.URL.Path, "/identity-provider/import-config"):
			_, _ = w.Write([]byte(`{"issuer":"https://customer.test","tokenUrl":"https://customer.test/t"}`))
		case strings.HasSuffix(r.URL.Path, "/mappers"):
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`[]`))
			}
		case r.URL.Path == prefix && r.Method == http.MethodPost:
			var rep map[string]any
			_ = json.NewDecoder(r.Body).Decode(&rep)
			if !f.hasFlow(rep) {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.instances[rep["alias"].(string)] = rep
		case strings.HasPrefix(r.URL.Path, prefix+"/"):
			alias := strings.TrimPrefix(r.URL.Path, prefix+"/")
			switch r.Method {
			case http.MethodGet:
				if rep, ok := f.instances[alias]; ok {
					_ = json.NewEncoder(w).Encode(rep)
				} else {
					w.WriteHeader(http.StatusNotFound)
				}
			case http.MethodPut:
				var rep map[string]any
				_ = json.NewDecoder(r.Body).Decode(&rep)
				if !f.hasFlow(rep) {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				f.instances[alias] = rep
				f.puts++
			case http.MethodDelete:
				delete(f.instances, alias)
			}
		case strings.Contains(r.URL.Path, "/users"):
			_, _ = w.Write([]byte(`[]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// hasFlow: Keycloak refuses (500) an instance that names a first-login flow the realm does not have. The
// stock flow is always there.
func (f *fakeKeycloak) hasFlow(rep map[string]any) bool {
	flow, _ := rep["firstBrokerLoginFlowAlias"].(string)
	return flow == "" || flow == "first broker login" || slices.Contains(f.flows, flow)
}

type ssoEnv struct {
	db    *pgdoc.DB
	svc   *sso.Service
	orgs  *org.Repo
	users *user.Repo
	repo  *sso.Repo
	kc    *fakeKeycloak
	txt   map[string][]string
	added map[string][]string // the project ids Provision asked for, by sub
	mu    sync.Mutex
}

// AddMemberToOrgProjects stands in for the project service: it records what Provision asks for.
func (e *ssoEnv) AddMemberToOrgProjects(_ context.Context, _, sub string, ids []string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.added[sub] = ids
	return nil
}

func newSSOEnv(t *testing.T) *ssoEnv {
	t.Helper()
	ctx := context.Background()
	db := freshPG(t)
	e := &ssoEnv{db: db, orgs: org.NewRepo(db), users: user.NewRepo(db), repo: sso.NewRepo(db), kc: newFakeKeycloak(t), txt: map[string][]string{}, added: map[string][]string{}}
	for _, ensure := range []func(context.Context) error{e.orgs.EnsureIndexes, e.users.EnsureIndexes, e.repo.EnsureIndexes} {
		if err := ensure(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.C("client_api_keys").Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	kc, err := sso.NewKCAdmin(ssoIssuer, e.kc.URL+"/realms/customers", "proxcloud-idp-admin", "s")
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e.svc = sso.NewService(e.repo, kc, textcrypt.New("test-key"), e.orgs, org.NewPolicy(e.orgs), e.users,
		audit.NewService(audit.NewRepo(db), log), db.C("client_api_keys"), e, log, sso.Options{
			MainIssuer:      ssoIssuer,
			OperatorClients: []string{"proxcloud-admin"},
			ReservedDomains: []string{"ops.test"},
			AllowInternal:   true,
			LookupTXT: func(_ context.Context, name string) ([]string, error) {
				e.mu.Lock()
				defer e.mu.Unlock()
				return e.txt[name], nil
			},
		})
	return e
}

func (e *ssoEnv) setTXT(domain, value string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.txt["_proxcloud-challenge."+domain] = append(e.txt["_proxcloud-challenge."+domain], value)
}

func (e *ssoEnv) org(t *testing.T, name, ownerSub string) string {
	t.Helper()
	o, err := e.orgs.Insert(context.Background(), &org.Organization{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.orgs.AddMember(context.Background(), o.ID, ownerSub, rbac.RoleOwner); err != nil {
		t.Fatal(err)
	}
	return o.ID
}

// verified claims and verifies a domain for an org.
func (e *ssoEnv) verified(t *testing.T, orgID, domain string) {
	t.Helper()
	ctx := context.Background()
	d, err := e.svc.ClaimDomain(ctx, &user.User{Sub: "actor"}, orgID, domain)
	if err != nil {
		t.Fatal(err)
	}
	e.setTXT(domain, d.Token)
	if _, err := e.svc.VerifyDomain(ctx, &user.User{Sub: "actor"}, orgID, domain); err != nil {
		t.Fatal(err)
	}
}

func (e *ssoEnv) configure(t *testing.T, orgID string, mutate func(*sso.PutRequest)) *sso.Provider {
	t.Helper()
	req := sso.PutRequest{Protocol: "oidc", DiscoveryURL: e.kc.URL + "/realms/x/.well-known/openid-configuration", ClientID: "c", ClientSecret: "s3cret",
		ProviderName: "IdP", AutoProvision: true, TrustEmail: true, Enabled: true, DefaultRole: rbac.RoleMember}
	if mutate != nil {
		mutate(&req)
	}
	p, err := e.svc.Put(context.Background(), &user.User{Sub: "actor"}, orgID, req)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func brokered(sub, alias, email string, groups ...string) *httpx.RequestContext {
	return &httpx.RequestContext{Sub: sub, Email: email, EmailVerified: true, Issuer: ssoIssuer, Azp: "proxcloud-ui", IdP: alias, IdPGroups: groups, SSOScope: true}
}

func local(sub, email string) *httpx.RequestContext {
	return &httpx.RequestContext{Sub: sub, Email: email, EmailVerified: true, Issuer: ssoIssuer, Azp: "proxcloud-ui", SSOScope: true}
}

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	he, ok := err.(*httpx.HTTPError)
	if !ok || he.Status != status {
		t.Fatalf("want status %d, got %v", status, err)
	}
}

func TestSSODomainClaims(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	actor := &user.User{Sub: "actor"}
	a, b := e.org(t, "A", "owner-a"), e.org(t, "B", "owner-b")

	if _, err := e.svc.ClaimDomain(ctx, actor, a, "ops.test"); err == nil {
		t.Fatal("reserved domain accepted")
	}
	if _, err := e.svc.ClaimDomain(ctx, actor, a, "x.ops.test"); err == nil {
		t.Fatal("subdomain of a reserved domain accepted")
	}
	da, err := e.svc.ClaimDomain(ctx, actor, a, "shared.test")
	if err != nil {
		t.Fatal(err)
	}
	db, err := e.svc.ClaimDomain(ctx, actor, b, "shared.test")
	if err != nil {
		t.Fatal("a pending claim must not block another org:", err)
	}
	if da.Token == db.Token {
		t.Fatal("tokens must differ per claim")
	}
	if _, err := e.svc.VerifyDomain(ctx, actor, a, "shared.test"); err == nil {
		t.Fatal("verified without a record")
	}
	e.setTXT("shared.test", db.Token)
	if _, err := e.svc.VerifyDomain(ctx, actor, a, "shared.test"); err == nil {
		t.Fatal("verified with another org's token")
	}
	e.setTXT("shared.test", da.Token)

	// Both orgs have a valid record: the unique index lets exactly one win, even concurrently.
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, id := range []string{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, results[i] = e.svc.VerifyDomain(ctx, actor, id, "shared.test")
		}()
	}
	wg.Wait()
	if (results[0] == nil) == (results[1] == nil) {
		t.Fatalf("exactly one org must win: %v / %v", results[0], results[1])
	}
	loser := a
	if results[0] == nil {
		loser = b
	}
	if _, err := e.svc.ClaimDomain(ctx, actor, loser, "shared.test"); err == nil {
		// the loser already holds a pending row; the verified owner still refuses it
		t.Fatal("verified domain must refuse another org")
	} else {
		wantStatus(t, err, http.StatusConflict)
		if strings.Contains(err.Error(), "A") && strings.Contains(err.Error(), a) {
			t.Fatal("error names the other org")
		}
	}
}

func TestSSOConfigGuardsRoles(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	id := e.org(t, "A", "owner")
	if _, err := e.orgs.InsertRole(ctx, &org.Role{OrganizationID: id, Name: "WILD", Permissions: []string{"organization:*"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.orgs.InsertRole(ctx, &org.Role{OrganizationID: id, Name: "OK", Permissions: []string{"organization:read"}}); err != nil {
		t.Fatal(err)
	}
	base := sso.PutRequest{Protocol: "oidc", DiscoveryURL: e.kc.URL + "/x/.well-known/openid-configuration", ClientID: "c", ClientSecret: "s", Enabled: true}
	for name, mutate := range map[string]func(*sso.PutRequest){
		"owner default":  func(r *sso.PutRequest) { r.DefaultRole = rbac.RoleOwner },
		"admin default":  func(r *sso.PutRequest) { r.DefaultRole = rbac.RoleAdmin },
		"wildcard group": func(r *sso.PutRequest) { r.GroupRoleMap = map[string]string{"g": "WILD"} },
		"admin group":    func(r *sso.PutRequest) { r.GroupRoleMap = map[string]string{"g": rbac.RoleAdmin} },
		"unknown role":   func(r *sso.PutRequest) { r.DefaultRole = "NOPE" },
		"too many glass": func(r *sso.PutRequest) { r.BreakGlassSubs = []string{"a", "b", "c"} },
		"glass non owner": func(r *sso.PutRequest) {
			r.BreakGlassSubs = []string{"stranger"}
		},
		"enforce no domain": func(r *sso.PutRequest) { r.EnforceSSO, r.BreakGlassSubs = true, []string{"owner"} },
	} {
		req := base
		mutate(&req)
		if _, err := e.svc.Put(ctx, &user.User{Sub: "actor"}, id, req); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	e.verified(t, id, "a.test")
	if _, err := e.svc.Put(ctx, &user.User{Sub: "actor"}, id, sso.PutRequest{Protocol: "oidc", DiscoveryURL: base.DiscoveryURL, ClientID: "c", ClientSecret: "s", Enabled: true, EnforceSSO: true}); err == nil {
		t.Error("enforce without break-glass accepted")
	}
	p := e.configure(t, id, func(r *sso.PutRequest) { r.GroupRoleMap = map[string]string{"g": "OK"} })
	if strings.Contains(p.ClientSecretEnc, "s3cret") || p.ClientSecretEnc == "" {
		t.Fatalf("secret not encrypted: %q", p.ClientSecretEnc)
	}
	var stored struct {
		ClientSecretEnc string `json:"clientSecretEnc"`
	}
	if _, err := e.db.C("org_identity_provider").FindOne(ctx, pgdoc.M{"alias": p.Alias}, &stored); err != nil || strings.Contains(stored.ClientSecretEnc, "s3cret") {
		t.Fatalf("stored secret: %q %v", stored.ClientSecretEnc, err)
	}
	if e.kc.instances[p.Alias]["hideOnLogin"] != true {
		t.Fatal("broker must be hidden on the login page")
	}
}

func TestSSOGuardDomainGateAndBinding(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	acme, evil := e.org(t, "Acme", "acme-owner"), e.org(t, "Evil", "evil-owner")
	e.verified(t, acme, "acme.test")
	e.verified(t, evil, "evil.test")
	pa, pe := e.configure(t, acme, nil), e.configure(t, evil, nil)

	if c := e.svc.Guard(ctx, brokered("u1", pa.Alias, "alice@acme.test")); c != "" {
		t.Fatalf("own domain refused: %s", c)
	}
	if c := e.svc.Guard(ctx, brokered("u2", pe.Alias, "ceo@acme.test")); c != sso.RefusedDomain {
		t.Fatalf("foreign domain: %q", c)
	}
	unverified := brokered("u1", pa.Alias, "alice@acme.test")
	unverified.EmailVerified = false
	if c := e.svc.Guard(ctx, unverified); c != sso.RefusedDomain {
		t.Fatalf("unverified email: %q", c)
	}
	if c := e.svc.Guard(ctx, brokered("u3", "org-unknown", "a@acme.test")); c != sso.RefusedIdPDisabled {
		t.Fatalf("unknown alias: %q", c)
	}

	// Bound to acme: the evil IdP may not reach this account, even asserting a clean evil address.
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "bound", Email: "bob@acme.test", EmailVerified: true, IdP: pa.Alias}); err != nil {
		t.Fatal(err)
	}
	if c := e.svc.Guard(ctx, brokered("bound", pe.Alias, "bob@evil.test")); c != sso.RefusedIdPMismatch {
		t.Fatalf("bound account, other IdP: %q", c)
	}
	// Unbound local account outside the IdP's domains: the rewritten claim must not unlock it, and
	// this has to hold in the very first minute of the account's life (no cached negative).
	if c := e.svc.Guard(ctx, local("fresh", "fresh@plain.test")); c != "" {
		t.Fatalf("local user: %q", c)
	}
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "fresh", Email: "fresh@plain.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	if c := e.svc.Guard(ctx, brokered("fresh", pe.Alias, "fresh@evil.test")); c != sso.RefusedIdPMismatch {
		t.Fatalf("unbound local account, foreign IdP: %q", c)
	}
	// A local account inside the org's own domain may be claimed by that org's IdP.
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "linked", Email: "carol@acme.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	if c := e.svc.Guard(ctx, brokered("linked", pa.Alias, "carol@acme.test")); c != "" {
		t.Fatalf("own domain, local account: %q", c)
	}

	// Operator client: a brokered session is refused, a local one passes. Other realms are untouched.
	op := brokered("u1", pa.Alias, "alice@acme.test")
	op.Azp = "proxcloud-admin"
	if c := e.svc.Guard(ctx, op); c != sso.RefusedOperator {
		t.Fatalf("operator client: %q", c)
	}
	other := brokered("u1", pe.Alias, "x@acme.test")
	other.Issuer = "https://id.test/realms/operators"
	if c := e.svc.Guard(ctx, other); c != "" {
		t.Fatalf("other realm: %q", c)
	}
	// A token that cannot say whether it was brokered is refused.
	noScope := local("u9", "z@plain.test")
	noScope.SSOScope = false
	if c := e.svc.Guard(ctx, noScope); c != sso.RefusedScopeMissing {
		t.Fatalf("missing scope: %q", c)
	}
}

func TestSSOProvisionNeverOverwritesAndRechecksRole(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	id := e.org(t, "Acme", "owner")
	e.verified(t, id, "acme.test")
	role, err := e.orgs.InsertRole(ctx, &org.Role{OrganizationID: id, Name: "DEV", Permissions: []string{"organization:read"}})
	if err != nil {
		t.Fatal(err)
	}
	p := e.configure(t, id, func(r *sso.PutRequest) { r.GroupRoleMap = map[string]string{"devs": "DEV"} })

	alice := &user.User{Sub: "alice", Email: "alice@acme.test"}
	if err := e.svc.Provision(ctx, brokered("alice", p.Alias, alice.Email, "devs"), alice); err != nil {
		t.Fatal(err)
	}
	m, _ := e.orgs.FindMember(ctx, id, "alice")
	if m == nil || m.Role() != "DEV" {
		t.Fatalf("member: %+v", m)
	}
	if err := e.orgs.UpdateMemberRole(ctx, id, "alice", rbac.RoleMember); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Provision(ctx, brokered("alice", p.Alias, alice.Email, "devs"), alice); err != nil {
		t.Fatal(err)
	}
	if m, _ := e.orgs.FindMember(ctx, id, "alice"); m.Role() != rbac.RoleMember {
		t.Fatalf("existing membership overwritten: %s", m.Role())
	}

	// The mapped role turns into an admin role after configuration: nobody new gets it.
	role.Permissions = []string{"organization:read", "organization:manage_members"}
	if err := e.orgs.SaveRole(ctx, role); err != nil {
		t.Fatal(err)
	}
	bob := &user.User{Sub: "bob", Email: "bob@acme.test"}
	if err := e.svc.Provision(ctx, brokered("bob", p.Alias, bob.Email, "devs"), bob); err != nil {
		t.Fatal(err)
	}
	if m, _ := e.orgs.FindMember(ctx, id, "bob"); m != nil {
		t.Fatalf("role that became admin was granted: %+v", m)
	}
	// A local login provisions nothing.
	carol := &user.User{Sub: "carol", Email: "carol@acme.test"}
	if err := e.svc.Provision(ctx, local("carol", carol.Email), carol); err != nil {
		t.Fatal(err)
	}
	if m, _ := e.orgs.FindMember(ctx, id, "carol"); m != nil {
		t.Fatal("local login was provisioned")
	}
}

func TestSSOEnforceAndBreakGlass(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	id := e.org(t, "Acme", "owner")
	if _, err := e.orgs.AddMember(ctx, id, "outsider", rbac.RoleMember); err != nil {
		t.Fatal(err)
	}
	if _, err := e.orgs.AddMember(ctx, id, "second-owner", rbac.RoleOwner); err != nil {
		t.Fatal(err)
	}
	e.verified(t, id, "acme.test")
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "patuser", Email: "pat@acme.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.orgs.AddMember(ctx, id, "patuser", rbac.RoleMember); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.C("client_api_keys").InsertOne(ctx, pgdoc.M{"_id": "pkabc", "sub": "patuser", "secretKey": "x"}); err != nil {
		t.Fatal(err)
	}
	p := e.configure(t, id, func(r *sso.PutRequest) { r.EnforceSSO, r.BreakGlassSubs = true, []string{"owner"} })

	pat := &httpx.RequestContext{Sub: "patuser", Issuer: ssoIssuer, PAT: true}
	cases := []struct {
		name string
		rc   *httpx.RequestContext
		want string
	}{
		{"through the IdP", brokered("sso-user", p.Alias, "alice@acme.test"), ""},
		{"local in the domain", local("loc", "loc@acme.test"), sso.RefusedRequired},
		// Added by email, never through the IdP: the organization's rule is not theirs (see
		// TestSSOEnforcementDoesNotReachPeopleAnOrganizationMerelyAdded).
		{"local member with an outside address", local("outsider", "x@plain.test"), ""},
		{"unrelated local user", local("other", "x@plain.test"), ""},
		{"break-glass owner", local("owner", "boss@acme.test"), ""},
		{"second owner, not break-glass", local("second-owner", "two@acme.test"), sso.RefusedRequired},
		{"API token of a member", pat, sso.RefusedRequired},
	}
	for _, c := range cases {
		if got := e.svc.Guard(ctx, c.rc); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
	if n, _ := e.db.C("client_api_keys").Count(ctx, pgdoc.M{"sub": "patuser"}); n != 0 {
		t.Error("turning enforcement on must revoke member API tokens")
	}

	// A demoted break-glass owner loses the bypass immediately.
	if err := e.orgs.UpdateMemberRole(ctx, id, "owner", rbac.RoleMember); err != nil {
		t.Fatal(err)
	}
	if got := e.svc.Guard(ctx, local("owner", "boss@acme.test")); got != sso.RefusedRequired {
		t.Errorf("demoted owner: %q", got)
	}

	// Operator emergency stop: logins refused, enforcement lifted, and the org cannot undo it.
	if err := e.svc.OperatorSetDisabled(ctx, "op", id, true); err != nil {
		t.Fatal(err)
	}
	if got := e.svc.Guard(ctx, brokered("sso-user", p.Alias, "alice@acme.test")); got != sso.RefusedIdPDisabled {
		t.Errorf("disabled IdP: %q", got)
	}
	if got := e.svc.Guard(ctx, local("loc", "loc@acme.test")); got != "" {
		t.Errorf("enforcement must not outlive the IdP: %q", got)
	}
	if d := e.svc.Discover(ctx, "alice@acme.test"); d.Found {
		t.Error("disabled IdP discovered")
	}
	if e.kc.instances[p.Alias]["enabled"] != false {
		t.Error("Keycloak instance still on")
	}
	_, err := e.svc.Put(ctx, &user.User{Sub: "actor"}, id, sso.PutRequest{Protocol: "oidc", DiscoveryURL: e.kc.URL + "/x/.well-known/openid-configuration", ClientID: "c", Enabled: true})
	wantStatus(t, err, http.StatusForbidden)
}

// An organization adds a member by email, with no consent from that person. Enforcement by membership let any
// organization lock such a person out of every organization they belong to, and delete their API tokens, by adding
// them and switching enforcement on. Enforcement reaches only whom the organization has a claim on: accounts its
// IdP provisioned and addresses in its verified domains.
func TestSSOEnforcementDoesNotReachPeopleAnOrganizationMerelyAdded(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	keys := e.db.C("client_api_keys")
	tokens := func(sub string) int64 {
		n, err := keys.Count(ctx, pgdoc.M{"sub": sub})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	mint := func(sub string) {
		if _, err := keys.InsertOne(ctx, pgdoc.M{"sub": sub, "secretKey": "x"}); err != nil {
			t.Fatal(err)
		}
	}
	evil := e.org(t, "Evil", "evil-owner")
	e.verified(t, evil, "evil.test")
	p := e.configure(t, evil, nil) // on, not enforcing yet

	// The victim: their own address, their own account, a member of their own organization, an API token.
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "victim", Email: "v@victim.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	home := e.org(t, "Home", "victim")
	mint("victim")
	// Evil's own people: one in its domain, one its IdP provisioned who has since taken an outside address.
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "staff", Email: "s@evil.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "bound", Email: "b@evil.test", EmailVerified: true, IdP: p.Alias}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "bound", Email: "b@plain.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"victim", "staff", "bound"} {
		if _, err := e.orgs.AddMember(ctx, evil, sub, rbac.RoleMember); err != nil { // what POST /organizations/{id}/member does
			t.Fatal(err)
		}
	}
	mint("staff")
	mint("bound")

	e.configure(t, evil, func(r *sso.PutRequest) { r.EnforceSSO, r.BreakGlassSubs = true, []string{"evil-owner"} })

	if got := e.svc.Guard(ctx, local("victim", "v@victim.test")); got != "" {
		t.Fatalf("a person the organization merely added is locked out: %q", got)
	}
	if got := e.svc.Guard(ctx, &httpx.RequestContext{Sub: "victim", Issuer: ssoIssuer, PAT: true}); got != "" {
		t.Fatalf("their API token is refused: %q", got)
	}
	if tokens("victim") != 1 {
		t.Fatal("turning enforcement on deleted the API tokens of a person the organization merely added")
	}
	// Enforcement still holds for the organization's own people, with a password and with a token.
	if got := e.svc.Guard(ctx, local("staff", "s@evil.test")); got != sso.RefusedRequired {
		t.Fatalf("a member in the verified domain: %q", got)
	}
	if got := e.svc.Guard(ctx, local("bound", "b@plain.test")); got != sso.RefusedRequired {
		t.Fatalf("an account the IdP provisioned, with an outside address: %q", got)
	}
	if got := e.svc.Guard(ctx, &httpx.RequestContext{Sub: "bound", Issuer: ssoIssuer, PAT: true}); got != sso.RefusedRequired {
		t.Fatalf("the API token of an account the IdP provisioned: %q", got)
	}
	if got := e.svc.Guard(ctx, brokered("bound", p.Alias, "b@evil.test")); got != "" {
		t.Fatalf("through the IdP: %q", got)
	}
	if tokens("staff") != 0 || tokens("bound") != 0 {
		t.Fatalf("enforcement left the tokens of the organization's own people: staff=%d bound=%d", tokens("staff"), tokens("bound"))
	}

	// Removal: the organization's own people lose their tokens, the person it merely added keeps theirs.
	mint("staff")
	for _, sub := range []string{"victim", "staff"} {
		if err := e.orgs.RemoveMember(ctx, evil, sub); err != nil {
			t.Fatal(err)
		}
		e.svc.OnMemberRemoved(ctx, evil, sub)
	}
	if tokens("victim") != 1 {
		t.Fatal("removing a merely added person deleted their API tokens")
	}
	if tokens("staff") != 0 {
		t.Fatal("removing a covered member kept their API tokens")
	}
	if m, _ := e.orgs.FindMember(ctx, home, "victim"); m == nil {
		t.Fatal("the victim's own organization membership changed")
	}
}

func TestSSODiscoverReconcileDelete(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	id := e.org(t, "Acme", "owner")
	if d := e.svc.Discover(ctx, "a@acme.test"); d.Found {
		t.Fatal("found before anything exists")
	}
	if _, err := e.svc.ClaimDomain(ctx, &user.User{Sub: "actor"}, id, "acme.test"); err != nil {
		t.Fatal(err)
	}
	p := e.configure(t, id, nil)
	if d := e.svc.Discover(ctx, "a@acme.test"); d.Found {
		t.Fatal("unverified domain discovered")
	}
	e.verified(t, id, "acme.test")
	d := e.svc.Discover(ctx, "a@ACME.test")
	if !d.Found || d.Alias != p.Alias || strings.Contains(d.Alias, id) {
		t.Fatalf("discover: %+v", d)
	}

	// A broker lost from Keycloak comes back from the stored secret.
	e.kc.mu.Lock()
	delete(e.kc.instances, p.Alias)
	e.kc.mu.Unlock()
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	cfg, ok := e.kc.instances[p.Alias]["config"].(map[string]any)
	if !ok || cfg["clientSecret"] != "s3cret" {
		t.Fatalf("recreated with config %v", e.kc.instances[p.Alias])
	}

	// Delete removes the broker and releases the bindings.
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "bound", Email: "b@acme.test", EmailVerified: true, IdP: p.Alias}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Delete(ctx, &user.User{Sub: "actor"}, id); err != nil {
		t.Fatal(err)
	}
	if _, found := e.kc.instances[p.Alias]; found {
		t.Fatal("broker left in Keycloak")
	}
	if u, _ := e.users.FindBySub(ctx, "bound"); u.SSOAlias != "" {
		t.Fatalf("binding kept: %s", u.SSOAlias)
	}
}

// An organization's provider goes through the realm job's first-login flow when the realm has it. Before the
// realm job ran it gets Keycloak's stock flow (naming a missing flow would fail every save), and the reconcile
// moves it once the flow exists, never back. Trust Email stays what the organization's form says.
func TestSSOOrganizationProviderFirstLoginFlow(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	id := e.org(t, "Acme", "owner")
	p := e.configure(t, id, nil) // the realm job has not run
	instance := func() map[string]any {
		e.kc.mu.Lock()
		defer e.kc.mu.Unlock()
		return e.kc.instances[p.Alias]
	}
	setFlows := func(flows ...string) {
		e.kc.mu.Lock()
		defer e.kc.mu.Unlock()
		e.kc.flows = flows
	}

	if got := instance(); got["firstBrokerLoginFlowAlias"] != "first broker login" || got["trustEmail"] != true {
		t.Fatalf("flow missing: %v %v", got["firstBrokerLoginFlowAlias"], got["trustEmail"])
	}
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := instance()["firstBrokerLoginFlowAlias"]; got != "first broker login" {
		t.Fatalf("named a missing flow: %v", got)
	}

	setFlows("first broker login", "proxcloud first login", "proxcloud post login")
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := instance(); got["firstBrokerLoginFlowAlias"] != "proxcloud first login" || got["trustEmail"] != true || got["postBrokerLoginFlowAlias"] != nil {
		t.Fatalf("not moved: %v", got)
	}

	// An instance from before the platform hid it from the account console's list of providers to link, and nothing else.
	if got := instance()["config"].(map[string]any); got["showInAccountConsole"] != "WHEN_LINKED" {
		t.Fatalf("a new instance: %v", got)
	}
	e.kc.mu.Lock()
	delete(e.kc.instances[p.Alias]["config"].(map[string]any), "showInAccountConsole")
	e.kc.mu.Unlock()
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := instance()["config"].(map[string]any); got["showInAccountConsole"] != "WHEN_LINKED" || got["clientId"] == nil {
		t.Fatalf("an older instance after the reconcile: %v", got)
	}

	setFlows() // gone: never back to the stock flow
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := instance()["firstBrokerLoginFlowAlias"]; got != "proxcloud first login" {
		t.Fatalf("moved back: %v", got)
	}

	setFlows("first broker login", "proxcloud first login")
	e.kc.mu.Lock()
	e.kc.flowsDeny = true // unreadable, then a save: never back to the stock flow
	e.kc.mu.Unlock()
	e.configure(t, id, nil)
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := instance()["firstBrokerLoginFlowAlias"]; got != "proxcloud first login" {
		t.Fatalf("moved back by a save with the flows unreadable: %v", got)
	}
	e.kc.mu.Lock()
	e.kc.flowsDeny = false
	e.kc.mu.Unlock()

	setFlows("first broker login", "proxcloud first login")
	e.configure(t, id, func(r *sso.PutRequest) { r.TrustEmail = false })
	if got := instance(); got["firstBrokerLoginFlowAlias"] != "proxcloud first login" || got["trustEmail"] != false {
		t.Fatalf("a save: %v %v", got["firstBrokerLoginFlowAlias"], got["trustEmail"])
	}
}

// The projects new SSO members join: a PUT that leaves defaultProjectIds out keeps the stored list
// (a client that does not know the field must not wipe it), [] clears it, and only projects of the
// organization are taken.
func TestSSODefaultProjectsKeptClearedAndChecked(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	a, b := e.org(t, "A", "owner-a"), e.org(t, "B", "owner-b")
	for id, orgID := range map[string]string{"pa1": a, "pa2": a, "pb1": b} {
		if _, err := e.db.C("project").InsertOne(ctx, pgdoc.M{"_id": id, "organizationId": orgID, "name": id}); err != nil {
			t.Fatal(err)
		}
	}
	r := chi.NewRouter()
	sso.NewHandler(e.svc, org.NewPolicy(e.orgs), e.users, ssoIssuer, nil).Routes(r)
	put := func(extra string) (int, []string) {
		t.Helper()
		body := `{"protocol":"oidc","discoveryUrl":"` + e.kc.URL + `/x/.well-known/openid-configuration","clientId":"c","clientSecret":"s","enabled":true` + extra + `}`
		req := httptest.NewRequest(http.MethodPut, "/organizations/"+a+"/sso", strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "owner-a", Email: "owner@a.test", EmailVerified: true}))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var out struct {
			Data struct {
				DefaultProjectIDs []string `json:"defaultProjectIds"`
			} `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out.Data.DefaultProjectIDs
	}
	stored := func() []string {
		t.Helper()
		p, err := e.repo.ProviderForOrg(ctx, a)
		if err != nil || p == nil {
			t.Fatalf("provider: %v", err)
		}
		return p.DefaultProjectIDs
	}

	if code, got := put(`,"defaultProjectIds":["pa1","pa2"]`); code != http.StatusOK || len(got) != 2 {
		t.Fatalf("set: %d %v", code, got)
	}
	if code, got := put(``); code != http.StatusOK || len(got) != 2 || len(stored()) != 2 {
		t.Fatalf("a PUT without the field must keep the list: %d %v stored %v", code, got, stored())
	}
	if code, _ := put(`,"defaultProjectIds":["pa1","pb1"]`); code != http.StatusBadRequest {
		t.Fatalf("another organization's project: want 400, got %d", code)
	}
	if code, _ := put(`,"defaultProjectIds":["nope"]`); code != http.StatusBadRequest {
		t.Fatalf("unknown project: want 400, got %d", code)
	}
	if got := stored(); len(got) != 2 {
		t.Fatalf("a refused PUT changed the list: %v", got)
	}
	if code, got := put(`,"defaultProjectIds":[]`); code != http.StatusOK || len(got) != 0 || len(stored()) != 0 {
		t.Fatalf("[] must clear the list: %d %v stored %v", code, got, stored())
	}
}

// First sign-in joins the default projects that are still the organization's: one moved or deleted
// since is left out, and with none left the person joins no project (nil would mean every project).
// Someone already in the organization is not added again.
func TestSSOProvisionDefaultProjectsStillInOrg(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	a, b := e.org(t, "Acme", "owner"), e.org(t, "Other", "owner-b")
	for _, id := range []string{"p1", "p2", "p3"} {
		if _, err := e.db.C("project").InsertOne(ctx, pgdoc.M{"_id": id, "organizationId": a, "name": id}); err != nil {
			t.Fatal(err)
		}
	}
	ids := []string{"p1", "p2"}
	p := e.configure(t, a, func(r *sso.PutRequest) { r.DefaultProjectIDs = &ids })
	if _, err := e.db.C("project").SetFieldsOne(ctx, pgdoc.M{"_id": "p2"}, pgdoc.M{"organizationId": b}, nil); err != nil {
		t.Fatal(err)
	}
	provision := func(sub string) ([]string, bool) {
		t.Helper()
		if err := e.svc.Provision(ctx, brokered(sub, p.Alias, sub+"@acme.test"), &user.User{Sub: sub, Email: sub + "@acme.test"}); err != nil {
			t.Fatal(err)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		got, ok := e.added[sub]
		delete(e.added, sub)
		return got, ok
	}

	if got, _ := provision("alice"); !slices.Equal(got, []string{"p1"}) {
		t.Fatalf("moved project not left out: %v", got)
	}
	if got, ok := provision("alice"); ok {
		t.Fatalf("an existing member joined projects again: %v", got)
	}
	if _, err := e.db.C("project").DeleteOne(ctx, pgdoc.M{"_id": "p1"}); err != nil {
		t.Fatal(err)
	}
	if got, ok := provision("bob"); ok && (got == nil || len(got) > 0) {
		t.Fatalf("no default project left, yet asked for %v (nil is every project)", got)
	}
}
