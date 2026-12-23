package billing

import (
	"context"
	"net/http"
	"time"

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
