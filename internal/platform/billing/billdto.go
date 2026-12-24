package billing

import (
	"encoding/json"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// BillDto + BillItemDto are the client wire shapes for GET /api/v1/bill/{bp}[/{billId}].
// Money is a JSON NUMBER (a big-decimal value), so the fields are json.Number — never
// money.Money (which quotes).
//
// Null-omit behavior: toBillDto never sets vatRate
// → it stays null → OMITTED; it never sets year/month → they stay 0 → primitive ints, EMITTED.
// sentAt/dueAt are OMITTED on an OPEN bill, also when they are stored (issuedDates).
// The gross/net/unpaid math reuses the existing pricing layer (tax → FX), so this is the
// I/O mapping only.
type BillItemDto struct {
	Name         string `json:"name,omitempty"`
	ResourceID   string `json:"resourceId,omitempty"`
	ResourceType string `json:"resourceType,omitempty"`
	// ProjectID lets the (org-scoped) bill be grouped/filtered per project on the client.
	ProjectID string      `json:"projectId,omitempty"`
	Currency  string      `json:"currency,omitempty"`
	NetAmount json.Number `json:"netAmount"`
}

type BillDto struct {
	ID                        string                             `json:"id,omitempty"`
	Status                    string                             `json:"status,omitempty"`
	Items                     []BillItemDto                      `json:"items"`
	BillingCycle              *pricing.BillBillingCycle          `json:"billingCycle,omitempty"`
	InvoiceNumber             string                             `json:"invoiceNumber,omitempty"`
	InvoiceCurrency           string                             `json:"invoiceCurrency,omitempty"`
	BillingProfileID          string                             `json:"billingProfileId,omitempty"`
	GrossAmount               json.Number                        `json:"grossAmount"`
	NetAmount                 json.Number                        `json:"netAmount"`
	UnpaidGrossAmount         json.Number                        `json:"unpaidGrossAmount"`
	AppliedAccountCredits     []pricing.AppliedAccountCredit     `json:"appliedAccountCredits,omitempty"`
	CollectedAmounts          []pricing.AppliedCollectedCredit   `json:"collectedAmounts,omitempty"`
	AppliedPromotionalCredits []pricing.AppliedPromotionalCredit `json:"appliedPromotionalCredits,omitempty"`
	Adjustments               []pricing.BillAdjustment           `json:"adjustments,omitempty"`
	// toBillDto leaves year/month at 0 (primitive ints — always emitted, NON_NULL keeps them).
	Year  int `json:"year"`
	Month int `json:"month"`
	// vatRate is NOT set by toBillDto → null → omitted (NON_NULL).
	// SentAt and DueAt are the dates the PDF prints; CreatedAt is when the cycle's bill was opened.
	SentAt    *time.Time `json:"sentAt,omitempty"`
	DueAt     *time.Time `json:"dueAt,omitempty"`
	CreatedAt *time.Time `json:"createdAt,omitempty"`
	UpdatedAt *time.Time `json:"updatedAt,omitempty"`
}

// ToBillDto builds the client BillDto from (billingProfile, bill). `rates` are the bill's tax
// rates (TaxTable.ForBill), `baseCurrency` the billingConfiguration base currency, `x` the FX exchanger
// (same-currency ⇒ identity, no fetch); `now` is the FX-rate instant. The net base is the
// with-adjustments product-currency net (matches getNetAmountBillProductCurrencyWithAdjustments).
func ToBillDto(profile *BillingProfile, bill *pricing.Bill, rates []pricing.TaxRate, baseCurrency string, x *pricing.Exchanger, now time.Time) (*BillDto, error) {
	// A profile an operator activated before it had billing details carries no currency: it bills in the base currency.
	currency := profile.Currency
	if currency == "" {
		currency = baseCurrency
	}
	netBase := pricing.GetNetAmountBillProductCurrencyWithAdjustments(bill)
	netAmount, err := x.ExchangeToBillingProfileCurrency(netBase, currency, baseCurrency, now)
	if err != nil {
		return nil, err
	}
	rate, err := x.GetExchangeRate(baseCurrency, currency, now)
	if err != nil {
		return nil, err
	}
	// The gross is rounded to what a card charge in the currency can carry, as settlement rounds it,
	// so the invoice's total and tax equal what the card is charged.
	taxBase := pricing.BillTaxBase(bill.Status, netBase)
	grossAmount := pricing.ChargeableAmount(rate.Mul(pricing.CalculateGrossAmount(taxBase, rates)), currency)

	unpaid := decimal.Zero
	if bill.Status == pricing.BillStatusSent {
		unpaid = unpaidGross(bill, rates, rate, currency)
	}

	// Items, adjustments and applied credits are stored in the base currency; the net and gross above are in the profile's. Every amount
	// goes out in the profile's currency, so the bill's lines add up to its total.
	items := make([]BillItemDto, 0, len(bill.Items))
	for i := range bill.Items {
		it := &bill.Items[i]
		items = append(items, BillItemDto{
			Name:         it.Name,
			ResourceID:   it.ResourceID,
			ResourceType: it.ResourceType,
			ProjectID:    it.ProjectID,
			Currency:     currency,
			NetAmount:    num(rate.Mul(it.NetAmount)),
		})
	}
	var adjustments []pricing.BillAdjustment
	for _, a := range bill.Adjustments {
		if a.Amount != nil {
			v := rate.Mul(*a.Amount)
			a.Amount = &v
		}
		adjustments = append(adjustments, a)
	}

	conv := func(d *decimal.Decimal) *decimal.Decimal {
		if d == nil {
			return nil
		}
		v := rate.Mul(*d)
		return &v
	}
	accountCredits := make([]pricing.AppliedAccountCredit, len(bill.AppliedAccountCredits))
	for i, c := range bill.AppliedAccountCredits {
		c.Amount, c.GrossAmount = conv(c.Amount), conv(c.GrossAmount)
		accountCredits[i] = c
	}
	collected := make([]pricing.AppliedCollectedCredit, len(bill.CollectedAmounts))
	for i, c := range bill.CollectedAmounts {
		c.Amount, c.GrossAmount = conv(c.Amount), conv(c.GrossAmount)
		collected[i] = c
	}
	promoCredits := make([]pricing.AppliedPromotionalCredit, len(bill.AppliedPromotionalCredits))
	for i, c := range bill.AppliedPromotionalCredits {
		c.Amount, c.GrossAmount = conv(c.Amount), conv(c.GrossAmount)
		promoCredits[i] = c
	}

	sentAt, dueAt := issuedDates(bill)
	return &BillDto{
		ID:                        bill.ID,
		Status:                    string(bill.Status),
		Items:                     items,
		BillingCycle:              bill.BillingCycle,
		InvoiceNumber:             bill.InvoiceNumber,
		InvoiceCurrency:           bill.InvoiceCurrency,
		BillingProfileID:          bill.BillingProfileID,
		GrossAmount:               num(grossAmount),
		NetAmount:                 num(netAmount),
		UnpaidGrossAmount:         num(unpaid),
		AppliedAccountCredits:     accountCredits,
		CollectedAmounts:          collected,
		AppliedPromotionalCredits: promoCredits,
		Adjustments:               adjustments,
		SentAt:                    sentAt,
		DueAt:                     dueAt,
		CreatedAt:                 bill.CreatedAt,
		UpdatedAt:                 bill.UpdatedAt,
	}, nil
}

// unpaidGross is what is left to pay on an issued bill, tax included, as a card is charged for it (CollectService),
// the mail asks for it (amountDue) and a recorded payment settles it (RecordManualPayment):
// the unpaid net in the profile's currency, taxed, rounded to what a charge in that currency can carry.
func unpaidGross(bill *pricing.Bill, rates []pricing.TaxRate, rate decimal.Decimal, currency string) decimal.Decimal {
	net := rate.Mul(pricing.GetUnpaidAmountBillProductCurrency(bill))
	return pricing.ChargeableAmount(pricing.CalculateGrossAmount(net, rates), currency)
}

// PayableAmount is what is left to pay, tax included, on the issued bills among a profile's `bills`: the sum of the
// amounts ToBillDto shows for them (each with the bill's own tax rates), in the profile's currency (also returned with an error). A bill with nothing left
// to pay is not charged and takes nothing off the others. An exchange rate is needed only when something is payable.
func PayableAmount(profile *BillingProfile, bills []pricing.Bill, taxes TaxTable, baseCurrency string, x *pricing.Exchanger, now time.Time) (decimal.Decimal, string, error) {
	currency := profile.Currency
	if currency == "" {
		currency = baseCurrency
	}
	total := decimal.Zero
	for i := range bills {
		b := &bills[i]
		if b.Status != pricing.BillStatusSent || !pricing.GetUnpaidAmountBillProductCurrency(b).IsPositive() {
			continue
		}
		rate, err := x.GetExchangeRate(baseCurrency, currency, now)
		if err != nil {
			return decimal.Zero, currency, err
		}
		total = total.Add(unpaidGross(b, taxes.ForBill(profile, b, now), rate, currency))
	}
	return total, currency, nil
}

// issuedDates returns the stored issue and due instants of an issued bill, nil for any other. An
// operator can set a sent bill back to OPEN, which keeps both stored. A due date before the issue date
// is the one of an earlier send, which a later send with nothing left to pay used to keep: not shown.
func issuedDates(bill *pricing.Bill) (sentAt, dueAt *time.Time) {
	switch bill.Status {
	case pricing.BillStatusSent, pricing.BillStatusPaid:
		if bill.SentAt != nil && bill.DueAt != nil && bill.DueAt.Before(*bill.SentAt) {
			return bill.SentAt, nil
		}
		return bill.SentAt, bill.DueAt
	}
	return nil, nil
}

// num renders a Decimal as a JSON number. The canonical decimal string is
// emitted unquoted; scale-exact big-decimal matching is a refinement.
func num(d decimal.Decimal) json.Number { return json.Number(d.String()) }
