package templateupdates

// Unit tests of the approval states (design 7): the pure decision mapping,
// the request validation and the fixed refusal codes. The store-level
// transitions run on real PostgreSQL in catalog_decisions_postgres_test.go.

import (
	"strings"
	"testing"
	"time"
)

func planFor(state string, hash string) catalogLinePlan {
	e := catalogEntry{Package: "proxcloud-vm-debian-14", Family: "debian", DisplayName: "Debian 14", TrustHash: hash, Stability: "stable"}
	return catalogLinePlan{entry: e, state: state}
}

func TestCatalogInventoryStates(t *testing.T) {
	const hash = "b4c4e0e1b9f1e9b3" // any fixed value; only equality matters here
	approved := catalogDecision{Status: stateApproved, TrustHash: hash, Package: "proxcloud-vm-debian-14", Stability: "stable", Actor: "op", MinPortal: "0.15.2"}
	row := catalogEntryRow{Package: "proxcloud-vm-debian-14", Revision: "0123456789abcdef01234567", Decision: &approved}
	cases := []struct {
		name       string
		plan       catalogLinePlan
		row        catalogEntryRow
		wantState  string
		wantReason string
	}{
		{"new undecided", planFor(stateNew, hash), catalogEntryRow{}, stateNew, ""},
		{"approved same hash", planFor(stateNew, hash), row, stateApproved, ""},
		{"changed hash", planFor(stateNew, "otherhash"), row, stateChanged, ""},
		{"rejected stays", planFor(stateNew, hash), catalogEntryRow{Package: row.Package, Revision: row.Revision, Decision: &catalogDecision{Status: stateRejected, TrustHash: hash, Package: row.Package, Stability: "stable", Actor: "op"}}, stateRejected, ""},
		{"builtin ignores approval", planFor(stateBuiltin, hash), row, stateBuiltin, ""},
		{"builtin ignores conflicting hash", planFor(stateBuiltin, "other"), row, stateBuiltin, ""},
		{"unsupported keeps the reason and the approval", catalogLinePlan{entry: catalogEntry{Package: "proxcloud-vm-debian-14", TrustHash: hash}, state: stateUnsupported, reason: "needs_portal"}, row, stateUnsupported, "needs_portal"},
		{"unsupported of a never-approved entry", planFor(stateUnsupported, hash), catalogEntryRow{}, stateUnsupported, ""},
	}
	for _, c := range cases {
		item := inventoryItem(c.plan, c.row)
		if item.state != c.wantState || item.reason != c.wantReason {
			t.Errorf("%s: state %q reason %q, want %q %q", c.name, item.state, item.reason, c.wantState, c.wantReason)
		}
	}
}

func TestCatalogTrustHashFieldsDriveChanged(t *testing.T) {
	// The trust hash covers exactly package, slug, family, variant,
	// os_release, default_user, rolling and min_resources: a change of any of
	// them must move an approved entry to changed (the store test drives the
	// states from these), and a change of only display_name, stability,
	// deprecated, min_portal or images must not.
	doc := func(edit func(m map[string]any)) string {
		raw := mutate(t, catalogFixture(t), func(m map[string]any) {
			e := m["entries"].([]any)[0].(map[string]any) // cachyos, sorts first
			e["images"] = []any{}
			if edit != nil {
				edit(e)
			}
			m["entries"] = m["entries"].([]any)[:1]
		})
		parsed, err := parseCatalogDocument(raw)
		if err != nil {
			t.Fatal(err)
		}
		return parsed.Entries[0].TrustHash
	}
	base := doc(nil)
	same := map[string]func(map[string]any){
		"display_name": func(e map[string]any) { e["display_name"] = "CachyOS renamed" },
		"stability":    func(e map[string]any) { e["stability"] = "stable" },
		"min_portal":   func(e map[string]any) { e["min_portal"] = "0.15.3" },
		"deprecated": func(e map[string]any) {
			e["deprecated"] = map[string]any{"since": "2026-11-16", "reason": "Example only", "replacement": nil}
		},
	}
	different := map[string]func(map[string]any){
		"family": func(e map[string]any) { e["family"] = "ubuntu" },
		"variant": func(e map[string]any) {
			e["variant"] = "desktop"
			e["slug"] = "cachyos-desktop"
			e["package"] = "proxcloud-vm-cachyos-desktop"
		},
		"os_release id": func(e map[string]any) { e["os_release"].(map[string]any)["id"] = "cachy-os" },
		"os_release build": func(e map[string]any) {
			e["os_release"].(map[string]any)["build_id"] = "20261210"
			e["rolling"] = false
		},
		"default_user": func(e map[string]any) { e["default_user"] = "admin" },
		"vcpu":         func(e map[string]any) { e["min_resources"].(map[string]any)["vcpu"] = 4 },
		"memory_mib":   func(e map[string]any) { e["min_resources"].(map[string]any)["memory_mib"] = 4096 },
		"disk_gib":     func(e map[string]any) { e["min_resources"].(map[string]any)["disk_gib"] = 10 },
	}
	for name, edit := range same {
		if got := doc(edit); got != base {
			t.Errorf("%s changed the trust hash; it must stay outside it", name)
		}
	}
	for name, edit := range different {
		if got := doc(edit); got == base {
			t.Errorf("%s did not change the trust hash; the entry must go to changed", name)
		}
	}
}

