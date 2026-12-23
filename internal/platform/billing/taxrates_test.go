package billing

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

func ids(rates []pricing.TaxRate) string {
	out := []string{}
	for _, r := range rates {
		out = append(out, r.ID)
	}
	return strings.Join(out, " ")
}

func TestTaxTable(t *testing.T) {
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	before, after := now.AddDate(0, -1, 0), now.AddDate(0, 1, 0)
	table := TaxTable{
		{ID: "de", Country: "DE", Level: pricing.TaxAudienceAll},
		{ID: "all", Level: pricing.TaxAudienceAll},
		{ID: "scoped", Country: "FR", Level: pricing.TaxAudienceBusinessOnly, AccessMode: pricing.AccessScoped},
		{ID: "ended", Country: "DE", Level: pricing.TaxAudienceAll, EndDate: &before, EndDateEnabled: true},
		{ID: "later", Country: "DE", Level: pricing.TaxAudienceAll, StartDate: &after, StartDateEnabled: true},
	}
	customer := func(off bool, rule string) *BillingProfile {
		return &BillingProfile{Country: "DE", TaxConfiguration: &TaxConfiguration{DisableAutomaticTaxCalculation: off, TaxRuleID: rule}}
	}
	for _, tc := range []struct {
		name string
		bp   *BillingProfile
		want string
	}{
		{"no settings", &BillingProfile{Country: "DE"}, "de"},
		{"automatic", customer(false, ""), "de"},
		{"automatic with a rule left on it", customer(false, "scoped"), "de"},
		{"no tax", customer(true, ""), ""},
		{"pinned, of another country and audience", customer(true, "scoped"), "scoped"},
		{"pinned, already automatic", customer(true, "de"), "de"},
		{"pinned, ended", customer(true, "ended"), "de"},
		{"pinned, not started", customer(true, "later"), "de"},
		{"pinned, deleted", customer(true, "gone"), "de"},
	} {
		got, err := table.ForProfile(tc.bp, now)
		if ids(got) != tc.want || got == nil || err != nil {
			t.Errorf("%s: %q (nil %v, %v), want %q", tc.name, ids(got), got == nil, err, tc.want)
		}
	}
	if got, err := table.ForProfile(customer(true, "later"), after.Add(time.Hour)); ids(got) != "later" || err != nil {
		t.Errorf("pinned, once started: %q, %v", ids(got), err)
	}
	// Without an automatic rate, a pinned rule that is not in force is an error and never "no tax".
	pinnedOnly := table[3:]
	for _, rule := range []string{"ended", "later", "gone"} {
		if got, err := pinnedOnly.ForProfile(customer(true, rule), now); !errors.Is(err, ErrTaxRuleUnresolved) {
			t.Errorf("%s, no automatic rate: %q, %v", rule, ids(got), err)
		}
	}
	for name, bp := range map[string]*BillingProfile{"no tax": customer(true, ""), "automatic": customer(false, "gone")} {
		if got, err := pinnedOnly.ForProfile(bp, now); err != nil || got == nil || len(got) != 0 {
			t.Errorf("%s, no automatic rate: %v, %v", name, got, err)
		}
	}

	// A bill: open follows the settings, issued keeps what it was issued with, issued before that was stored stays automatic.
	noTax, sentThen := customer(true, ""), before.Add(-time.Hour)
	for _, tc := range []struct {
		name string
		bill pricing.Bill
		want string
	}{
		{"open", pricing.Bill{Status: pricing.BillStatusOpen, TaxRates: table[:1]}, ""},
		{"sent with a rate", pricing.Bill{Status: pricing.BillStatusSent, TaxRates: table[1:2]}, "all"},
		{"paid without tax", pricing.Bill{Status: pricing.BillStatusPaid, TaxRates: []pricing.TaxRate{}}, ""},
		{"sent before the upgrade", pricing.Bill{Status: pricing.BillStatusSent, SentAt: &sentThen}, "de ended"},
		{"sent before the upgrade, no date", pricing.Bill{Status: pricing.BillStatusSent}, "de"},
	} {
		if got := ids(table.ForBill(noTax, &tc.bill, now)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	taxed := &BillingProfile{Country: "DE"}
	if got := table.ForBill(taxed, &pricing.Bill{Status: pricing.BillStatusSent, TaxRates: []pricing.TaxRate{}}, now); len(got) != 0 {
		t.Errorf("a bill issued without tax got %q after the customer's settings changed", ids(got))
	}
}

// "Issued without tax" and "not stored" must not be the same once the bill was written and read.
func TestBillTaxRatesRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rates  []pricing.TaxRate
		stored bool
	}{{"none stored", nil, false}, {"no tax", []pricing.TaxRate{}, true}, {"one", []pricing.TaxRate{{ID: "de"}}, true}} {
		raw, err := json.Marshal(pricing.Bill{TaxRates: tc.rates})
		if err != nil {
			t.Fatal(err)
		}
		var back pricing.Bill
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "taxRates") != tc.stored || (back.TaxRates != nil) != tc.stored || len(back.TaxRates) != len(tc.rates) {
			t.Errorf("%s: %s came back as %v", tc.name, raw, back.TaxRates)
		}
	}
}

func TestLoadTaxTableWithoutPricing(t *testing.T) {
	if table, err := LoadTaxTable(context.Background(), nil); err != nil || len(table) != 0 {
		t.Fatalf("no pricing repo: %v, %v", table, err)
	}
}

// Every amount with tax must come from TaxTable: a caller that picks rates by itself forgets the customer's Tax tab
// or an issued bill's rates.
func TestTaxRatesArePickedInOnePlace(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	allowed := map[string][]string{
		"SelectTaxRates(": {"internal/platform/billing/taxrates.go", "internal/platform/pricing/tax.go"},
		// admin/handler.go lists the rates for the operator.
		"AllTaxRates(": {"internal/platform/billing/taxrates.go", "internal/platform/pricing/repo.go", "internal/platform/admin/handler.go"},
	}
	seen := map[string]int{}
	for _, dir := range []string{"internal", "cmd", "pkg"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			for call, files := range allowed {
				if !strings.Contains(string(src), call) {
					continue
				}
				ok := false
				for _, f := range files {
					ok = ok || filepath.ToSlash(rel) == f
				}
				if !ok {
					t.Errorf("%s calls %s): use billing.LoadTaxTable with ForProfile or ForBill", rel, call)
				}
				seen[call]++
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for call, files := range allowed {
		if seen[call] != len(files) {
			t.Errorf("%s) found in %d files, want %d: is the test still looking at the code?", call, seen[call], len(files))
		}
	}
}
