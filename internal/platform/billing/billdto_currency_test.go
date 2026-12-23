package billing

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// An operator can activate a profile before it has billing details, so it has no currency: its
// bills read in the base currency instead of failing (the bill list answered 500).
func TestToBillDto_NoProfileCurrency(t *testing.T) {
	dto, err := ToBillDto(&BillingProfile{}, goldenBill(pricing.BillStatusSent, "1.25"), nil, "USD", pricing.NewExchanger(nil), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if dto.NetAmount != "1.25" || dto.UnpaidGrossAmount != "1.25" {
		t.Fatalf("net = %s, unpaid = %s", dto.NetAmount, dto.UnpaidGrossAmount)
	}
}

type fixedRate decimal.Decimal

func (r fixedRate) GetExchangeRate(string, string, time.Time) (decimal.Decimal, error) {
	return decimal.Decimal(r), nil
}

// A profile in its own currency: the net is converted, so the items and adjustments must be too, or the bill page's
// subtotal (net minus adjustments) mixes currencies (EUR at 0.9, items $100, adjustment -$10 printed 91.00, not 90).
func TestToBillDto_OneCurrency(t *testing.T) {
	bill := goldenBill(pricing.BillStatusOpen, "100")
	minus10 := decimal.RequireFromString("-10")
	bill.Adjustments = []pricing.BillAdjustment{{Amount: &minus10, Type: "SAVINGS_CONTRACT"}}
	x := pricing.NewExchanger(fixedRate(decimal.RequireFromString("0.9")))
	dto, err := ToBillDto(&BillingProfile{Currency: "EUR"}, bill, nil, "USD", x, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	dec := func(s string) decimal.Decimal { return decimal.RequireFromString(s) }
	net, item, adj := dec(string(dto.NetAmount)), dec(string(dto.Items[0].NetAmount)), *dto.Adjustments[0].Amount
	if !net.Equal(dec("81")) || !item.Equal(dec("90")) || !adj.Equal(dec("-9")) || dto.Items[0].Currency != "EUR" {
		t.Fatalf("net %s item %s %s adjustment %s", net, item, dto.Items[0].Currency, adj)
	}
	if !net.Sub(adj).Equal(item) {
		t.Fatalf("subtotal %s is not the items' %s", net.Sub(adj), item)
	}
	if !bill.Adjustments[0].Amount.Equal(minus10) {
		t.Fatalf("the stored adjustment changed: %s", bill.Adjustments[0].Amount)
	}
}

// Applied credits are stored in the base currency too: a $10 credit on an EUR bill at 0.9 reads -€9, so the credit
// lines add up to the amount due.
func TestToBillDto_CreditsInProfileCurrency(t *testing.T) {
	bill := goldenBill(pricing.BillStatusSent, "100")
	ten := decimal.RequireFromString("10")
	bill.AppliedAccountCredits = []pricing.AppliedAccountCredit{{Amount: &ten, GrossAmount: &ten}}
	bill.AppliedPromotionalCredits = []pricing.AppliedPromotionalCredit{{Amount: &ten}}
	bill.CollectedAmounts = []pricing.AppliedCollectedCredit{{Amount: &ten}}
	x := pricing.NewExchanger(fixedRate(decimal.RequireFromString("0.9")))
	dto, err := ToBillDto(&BillingProfile{Currency: "EUR"}, bill, nil, "USD", x, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	nine := decimal.RequireFromString("9")
	for name, d := range map[string]*decimal.Decimal{
		"account": dto.AppliedAccountCredits[0].Amount, "account gross": dto.AppliedAccountCredits[0].GrossAmount,
		"promotional": dto.AppliedPromotionalCredits[0].Amount, "collected": dto.CollectedAmounts[0].Amount,
	} {
		if d == nil || !d.Equal(nine) {
			t.Fatalf("%s credit = %v, want 9", name, d)
		}
	}
	if !bill.AppliedAccountCredits[0].Amount.Equal(ten) {
		t.Fatalf("the stored credit changed: %s", bill.AppliedAccountCredits[0].Amount)
	}
}

// What is left to pay in another currency is what the card is charged: the net is converted, then taxed, then rounded.
// 0.04 at 151.37 is 6.0548, with 9 % tax 6.60, charged 7; taxed and rounded before the conversion it would be 6.
func TestPayableAmount_ConvertsAsTheCharge(t *testing.T) {
	bill := goldenBill(pricing.BillStatusSent, "0.04")
	rates := []pricing.TaxRate{{Level: pricing.TaxAudienceAll, RateLevels: []pricing.TaxLevel{{Level: 1, Percentage: 9}}}}
	x := pricing.NewExchanger(fixedRate(decimal.RequireFromString("151.37")))
	profile, now := &BillingProfile{Currency: "JPY"}, time.Now().UTC()
	dto, err := ToBillDto(profile, bill, rates, "USD", x, now)
	if err != nil {
		t.Fatal(err)
	}
	payable, currency, err := PayableAmount(profile, []pricing.Bill{*bill, *bill}, rates, "USD", x, now)
	if err != nil || currency != "JPY" || payable.String() != "14" || dto.UnpaidGrossAmount != "7" {
		t.Fatalf("payable = %s %s (%v), the bill shows %s; want 14 JPY for two bills of 7", payable, currency, err, dto.UnpaidGrossAmount)
	}
}