func TestCatalogDecisionRequestValidation(t *testing.T) {
	good := CatalogDecisionRequest{Serial: "20261212100000", Digest: dg('a'), TrustHash: strings.Repeat("b", 64)}
	for _, tc := range []struct {
		name   string
		action string
		req    CatalogDecisionRequest
		ok     bool
	}{
		{"approve", "approve", good, true},
		{"approve with preview ack", "approve", CatalogDecisionRequest{Serial: good.Serial, Digest: good.Digest, TrustHash: good.TrustHash, AcknowledgePreview: true}, true},
		{"reject", "reject", good, true},
		{"reject with ack", "reject", CatalogDecisionRequest{Serial: good.Serial, Digest: good.Digest, TrustHash: good.TrustHash, AcknowledgePreview: true}, false},
		{"reset", "reset", CatalogDecisionRequest{Serial: good.Serial, Digest: good.Digest}, true},
		{"reset with hash", "reset", good, false},
		{"bad serial", "approve", CatalogDecisionRequest{Serial: "20260231000000", Digest: good.Digest, TrustHash: good.TrustHash}, false},
		{"bad digest", "approve", CatalogDecisionRequest{Serial: good.Serial, Digest: "v1", TrustHash: good.TrustHash}, false},
		{"no hash", "approve", CatalogDecisionRequest{Serial: good.Serial, Digest: good.Digest}, false},
		{"bad revision", "approve", CatalogDecisionRequest{Serial: good.Serial, Digest: good.Digest, TrustHash: good.TrustHash, Revision: "nope"}, false},
		{"unknown action", "decide", good, false},
	} {
		if got := tc.req.valid(tc.action); got != tc.ok {
			t.Errorf("%s: valid=%t want %t", tc.name, got, tc.ok)
		}
	}
}

func TestCatalogDecisionErrorCodesAreFixed(t *testing.T) {
	for _, code := range []string{"preview_not_acknowledged", "catalog_snapshot_changed", "catalog_decision_changed", "catalog_entry_changed",
		"catalog_builtin", reasonUnknownFamily, "needs_portal", "catalog_unavailable", "catalog_revoked_locally"} {
		err := catalogDecisionError(errFixture(code))
		var le interface{ Error() string } = err
		if _, ok := err.(*LifecycleError); !ok {
			t.Fatalf("%s: not a lifecycle error", code)
		}
		if le.Error() == code {
			t.Errorf("%s: the message repeats the code instead of a fixed sentence", code)
		}
	}
	err := catalogDecisionError(errFixture("private driver detail: host=db7"))
	lerr, _ := err.(*LifecycleError)
	if lerr.Status != 503 || lerr.Code != "catalog_decision_unavailable" || strings.Contains(lerr.Message, "private") {
		t.Fatal(lerr)
	}
}

type errFixtureErr string

func (e errFixtureErr) Error() string { return string(e) }

func errFixture(s string) error { return errFixtureErr(s) }

