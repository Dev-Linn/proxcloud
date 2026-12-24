package sso

import (
	"testing"
)

// hostile is an instance as an operator may leave it by hand: Trust Email the wrong way round, sync
// mode Force, link only, tokens stored, Keycloak's stock first-login flow and no post-login flow.
func hostile(kind string, cfg map[string]any) map[string]any {
	c := map[string]any{"syncMode": "FORCE", "clientId": "id", "clientSecret": "**********"}
	for k, v := range cfg {
		c[k] = v
	}
	return map[string]any{"alias": kind, "providerId": kind, "enabled": true, "trustEmail": kind != "google",
		"linkOnly": true, "storeToken": true, "firstBrokerLoginFlowAlias": stockFirstLogin, "config": c}
}

var bothFlows = map[string]bool{flowFirstLogin: true, flowPostLogin: true, stockFirstLogin: true}

type token struct {
	verified bool // the provider says the address is verified
	work     bool // a Microsoft work or school account
}

type holder struct {
	exists, proven, otp, sameAlias bool // sameAlias: the account already has another identity of this provider
}

// keycloak is what Keycloak 26.8.2 does at a first sign-in through the instance (lab LK1 L1 and L3; K1 of
// the security review: with sync mode Import neither a later sign-in nor a link changes the address or
// its flag). The pins decide the instance; the linking table rests on these few rules.
func keycloak(rep map[string]any, t token, h holder) string {
	cfg := cfgOf(rep)
	switch {
	case t.work && str(cfg["tenantId"]) == "consumers":
		return "cannot arrive"
	case cfg["filteredByClaim"] == "true" && cfg["claimFilterName"] == "email_verified" && cfg["claimFilterValue"] == "true" && !t.verified:
		return "refused, no account, no link"
	case !h.exists && rep["trustEmail"] == true && t.verified:
		return "new proven account"
	case !h.exists:
		return "new unproven account"
	case str(rep["firstBrokerLoginFlowAlias"]) != flowFirstLogin || str(cfg["syncMode"]) != "IMPORT":
		return "unsafe"
	case h.sameAlias:
		return "refused, already linked"
	case h.otp && str(rep["postBrokerLoginFlowAlias"]) == flowPostLogin:
		return "linked after a sign-in to the account with its one-time code, flag kept"
	case h.otp:
		return "unsafe"
	}
	return "linked after a sign-in to the account, flag kept"
}

