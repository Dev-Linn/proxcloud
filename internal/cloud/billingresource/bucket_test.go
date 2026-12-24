package billingresource

import (
	"context"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// TestBucketProvider: the flat bucket cache row → a "bucket" billing resource with size ceil'd
// to whole GB (any non-empty bucket bills at least 1), and the type is in the catalog so the
// admin rule form can price it.
func TestBucketProvider(t *testing.T) {
	p := NewBucketProvider()
	rs, err := p.GetBillingInformation(context.Background(), billingapi.BillingContext{}, &cloud.CloudResource{
		ID: "r1", ProjectID: "p1", Type: cloud.TypeBucket, ExternalID: "backups",
		Data: map[string]any{"bucketName": "backups", "sizeInBytes": float64(1536 * 1024 * 1024), "objectCount": float64(42)},
	})
	if err != nil || len(rs) != 1 {
		t.Fatalf("rs=%v err=%v", rs, err)
	}
	r := rs[0]
	if r.ResourceType != "bucket" || r.NotEligibleForBilling {
		t.Errorf("resource = %+v", r)
	}
	if r.Values["size_gb"] != float64(2) { // 1.5 GiB → ceil 2
		t.Errorf("size_gb = %v, want 2", r.Values["size_gb"])
	}
	if r.Values["object_count"] != float64(42) || r.Values["display_name"] != "backups" {
		t.Errorf("values = %v", r.Values)
	}

	// Empty bucket bills 0 GB (an existence-priced rule still charges the flat fee).
	rs, _ = p.GetBillingInformation(context.Background(), billingapi.BillingContext{}, &cloud.CloudResource{
		ID: "r2", ProjectID: "p1", Type: cloud.TypeBucket, ExternalID: "empty", Data: map[string]any{},
	})
	if rs[0].Values["size_gb"] != float64(0) || rs[0].Values["display_name"] != "empty" {
		t.Errorf("empty bucket values = %v", rs[0].Values)
	}

	found := false
	for _, bt := range Catalog() {
		if bt.ResourceType == "bucket" {
			found = true
		}
	}
	if !found {
		t.Error("bucket type missing from the catalog")
	}
}

// What a bucket is charged when its size changes, charge by charge, with real rules at 1 per unit. Hours before a change
// that no charge has closed are billed at what the bucket had then, whatever is priced.
func TestBucketChargeFollowsItsSize(t *testing.T) {
	at := func(d, h, m, s int) time.Time { return time.Date(2026, 11, d, h, m, s, 0, time.UTC) }
	created := at(1, 0, 0, 0)
	usage := func(sizeGiB, quotaGiB float64, past ...any) map[string]any {
		d := map[string]any{"bucketName": "photos", "sizeInBytes": sizeGiB * (1 << 30)}
		if quotaGiB > 0 {
			d["quotaBytes"] = quotaGiB * (1 << 30)
		}
		if len(past) > 0 {
			d["pastUsage"] = past
		}
		return d
	}
	had := func(until time.Time, sizeGiB, quotaGiB float64) any {
		d := usage(sizeGiB, quotaGiB)
		d["until"] = until.Format(time.RFC3339)
		return d
	}
	rule := func(unit string, attrs ...string) []pricing.PricePlanRule {
		one := decimal.NewFromInt(1)
		r := pricing.PricePlanRule{ID: "r", TimeUnit: unit, ResourceType: "bucket", ApplyMethod: pricing.ApplyAddToTotal}
		for _, a := range attrs {
			r.Prices = append(r.Prices, pricing.PricePlanRulePrice{AttributeName: a, Tiers: []pricing.PriceTier{{Value: &one}}})
		}
		return []pricing.PricePlanRule{r}
	}
	hour, minute, month := pricing.TimeUnitHour, pricing.TimeUnitMinute, pricing.TimeUnitMonth
	type charge struct {
		at   time.Time
		data map[string]any
		want string
	}
	for _, c := range []struct {
		name    string
		rules   []pricing.PricePlanRule
		deleted time.Time
		charges []charge
	}{
		{name: "empty for nine days, data seen inside an hour", rules: rule(hour, "size_gb"), charges: []charge{
			{at(10, 10, 0, 0), usage(0, 0), "0"},
			{at(10, 11, 0, 0), usage(5, 0, had(at(10, 10, 7, 0), 0, 0)), "5"},
			{at(10, 14, 0, 0), usage(5, 0, had(at(10, 10, 7, 0), 0, 0)), "20"},
		}},
		{name: "data seen in the first second of an hour", rules: rule(hour, "size_gb"), charges: []charge{
			{at(10, 11, 0, 0), usage(5, 0, had(at(10, 10, 0, 0), 0, 0)), "5"},
		}},
		{name: "data seen in the first second of a minute", rules: rule(minute, "size_gb"), charges: []charge{
			{at(10, 10, 8, 0), usage(5, 0, had(at(10, 10, 7, 0), 0, 0)), "5"},
		}},
		{name: "a quota is owed while the bucket is empty", rules: rule(hour, "quota_gb"), charges: []charge{
			{at(1, 9, 0, 0), usage(0, 10), "90"},
			{at(1, 13, 0, 0), usage(5, 10, had(at(1, 12, 1, 0), 0, 10)), "130"},
		}},
		{name: "quota, size and a fee in one plan", rules: rule(hour, "quota_gb", "size_gb", "existence"), charges: []charge{
			{at(1, 9, 0, 0), usage(0, 10), "99"},
			{at(1, 13, 0, 0), usage(5, 10, had(at(1, 12, 1, 0), 0, 10)), "148"}, // 13 x 11, and 5 GB for one hour
		}},
		{name: "a stale size above 0 and missed charges", rules: rule(hour, "size_gb"), charges: []charge{
			{at(1, 9, 0, 0), usage(1, 0), "9"},
			{at(1, 13, 0, 0), usage(10, 0, had(at(1, 12, 1, 0), 1, 0)), "22"},
		}},
		{name: "shrinks and grows again", rules: rule(hour, "size_gb"), charges: []charge{
			{at(1, 10, 0, 0), usage(100, 0), "1000"},
			{at(1, 11, 0, 0), usage(1, 0, had(at(1, 10, 7, 0), 100, 0)), "1001"},
			{at(1, 12, 0, 0), usage(100, 0, had(at(1, 10, 7, 0), 100, 0), had(at(1, 11, 7, 0), 1, 0)), "1101"},
		}},
		{name: "the next sync runs before the charge of the hour", rules: rule(hour, "size_gb"), charges: []charge{
			{at(10, 11, 0, 0), usage(6, 0, had(at(10, 10, 7, 0), 0, 0), had(at(10, 11, 0, 1), 5, 0)), "5"},
			{at(10, 12, 0, 0), usage(6, 0, had(at(10, 10, 7, 0), 0, 0), had(at(10, 11, 0, 1), 5, 0)), "11"},
		}},
		{name: "deleted after the change", rules: rule(hour, "size_gb"), deleted: at(10, 11, 20, 0), charges: []charge{
			{at(10, 15, 0, 0), usage(5, 0, had(at(10, 10, 7, 0), 0, 0)), "10"},
			{at(10, 16, 0, 0), usage(5, 0, had(at(10, 10, 7, 0), 0, 0)), "10"},
		}},
		{name: "a month price is charged once and does not go down", rules: rule(month, "size_gb"), charges: []charge{
			{at(2, 0, 0, 0), usage(10, 0), "10"},
			{at(3, 0, 0, 0), usage(2, 0, had(at(2, 10, 7, 0), 10, 0)), "10"},
			{at(4, 0, 0, 0), usage(12, 0, had(at(2, 10, 7, 0), 10, 0), had(at(3, 10, 7, 0), 2, 0)), "12"},
		}},
	} {
		bill := &pricing.Bill{InvoiceCurrency: "USD", BillingCycle: &pricing.BillBillingCycle{StartDate: &created}}
		for _, ch := range c.charges {
			rs, err := NewBucketProvider().GetBillingInformation(context.Background(), billingapi.BillingContext{},
				&cloud.CloudResource{ID: "r1", ProjectID: "p1", Type: cloud.TypeBucket, ExternalID: "photos", Data: ch.data})
			if err != nil {
				t.Fatal(err)
			}
			res := pricing.FromAPIResource(rs[0])
			res.CreatedAt = &created
			if !c.deleted.IsZero() {
				res.DeletedAt = &c.deleted
			}
			rc := pricing.RatingContext{TimeUnit: c.rules[0].TimeUnit, CycleTimestamp: ch.at}
			for range 2 { // a charge that runs twice counts once
				if err := pricing.ChargeResource(pricing.NewEngine(nil), rc, pricing.BillingContext{}, bill, c.rules, res); err != nil {
					t.Fatal(err)
				}
			}
			if got := bill.Items[0].NetAmount; !got.Equal(decimal.RequireFromString(ch.want)) {
				t.Errorf("%s: %s at %s, want %s", c.name, got, ch.at.Format("02 15:04"), ch.want)
			}
		}
	}
}
