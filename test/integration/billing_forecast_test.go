//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/cloud/metrics"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/billingjob"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// TestMonthEndForecastFollowsTheCharge runs the real hourly charge on a running VM, then asks the
// forecaster (the charge job's resolution + rules, read-only) for the month end: it must be the
// current cost plus the VM's hourly rate × the hours left, and nothing may be written by it.
func TestMonthEndForecastFollowsTheCharge(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC) // an hourly pass
	created := now.Add(-3 * time.Hour)

	billingRepo := billing.NewRepo(db)
	cloudRepo := cloud.NewRepo(db)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	profileID := mustInsertID(t, db, "billingProfile", pgdoc.M{
		"status": billing.StatusActive, "currency": "USD", "pricePlanConfig": pgdoc.M{"includePublicPricePlans": true},
	})
	orgID, err := db.C("organization").InsertOne(ctx, pgdoc.M{"name": "acme", "billingProfileId": profileID})
	if err != nil {
		t.Fatal(err)
	}
	projectID := mustInsertID(t, db, "project", pgdoc.M{
		"name": "p1", "status": project.StatusEnabled, "organizationId": orgID,
		"memberships": []any{}, "services": []any{pgdoc.M{"serviceId": "svc-x"}},
	})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "svc-x", "type": externalservice.TypeCloud, "name": "dev", "config": pgdoc.M{}})
	server := func(name, status string) *cloud.CloudResource {
		return &cloud.CloudResource{
			ExternalID: name, ServiceID: "svc-x", ProjectID: projectID, Type: cloud.TypeServer,
			Data: map[string]any{"flavorName": "m1", "server": map[string]any{
				"name": name, "status": status, "flavor": map[string]any{"ram": int64(2048), "vcpus": int64(2), "disk": int64(20)},
			}},
			CreatedAt: &created, UpdatedAt: &created,
		}
	}
	vm, err := cloudRepo.Insert(ctx, server("vm-running", "ACTIVE"))
	if err != nil {
		t.Fatal(err)
	}
	// A server in ERROR is not billed by the charge, so it must not be forecast either.
	if _, err := cloudRepo.Insert(ctx, server("vm-error", "ERROR")); err != nil {
		t.Fatal(err)
	}
	// 0.01 per vCPU-hour → the VM costs 0.02 an hour.
	mustInsert(t, db, "pricePlan", pricing.PricePlan{ID: "pp", Enabled: true, AccessMode: pricing.AccessPublic})
	mustInsert(t, db, "pricePlanRule", pricing.PricePlanRule{
		PricePlanID: "pp", TimeUnit: pricing.TimeUnitHour, ResourceType: "instance",
		Prices: []pricing.PricePlanRulePrice{{AttributeName: "vcpus", Tiers: []pricing.PriceTier{{Value: dptr("0.01")}}}},
	})

	driver := billingjob.New(billingjob.Deps{
		Billing: billingRepo, ExternalServices: externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k")),
		Projects: project.NewRepo(db), Orgs: org.NewRepo(db), Pricing: pricing.NewRepo(db),
		Engine: pricing.NewEngine(pricing.SystemClock()), Cloud: cloudRepo,
		Registry: map[string]billingresource.Provider{cloud.TypeServer: billingresource.NewServerProvider(metrics.NewRepo(db))},
		Now:      func() time.Time { return now },
	})
	if err := driver.ChargeProfileByID(ctx, profileID, pricing.TimeUnitHour, now); err != nil {
		t.Fatalf("charge: %v", err)
	}
	bills, err := billingRepo.BillsByBillingProfile(ctx, profileID)
	if err != nil || len(bills) != 1 {
		t.Fatalf("bills = %d (%v)", len(bills), err)
	}
	cur, _ := billing.MonthlyBillCosts(bills, now)
	if !cur.Equal(decimal.RequireFromString("0.06")) { // 3 hours × 0.02
		t.Fatalf("current = %s, want 0.06", cur)
	}

	f := billing.MonthEndForecast(ctx, driver, profileID, bills, now)
	ci := billing.CostInfoMap(billing.BillCostBreakdown(bills, now, nil))
	billing.ApplyForecast(ci, f, "")
	hoursLeft := decimal.NewFromInt(int64(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Sub(now) / time.Hour)) // 372
	want := cur.Add(decimal.RequireFromString("0.02").Mul(hoursLeft))                                         // 0.06 + 7.44
	if got := decimal.RequireFromString(ci["forecastedMonthEndCosts"].(json.Number).String()); !got.Equal(want) {
		t.Fatalf("forecast = %s, want %s", got, want)
	}
	if ci["forecastApproximate"] != false {
		t.Fatalf("fully rated → not approximate, got %v (%v)", ci["forecastApproximate"], ci["forecastApproximateReasons"])
	}
	if got := f.ByResource[vm.ID]; !got.Equal(decimal.RequireFromString("0.02").Mul(hoursLeft)) {
		t.Fatalf("vm projection = %s", got)
	}

	// Read-only: the forecast changed no bill.
	after, _ := billingRepo.BillsByBillingProfile(ctx, profileID)
	if c2, _ := billing.MonthlyBillCosts(after, now); !c2.Equal(cur) || len(after) != 1 {
		t.Fatalf("forecast wrote: current %s → %s, bills %d", cur, c2, len(after))
	}

	// Strictly read-only: an ACTIVE profile with no currency (which FindByID backfills) stays blank.
	if _, err := db.C("billingProfile").SetByID(ctx, profileID, pgdoc.M{}, []string{"currency"}); err != nil {
		t.Fatal(err)
	}
	if _, err := driver.ForecastInput(ctx, profileID, now); err != nil {
		t.Fatal(err)
	}
	var raw pgdoc.M
	if found, err := db.C("billingProfile").Get(ctx, profileID, &raw); err != nil || !found {
		t.Fatalf("reload profile: %v", err)
	}
	if c, ok := raw["currency"]; ok && c != "" {
		t.Fatalf("the forecast wrote the profile's currency: %v", c)
	}

	// A suspended profile accrues nothing more: forecast == current.
	if _, err := db.C("billingProfile").SetByID(ctx, profileID, pgdoc.M{"status": billing.StatusSuspended}, nil); err != nil {
		t.Fatal(err)
	}
	f = billing.MonthEndForecast(ctx, driver, profileID, bills, now)
	if !f.Projected.IsZero() {
		t.Fatalf("suspended profile projected %s", f.Projected)
	}

	if _, err := db.C("billingProfile").SetByID(ctx, profileID, pgdoc.M{"status": billing.StatusActive, "currency": "USD"}, nil); err != nil {
		t.Fatal(err)
	}
	// Snapshots that ended this month (an hourly rotation) do not use up the resource cap, and change no projection.
	want = billing.MonthEndForecast(ctx, driver, profileID, bills, now).Projected
	ended := now.Add(-time.Hour)
	for i := 0; i <= billing.ForecastMaxResources; i++ {
		started := ended.Add(-time.Duration(i+1) * time.Second)
		mustInsert(t, db, "cloudResourceHistory", cloud.History{
			CloudResourceID: fmt.Sprintf("%s-snapshots-s-%d", vm.ID, started.Unix()), ServiceID: "svc-x", ProjectID: projectID,
			Type: cloud.TypeServerAddon, CreatedAt: &started, DeletedAt: &ended,
			Data: map[string]any{cloud.DataAddonOf: vm.ID, "server": map[string]any{"snapshots": map[string]any{
				"diskGb": 20, "items": []any{map[string]any{"name": "s", "createdAt": started.Format(time.RFC3339)}}}}},
		})
	}
	if _, err := driver.ForecastInput(ctx, profileID, now); err != nil {
		t.Fatalf("ended snapshots: %v", err)
	}
	if got := billing.MonthEndForecast(ctx, driver, profileID, bills, now).Projected; !got.Equal(want) {
		t.Fatalf("ended snapshots moved the projection: %s, want %s", got, want)
	}

	// Past the resource cap the resolution refuses rather than run unbounded.
	for i := 0; i < billing.ForecastMaxResources; i++ {
		if _, err := cloudRepo.Insert(ctx, server(fmt.Sprintf("bulk-%d", i), "ACTIVE")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := driver.ForecastInput(ctx, profileID, now); !errors.Is(err, billing.ErrForecastTooLarge) {
		t.Fatalf("over the cap: err = %v, want ErrForecastTooLarge", err)
	}
}

// oneResourceForecast is a profile with one project and this one row, priced by these rules. charge runs the real charge
// job on it. check compares what is billed, and the month end that is forecast, at a time.
func oneResourceForecast(t *testing.T, row cloud.CloudResource, provider billingresource.Provider, rules ...pricing.PricePlanRule) (charge func(timeUnit string, at time.Time), check func(at time.Time, billed, monthEnd string)) {
	t.Helper()
	ctx := context.Background()
	db := freshPG(t)
	billingRepo := billing.NewRepo(db)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	profileID := mustInsertID(t, db, "billingProfile", pgdoc.M{
		"status": billing.StatusActive, "currency": "USD", "pricePlanConfig": pgdoc.M{"includePublicPricePlans": true},
	})
	row.ServiceID = "s3"
	row.ProjectID = mustInsertID(t, db, "project", pgdoc.M{
		"name": "p1", "status": project.StatusEnabled, "billingProfileId": profileID,
		"memberships": []any{}, "services": []any{pgdoc.M{"serviceId": "s3"}},
	})
	mustInsert(t, db, "externalService", pgdoc.M{"_id": "s3", "type": externalservice.TypeCloud, "name": "store", "config": pgdoc.M{"provider": "rustfs"}})
	if _, err := cloud.NewRepo(db).Insert(ctx, &row); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, db, "pricePlan", pricing.PricePlan{ID: "pp", Enabled: true, AccessMode: pricing.AccessPublic})
	for _, r := range rules {
		r.PricePlanID, r.ResourceType = "pp", provider.Type()
		mustInsert(t, db, "pricePlanRule", r)
	}
	driver := billingjob.New(billingjob.Deps{
		Billing: billingRepo, ExternalServices: externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("k")),
		Projects: project.NewRepo(db), Orgs: org.NewRepo(db), Pricing: pricing.NewRepo(db),
		Engine: pricing.NewEngine(pricing.SystemClock()), Cloud: cloud.NewRepo(db),
		Registry: map[string]billingresource.Provider{row.Type: provider},
	})
	charge = func(timeUnit string, at time.Time) {
		t.Helper()
		if err := driver.ChargeProfileByID(ctx, profileID, timeUnit, at); err != nil {
			t.Fatal(err)
		}
	}
	check = func(at time.Time, billed, monthEnd string) {
		t.Helper()
		bills, err := billingRepo.BillsByBillingProfile(ctx, profileID)
		if err != nil {
			t.Fatal(err)
		}
		cur, _ := billing.MonthlyBillCosts(bills, at)
		end := cur.Add(billing.MonthEndForecast(ctx, driver, profileID, bills, at).Projected)
		if !cur.Equal(decimal.RequireFromString(billed)) || !end.Equal(decimal.RequireFromString(monthEnd)) {
			t.Errorf("%s: billed %s and %s at the month end, want %s and %s", at.Format("02 15:04"), cur, end, billed, monthEnd)
		}
	}
	return charge, check
}