// The linking table of the docs (self-hosting, Single Sign-On, "What an address proves"), one row per
// cell, on instances that started hostile and were pinned. Then the conditions of a silent link: none
// links without a sign-in to the account.
func TestLinkingTable(t *testing.T) {
	const linked, proven, unproven = "linked after a sign-in to the account, flag kept", "new proven account", "new unproven account"
	none, provenHolder, unprovenHolder := holder{}, holder{exists: true, proven: true}, holder{exists: true}
	cells := []struct {
		row, column string
		kind        string
		cfg         map[string]any
		tok         token
		h           holder
		want        string
	}{
		{"Google, gmail.com or Workspace, verified", "no account holds E", "google", nil, token{verified: true}, none, proven},
		{"Google, gmail.com or Workspace, verified", "a proven account holds E", "google", nil, token{verified: true}, provenHolder, linked},
		{"Google, gmail.com or Workspace, verified", "an unproven account holds E", "google", nil, token{verified: true}, unprovenHolder, linked},
		{"Google, another address, verified (R1)", "no account holds E", "google", nil, token{verified: true}, none, proven},
		{"Google, another address, verified (R1)", "a proven account holds E", "google", nil, token{verified: true}, provenHolder, linked},
		{"Google, another address, verified (R1)", "an unproven account holds E", "google", nil, token{verified: true}, unprovenHolder, linked},
		{"Google, not verified", "no account holds E", "google", nil, token{}, none, "refused, no account, no link"},
		{"Google, not verified", "a proven account holds E", "google", nil, token{}, provenHolder, "refused, no account, no link"},
		{"Google, not verified", "an unproven account holds E", "google", nil, token{}, unprovenHolder, "refused, no account, no link"},
		{"Microsoft personal (tenant consumers)", "no account holds E", "microsoft", map[string]any{"tenantId": "consumers"}, token{verified: true}, none, unproven},
		{"Microsoft personal (tenant consumers)", "a proven account holds E", "microsoft", map[string]any{"tenantId": "consumers"}, token{verified: true}, provenHolder, linked},
		{"Microsoft personal (tenant consumers)", "an unproven account holds E", "microsoft", map[string]any{"tenantId": "consumers"}, token{verified: true}, unprovenHolder, linked},
		{"Microsoft work or school, tenant consumers", "no account holds E", "microsoft", map[string]any{"tenantId": "consumers"}, token{verified: true, work: true}, none, "cannot arrive"},
		{"Microsoft work or school, tenant consumers", "a proven account holds E", "microsoft", map[string]any{"tenantId": "consumers"}, token{verified: true, work: true}, provenHolder, "cannot arrive"},
		{"Microsoft work or school, tenant consumers", "an unproven account holds E", "microsoft", map[string]any{"tenantId": "consumers"}, token{verified: true, work: true}, unprovenHolder, "cannot arrive"},
		{"Microsoft work or school, another tenant (warned)", "no account holds E", "microsoft", map[string]any{"tenantId": "common"}, token{verified: true, work: true}, none, unproven},
		{"Microsoft work or school, another tenant (warned)", "a proven account holds E", "microsoft", map[string]any{"tenantId": "common"}, token{verified: true, work: true}, provenHolder, linked},
		{"Microsoft work or school, another tenant (warned)", "an unproven account holds E", "microsoft", map[string]any{"tenantId": "common"}, token{verified: true, work: true}, unprovenHolder, linked},
		{"GitHub", "no account holds E", "github", nil, token{verified: true}, none, unproven},
		{"GitHub", "a proven account holds E", "github", nil, token{verified: true}, provenHolder, linked},
		{"GitHub", "an unproven account holds E", "github", nil, token{verified: true}, unprovenHolder, linked},
		// M3: none of these links silently.
		{"no silent link", "a second identity of the same provider", "google", nil, token{verified: true}, holder{exists: true, proven: true, sameAlias: true}, "refused, already linked"},
		{"no silent link", "an account with a one-time code", "google", nil, token{verified: true}, holder{exists: true, proven: true, otp: true}, "linked after a sign-in to the account with its one-time code, flag kept"},
		{"no silent link", "an unproven account", "github", nil, token{verified: true}, unprovenHolder, linked},
		{"no silent link", "an account an organization's provider made (the guard then answers sso_idp_mismatch)", "google", nil, token{verified: true}, provenHolder, linked},
	}
	for _, c := range cells {
		rep := hostile(c.kind, c.cfg)
		pin(rep, bothFlows, false)
		if got := keycloak(rep, c.tok, c.h); got != c.want {
			t.Errorf("%s / %s: %q, want %q", c.row, c.column, got, c.want)
		}
		// Control: the instance as it was left by hand answers otherwise, so the row tests the pins.
		// Microsoft's own page stops a work account on tenant consumers, whatever Keycloak holds.
		if got := keycloak(hostile(c.kind, c.cfg), c.tok, c.h); got == c.want && c.want != "cannot arrive" {
			t.Errorf("%s / %s: the unpinned instance gives the same answer %q", c.row, c.column, got)
		}
	}
}

