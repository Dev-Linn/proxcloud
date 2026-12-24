package pricing

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"time"
)

// ErrChargeReconciliation prevents an async backlog from reopening an issued
// month or acknowledging a missing closing interval. Operators must reconcile;
// silently changing an issued/paid bill is never a queue retry side effect.
// A month nothing charged has no bill and no closing interval: that is no
// reconciliation.
var ErrChargeReconciliation = errors.New("billing cycle requires reconciliation (issued bill or missing closing bill)")

// ChargeResource rates one resource onto the bill at its values now. A resource whose values changed since its last
// charge (BillingResource.Past) is first charged up to the start of the unit of each change at the values it had then,
// also when those rate to nothing: its watermark moves there, so the new values never reach back over that time.
// A change behind the watermark is one a charge has passed already.
func ChargeResource(eng *Engine, rc RatingContext, bc BillingContext, bill *Bill, rules []PricePlanRule, res *BillingResource) error {
	rate := func(rc RatingContext, res *BillingResource) error {
		results, err := eng.At(rc.CycleTimestamp).ApplyPricePlanRules(rules, res, rc.TimeUnit)
		if err == nil {
			SaveChargingToBill(rc, bc, bill, res, results, rc.CycleTimestamp)
		}
		return err
	}
	unit := map[string]time.Duration{TimeUnitMinute: time.Minute, TimeUnitHour: time.Hour}[rc.TimeUnit]
	for _, past := range res.Past {
		if unit == 0 || res.NotEligibleForBilling {
			break
		}
		upTo := past.Until.UTC().Truncate(unit)
		if upTo.After(rc.CycleTimestamp) {
			upTo = rc.CycleTimestamp
		}
		if res.DeletedAt != nil && res.DeletedAt.Before(upTo) {
			upTo = *res.DeletedAt
		}
		last := watermark(bill, res, rc.TimeUnit)
		if last == nil {
			last = getLastRateTime(bill, res)
		}
		if last == nil || !upTo.After(*last) {
			continue
		}
		then, was := rc, *res
		then.CycleTimestamp, was.Past, was.Values = upTo, nil, maps.Clone(res.Values)
		maps.Copy(was.Values, past.Values)
		if err := rate(then, &was); err != nil {
			return err
		}
		for i := range bill.Items {
			if it := &bill.Items[i]; it.ResourceID == res.ResourceID && it.ResourceType == res.ResourceType {
				advanceWatermark(then, it, &was)
			}
		}
	}
	return rate(rc, res)
}

// ChargeBillingResources performs the per-(profile, service) charge step: under the profile lock,
// get or create the cycle's OPEN bill, rate each billing resource through the Engine, accumulate it
// onto the bill via SaveChargingToBill, then persist.
//
// The lock is what makes "one OPEN bill per cycle" and "no lost charge" true: the crons (hourly and
// monthly share a spec and have different ShedLock names), the debug triggers, the fan-out consumers
// and other replicas all arrive here at once. Nothing in the section touches a cloud or a gateway:
// rating and `adjust` are pure, and the caller resolved its inputs beforehand.
//
// The pure pieces (Engine.ApplyPricePlanRules, SaveChargingToBill) are golden-tested; this
// is the I/O orchestration tying them to the bill. `adjust` (nil-safe) runs after the
// rating loop, before save — it applies the
// savings-contract discount + price-adjustment rules to the bill. cycleStart/End bound the
// billing month; `now` is the charge instant (rc.CycleTimestamp). A `now` at cycleEnd is the pass
// closing that cycle's last interval: it tops up the OPEN bill and never opens one.
// An issued cycle or a missing nonempty closing bill requires reconciliation,
// not a success receipt or a fresh bill with reset month-long watermarks.
// The one exception is a month no pass inside it ever charged (a scheduler whose first
// pass is this closing one): it never had a bill, so the pass has nothing to close and
// succeeds, and the month is not billed, as if the scheduler had started after it.
func ChargeBillingResources(
	ctx context.Context,
	repo *Repo,
	eng *Engine,
	rc RatingContext,
	bc BillingContext,
	billingProfileID string,
	rules []PricePlanRule,
	resources []*BillingResource,
	cycleStart, cycleEnd, now time.Time,
	currency string,
	adjust func(*Bill),
) (*Bill, error) {
	if err := repo.PrepareCharges(ctx); err != nil {
		return nil, err
	}
	var saved *Bill
	err := repo.db.WithTx(ctx, func(ctx context.Context) error {
		if err := repo.db.LockXact(ctx, ProfileLockKey(billingProfileID)); err != nil {
			return err
		}
		issued, err := repo.IssuedBill(ctx, billingProfileID, cycleStart, cycleEnd)
		if err != nil {
			return err
		}
		if issued != nil {
			return ErrChargeReconciliation
		}
		bill, err := repo.openBill(ctx, billingProfileID, cycleStart, cycleEnd)
		if err != nil {
			return err
		}
		if bill == nil {
			if !now.Before(cycleEnd) {
				if len(resources) == 0 {
					return nil
				}
				charged, err := repo.cycleCharged(ctx, billingProfileID, cycleStart, cycleEnd)
				if err != nil {
					return err
				}
				if charged {
					return ErrChargeReconciliation
				}
				// ponytail: a pass inside the month that is still queued (its attempt failed) and runs after this
				// one opens the bill with its own charges only. Ask the durable backlog here if that matters.
				slog.Warn("closing charge: nothing was charged in this month, so it has no bill and stays unbilled",
					"billingProfileId", billingProfileID, "cycleStart", cycleStart, "timeUnit", rc.TimeUnit)
				return nil
			}
			if bill, err = repo.createBill(ctx, billingProfileID, cycleStart, cycleEnd, currency); err != nil {
				return err
			}
		}
		for _, res := range resources {
			if res.CreatedAt != nil && res.CreatedAt.After(rc.CycleTimestamp) {
				continue
			}
			if err := ChargeResource(eng, rc, bc, bill, rules, res); err != nil {
				return err
			}
		}
		if adjust != nil {
			adjust(bill)
		}
		ClampAdjustments(bill)
		saved, err = repo.saveBill(ctx, bill)
		return err
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}
