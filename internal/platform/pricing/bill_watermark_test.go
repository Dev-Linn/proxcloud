package pricing

import (
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// Older queued cycles may run after a newer one; they must not rewind a watermark
// and make the next new cycle charge that interval for a second time.
func TestWatermarksNeverRewind(t *testing.T) {
	start := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	for _, unit := range []string{TimeUnitMinute, TimeUnitHour} {
		d := time.Hour
		if unit == TimeUnitMinute {
			d = time.Minute
		}
		cycle := start.AddDate(0, 0, -4)
		bill := &Bill{InvoiceCurrency: "USD", BillingCycle: &BillBillingCycle{StartDate: &cycle}}
		res := billRes("r", nil)
		res.CreatedAt = &start
		rules := []PricePlanRuleResult{result("rule1", ApplyAddToTotal, amt("vcpu", "5"))}
		for _, n := range []int{2, 1, 3} {
			ct := start.Add(time.Duration(n) * d)
			SaveChargingToBill(RatingContext{TimeUnit: unit, CycleTimestamp: ct}, BillingContext{}, bill, res, rules, ct)
		}
		it := onlyItem(t, bill)
		if !it.NetAmount.Equal(mustDec("15")) {
			t.Fatalf("%s out-of-order net=%s want15", unit, it.NetAmount)
		}
	}
}

// A row archived after a cycle boundary but before that cycle's charge ran (deleted 13:00:10, the 13:00 charge runs at
// 13:00:30) is rated up to its deletion, so the next charge must not rate the 13:00 hour again: the hours it existed
// in are 10, 11, 12 and 13.
func TestDeletedPastTheCycleIsBilledOnce(t *testing.T) {
	day := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	at := func(h, m, s int) time.Time {
		return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second)
	}
	cycle := day.AddDate(0, 0, -4)
	bill := &Bill{InvoiceCurrency: "USD", BillingCycle: &BillBillingCycle{StartDate: &cycle}}
	rule := []PricePlanRuleResult{result("rule1", ApplyAddToTotal, amt("vcpu", "5"))}
	res := billRes("r", nil)
	created := at(10, 20, 0)
	res.CreatedAt = &created
	charge := func(ct time.Time, r *BillingResource) {
		SaveChargingToBill(RatingContext{TimeUnit: TimeUnitHour, CycleTimestamp: ct}, BillingContext{}, bill, r, rule, ct)
	}
	charge(at(11, 0, 0), res)
	charge(at(12, 0, 0), res)
	archived := *res
	deleted := at(13, 0, 10)
	archived.DeletedAt = &deleted
	for h := 13; h <= 15; h++ {
		charge(at(h, 0, 0), &archived)
	}
	if it := onlyItem(t, bill); *it.TimeUnits.Hour != 4 || !it.NetAmount.Equal(mustDec("20")) {
		t.Errorf("hour=%d net=%s, want 4 / 20", *it.TimeUnits.Hour, it.NetAmount)
	}
}

// A sandbox's minutes (internal/cloud/billingresource/sandbox.go hands the engine a start and an end on minute
// boundaries): 39 s run in the 18:48 minute is one minute, 4m50s from 18:44 is five, whichever charges see them.
func TestSandboxMinutesBilledOnce(t *testing.T) {
	day := time.Date(2026, 11, 7, 18, 0, 0, 0, time.UTC)
	at := func(m int) time.Time { return day.Add(time.Duration(m) * time.Minute) }
	cycle := day.AddDate(0, 0, -6)
	rule := []PricePlanRuleResult{result("rule1", ApplyAddToTotal, amt("vcpus", "1"))}
	for _, tc := range []struct {
		name              string
		start, end        time.Time
		running, archived []time.Time // charges while the row runs, then after it ended
		want              int64
	}{
		{"short, ended before the first charge", at(48), at(49), nil, []time.Time{at(48), at(50)}, 1},
		{"rated while running, then ended", at(44), at(49), []time.Time{at(48)}, []time.Time{at(50), at(51)}, 5},
	} {
		bill := &Bill{InvoiceCurrency: "USD", BillingCycle: &BillBillingCycle{StartDate: &cycle}}
		res := billRes("r", nil)
		res.CreatedAt = &tc.start
		for _, ct := range tc.running {
			SaveChargingToBill(RatingContext{TimeUnit: TimeUnitMinute, CycleTimestamp: ct}, BillingContext{}, bill, res, rule, ct)
		}
		ended := *res
		ended.DeletedAt = &tc.end
		for _, ct := range tc.archived {
			SaveChargingToBill(RatingContext{TimeUnit: TimeUnitMinute, CycleTimestamp: ct}, BillingContext{}, bill, &ended, rule, ct)
		}
		if it := onlyItem(t, bill); *it.TimeUnits.Minute != tc.want {
			t.Errorf("%s: %d minutes, want %d", tc.name, *it.TimeUnits.Minute, tc.want)
		}
	}
}

