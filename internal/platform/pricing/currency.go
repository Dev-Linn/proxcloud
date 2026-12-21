package pricing

import (
	"strings"

	"github.com/shopspring/decimal"
)

// currency.go is the one place that knows how many decimals a currency has when it is charged.
// The billing invoice PDF and the payment gateways both read it, so the printed total is exactly
// the amount the gateway is asked for.
//
// zeroDecimal are the currencies charged in whole units.
var zeroDecimal = map[string]bool{
	"BIF": true, "CLP": true, "DJF": true, "GNF": true, "ISK": true, "JPY": true, "KMF": true, "KRW": true,
	"MGA": true, "PYG": true, "RWF": true, "UGX": true, "UYI": true, "VND": true, "VUV": true, "XAF": true,
	"XOF": true, "XPF": true,
}

// threeDecimal are the currencies whose minor unit is a thousandth.
var threeDecimal = map[string]bool{"BHD": true, "IQD": true, "JOD": true, "KWD": true, "LYD": true, "OMR": true, "TND": true}

func currencyCode(currency string) string { return strings.ToUpper(strings.TrimSpace(currency)) }

// MinorUnitExponent is the number of decimals of the currency's smallest unit (ISO 4217, MGA as 0).
func MinorUnitExponent(currency string) int32 {
	switch c := currencyCode(currency); {
	case zeroDecimal[c]:
		return 0
	case threeDecimal[c]:
		return 3
	}
	return 2
}

// ChargeExponent is the number of decimals a card charge in the currency can carry: the minor-unit
// exponent, and 2 for a three-decimal currency, whose last digit a gateway refuses.
func ChargeExponent(currency string) int32 {
	if e := MinorUnitExponent(currency); e < 2 {
		return e
	}
	return 2
}

// ChargeableAmount rounds a major-unit amount to what a card charge in the currency can carry
// (HALF_UP). The flows round the gross with it before they store it, so the amount on the
// transaction is the amount the gateway is asked for.
func ChargeableAmount(amount decimal.Decimal, currency string) decimal.Decimal {
	return amount.Round(ChargeExponent(currency))
}
