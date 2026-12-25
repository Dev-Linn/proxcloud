package pricing_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/deploy/seed"
	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// The seed's container registry rule holds the default price (docs/pricing-rate-card.md): 0.10 per GB-month over 730
// hours = 0.000137 per GB-hour of what a project has stored, rounded up. Its name is what seed-operator.py matches: a
// rename would be added beside the old rule on a seeded site.
func TestSeedRegistryRule(t *testing.T) {
	var file struct {
		Rules []pricing.PricePlanRule `json:"rules"`
	}
	if err := json.Unmarshal(seed.PricePlan, &file); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, r := range file.Rules {
		if r.ResourceType != "registry" {
			continue
		}
		found++
		if r.Name != "Container registry (per GB)" || r.TimeUnit != pricing.TimeUnitHour || r.ApplyMethod != pricing.ApplyAddToTotal ||
			len(r.Filters) != 0 || len(r.Modifiers) != 0 || len(r.Prices) != 1 || r.Prices[0].AttributeName != "size_gb" {
			t.Errorf("rule %+v", r)
		}
	}
	if found != 1 {
		t.Fatalf("%d registry rules in the seed, want 1: every matching rule adds up", found)
	}
	for _, c := range []struct {
		bytes float64
		want  string
	}{{1, "0.000137"}, {10.5 * (1 << 30), "0.001507"}, {0, "0"}} {
		out, err := billingresource.NewRegistryProvider().GetBillingInformation(context.Background(), billingapi.BillingContext{},
			&cloud.CloudResource{ID: "r1", ProjectID: "p1", Type: cloud.TypeRegistry, Data: map[string]any{"usedBytes": c.bytes}})
		if err != nil || len(out) != 1 {
			t.Fatalf("out=%v err=%v", out, err)
		}
		results, err := pricing.NewEngine(nil).ApplyPricePlanRules(file.Rules, pricing.FromAPIResource(out[0]), pricing.TimeUnitHour)
		if err != nil {
			t.Fatal(err)
		}
		if got := pricing.SumNetAmount(results); !got.Equal(decimal.RequireFromString(c.want)) {
			t.Errorf("%v bytes: %s an hour, want %s", c.bytes, got, c.want)
		}
	}
}