// ChargedUpTo says a charge at the cutoff counts nothing for a resource exactly when getTimeUnitsDiff is 0
// for its item, and that a resource the charge does not rate is no unit left.
func TestChargedUpTo(t *testing.T) {
	cutoff := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := cutoff.Add(d); return &v }
	for _, c := range []struct {
		name string
		mark *time.Time // the item's hour watermark; nil = no item
		res  func(*BillingResource)
		want bool
	}{
		{"watermark on the cutoff", at(0), nil, true},
		{"watermark an hour short", at(-time.Hour), nil, false},
		{"no item", nil, nil, false},
		{"deleted before the cutoff, watermark on the deletion", at(-11*time.Hour - 40*time.Minute), func(r *BillingResource) { r.DeletedAt = at(-11*time.Hour - 40*time.Minute) }, true},
		{"deleted before the cutoff, watermark short of it", at(-12 * time.Hour), func(r *BillingResource) { r.DeletedAt = at(-11*time.Hour - 40*time.Minute) }, false},
		{"created after the cutoff", nil, func(r *BillingResource) { r.CreatedAt = at(time.Minute) }, true},
		{"an earlier interval on an hour charge", nil, func(r *BillingResource) { r.EarlierInterval = true }, true},
	} {
		res := billRes("r", nil)
		if c.res != nil {
			c.res(res)
		}
		bill := &Bill{}
		if c.mark != nil {
			bill.Items = []BillItem{itemWith(&BillItemTimeUnits{Hour: ptr64(1), HourLastRateTime: c.mark})}
			if diff := getTimeUnitsDiff(BillingContext{}, RatingContext{TimeUnit: TimeUnitHour, CycleTimestamp: cutoff}, &bill.Items[0], res); (diff == 0) != c.want {
				t.Fatalf("%s: getTimeUnitsDiff = %d, the case is wrong", c.name, diff)
			}
		}
		if got := ChargedUpTo(bill, []*BillingResource{res}, TimeUnitHour, cutoff); got != c.want {
			t.Errorf("%s: ChargedUpTo = %v, want %v", c.name, got, c.want)
		}
	}
}

// A charge leaves out each unit that ended in an unobserved time, whichever pass opened the item and whether or not one
// has moved it before.
func TestUnobservedUnitsAreNotCounted(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 11, 7, h, m, 0, 0, time.UTC) }
	cycle := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	rule := []PricePlanRuleResult{result("rule1", ApplyAddToTotal, amt("vcpus", "1"))}
	unobserved := []billingapi.Interval{{From: at(10, 40), To: at(12, 10)}, {From: at(11, 30), To: at(12, 0)}} // the two overlap
	for _, tc := range []struct {
		name          string
		created       time.Time
		first, second int // the hours of two charges; second 0 = none
		deleted       *time.Time
		want          int64
	}{
		{"every hour but the last closed unobserved", at(10, 5), 13, 0, nil, 1},
		{"hours before the time and after it count", at(8, 30), 14, 0, nil, 4}, // 8, 9, 12 and 13
		{"the time ends with the charge", at(10, 5), 12, 13, nil, 1},
		{"an item that was moved before the time", at(9, 5), 10, 13, nil, 2}, // 9 and 12
		{"deleted in the time", at(10, 5), 13, 0, new(at(11, 40)), 0},
	} {
		bill := &Bill{InvoiceCurrency: "USD", BillingCycle: &BillBillingCycle{StartDate: &cycle}}
		res := billRes("r", nil)
		res.CreatedAt, res.DeletedAt, res.Unobserved = &tc.created, tc.deleted, unobserved
		SaveChargingToBill(RatingContext{TimeUnit: TimeUnitMinute, CycleTimestamp: at(tc.first, 0)}, BillingContext{}, bill, res, nil, cycle) // no minute rule
		for _, h := range []int{tc.first, tc.second} {
			if h > 0 {
				SaveChargingToBill(RatingContext{TimeUnit: TimeUnitHour, CycleTimestamp: at(h, 0)}, BillingContext{}, bill, res, rule, cycle)
			}
		}
		if it := onlyItem(t, bill); *it.TimeUnits.Hour != tc.want {
			t.Errorf("%s: %d hours, want %d", tc.name, *it.TimeUnits.Hour, tc.want)
		}
	}
}