// The pins write each field back, report the value they replaced, and leave the rest alone.
func TestPinWritesBackAndReportsTheOldValue(t *testing.T) {
	rep := hostile("microsoft", map[string]any{"tenantId": "common", "hideOnLoginPage": "x"})
	changes := pin(rep, bothFlows, false)
	old := map[string]any{}
	for _, c := range changes {
		old[c.Field] = c.OldValue
	}
	want := map[string]any{"firstBrokerLoginFlowAlias": stockFirstLogin, "postBrokerLoginFlowAlias": nil, "trustEmail": true,
		"linkOnly": true, "storeToken": true, "config.syncMode": "FORCE", "config.loginHint": nil, "config.showInAccountConsole": nil}
	if len(old) != len(want) {
		t.Fatalf("changes %v, want the fields %v", old, want)
	}
	for f, v := range want {
		if o, ok := old[f]; !ok || o != v {
			t.Errorf("%s: old value %v (reported %v), want %v", f, o, ok, v)
		}
	}
	cfg := cfgOf(rep)
	if cfg["tenantId"] != "common" || cfg["clientId"] != "id" || cfg["clientSecret"] != "**********" || cfg["hideOnLoginPage"] != "x" || cfg["filteredByClaim"] != nil {
		t.Errorf("a field the operator owns was changed: %v", cfg)
	}
	if again := pin(rep, bothFlows, false); len(again) != 0 {
		t.Errorf("a pinned instance changed again: %v", again)
	}
	// A flow the realm lacks is not named: the instance keeps the one it has.
	rep = hostile("google", nil)
	pin(rep, map[string]bool{}, false)
	if rep["firstBrokerLoginFlowAlias"] != stockFirstLogin || rep["postBrokerLoginFlowAlias"] != nil || rep["trustEmail"] != true {
		t.Errorf("flows missing: %v", rep)
	}
	// "Verify email" on: the kinds that do not prove the address are turned off, Google is not.
	for kind, on := range map[string]bool{"google": true, "microsoft": false, "github": false} {
		rep = hostile(kind, nil)
		pin(rep, bothFlows, true)
		if rep["enabled"] != on {
			t.Errorf("Verify email on, %s: enabled %v, want %v", kind, rep["enabled"], on)
		}
	}
}

// The guard takes a pinned kind with Trust Email or sync mode changed by hand for a provider turned off,
// until the reconcile sets them back. A kind outside the three has nothing pinned.
func TestRealmStateRefusesAPinnedKindWithAChangedField(t *testing.T) {
	pinned := func(kind string, edit func(rep map[string]any)) map[string]any {
		rep := hostile(kind, nil)
		pin(rep, bothFlows, false)
		if edit != nil {
			edit(rep)
		}
		return rep
	}
	fresh := func(kind string) map[string]any {
		return map[string]any{"alias": "new-" + kind, "providerId": kind, "enabled": true, "trustEmail": false, "config": map[string]any{}}
	}
	pinFresh := func(rep map[string]any) map[string]any {
		pin(rep, bothFlows, false)
		return rep
	}
	for _, c := range []struct {
		name string
		rep  map[string]any
		want int
	}{
		{"google pinned", pinned("google", nil), realmOn},
		{"github pinned", pinned("github", nil), realmOn},
		{"google, Trust Email off", pinned("google", func(r map[string]any) { r["trustEmail"] = false }), realmOff},
		{"microsoft, Trust Email on", pinned("microsoft", func(r map[string]any) { r["trustEmail"] = true }), realmOff},
		{"github, sync mode Force", pinned("github", func(r map[string]any) { cfgOf(r)["syncMode"] = "FORCE" }), realmOff},
		{"github, sync mode Legacy", pinned("github", func(r map[string]any) { cfgOf(r)["syncMode"] = "LEGACY" }), realmOff},
		{"microsoft, no config", pinned("microsoft", func(r map[string]any) { delete(r, "config") }), realmOff},
		{"google pinned but turned off", pinned("google", func(r map[string]any) { r["enabled"] = false }), realmOff},
		{"another kind, Trust Email on, Force", hostile("oidc", nil), realmOn},
		// As Keycloak adds a provider (Trust Email off): refused until the next check pins it.
		{"google as Keycloak adds it", fresh("google"), realmOff},
		{"google as Keycloak adds it, then pinned", pinFresh(fresh("google")), realmOn},
		{"another kind as Keycloak adds it", fresh("oidc"), realmOn},
	} {
		alias := str(c.rep["alias"])
		if got := realmState(c.rep, true, alias); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}
