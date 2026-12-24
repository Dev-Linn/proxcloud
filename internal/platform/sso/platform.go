package sso

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
)

// The providers for everybody are the instances the operator added to the customer realm, outside the
// product's org- namespace. Client id and secret stay the operator's, in Keycloak. For the kinds google,
// microsoft and github the product sets the fields that decide what an address proves and whether an
// existing account is joined without a sign-in to it ("pins"), at API start and every 5 minutes, and
// audits each change with the value it replaced.

const (
	flowFirstLogin  = "proxcloud first login" // the realm job's flows (keycloak-sso.json)
	flowPostLogin   = "proxcloud post login"
	stockFirstLogin = "first broker login"

	actionPlatformPinned = "sso.platform_provider_pinned"
)

// pinnedKinds are the kinds whose fields are pinned, each with its Trust Email: Google proves the address
// it sends (the essential claim email_verified=true refuses any other), Microsoft and GitHub do not.
var pinnedKinds = map[string]bool{"google": true, "microsoft": false, "github": false}

// buttonKinds have a button on the portal's own page.
var buttonKinds = map[string]bool{"google": true}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func cfgOf(rep map[string]any) map[string]any {
	c, _ := rep["config"].(map[string]any)
	return c
}

func kindOf(rep map[string]any) string { return str(rep["providerId"]) }

// forEverybody: a realm instance outside the product's namespace.
func forEverybody(rep map[string]any) bool {
	alias := str(rep["alias"])
	return alias != "" && user.OrgAlias(alias) == ""
}

// pinsHold says whether the two fields the guard checks have their pinned values. A kind outside the
// three has nothing pinned.
func pinsHold(rep map[string]any) bool {
	trust, pinned := pinnedKinds[kindOf(rep)]
	return !pinned || ((rep["trustEmail"] == true) == trust && str(cfgOf(rep)["syncMode"]) == "IMPORT")
}

// showInAccount says where Keycloak's account console lists a provider. whenLinked leaves out one the account is not
// linked to: its "Link account" button would lead to an action the realm file turns off (idp_link).
const (
	showInAccount = "showInAccountConsole"
	whenLinked    = "WHEN_LINKED"
)

// pin sets the pinned fields on rep, an instance of one of the three kinds, and returns what it changed.
// A flow is named only when the realm has it; a missing one leaves the field as it is. With "Verify
// email" on, a kind that does not prove the address is turned off: Keycloak would mail its accounts a
// link that proves an address the provider never checked. The tenant and everything else stay the
// operator's.
func pin(rep map[string]any, flows map[string]bool, verifyEmail bool) []audit.PropertyChange {
	var changes []audit.PropertyChange
	set := func(m map[string]any, field, name string, want any) {
		old := m[field]
		if old == want || (old == nil && want == false) {
			return
		}
		m[field] = want
		changes = append(changes, audit.PropertyChange{Field: name, OldValue: old, NewValue: want})
	}
	kind := kindOf(rep)
	if flows[flowFirstLogin] {
		set(rep, "firstBrokerLoginFlowAlias", "firstBrokerLoginFlowAlias", flowFirstLogin)
	}
	if flows[flowPostLogin] {
		set(rep, "postBrokerLoginFlowAlias", "postBrokerLoginFlowAlias", flowPostLogin)
	}
	set(rep, "trustEmail", "trustEmail", pinnedKinds[kind])
	set(rep, "linkOnly", "linkOnly", false)
	set(rep, "storeToken", "storeToken", false)
	cfg := cfgOf(rep)
	if cfg == nil {
		cfg = map[string]any{}
		rep["config"] = cfg
	}
	set(cfg, "syncMode", "config.syncMode", "IMPORT")
	set(cfg, "loginHint", "config.loginHint", "true")
	set(cfg, showInAccount, "config."+showInAccount, whenLinked)
	if kind == "google" {
		set(cfg, "filteredByClaim", "config.filteredByClaim", "true")
		set(cfg, "claimFilterName", "config.claimFilterName", "email_verified")
		set(cfg, "claimFilterValue", "config.claimFilterValue", "true")
	}
	if verifyEmail && !pinnedKinds[kind] {
		set(rep, "enabled", "enabled", false)
	}
	return changes
}

