package payment

import (
	"fmt"
	"strings"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// currency.go is the one place that knows how many decimals a currency has when it is charged.
// Money is carried in major units (10.50 USD, 1000 JPY, 5.120 KWD) everywhere above the gateways;
// a gateway converts on its own wire: Stripe takes an integer in the currency's smallest unit,
// Airwallex a decimal in major units. Multiplying every currency by 100 charged a zero-decimal
// currency a hundred times the amount and a three-decimal one a tenth of it.
//
// The table is ISO 4217's minor-unit exponent, with what Stripe documents differently
// (https://docs.stripe.com/currencies, "Zero-decimal currencies", "Three-decimal currencies" and
// "Special cases"):
//   - MGA has exponent 2 in ISO 4217 and is zero-decimal at Stripe; nobody prices in a fifth of an
//     ariary, so it is charged in whole units everywhere.
//   - ISK and UGX are zero-decimal, and Stripe still wants them as a two-decimal integer whose
//     last two digits are 00 ("to charge 5 ISK, provide an amount value of 500").
//   - The three-decimal currencies (BHD, JOD, KWD, OMR, TND) are sent times 1000 with the last
//     digit 0, so a charge has two usable decimals.
//   - HUF and TWD are plain two-decimal currencies for a charge (their rule is about payouts).

func currencyCode(currency string) string { return strings.ToUpper(strings.TrimSpace(currency)) }

// stripeTwoDecimalWire are the zero-decimal currencies Stripe takes as a two-decimal integer ending in 00.
var stripeTwoDecimalWire = map[string]bool{"ISK": true, "UGX": true}

// MinorUnitExponent, ChargeExponent and ChargeableAmount live in pricing so the invoice PDF and the
// gateways round with the same table.
func MinorUnitExponent(currency string) int32 { return pricing.MinorUnitExponent(currency) }
func ChargeExponent(currency string) int32    { return pricing.ChargeExponent(currency) }
func ChargeableAmount(amount decimal.Decimal, currency string) decimal.Decimal {
	return pricing.ChargeableAmount(amount, currency)
}

// roundHalfDown rounds a non-negative amount to `places` decimals with ties toward zero, the rounding
// the card charge has always used for an amount that still has more decimals than it can carry.
func roundHalfDown(amount decimal.Decimal, places int32) decimal.Decimal {
	if amount.IsNegative() {
		return amount.Truncate(places)
	}
	return amount.Shift(places).Sub(decimal.NewFromFloat(0.5)).Ceil().Shift(-places)
}

// gatewayAmount is the major-unit amount a gateway is asked for: a positive amount at the
// currency's charge precision. An amount that rounds to nothing is refused, never sent as 0.
func gatewayAmount(amount decimal.Decimal, currency string) (decimal.Decimal, error) {
	if currencyCode(currency) == "" {
		return decimal.Zero, fmt.Errorf("payment: no currency for an amount of %s", amount)
	}
	out := roundHalfDown(amount, ChargeExponent(currency))
	if !out.IsPositive() {
		return decimal.Zero, fmt.Errorf("payment: %s %s is not a chargeable amount", amount, currencyCode(currency))
	}
	return out, nil
}

// StripeAmount converts a major-unit amount to the integer Stripe's API takes for the currency.
func StripeAmount(amount decimal.Decimal, currency string) (int64, error) {
	major, err := gatewayAmount(amount, currency)
	if err != nil {
		return 0, err
	}
	return major.Shift(stripeWireExponent(currency)).IntPart(), nil
}

// StripeMajorAmount converts an integer amount read from Stripe's API back to major units.
func StripeMajorAmount(units int64, currency string) decimal.Decimal {
	return decimal.New(units, -stripeWireExponent(currency))
}

// stripeWireExponent is the power of ten between a major unit and Stripe's integer for the currency.
func stripeWireExponent(currency string) int32 {
	c := currencyCode(currency)
	if stripeTwoDecimalWire[c] {
		return 2
	}
	return MinorUnitExponent(c)
}

// CardVerificationAmount is the hold placed on a card being registered: 1.00 in a currency with
// decimals, 100 units in a zero-decimal one (1 yen is below what a gateway authorizes).
func CardVerificationAmount(currency string) decimal.Decimal {
	if MinorUnitExponent(currency) == 0 {
		return decimal.NewFromInt(100)
	}
	return decimal.NewFromInt(1)
}