func priceOf(timeUnit, attribute, price string) pricing.PricePlanRule {
	return pricing.PricePlanRule{TimeUnit: timeUnit, Prices: []pricing.PricePlanRulePrice{{AttributeName: attribute, Tiers: []pricing.PriceTier{{Value: dptr(price)}}}}}
}

// A bucket that was empty until 10:07 on the 10th, through the real charge job: the forecast before its first charge, the
// charges and the forecast after them all count from that hour, not from the start of the month.
func TestBucketForecastCountsFromTheChange(t *testing.T) {
	created := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	seen := time.Date(2026, 11, 10, 10, 7, 0, 0, time.UTC)
	charge, check := oneResourceForecast(t, cloud.CloudResource{
		ExternalID: "photos", Type: cloud.TypeBucket, CreatedAt: &created, UpdatedAt: &seen,
		Data: map[string]any{"bucketName": "photos", "sizeInBytes": 5 << 30,
			"pastUsage": []any{map[string]any{"until": seen.Format(time.RFC3339), "sizeInBytes": 0}}},
	}, billingresource.NewBucketProvider(), priceOf(pricing.TimeUnitHour, "size_gb", "1"))
	const all = "2470" // 494 hours from 10:00 on the 10th, 5 GB
	check(seen.Add(10*time.Minute), "0", all)
	for _, c := range []struct {
		at     time.Time
		billed string
	}{{seen.Truncate(time.Hour).Add(time.Hour), "5"}, {time.Date(2026, 11, 30, 23, 0, 0, 0, time.UTC), "2465"}} {
		charge(pricing.TimeUnitHour, c.at)
		check(c.at.Add(time.Minute), c.billed, all)
	}
}