func TestCatalogResetValidation(t *testing.T) {
	high := catalogMark{Serial: "20261212110000", Digest: dg('a')}
	follow := catalogPolicy{mode: catalogFollow, floor: "20261211090000"}
	base := catalogRecovery{Highest: high, ConfirmSerial: high.Serial, TargetDigest: dg('b'), Reason: "restore verified snapshot"}
	for _, tc := range []struct {
		name   string
		policy catalogPolicy
		actor  string
		req    catalogRecovery
		want   string
	}{
		{"follow ok", follow, "op", base, ""},
		{"off", catalogPolicy{mode: catalogOff}, "op", base, "catalog_disabled"},
		{"unconfirmed", follow, "op", func() catalogRecovery { q := base; q.ConfirmSerial = ""; return q }(), "catalog_confirmation_required"},
		{"wrong serial", follow, "op", func() catalogRecovery { q := base; q.ConfirmSerial = "20261212100000"; return q }(), "catalog_confirmation_required"},
		{"pointer target", follow, "op", func() catalogRecovery { q := base; q.TargetDigest = "v1"; return q }(), "catalog_invalid_recovery_target"},
		{"same digest", follow, "op", func() catalogRecovery { q := base; q.TargetDigest = high.Digest; return q }(), "catalog_invalid_recovery_target"},
		{"empty actor", follow, " ", base, "catalog_invalid_recovery_request"},
		{"empty reason", follow, "op", func() catalogRecovery { q := base; q.Reason = "  "; return q }(), "catalog_invalid_recovery_request"},
		{"multiline", follow, "op", func() catalogRecovery { q := base; q.Reason = "one\ntwo"; return q }(), "catalog_invalid_recovery_request"},
		{"long reason", follow, "op", func() catalogRecovery { q := base; q.Reason = strings.Repeat("a", 513); return q }(), "catalog_invalid_recovery_request"},
	} {
		err := tc.req.validate(tc.policy, tc.actor)
		got := ""
		if err != nil {
			got = err.Error()
		}
		if got != tc.want {
			t.Errorf("%s: %q want %q", tc.name, got, tc.want)
		}
	}
	pinned := catalogPolicy{mode: catalogPinned, pin: dg('c'), floor: "20261211090000"}
	if err := base.validate(pinned, "op"); err == nil || err.Error() != "catalog_pin_mismatch" {
		t.Fatal(err)
	}
	if err := func() catalogRecovery { q := base; q.TargetDigest = pinned.pin; return q }().validate(pinned, "op"); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogDecisionRowValidity(t *testing.T) {
	good := catalogDecision{Package: "proxcloud-vm-debian-14", Status: stateApproved, TrustHash: strings.Repeat("b", 64),
		Serial: "20261212100000", Actor: "op", Stability: "stable", At: time.Now()}
	row := catalogEntryRow{Package: good.Package, Revision: "0123456789abcdef01234567", Decision: &good}
	if !row.valid() {
		t.Fatal("a stored approval is not valid")
	}
	for name, bad := range map[string]catalogEntryRow{
		"no revision":      {Package: good.Package, Decision: &good},
		"package mismatch": {Package: "proxcloud-vm-debian-13", Revision: "x", Decision: &good},
		"inner mismatch":   {Package: good.Package, Revision: "x", Decision: &catalogDecision{Package: "other", Status: stateApproved, TrustHash: strings.Repeat("b", 64), Serial: "20261212100000", Actor: "op", Stability: "stable", At: time.Now()}},
		"no actor":         {Package: good.Package, Revision: "x", Decision: &catalogDecision{Package: good.Package, Status: stateApproved, TrustHash: strings.Repeat("b", 64), Serial: "20261212100000", Stability: "stable", At: time.Now()}},
		"preview unacked":  {Package: good.Package, Revision: "x", Decision: &catalogDecision{Package: good.Package, Status: stateApproved, TrustHash: strings.Repeat("b", 64), Serial: "20261212100000", Actor: "op", Stability: "preview", At: time.Now()}},
		"bad serial":       {Package: good.Package, Revision: "x", Decision: &catalogDecision{Package: good.Package, Status: stateApproved, TrustHash: strings.Repeat("b", 64), Serial: "20260231000000", Actor: "op", Stability: "stable", At: time.Now()}},
		"bad trust hash":   {Package: good.Package, Revision: "x", Decision: &catalogDecision{Package: good.Package, Status: stateApproved, TrustHash: "short", Serial: "20261212100000", Actor: "op", Stability: "stable", At: time.Now()}},
	} {
		if bad.valid() {
			t.Errorf("%s: a corrupt row validated", name)
		}
	}
	if !(catalogEntryRow{Package: good.Package, Revision: "x"}).valid() {
		t.Fatal("an empty (tombstone-less) row should read as no decision")
	}
}
