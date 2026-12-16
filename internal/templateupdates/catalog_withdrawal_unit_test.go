package templateupdates

// Unit tests of the upstream-withdrawal refusal (design 7, D5): the fixed
// 409 code with the publisher's reason and advisory, and the display-baseline
// field map the audit event diffs. The store-level gates run on real
// PostgreSQL in catalog_withdrawal_test.go and the audit event in
// catalog_display_postgres_test.go.

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestDigestWithdrawnUpstreamErrorShape(t *testing.T) {
	err := digestWithdrawnUpstreamError(catalogWithdrawal{Package: "proxcloud-vm-ubuntu-2604", Digest: withdrawCachyDigest,
		Since: "2026-11-16", Reason: withdrawCachyReason, Advisory: withdrawCachyAdvisory})
	var le *LifecycleError
	if !errors.As(err, &le) || le.Status != 409 || le.Code != "digest_withdrawn_upstream" {
		t.Fatalf("shape: %+v", err)
	}
	if le.Details["reason"] != withdrawCachyReason || le.Details["since"] != "2026-11-16" || le.Details["advisory"] != withdrawCachyAdvisory {
		t.Fatalf("details: %v", le.Details)
	}
	// An entry without an advisory carries none rather than an empty one.
	plain := digestWithdrawnUpstreamError(catalogWithdrawal{Reason: withdrawCachyReason})
	var le2 *LifecycleError
	errors.As(plain, &le2)
	if _, ok := le2.Details["advisory"]; ok {
		t.Fatalf("empty advisory: %v", le2.Details)
	}
}

func TestDocWithdrawnMatchesFullDigestOnly(t *testing.T) {
	doc := &catalogDocument{Withdrawn: []catalogWithdrawal{{Digest: withdrawCachyDigest, Reason: withdrawCachyReason}}}
	if w, ok := docWithdrawn(doc, withdrawCachyDigest); !ok || w.Reason != withdrawCachyReason {
		t.Fatal("full digest did not match")
	}
	// Never a prefix or a tag: the shortened pc-src value and a tag suffix miss.
	for _, miss := range []string{"", withdrawCachyDigest[:20], "sha256:1", "cachyos-os-20261210120000"} {
		if _, ok := docWithdrawn(doc, miss); ok {
			t.Fatalf("%q matched a withdrawn digest", miss)
		}
	}
	if _, ok := docWithdrawn(nil, withdrawCachyDigest); ok {
		t.Fatal("nil document matched")
	}
}

func TestCatalogDisplayBaselineFields(t *testing.T) {
	d := catalogDisplayBaseline{Package: decisionPkg, Name: "Debian 14 desktop", Serial: "20261212100000"}
	if fields := d.fields(); len(fields) != 1 || fields["display_name"] != "Debian 14 desktop" {
		t.Fatalf("fields: %v", fields)
	}
	d.Deprecated = &catalogDeprecation{Since: "2026-11-16", Reason: "Example only"}
	fields := d.fields()
	if len(fields) != 3 || fields["deprecated.since"] != "2026-11-16" || fields["deprecated.reason"] != "Example only" {
		t.Fatalf("fields: %v", fields)
	}
	d.Deprecated.Replacement = "proxcloud-vm-debian-15-desktop"
	if fields = d.fields(); len(fields) != 4 || fields["deprecated.replacement"] != "proxcloud-vm-debian-15-desktop" {
		t.Fatalf("fields: %v", fields)
	}
}

// The catalog report's withdrawn[] uses the documented lowercase keys.
func TestCatalogWithdrawalJSONKeys(t *testing.T) {
	b, err := json.Marshal(catalogWithdrawal{Package: "p", Digest: "d", Since: "s", Reason: "r", Advisory: "a"})
	if err != nil || string(b) != `{"package":"p","digest":"d","since":"s","reason":"r","advisory":"a"}` {
		t.Fatalf("%s %v", b, err)
	}
}
