//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/sso"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
)

// handMade is a provider for everybody as an operator may leave it in Keycloak: Trust Email the wrong way
// round, sync mode Force, link only, tokens stored, the stock first-login flow, no post-login flow.
func handMade(alias, kind string, cfg map[string]any) map[string]any {
	c := map[string]any{"syncMode": "FORCE", "clientId": "id-" + alias, "clientSecret": "**********"}
	for k, v := range cfg {
		c[k] = v
	}
	return map[string]any{"alias": alias, "providerId": kind, "displayName": alias, "enabled": true, "trustEmail": kind != "google",
		"linkOnly": true, "storeToken": true, "firstBrokerLoginFlowAlias": "first broker login", "config": c}
}

// put stores instances in the fake Keycloak, deep copies so the test keeps what it wrote.
func (e *ssoEnv) put(reps ...map[string]any) {
	e.kc.mu.Lock()
	defer e.kc.mu.Unlock()
	for _, rep := range reps {
		e.kc.instances[rep["alias"].(string)] = clone(rep)
	}
}

func (e *ssoEnv) instance(alias string) map[string]any {
	e.kc.mu.Lock()
	defer e.kc.mu.Unlock()
	return clone(e.kc.instances[alias])
}

func clone(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func (e *ssoEnv) pinEvents(t *testing.T, alias string) []pgdoc.M {
	t.Helper()
	var out []pgdoc.M
	if err := e.db.C("auditEvent").Find(context.Background(), pgdoc.M{"action": "sso.platform_provider_pinned", "resourceId": alias}, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// At start and in the reconcile loop the API writes back the pinned fields of every provider for
// everybody of kind google, microsoft and github, and audits each change with the value it replaced.
// The tenant, the client and every other kind stay as the operator left them.
func TestSSOPinsProvidersForEverybody(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	e.kc.flows = []string{"first broker login", "proxcloud first login", "proxcloud post login"}
	e.kc.realm = map[string]any{"verifyEmail": false, "registrationAllowed": false, "smtpServer": map[string]any{}}
	corp := handMade("corp", "oidc", nil)
	org := handMade("org-aaaaaaaaaaaa", "oidc", nil)
	orgGoogle := handMade("org-bbbbbbbbbbbb", "google", nil) // an organization's, of a pinned kind
	e.put(handMade("google", "google", nil), handMade("microsoft", "microsoft", map[string]any{"tenantId": "common"}),
		handMade("github", "github", nil), corp, org, orgGoogle)

	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	for _, alias := range []string{"google", "microsoft", "github"} {
		rep := e.instance(alias)
		cfg := rep["config"].(map[string]any)
		if rep["firstBrokerLoginFlowAlias"] != "proxcloud first login" || rep["postBrokerLoginFlowAlias"] != "proxcloud post login" ||
			rep["trustEmail"] != (alias == "google") || rep["linkOnly"] != false || rep["storeToken"] != false || rep["enabled"] != true ||
			cfg["syncMode"] != "IMPORT" || cfg["loginHint"] != "true" || cfg["showInAccountConsole"] != "WHEN_LINKED" || cfg["clientId"] != "id-"+alias || cfg["clientSecret"] != "**********" {
			t.Errorf("%s not pinned as it should be: %v", alias, rep)
		}
		if claim := cfg["filteredByClaim"] == "true" && cfg["claimFilterName"] == "email_verified" && cfg["claimFilterValue"] == "true"; claim != (alias == "google") {
			t.Errorf("%s: essential claim email_verified %v", alias, claim)
		}
	}
	if cfg := e.instance("microsoft")["config"].(map[string]any); cfg["tenantId"] != "common" {
		t.Errorf("the tenant was rewritten: %v", cfg["tenantId"])
	}
	for alias, want := range map[string]map[string]any{"corp": corp, "org-aaaaaaaaaaaa": org, "org-bbbbbbbbbbbb": orgGoogle} {
		if got := e.instance(alias); !reflect.DeepEqual(got, want) {
			t.Errorf("an instance outside the three kinds, or an organization's, was changed: %s %v", alias, got)
		}
	}

	evs := e.pinEvents(t, "google")
	if len(evs) != 1 {
		t.Fatalf("google: %d audit events, want 1", len(evs))
	}
	old := map[string]any{}
	for _, c := range evs[0]["changes"].([]any) {
		c := c.(map[string]any)
		old[c["field"].(string)] = c["oldValue"]
	}
	for field, v := range map[string]any{"trustEmail": false, "config.syncMode": "FORCE", "firstBrokerLoginFlowAlias": "first broker login",
		"linkOnly": true, "storeToken": true, "config.filteredByClaim": nil, "config.loginHint": nil, "postBrokerLoginFlowAlias": nil} {
		if o, ok := old[field]; !ok || o != v {
			t.Errorf("google audit: %s old value %v (present %v), want %v; all: %v", field, o, ok, v, old)
		}
	}
	if len(e.pinEvents(t, "microsoft")) != 1 || len(e.pinEvents(t, "github")) != 1 || len(e.pinEvents(t, "corp")) != 0 {
		t.Error("one audit event per pinned instance, none for another kind")
	}

	// Nothing changed since: nothing written, nothing audited.
	puts := e.kc.puts
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if e.kc.puts != puts || len(e.pinEvents(t, "google")) != 1 {
		t.Errorf("a second reconcile wrote %d instances", e.kc.puts-puts)
	}

	// The operator sets Trust Email on GitHub by hand; the next reconcile sets it back, audited.
	gh := e.instance("github")
	gh["trustEmail"] = true
	e.put(gh)
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if e.instance("github")["trustEmail"] != false || len(e.pinEvents(t, "github")) != 2 {
		t.Errorf("Trust Email on GitHub not set back and audited: %v", e.instance("github"))
	}
}

// A realm without the product's flows (an API that starts before the realm job, or a site with the job
// off): the provider keeps the flow it has, the rest is pinned, and the operator's list says why. With
// "Verify email" on, Microsoft and GitHub are turned off, audited; Google stays on.
func TestSSOPinsFlowMissingAndVerifyEmail(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	e.kc.flows = []string{"first broker login"}
	e.kc.realm = map[string]any{"verifyEmail": true, "registrationAllowed": true, "smtpServer": map[string]any{"host": "smtp.example.test"}}
	e.put(handMade("google", "google", nil), handMade("microsoft", "microsoft", map[string]any{"tenantId": "consumers"}), handMade("github", "github", nil),
		handMade("org-aaaaaaaaaaaa", "oidc", nil))

	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	g := e.instance("google")
	if g["firstBrokerLoginFlowAlias"] != "first broker login" || g["postBrokerLoginFlowAlias"] != nil || g["trustEmail"] != true || g["enabled"] != true {
		t.Errorf("flow missing: google %v", g)
	}
	for _, alias := range []string{"microsoft", "github"} {
		if e.instance(alias)["enabled"] != false {
			t.Errorf("Verify email on: %s still enabled", alias)
		}
		evs, found := e.pinEvents(t, alias), false
		for _, ev := range evs {
			for _, c := range ev["changes"].([]any) {
				c := c.(map[string]any)
				found = found || (c["field"] == "enabled" && c["oldValue"] == true && c["newValue"] == false)
			}
		}
		if len(evs) != 1 || !found {
			t.Errorf("%s: turning it off is not audited: %v", alias, evs)
		}
	}
}

// The guard takes a provider of the three kinds whose Trust Email or sync mode was changed by hand for
// one turned off, until the reconcile sets them back; another kind has nothing pinned. #682's rows are
// in TestSSOGuardRealmLevelProviders.
func TestSSOGuardPinnedFields(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	pinned := func(alias, kind string, edit func(rep, cfg map[string]any)) map[string]any {
		rep := handMade(alias, kind, nil)
		rep["trustEmail"], rep["linkOnly"], rep["storeToken"] = kind == "google", false, false
		rep["config"].(map[string]any)["syncMode"] = "IMPORT"
		if edit != nil {
			edit(rep, rep["config"].(map[string]any))
		}
		return rep
	}
	e.put(pinned("google", "google", nil), pinned("github", "github", nil),
		pinned("google-trust-off", "google", func(rep, _ map[string]any) { rep["trustEmail"] = false }),
		pinned("microsoft-trust-on", "microsoft", func(rep, _ map[string]any) { rep["trustEmail"] = true }),
		pinned("github-force", "github", func(_, cfg map[string]any) { cfg["syncMode"] = "FORCE" }),
		pinned("github-legacy", "github", func(_, cfg map[string]any) { cfg["syncMode"] = "LEGACY" }),
		handMade("corp", "oidc", nil)) // Trust Email on, Force: not a kind the product pins
	rows := map[string]string{"google": "", "github": "", "corp": "", "google-trust-off": sso.RefusedIdPDisabled,
		"microsoft-trust-on": sso.RefusedIdPDisabled, "github-force": sso.RefusedIdPDisabled, "github-legacy": sso.RefusedIdPDisabled}
	check := func(when string) {
		t.Helper()
		for alias, want := range rows {
			if got := e.svc.Guard(ctx, brokered("p-"+alias, alias, "p-"+alias+"@mail.test")); got != want {
				t.Errorf("%s, %s: %q, want %q", when, alias, got, want)
			}
		}
	}
	check("no organization provider")
	id := e.org(t, "Acme", "owner")
	e.verified(t, id, "acme.test")
	e.configure(t, id, nil)
	check("next to an organization provider")
}

// M7 point 8: an account a provider for everybody made for an address in the verified domain of an
// organization that enforces SSO can never be used (sso_required) and holds the address against the
// person's own provider. The sweep removes it when it holds nothing: no ProxCloud user, no credential,
// no second link. Nothing is removed while no organization enforces.
func TestSSOSweepPlatformAccountsInEnforcedDomain(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	rep := handMade("google", "google", nil)
	rep["trustEmail"], rep["config"].(map[string]any)["syncMode"] = true, "IMPORT"
	e.put(rep, handMade("github", "github", nil))
	strict, open := e.org(t, "Strict", "strict-owner"), e.org(t, "Open", "open-owner")
	e.verified(t, strict, "strict.test")
	e.verified(t, open, "open.test")
	e.configure(t, open, nil)
	e.kc.users = map[string]*fakeKCUser{
		"empty":  {email: "empty@strict.test", links: []string{"google"}},
		"row":    {email: "row@strict.test", links: []string{"google"}},
		"cred":   {email: "cred@strict.test", links: []string{"google"}, creds: 1},
		"second": {email: "second@strict.test", links: []string{"google", "github"}},
		"open":   {email: "dave@open.test", links: []string{"google"}},
		"gmail":  {email: "g@mail.test", links: []string{"google"}},
	}
	if _, err := e.users.FromClaims(ctx, user.Claims{Sub: "row", Email: "row@strict.test", EmailVerified: true, IdP: "google"}); err != nil {
		t.Fatal(err)
	}
	all := []string{"cred", "empty", "gmail", "open", "own", "row", "second"}
	left := func() []string {
		e.kc.mu.Lock()
		defer e.kc.mu.Unlock()
		var out []string
		for id := range e.kc.users {
			out = append(out, id)
		}
		slices.Sort(out)
		return out
	}

	// An empty account the enforcing organization's own provider made in its own domain stays.
	own := e.configure(t, strict, nil).Alias
	e.kc.mu.Lock()
	e.kc.users["own"] = &fakeKCUser{email: "own@strict.test", links: []string{own}}
	e.kc.mu.Unlock()
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := left(); !slices.Equal(got, all) {
		t.Fatalf("no organization enforces: removed %v", got)
	}

	e.configure(t, strict, func(r *sso.PutRequest) { r.EnforceSSO, r.BreakGlassSubs = true, []string{"strict-owner"} })
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := left(); !slices.Equal(got, []string{"cred", "gmail", "open", "own", "row", "second"}) {
		t.Fatalf("after the sweep: %v", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var evs []pgdoc.M
		if err := e.db.C("auditEvent").Find(ctx, pgdoc.M{"action": "sso.foreign_user_removed", "resourceId": "google"}, &evs); err != nil {
			t.Fatal(err)
		}
		if len(evs) == 1 && evs[0]["organizationId"] == strict {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("removal not audited under the enforcing organization: %v", evs)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// More accounts than one page: the one Keycloak lists last is removed too.
	e.kc.mu.Lock()
	for i := range 1000 {
		e.kc.users[fmt.Sprintf("other-%04d", i)] = &fakeKCUser{email: fmt.Sprintf("other-%04d@mail.test", i), links: []string{"google"}}
	}
	e.kc.users["zz"] = &fakeKCUser{email: "zz@strict.test", links: []string{"google"}}
	e.kc.mu.Unlock()
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if got := left(); len(got) != 1006 || slices.Contains(got, "zz") {
		t.Errorf("1001 accounts on google: zz kept or another removed, %d left", len(got))
	}
}

// The operator's read-only list and the public buttons.
func TestSSOPlatformListAndPublicProviders(t *testing.T) {
	e := newSSOEnv(t)
	ctx := context.Background()
	e.kc.flows = []string{"first broker login"}
	e.kc.realm = map[string]any{"verifyEmail": true, "registrationAllowed": true, "smtpServer": map[string]any{}}
	hidden := handMade("google-hidden", "google", nil)
	hidden["hideOnLogin"] = true
	off := handMade("google-off", "google", nil)
	off["enabled"] = false
	orgGoogle := handMade("org-bbbbbbbbbbbb", "google", nil) // as if pinned: only its namespace keeps it off the list
	orgGoogle["trustEmail"], orgGoogle["config"].(map[string]any)["syncMode"] = true, "IMPORT"
	e.put(handMade("google", "google", nil), hidden, off, handMade("microsoft", "microsoft", nil), handMade("corp", "oidc", nil),
		handMade("org-aaaaaaaaaaaa", "oidc", nil), orgGoogle)
	e.kc.users = map[string]*fakeKCUser{"a": {email: "a@mail.test", links: []string{"google"}}, "b": {email: "b@mail.test", links: []string{"google", "corp"}}}

	// Before the first reconcile Google's Trust Email is off: no button, refused.
	if got := e.svc.PublicProviders(ctx); len(got) != 0 {
		t.Errorf("buttons before the pins: %v", got)
	}
	v, err := e.svc.PlatformList(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p := find(v.Providers, "google"); p == nil || p.State != "refused" || p.Button {
		t.Errorf("google before the pins: %+v", p)
	}
	if err := e.svc.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err = e.svc.PlatformList(ctx); err != nil {
		t.Fatal(err)
	}
	if len(v.Providers) != 5 {
		t.Fatalf("an organization's provider in the list, or one missing: %+v", v.Providers)
	}
	for alias, want := range map[string]struct {
		state         string
		button        bool
		linked        int
		warningsAbout []string
	}{
		"google":        {"on", true, 2, []string{"ProxCloud set back "}},
		"google-hidden": {"on", false, 0, nil},
		"google-off":    {"off", false, 0, nil},
		"microsoft":     {"off", false, 0, []string{"Turned off by ProxCloud while the realm has Verify email on", "Tenant common, not consumers"}},
		"corp":          {"on", false, 1, []string{"Not a kind ProxCloud pins"}},
	} {
		p := find(v.Providers, alias)
		if p == nil || p.State != want.state || p.Button != want.button || p.LinkedAccounts != want.linked {
			t.Errorf("%s: %+v, want %+v", alias, p, want)
			continue
		}
		for _, w := range want.warningsAbout {
			if !slices.ContainsFunc(p.Warnings, func(s string) bool { return len(s) >= len(w) && s[:len(w)] == w }) {
				t.Errorf("%s: no warning %q in %v", alias, w, p.Warnings)
			}
		}
	}
	for _, w := range []string{`The realm has no flow "proxcloud first login"`, `The realm has no flow "proxcloud post login"`, "Password registration is on and the realm has no mail server"} {
		if !slices.ContainsFunc(v.Warnings, func(s string) bool { return len(s) >= len(w) && s[:len(w)] == w }) {
			t.Errorf("no warning %q in %v", w, v.Warnings)
		}
	}

	// A mail server while an organization's provider is on the stock flow.
	e.kc.realm = map[string]any{"verifyEmail": false, "smtpServer": map[string]any{"host": "smtp.example.test"}}
	if v, err = e.svc.PlatformList(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(v.Warnings, func(s string) bool { return s[:len("The realm has a mail server")] == "The realm has a mail server" }) {
		t.Errorf("no mail-server warning: %v", v.Warnings)
	}

	// Without view-realm the list says what is not checked.
	e.kc.realm = map[string]any{"id": "customers"}
	if v, err = e.svc.PlatformList(ctx); err != nil || len(v.Warnings) == 0 || v.Warnings[0][:len("The service account")] != "The service account" {
		t.Errorf("without view-realm: %+v %v", v, err)
	}

	// The public list is kept a minute: a fresh service reads the pinned realm. A caller that hangs up
	// while it is read does not empty it for the next one.
	fresh := restartedSSOService(t, e, e.kc.URL)
	gone, cancel := context.WithCancel(ctx)
	cancel()
	fresh.PublicProviders(gone)
	if got := fresh.PublicProviders(ctx); len(got) != 1 || got[0] != (sso.PublicProvider{Alias: "google", Name: "google", Kind: "google"}) {
		t.Errorf("buttons: %+v", got)
	}
}

func find(ps []sso.PlatformProvider, alias string) *sso.PlatformProvider {
	for i := range ps {
		if ps[i].Alias == alias {
			return &ps[i]
		}
	}
	return nil
}