// A container registry emptied at 10:07 on the 10th, with a price on existence: the charge counts no hour from then on, and
// neither does the forecast. The month rule, which the charge still adds once, stays in it.
func TestEmptyRegistryForecast(t *testing.T) {
	created := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	emptied := time.Date(2026, 11, 10, 10, 7, 0, 0, time.UTC)
	charge, check := oneResourceForecast(t, cloud.CloudResource{
		ExternalID: "images", Type: cloud.TypeRegistry, CreatedAt: &created, UpdatedAt: &emptied,
		Data: map[string]any{"usedBytes": 0, "sizes": []any{
			map[string]any{"at": created.Format(time.RFC3339), "gb": 5}, map[string]any{"at": emptied.Format(time.RFC3339), "gb": 0}}},
	}, billingresource.NewRegistryProvider(), priceOf(pricing.TimeUnitHour, "existence", "1"), priceOf(pricing.TimeUnitMonth, "existence", "100"))
	check(emptied.Add(-time.Minute), "0", "820") // still 5 GB: the 720 hours of the month
	check(emptied.Add(time.Minute), "0", "100")  // the 226 hours before are the next charge's
	eleven := emptied.Truncate(time.Hour).Add(time.Hour)
	charge(pricing.TimeUnitHour, eleven)
	check(eleven.Add(time.Minute), "226", "326")
	charge(pricing.TimeUnitMonth, eleven)
	charge(pricing.TimeUnitHour, eleven.Add(time.Hour))
	check(eleven.Add(time.Hour+time.Minute), "326", "326")
}
