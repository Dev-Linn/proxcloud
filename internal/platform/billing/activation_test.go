package billing

import (
	"encoding/json"
	"testing"

	"github.com/shopspring/decimal"
)

// The constraints pass on what the profile has: an approved validation, a card, deposits of the minimum amount.
func TestCanActivateByConstraint(t *testing.T) {
	card := activationFacts{card: true}
	paid := func(s string) activationFacts { return activationFacts{deposited: decimal.RequireFromString(s)} }
	validated := activationFacts{validated: true}
	for _, c := range []struct {
		name, flow string
		facts      activationFacts
		want       bool
	}{
		{"nothing set", `{}`, activationFacts{}, true},
		{"validation missing", `{"billingProfileValidation":"REQUIRED","paymentMethod":"DISABLED"}`, activationFacts{}, false},
		{"validation approved", `{"billingProfileValidation":"REQUIRED","paymentMethod":"DISABLED"}`, validated, true},
		{"no payment method", `{"paymentMethod":"REQUIRED"}`, activationFacts{}, false},
		{"any method, card", `{"paymentMethod":"REQUIRED"}`, card, true},
		{"any method, deposit", `{"paymentMethod":"REQUIRED"}`, paid("0.01"), true},
		{"a card is asked for", `{"paymentMethod":"REQUIRED","paymentMethodCard":"REQUIRED","paymentMethodDeposit":"DISABLED"}`, paid("500"), false},
		{"below the minimum", `{"paymentMethod":"REQUIRED","paymentMethodDeposit":"REQUIRED","minimumDepositAmount":10.1}`, paid("10.09"), false},
		{"exactly the minimum", `{"paymentMethod":"REQUIRED","paymentMethodDeposit":"REQUIRED","minimumDepositAmount":"10.1"}`, paid("10.10"), true},
		{"null minimum", `{"paymentMethod":"REQUIRED","minimumDepositAmount":null}`, paid("1"), true},
		{"a minimum that is no number", `{"paymentMethod":"REQUIRED","minimumDepositAmount":{"a":1}}`, paid("1000"), false},
		{"card or deposit, card", `{"paymentMethod":"REQUIRED","paymentMethodCard":"ALTERNATIVE","paymentMethodDeposit":"ALTERNATIVE"}`, card, true},
		{"methods without the payment method", `{"paymentMethod":"DISABLED","paymentMethodCard":"REQUIRED","billingProfileValidation":"DISABLED"}`, activationFacts{}, true},
		{"payment or validation, validated", `{"paymentMethod":"ALTERNATIVE","billingProfileValidation":"ALTERNATIVE"}`, validated, true},
		{"validation required, payment one alternative, validated alone", `{"paymentMethod":"ALTERNATIVE","billingProfileValidation":"REQUIRED"}`, validated, false},
		{"payment and validation, card alone", `{"paymentMethod":"REQUIRED","billingProfileValidation":"REQUIRED"}`, card, false},
	} {
		var flow AutoActivationFlow
		if err := json.Unmarshal([]byte(c.flow), &flow); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := canActivate(&BillingProfile{Status: StatusNew}, &flow, c.facts); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
