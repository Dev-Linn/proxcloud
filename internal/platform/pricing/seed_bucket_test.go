package pricing_test

import (
	"context"
	"encoding/json"
	"maps"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/deploy/seed"
	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// The seed's object storage rule holds the default price decided for the managed object store (docs/pricing-rate-card.md):
// 0.02 per GB-month over 730 hours = 0.0000274 per GB-hour, storage only, on `size_gb` (used, rounded up). This holds
// the rule to that decimal string, to its name (seed-operator.py matches rules by name, so a rename would be added
// beside the old one on a seeded site) and to its shape, and rates a bucket as its billing provider hands it over with
// every rule of the seed.
func TestSeedBucketRule(t *testing.T) {
	var file struct {
		Rules []json.RawMessage `json:"rules"`
	}
	if err := json.Unmarshal(seed.PricePlan, &file); err != nil {
		t.Fatal(err)
	}
	var rules []pricing.PricePlanRule
	found := 0
	for _, raw := range file.Rules {
		var r pricing.PricePlanRule
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		rules = append(rules, r)
		if r.ResourceType != "bucket" {
			continue
		}
		found++
		var written struct {
			Prices []struct {
				AttributeName string `json:"attributeName"`
				Tiers         []struct {
					From, To *string
					Value    string `json:"value"`
				} `json:"tiers"`
			} `json:"prices"`
		}
		if err := json.Unmarshal(raw, &written); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, p := range written.Prices {
			if len(p.Tiers) != 1 || p.Tiers[0].From != nil || p.Tiers[0].To != nil {
				t.Fatalf("%s: want one flat tier, got %+v", p.AttributeName, p.Tiers)
			}
			got[p.AttributeName] = p.Tiers[0].Value
		}
		if want := map[string]string{"size_gb": "0.0000274"}; !maps.Equal(got, want) {
			t.Errorf("prices %v, want %v", got, want)
		}
		if r.Name != "Object storage (per GB)" || r.TimeUnit != pricing.TimeUnitHour ||
			r.ApplyMethod != pricing.ApplyAddToTotal || len(r.Filters) != 0 || len(r.Modifiers) != 0 {
			t.Errorf("rule %+v", r)
		}
	}
	if found != 1 {
		t.Fatalf("%d bucket rules in the seed, want 1: every matching rule adds up", found)
	}

	// A bucket as the sync caches it: sizeInBytes. 10.5 GiB rounds up to 11 whole GB.
	for _, c := range []struct {
		bytes int64
		want  string
	}{{1 << 30, "0.0000274"}, {11 << 30, "0.0003014"}, {0, "0"}} {
		out, err := billingresource.NewBucketProvider().GetBillingInformation(context.Background(), billingapi.BillingContext{},
			&cloud.CloudResource{ID: "r1", ProjectID: "p1", Type: cloud.TypeBucket, Data: map[string]any{
				"bucketName": "logs", "sizeInBytes": c.bytes, "objectCount": 3,
			}})
		if err != nil || len(out) != 1 {
			t.Fatalf("out=%v err=%v", out, err)
		}
		results, err := pricing.NewEngine(nil).ApplyPricePlanRules(rules, pricing.FromAPIResource(out[0]), pricing.TimeUnitHour)
		if err != nil {
			t.Fatal(err)
		}
		if got := pricing.SumNetAmount(results); !got.Equal(decimal.RequireFromString(c.want)) {
			t.Errorf("%d bytes: %s an hour, want %s", c.bytes, got, c.want)
		}
	}
}
