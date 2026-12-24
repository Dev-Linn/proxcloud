package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// TaxConfiguration is the billing profile's Tax tab.
//
//	switch off                    tax is automatic (country, audience, window)
//	switch on, no rule            the customer pays no tax
//	switch on, a rule             that rate and no other, whatever its country, audience and access mode
//	switch on, a rule that is
//	deleted or outside its window tax is automatic; ErrTaxRuleUnresolved when no automatic rate applies either
type TaxConfiguration struct {
	DisableAutomaticTaxCalculation bool   `json:"disableAutomaticTaxCalculation"`
	TaxRuleID                      string `json:"taxRuleId,omitempty"`
}

// ErrTaxRuleUnresolved refuses to issue a bill or to charge a customer whose pinned rule is gone while nothing can stand
// in for it: only the operator's explicit "no tax" may charge none.
var ErrTaxRuleUnresolved = httpx.NewError(http.StatusConflict, http.StatusConflict,
	"The tax rule set for this billing profile has ended, has not started or was deleted, and no other tax rate applies. An operator has to choose the tax on the Tax tab of the billing profile.")

// TaxTable is every configured tax rate. It is the one place that picks the rates of a customer or of a bill: every
// amount with tax (bill, invoice, mail, charge, deposit, payment, order) asks it, so they agree.
// TestTaxRatesArePickedInOnePlace refuses another reader.
type TaxTable []pricing.TaxRate

// LoadTaxTable reads the rates. A failed read is an error, never an empty table: that would charge no tax. A nil repo
// has no rates.
func LoadTaxTable(ctx context.Context, repo *pricing.Repo) (TaxTable, error) {
	if repo == nil {
		return nil, nil
	}
	return repo.AllTaxRates(ctx)
}

// ForProfile picks the rates the customer is charged at `at` (empty, never nil, for no tax).
func (t TaxTable) ForProfile(bp *BillingProfile, at time.Time) ([]pricing.TaxRate, error) {
	automatic := pricing.SelectTaxRates(t, bp.Country, bp.Company, at)
	c := bp.TaxConfiguration
	if c == nil || !c.DisableAutomaticTaxCalculation {
		return automatic, nil
	}
	if c.TaxRuleID == "" {
		return []pricing.TaxRate{}, nil
	}
	for _, r := range t {
		if r.ID == c.TaxRuleID && r.InForce(at) {
			return []pricing.TaxRate{r}, nil
		}
	}
	if len(automatic) == 0 {
		return nil, ErrTaxRuleUnresolved
	}
	return automatic, nil
}

// ForBill picks the rates of one bill. An open bill follows the customer's settings; it is only shown, so one whose
// pinned rule is unresolved is shown without tax, and the send refuses it. An issued one keeps the rates it was issued
// with. One issued before bills stored them (none on it) was taxed automatically, whatever the Tax tab said, so it keeps
// that: the rates in force at its issue instant.
func (t TaxTable) ForBill(bp *BillingProfile, bill *pricing.Bill, now time.Time) []pricing.TaxRate {
	if !pricing.IsIssued(bill.Status) {
		rates, _ := t.ForProfile(bp, now)
		return rates
	}
	if bill.TaxRates != nil {
		return bill.TaxRates
	}
	at := now
	if bill.SentAt != nil {
		at = *bill.SentAt
	}
	return pricing.SelectTaxRates(t, bp.Country, bp.Company, at)
}

// KeepIssuedTaxRates stores on every issued bill that holds no tax rates (one issued before 0.17) the rates it is shown
// and charged with now, so that a later change of a rate or of the customer's country does not move it. No amount
// changes. It runs at every start: a replica of an older version may still issue such a bill during the upgrade. Returns
// how many bills it wrote; one profile's failure does not stop the others.
func (r *Repo) KeepIssuedTaxRates(ctx context.Context, pricingRepo *pricing.Repo) (int, error) {
	taxes, err := LoadTaxTable(ctx, pricingRepo)
	if err != nil {
		return 0, err
	}
	bare := func(more pgdoc.M) pgdoc.M {
		more["status"] = pgdoc.M{"$in": []string{string(pricing.BillStatusSent), string(pricing.BillStatusPaid)}}
		more["taxRates"] = pgdoc.M{"$exists": false}
		return more
	}
	// One read for all, without the items: the API answers no probe until this is done, and a read of the bills of one
	// profile goes through the whole table.
	var old []struct {
		ID               string             `json:"id"`
		BillingProfileID string             `json:"billingProfileId"`
		Status           pricing.BillStatus `json:"status"`
		SentAt           *time.Time         `json:"sentAt"`
	}
	if err := r.bills.Find(ctx, bare(pgdoc.M{}), &old); err != nil {
		return 0, err
	}
	if err := r.profiles.Ensure(ctx); err != nil { // cannot be done in the transactions below
		return 0, err
	}
	byProfile := map[string][]pricing.Bill{}
	for _, b := range old {
		byProfile[b.BillingProfileID] = append(byProfile[b.BillingProfileID], pricing.Bill{ID: b.ID, Status: b.Status, SentAt: b.SentAt})
	}
	kept := 0
	var failed error
	for id, bills := range byProfile {
		n := 0
		// A payment replaces the bill whole: without the lock it could write the bill back without the rates.
		err := r.lockProfile(ctx, id, func(ctx context.Context) error {
			bp, err := r.FindByIDReadOnly(ctx, id)
			if err != nil {
				return err
			}
			if bp == nil {
				bp = &BillingProfile{} // a bill whose profile is gone: as RecordManualPayment taxes it
			}
			now := time.Now().UTC()
			same := map[string][]string{} // the bills that get the same rates, by those rates
			rates := map[string][]pricing.TaxRate{}
			for i := range bills {
				picked := taxes.ForBill(bp, &bills[i], now)
				key, err := json.Marshal(picked)
				if err != nil {
					return err
				}
				same[string(key)], rates[string(key)] = append(same[string(key)], bills[i].ID), picked
			}
			for key, ids := range same {
				wrote, err := r.bills.SetFields(ctx, bare(pgdoc.M{"_id": pgdoc.M{"$in": ids}}), pgdoc.M{"taxRates": rates[key]}, nil)
				if err != nil {
					return err
				}
				n += int(wrote)
			}
			return nil
		})
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("billing profile %s: %w", id, err))
			continue
		}
		kept += n
	}
	return kept, failed
}
