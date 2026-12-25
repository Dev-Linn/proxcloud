package billingresource

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// A registry row says the size it had at the moment the pass closes, the sizes before it and when it held nothing.
func TestRegistrySizeAtTheCutoff(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 11, 10, h, m, 0, 0, time.UTC) }
	var sizes any
	add := func(when time.Time, gib int64) int {
		raw, err := json.Marshal(RegistrySizes(sizes, gib<<30, when)) // as the row holds it
		if err != nil {
			t.Fatal(err)
		}
		sizes = nil
		if err := json.Unmarshal(raw, &sizes); err != nil {
			t.Fatal(err)
		}
		return len(sizes.([]any))
	}
	for _, m := range []struct {
		at      time.Time
		gib     int64
		entries int
	}{{at(1, 0), 5, 1}, {at(1, 5), 5, 1}, {at(2, 0), 0, 2}, {at(3, 30), 7, 3}, {at(3, 30), 8, 3}} {
		if n := add(m.at, m.gib); n != m.entries {
			t.Errorf("%d entries after %d GiB at %s, want %d", n, m.gib, m.at, m.entries)
		}
	}
	bill := func(cutoff, cycleStart time.Time) *billingapi.BillingResource {
		out, err := NewRegistryProvider().GetBillingInformation(context.Background(), billingapi.BillingContext{At: cutoff, CycleStart: cycleStart},
			&cloud.CloudResource{ID: "r", Data: map[string]any{"usedBytes": float64(8 << 30), "sizes": sizes}})
		if err != nil || len(out) != 1 {
			t.Fatalf("%v %v", out, err)
		}
		return out[0]
	}
	for _, c := range []struct {
		cutoff time.Time
		want   float64
		past   []float64
	}{{at(0, 0), 5, nil}, {at(1, 0), 5, nil}, {at(2, 0), 0, []float64{5}}, {at(3, 0), 0, []float64{5}}, {at(4, 0), 8, []float64{5, 0}}, {time.Time{}, 8, []float64{5, 0}}} {
		b := bill(c.cutoff, time.Time{})
		var past []float64
		for _, p := range b.Past {
			past = append(past, p.Values["size_gb"].(float64))
		}
		if b.Values["size_gb"] != c.want || !slices.Equal(past, c.past) || b.NotEligibleForBilling || !b.SkipInterval || !b.VariableRate {
			t.Errorf("at %s: %+v, want %v GB after %v", c.cutoff, b, c.want, c.past)
		}
		for h := 1; h <= 4 && c.cutoff.Equal(at(4, 0)); h++ {
			if empty := len(b.Unobserved) == 1 && b.Unobserved[0].Covers(at(h, 0)); empty != (h == 2 || h == 3) {
				t.Errorf("%d:00 is empty: %v (%+v)", h, empty, b.Unobserved)
			}
		}
	}
	if b := bill(at(3, 0), at(2, 30)); !b.NotEligibleForBilling || !b.SkipInterval {
		t.Errorf("nothing stored in the whole cycle: %+v", b)
	}
	// What no pass can ask for any more is forgotten, but for the size that held at the start of what is kept.
	if n := add(at(3, 30).Add(registrySizesKept+time.Hour), 9); n != 2 {
		t.Errorf("%d entries a week later, want the last old one and the new one", n)
	}
}

// Each hour costs the size that was measured last when it ended, one with nothing stored costs nothing, and the bill does
// not depend on which of the passes ran: the last one makes up for those that did not.
func TestRegistryChargeDoesNotDependOnThePasses(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 11, 10, h, m, 0, 0, time.UTC) }
	created := at(0, 10)
	var sizes any
	for _, m := range []struct {
		at  time.Time
		gib int64
	}{{created, 5}, {at(1, 20), 9}, {at(1, 40), 2}, {at(3, 0), 0}, {at(3, 30), 7}, {at(3, 50), 0}, {at(5, 10), 4}, {at(6, 0), 6}, {at(6, 30), 0}} {
		sizes = RegistrySizes(sizes, m.gib<<30, m.at)
	}
	const passes = 7
	hours := []float64{5, 2, 0, 0, 0, 6, 0}
	one := decimal.NewFromInt(1)
	for _, c := range []struct {
		attrs []string
		want  func(gb float64) float64
	}{
		{[]string{"size_gb"}, func(gb float64) float64 { return gb }},
		{[]string{"size_gb", "existence"}, func(gb float64) float64 { return gb + min(gb, 1) }},
	} {
		rule := pricing.PricePlanRule{ID: "r", TimeUnit: pricing.TimeUnitHour, ResourceType: "registry", ApplyMethod: pricing.ApplyAddToTotal}
		for _, a := range c.attrs {
			rule.Prices = append(rule.Prices, pricing.PricePlanRulePrice{AttributeName: a, Tiers: []pricing.PriceTier{{Value: &one}}})
		}
		for ran := range 1 << passes {
			start, want := at(0, 0), 0.0
			bill := &pricing.Bill{InvoiceCurrency: "USD", BillingCycle: &pricing.BillBillingCycle{StartDate: &start}}
			last := 0
			for h := 1; h <= passes; h++ {
				if ran&(1<<(h-1)) == 0 {
					continue
				}
				out, err := NewRegistryProvider().GetBillingInformation(context.Background(), billingapi.BillingContext{At: at(h, 0), CycleStart: start},
					&cloud.CloudResource{ID: "r", Data: map[string]any{"sizes": sizes}})
				if err != nil {
					t.Fatal(err)
				}
				res := pricing.FromAPIResource(out[0])
				res.CreatedAt = &created
				rc := pricing.RatingContext{TimeUnit: pricing.TimeUnitHour, CycleTimestamp: at(h, 0)}
				if err := pricing.ChargeResource(pricing.NewEngine(nil), rc, pricing.BillingContext{}, bill, []pricing.PricePlanRule{rule}, res); err != nil {
					t.Fatal(err)
				}
				for ; last < h; last++ {
					want += c.want(hours[last])
				}
				if got := bill.Items[0].NetAmount; !got.Equal(decimal.NewFromFloat(want)) {
					t.Fatalf("price on %v, passes %07b, at %d:00: %s, want %v", c.attrs, ran, h, got, want)
				}
			}
		}
	}
}
