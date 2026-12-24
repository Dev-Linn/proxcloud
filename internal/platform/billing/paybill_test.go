package billing

import (
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// Over many bills, taxes and payments, in currencies with 0, 2 and 3 decimals: the amount the bill shows closes it without
// credit, anything above it closes the bill too, and the credit is never more than the money received above what the bill
// owes. With cents the split is the plain proportion of what the bill owes, as it was before the shown amount was used.
func TestSplitReceived(t *testing.T) {
	one := decimal.NewFromInt(1)
	level := func(l, p int) pricing.TaxLevel { return pricing.TaxLevel{Level: l, Percentage: p} }
	taxes := map[string][]pricing.TaxRate{
		"no tax":     nil,
		"9%":         {{RateLevels: []pricing.TaxLevel{level(1, 9)}}},
		"20%":        {{RateLevels: []pricing.TaxLevel{level(1, 20)}}},
		"5% then 8%": {{RateLevels: []pricing.TaxLevel{level(1, 5), level(2, 8)}}},
		"100%":       {{RateLevels: []pricing.TaxLevel{level(1, 100)}}},
	}
	var nets []decimal.Decimal
	for cents := int64(1); cents <= 1200; cents++ {
		nets = append(nets, decimal.New(cents, -2))
	}
	for _, cents := range []int64{10005, 10049, 10050, 99999, 12345678, 999999999949} {
		nets = append(nets, decimal.New(cents, -2))
	}
	for _, currency := range []string{"JPY", "USD", "KWD"} {
		exp := pricing.MinorUnitExponent(currency)
		unit := decimal.New(1, -exp)
		for name, rates := range taxes {
			for _, net := range nets {
				bill := &pricing.Bill{Items: []pricing.BillItem{{NetAmount: net}}}
				due := unpaidGross(bill, rates, one, currency)
				gross := pricing.CalculateGrossAmount(net, rates)

				payments := []decimal.Decimal{due}
				for _, units := range []int64{1, 2, 4, 5, 6, 9, 10, 15, 999, 1005} {
					payments = append(payments, unit.Mul(decimal.NewFromInt(units)), due.Add(unit.Mul(decimal.NewFromInt(units))), due.Sub(unit.Mul(decimal.NewFromInt(units))))
				}
				payments = append(payments, due.Div(decimal.NewFromInt(3)).Round(exp), due.Mul(decimal.NewFromInt(7)),
					decimal.NewFromInt(1000), decimal.NewFromInt(10000), decimal.New(1, 12))
				for _, received := range payments {
					if !received.IsPositive() {
						continue // refused before the split
					}
					taken, credit := splitReceived(received, due, gross, net)
					bad := func(what string) {
						t.Fatalf("%s %s, net %s, owed %s, shown %s, received %s: the bill takes %s, credit %s: %s",
							currency, name, net, gross, due, received, taken, credit, what)
					}
					switch {
					case taken.IsNegative() || taken.GreaterThan(net) || credit.IsNegative():
						bad("out of range")
					case received.Equal(due) && !(taken.Equal(net) && credit.IsZero()):
						bad("the shown amount must close the bill without credit")
					case received.LessThan(due) && !credit.IsZero():
						bad("a part payment gives credit")
					case received.GreaterThan(due) && !taken.Equal(net):
						bad("a payment above the shown amount leaves the bill open")
					case credit.IsPositive() && credit.GreaterThan(received.Sub(gross)):
						bad("more credit than was received above what the bill owes")
					case !credit.Equal(credit.Truncate(2)):
						bad("a credit of more than 2 decimals")
					}
					if received.GreaterThan(due) {
						// What came in above the bill, less its tax share, to the cent: none of the money is lost.
						want := received.Truncate(2).Sub(gross).Mul(net).Div(gross)
						if credit.Sub(want).Abs().GreaterThan(decimal.New(5, -3)) {
							bad("want a credit of about " + want.String())
						}
					}
					if currency == "USD" {
						share := net.Mul(received).Div(gross).Round(2)
						if !taken.Add(credit).Equal(share) || !taken.Equal(decimal.Min(share, net)) {
							bad("want the plain share " + share.String())
						}
					}
				}
			}
		}
	}
}