// realmFacts reads which flows the realm has and whether "Verify email" is on. Both need view-realm,
// which the realm job gives: without it no flow is named and nothing is turned off (the operator's list
// says so). Keep a failed listing distinct from a successful listing that lacks an expected alias.
func (s *Service) realmFacts(ctx context.Context) (flows map[string]bool, flowErr error, verifyEmail bool) {
	flows, flowErr = s.kc.FlowAliases(ctx)
	if flowErr != nil {
		s.log.Warn("sso: could not read the realm's flow list", "reason", flowListFailure(flowErr))
	}
	realm, err := s.kc.Realm(ctx)
	if err != nil {
		s.log.Warn("sso: reading the realm's settings", "err", err)
	}
	return flows, flowErr, realm["verifyEmail"] == true
}

// missingPlatformFlows reports only fixed, expected aliases and only after a successful listing.
// A read error says nothing about which flows actually exist in the realm.
func missingPlatformFlows(flows map[string]bool, flowErr error) []string {
	if flowErr != nil {
		return nil
	}
	var missing []string
	for _, alias := range [...]string{flowFirstLogin, flowPostLogin} {
		if !flows[alias] {
			missing = append(missing, alias)
		}
	}
	return missing
}

// pinPlatform pins every instance of the three kinds among the providers for everybody and returns the
// aliases of all providers for everybody. A failed write is reported and the others still get theirs.
func (s *Service) pinPlatform(ctx context.Context) ([]string, error) {
	reps, err := s.kc.ListIdPs(ctx)
	if err != nil {
		return nil, err
	}
	flows, flowErr, verifyEmail := s.realmFacts(ctx)
	missing := missingPlatformFlows(flows, flowErr)
	var aliases []string
	var firstErr error
	warned := false
	for _, rep := range reps {
		if !forEverybody(rep) {
			continue
		}
		alias, kind := str(rep["alias"]), kindOf(rep)
		aliases = append(aliases, alias)
		if _, ok := pinnedKinds[kind]; !ok {
			continue
		}
		if !warned && len(missing) != 0 {
			warned = true
			s.log.Warn("sso: flow list read successfully but expected flows are missing; their bindings are left unchanged", "missing", missing)
		}
		changes := pin(rep, flows, verifyEmail)
		if len(changes) == 0 {
			continue
		}
		if err := s.kc.UpdateIdP(ctx, alias, rep); err != nil {
			s.log.Warn("sso: pinning a provider for everybody", "alias", alias, "err", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		s.realm.put(alias, realmState(rep, true, alias))
		ev := audit.SystemEvent()
		ev.Action, ev.ResourceType, ev.ResourceID, ev.Outcome = actionPlatformPinned, resourceSSO, alias, audit.OutcomeSuccess
		ev.Changes, ev.ResourceMetadata = changes, map[string]any{"kind": kind}
		if err := s.audit.Log(ctx, ev); err != nil {
			s.log.Warn("sso: auditing a pin", "alias", alias, "err", err)
		}
	}
	return aliases, firstErr
}

// PublicProvider is a button of the portal's sign-in page.
type PublicProvider struct {
	Alias string `json:"alias"`
	Name  string `json:"name"`
	Kind  string `json:"kind"`
}

// PublicProviders lists the providers for everybody that get a button on the portal's page: on, not
// hidden, of a kind with a button, Trust Email and sync mode at the pinned values.
// ponytail: one answer a minute for every caller, an empty one when Keycloak does not answer.
func (s *Service) PublicProviders(ctx context.Context) []PublicProvider {
	if v, ok := s.public.get(""); ok {
		return v
	}
	out := []PublicProvider{}
	// The answer is kept for every caller: one that hangs up does not end the read.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	reps, err := s.kc.ListIdPs(ctx)
	if err != nil {
		s.log.Warn("sso: listing the realm's providers", "err", err)
	}
	for _, rep := range reps {
		if forEverybody(rep) && rep["enabled"] == true && rep["hideOnLogin"] != true && buttonKinds[kindOf(rep)] && pinsHold(rep) {
			name := str(rep["displayName"])
			if name == "" {
				name = str(rep["alias"])
			}
			out = append(out, PublicProvider{Alias: str(rep["alias"]), Name: name, Kind: kindOf(rep)})
		}
	}
	s.public.put("", out)
	return out
}

// PlatformProvider is one row of the operator's read-only list of providers for everybody.
type PlatformProvider struct {
	Alias          string   `json:"alias"`
	Kind           string   `json:"kind"`
	Name           string   `json:"name"`
	State          string   `json:"state"` // on, off, or refused: on in Keycloak but Trust Email or sync mode differs from the pinned value
	Pinned         bool     `json:"pinned"`
	Button         bool     `json:"button"` // shown on the portal's sign-in page
	RedirectURI    string   `json:"redirectUri"`
	LinkedAccounts int      `json:"linkedAccounts"`
	Warnings       []string `json:"warnings"`
}

// PlatformView is the operator's list and the warnings about the realm.
type PlatformView struct {
	Providers []PlatformProvider `json:"providers"`
	Warnings  []string           `json:"warnings"`
}

// PlatformList reads the providers for everybody and what the realm does around them.
func (s *Service) PlatformList(ctx context.Context) (*PlatformView, error) {
	reps, err := s.kc.ListIdPs(ctx)
	if err != nil {
		return nil, keycloakError(err)
	}
	v := &PlatformView{Providers: []PlatformProvider{}, Warnings: []string{}}
	flows, flowErr := s.kc.FlowAliases(ctx)
	realm, realmErr := s.kc.Realm(ctx)
	if _, readable := realm["verifyEmail"]; flowErr != nil || realmErr != nil || !readable {
		v.Warnings = append(v.Warnings, "The service account proxcloud-idp-admin cannot read the realm's flows or settings (view-realm): "+
			"no flow is set on the providers and Verify email is not checked. Run the realm job.")
	} else {
		for _, f := range []string{flowFirstLogin, flowPostLogin} {
			if !flows[f] {
				v.Warnings = append(v.Warnings, fmt.Sprintf("The realm has no flow %q: the providers keep the flow they have. Run the realm job.", f))
			}
		}
	}
	verifyEmail := realm["verifyEmail"] == true
	smtp, _ := realm["smtpServer"].(map[string]any)
	mail := str(smtp["host"]) != ""
	anyOn, stockOrg := false, false
	since := time.Now().Add(-24 * time.Hour)
	for _, rep := range reps {
		alias, kind := str(rep["alias"]), kindOf(rep)
		if !forEverybody(rep) {
			if onStockFlow(rep) {
				stockOrg = true
			}
			continue
		}
		trust, pinned := pinnedKinds[kind]
		p := PlatformProvider{Alias: alias, Kind: kind, Name: str(rep["displayName"]), Pinned: pinned, Warnings: []string{}}
		switch {
		case rep["enabled"] != true:
			p.State = "off"
		case !pinsHold(rep):
			p.State = "refused"
			p.Warnings = append(p.Warnings, "Trust Email or sync mode is not the pinned value: ProxCloud refuses its sessions until it sets the value back, within 5 minutes.")
		default:
			p.State, anyOn = "on", true
		}
		p.Button = p.State == "on" && buttonKinds[kind] && rep["hideOnLogin"] != true
		// ponytail: reads every linked account to count them; a count call when a site links a great many.
		users, err := s.kc.UsersOfIdP(ctx, alias)
		if err != nil {
			return nil, keycloakError(err)
		}
		p.LinkedAccounts = len(users)
		switch {
		case !pinned:
			p.Warnings = append(p.Warnings, "Not a kind ProxCloud pins (google, microsoft, github): its Trust Email, sync mode and flows are yours to keep as the docs say.")
		case verifyEmail && !trust:
			p.Warnings = append(p.Warnings, "Turned off by ProxCloud while the realm has Verify email on: this provider does not prove the addresses it sends.")
		}
		if kind == "microsoft" && str(cfgOf(rep)["tenantId"]) != "consumers" {
			tenant := str(cfgOf(rep)["tenantId"])
			if tenant == "" {
				tenant = "common"
			}
			p.Warnings = append(p.Warnings, "Tenant "+tenant+", not consumers: work and school accounts can sign in through it. ProxCloud does not change the tenant.")
		}
		if pinned {
			evs, err := s.audit.QueryAll(ctx, audit.Filter{ResourceType: resourceSSO, ResourceID: alias, Action: actionPlatformPinned, From: &since, Operator: true}, 1)
			if err != nil {
				return nil, err
			}
			if len(evs) > 0 && evs[0].Timestamp != nil {
				var fields []string
				for _, c := range evs[0].Changes {
					fields = append(fields, c.Field)
				}
				p.Warnings = append(p.Warnings, "ProxCloud set back "+strings.Join(fields, ", ")+" at "+evs[0].Timestamp.UTC().Format(time.RFC3339)+".")
			}
		}
		v.Providers = append(v.Providers, p)
	}
	if realm["registrationAllowed"] == true && !mail && anyOn {
		v.Warnings = append(v.Warnings, "Password registration is on and the realm has no mail server: an account registered with a password can never prove its address.")
	}
	if w := s.mailWarning(ctx, realm); w != "" {
		v.Warnings = append(v.Warnings, w)
	}
	if mail && stockOrg {
		v.Warnings = append(v.Warnings, "The realm has a mail server while organization providers use Keycloak's stock first-login flow, which then links an existing account by a mail link.")
	}
	return v, nil
}
