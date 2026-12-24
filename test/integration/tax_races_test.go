//go:build integration

package integration

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/order"
	"github.com/mutex-solutions/proxcloud/internal/platform/payment"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const taxTab = "/admin/billing-profile/tax-configuration/"

// mailHook runs at every mail, like something that happens while a job is busy with one customer.
type mailHook func(key string, to []string, vars map[string]any)

func (f mailHook) SendTemplate(_ context.Context, key string, to []string, vars map[string]any) error {
	f(key, to, vars)
	return nil
}

// whileLocked holds the row of one document, starts the calls one after the other, each once the one before waits for a
// lock or is done, and lets go. It returns when all calls are done.
func whileLocked(t *testing.T, db *pgdoc.DB, table, id string, calls ...func()) {
	t.Helper()
	ctx := context.Background()
	done := make(chan struct{}, len(calls))
	err := db.WithTx(ctx, func(tx context.Context) error {
		var doc pgdoc.M
		if found, err := db.C(table).GetForUpdate(tx, id, &doc); err != nil || !found {
			return fmt.Errorf("lock %s %s: %v, %v", table, id, found, err)
		}
		for i, call := range calls {
			go func() { call(); done <- struct{}{} }()
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				var waiting int
				if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
					return err
				}
				if waiting+len(done) == i+1 {
					break
				}
				if time.Now().After(deadline) {
					return fmt.Errorf("call %d neither waits nor ends", i)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for range calls {
		<-done
	}
}

func (r *taxRig) send(method, path, body string) int {
	return doAdmin(r.admin, &httpx.RequestContext{Sub: "op", Issuer: "iss", Azp: "cid"}, method, path, body).Code
}

// A change of the profile's status that read the profile before an operator saved another part of it keeps what the
// operator saved.
func TestStatusChangeKeepsWhatAnOperatorSaved(t *testing.T) {
	ctx := context.Background()
	verified := []any{map[string]any{"verified": false}}
	for _, tc := range []struct {
		name, was, want string
		change          func(*billing.ActivationService, *billing.SuspensionJob, *billing.BillingProfile) error
	}{
		{"suspend", billing.StatusActive, billing.StatusSuspended, func(s *billing.ActivationService, _ *billing.SuspensionJob, bp *billing.BillingProfile) error {
			return s.Suspend(ctx, bp, billing.SourceAdmin)
		}},
		{"resume", billing.StatusSuspended, billing.StatusActive, func(s *billing.ActivationService, _ *billing.SuspensionJob, bp *billing.BillingProfile) error {
			return s.Unsuspend(ctx, bp, billing.SourceAdmin)
		}},
		{"activate", billing.StatusNew, billing.StatusActive, func(s *billing.ActivationService, _ *billing.SuspensionJob, bp *billing.BillingProfile) error {
			if err := s.MarkKycVerificationsAsVerified(ctx, bp); err != nil {
				return err
			}
			return s.Activate(ctx, bp, billing.SourceAdmin)
		}},
		{"resume by a payment", billing.StatusSuspended, billing.StatusActive, func(_ *billing.ActivationService, j *billing.SuspensionJob, bp *billing.BillingProfile) error {
			return j.ReviewBillingProfile(ctx, bp)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTaxRig(t, nil)
			if _, err := r.db.C("billingConfiguration").SetFields(ctx, pgdoc.M{}, pgdoc.M{"suspensionConfiguration": pgdoc.M{"enabled": true, "type": "BALANCE",
				"suspendedAt": pgdoc.M{"balance": decimalOf(t, "-100")}, "notifications": []any{pgdoc.M{"balance": decimalOf(t, "-50")}}}}, nil); err != nil {
				t.Fatal(err)
			}
			mustInsert(t, r.db, "suspension", pgdoc.M{"billingProfileId": taxCustomer, "status": billing.SuspensionSuspended})
			if _, err := r.db.C("billingProfile").SetByID(ctx, taxCustomer, pgdoc.M{"status": tc.was, "verifications": verified}, nil); err != nil {
				t.Fatal(err)
			}
			read := r.customer()
			r.operator(http.MethodPut, taxTab+taxCustomer, `{"disableAutomaticTaxCalculation":true}`, 200)
			r.operator(http.MethodPut, "/admin/billing-profile/"+taxCustomer, `{"bank":"Example Bank","paymentMode":"POSTPAID","pricePlanConfig":{"pricePlanIds":["p"],"includePublicPricePlans":false}}`, 200)
			if err := tc.change(billing.NewActivationService(r.billing, nil, nil), billing.NewSuspensionJob(r.billing, nil), read); err != nil {
				t.Fatal(err)
			}
			now := r.customer()
			if now.Status != tc.want {
				t.Errorf("status %s, want %s", now.Status, tc.want)
			}
			if c := now.TaxConfiguration; c == nil || !c.DisableAutomaticTaxCalculation {
				t.Errorf("the tax setting is gone: %+v", c)
			}
			if c := now.PricePlanConfig; c == nil || c.IncludePublicPricePlans || len(c.PricePlanIDs) != 1 || !now.IsPostpaid() {
				t.Errorf("the price plans or the payment mode are gone: %+v, %q", c, now.PaymentMode)
			}
			var raw pgdoc.M
			if _, err := r.db.C("billingProfile").Get(ctx, taxCustomer, &raw); err != nil || raw["bank"] != "Example Bank" {
				t.Errorf("bank %v (%v)", raw["bank"], err)
			}
			if tc.was == billing.StatusNew {
				if v, _ := now.Verifications[0].(map[string]any); v["verified"] != true || len(now.ActivationConstraints) != 1 || now.ActivatedAt == nil {
					t.Errorf("activated with %+v, %+v, %v", now.Verifications, now.ActivationConstraints, now.ActivatedAt)
				}
			}
		})
	}
}

// The suspension job reads its profiles at its start. A tax setting saved while it mails the customer stays.
func TestSuspensionJobKeepsWhatAnOperatorSaved(t *testing.T) {
	ctx := context.Background()
	r := newTaxRig(t, nil)
	if _, err := r.db.C("billingConfiguration").SetFields(ctx, pgdoc.M{}, pgdoc.M{"suspensionConfiguration": pgdoc.M{"enabled": true, "type": "BALANCE",
		"suspendedAt": pgdoc.M{"balance": decimalOf(t, "-100")}, "notifications": []any{pgdoc.M{"balance": decimalOf(t, "-50")}}}}, nil); err != nil {
		t.Fatal(err)
	}
	r.bill("SENT", "150")
	job := billing.NewSuspensionJob(r.billing, nil)
	job.SetNotifier(mailHook(func(key string, _ []string, _ map[string]any) {
		if key == "notify_customer_before_suspension_balance" {
			r.operator(http.MethodPut, taxTab+taxCustomer, `{"disableAutomaticTaxCalculation":true}`, 200)
		}
	}))
	if n, err := job.ExecuteDunning(ctx); err != nil || n != 1 {
		t.Fatalf("suspended %d (%v), want 1", n, err)
	}
	if bp := r.customer(); bp.Status != billing.StatusSuspended || bp.TaxConfiguration == nil || !bp.TaxConfiguration.DisableAutomaticTaxCalculation {
		t.Errorf("status %s, tax settings %+v", bp.Status, bp.TaxConfiguration)
	}
}

// Two saves of one rate at the same moment: the one that sets the end and the one that only renames it.
func TestTwoSavesOfATaxRateKeepBoth(t *testing.T) {
	r := newTaxRig(t, nil)
	save := func(body string) func() {
		return func() {
			if code := r.send(http.MethodPut, "/admin/tax/vat", body); code != 200 {
				t.Errorf("%s: %d", body, code)
			}
		}
	}
	whileLocked(t, r.db, "taxRate", "vat",
		save(`{"name":"VAT","level":"ALL","accessMode":"PUBLIC","endDate":"2027-01-01T00:00:00Z","endDateEnabled":true}`),
		save(`{"name":"New name","level":"ALL","accessMode":"PUBLIC"}`))
	var d pgdoc.M
	if _, err := r.db.C("taxRate").Get(context.Background(), "vat", &d); err != nil {
		t.Fatal(err)
	}
	if d["name"] != "New name" || d["endDateEnabled"] != true || d["endDate"] == nil {
		t.Errorf("the rate is %v, want the new name and the end date", d)
	}
}

// A rule that is being pinned cannot be deleted, and one that is being deleted cannot be pinned.
func TestPinAndDeleteOfATaxRule(t *testing.T) {
	pin := `{"disableAutomaticTaxCalculation":true,"taxRuleId":"low"}`
	for _, tc := range []struct {
		name, table, id string
		pinFirst        bool
	}{
		{"the pin is between its check and its write", "billingProfile", taxCustomer, true},
		{"the delete is between its check and its delete", "taxRate", "low", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTaxRig(t, nil)
			var pinned, deleted int
			calls := []func(){
				func() { pinned = r.send(http.MethodPut, taxTab+taxCustomer, pin) },
				func() { deleted = r.send(http.MethodDelete, "/admin/tax/low", "") },
			}
			if !tc.pinFirst {
				calls[0], calls[1] = calls[1], calls[0]
			}
			whileLocked(t, r.db, tc.table, tc.id, calls...)
			exists, err := r.db.C("taxRate").Exists(context.Background(), pgdoc.M{"_id": "low"})
			if err != nil {
				t.Fatal(err)
			}
			c := r.customer().TaxConfiguration
			switch isPinned := c != nil && c.TaxRuleID == "low"; {
			case tc.pinFirst && (pinned != 200 || deleted != 400 || !isPinned || !exists):
				t.Errorf("pin %d, delete %d; pinned %v, the rule exists %v", pinned, deleted, isPinned, exists)
			case !tc.pinFirst && (pinned != 400 || deleted != 202 || isPinned || exists):
				t.Errorf("pin %d, delete %d; pinned %v, the rule exists %v", pinned, deleted, isPinned, exists)
			}
		})
	}
}

// A tax setting saved while the daily send is busy with another customer counts for the bill that follows.
func TestDailySendUsesTheTaxSettingOfNow(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, due string }{{"no tax", "100.00"}, {"a rule made meanwhile", "107.00"}, {"another country", "120.00"}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTaxRig(t, nil)
			const second = "bp-tax-2"
			mustInsert(t, r.db, "taxRate", pgdoc.M{"_id": "de", "name": "DE", "country": "DE", "level": "ALL", "accessMode": "PUBLIC", "rateLevels": []any{pgdoc.M{"level": 1, "percentage": 20}}})
			mustInsert(t, r.db, "billingProfile", pgdoc.M{"_id": second, "status": billing.StatusActive, "currency": "USD", "email": "b@example.test"})
			first := r.bill("OPEN", "100")
			var doc pgdoc.M
			if _, err := r.db.C("bill").Get(ctx, first, &doc); err != nil {
				t.Fatal(err)
			}
			delete(doc, "_id")
			delete(doc, "id")
			doc["billingProfileId"] = second
			mustInsert(t, r.db, "bill", doc)

			due := []string{}
			send := billing.NewBillSendService(r.billing, r.prices)
			send.SetNotifier(mailHook(func(_ string, to []string, vars map[string]any) {
				due = append(due, vars["amountDue"].(string))
				if len(due) > 1 {
					return
				}
				other := second
				if to[0] == "b@example.test" {
					other = taxCustomer
				}
				switch tc.name {
				case "no tax":
					r.operator(http.MethodPut, taxTab+other, `{"disableAutomaticTaxCalculation":true}`, 200)
				case "another country":
					r.operator(http.MethodPut, "/admin/billing-profile/"+other, `{"country":"DE"}`, 200)
				default:
					mustInsert(t, r.db, "taxRate", pgdoc.M{"_id": "seven", "name": "Seven", "level": "ALL", "accessMode": "SCOPED", "rateLevels": []any{pgdoc.M{"level": 1, "percentage": 7}}})
					r.operator(http.MethodPut, taxTab+other, `{"disableAutomaticTaxCalculation":true,"taxRuleId":"seven"}`, 200)
				}
			}))
			if n, err := send.SendAllBills(ctx, time.Now().UTC()); err != nil || n != 2 {
				t.Fatalf("sent %d (%v), want 2", n, err)
			}
			if len(due) != 2 || due[0] != "110.00" || due[1] != tc.due {
				t.Errorf("the mails ask for %v, want 110.00 and %s", due, tc.due)
			}
		})
	}
}

// The upgrade stores the tax rates of the bills that were issued without them. Nothing they show changes then, and
// nothing moves them later.
func TestUpgradeKeepsTheTaxOfOldBills(t *testing.T) {
	ctx := context.Background()
	r := newTaxRig(t, pgdoc.M{"disableAutomaticTaxCalculation": true}) // the old bills were taxed all the same
	hour := time.Now().UTC().Add(-time.Hour)
	old := func(status, profile string) string {
		id := r.bill(status, "100")
		if _, err := r.db.C("bill").SetByID(ctx, id, pgdoc.M{"sentAt": hour, "billingProfileId": profile}, nil); err != nil {
			t.Fatal(err)
		}
		return id
	}
	sent, paid, open := old("SENT", taxCustomer), old("PAID", taxCustomer), old("OPEN", taxCustomer)
	orphan := old("SENT", "gone")
	untaxed := old("SENT", taxCustomer)
	if _, err := r.db.C("bill").SetByID(ctx, untaxed, pgdoc.M{"taxRates": []any{}}, nil); err != nil {
		t.Fatal(err)
	}
	shown := func(when string) {
		t.Helper()
		r.shown(when+", unpaid", sent, "110")
		r.shown(when+", paid", paid, "110")
		r.shown(when+", open", open, "100")
		r.shown(when+", issued without tax", untaxed, "100")
	}
	shown("before")
	for i, want := range []int{3, 0} {
		if n, err := r.billing.KeepIssuedTaxRates(ctx, r.prices); err != nil || n != want {
			t.Fatalf("start %d stored the rates of %d bills (%v), want %d", i+1, n, err, want)
		}
	}
	shown("after the upgrade")
	var b pricing.Bill
	if _, err := r.db.C("bill").Get(ctx, open, &b); err != nil || b.TaxRates != nil {
		t.Errorf("the open bill holds rates: %v (%v)", b.TaxRates, err)
	}
	if _, err := r.db.C("bill").Get(ctx, orphan, &b); err != nil || len(b.TaxRates) != 1 || b.TaxRates[0].ID != "vat" {
		t.Errorf("the bill without a profile holds %v (%v)", b.TaxRates, err)
	}

	r.operator(http.MethodPut, "/admin/tax/vat", `{"name":"VAT","level":"ALL","accessMode":"PUBLIC","rateLevels":[{"level":1,"percentage":20}]}`, 200)
	mustInsert(t, r.db, "taxRate", pgdoc.M{"_id": "de", "name": "DE", "country": "DE", "level": "ALL", "accessMode": "PUBLIC", "rateLevels": []any{pgdoc.M{"level": 1, "percentage": 50}}})
	r.operator(http.MethodPut, "/admin/billing-profile/"+taxCustomer, `{"country":"DE"}`, 200)
	shown("after an edit of the rate and of the country")
	r.operator(http.MethodDelete, "/admin/tax/vat", "", 202)
	shown("after the delete of the rate")
	if _, err := r.collect.CollectBill(ctx, r.customer(), sent, payment.CollectBillRequest{}); err != nil || r.gw.lastAmountCents != 11000 {
		t.Errorf("charged %d cents (%v), want 11000", r.gw.lastAmountCents, err)
	}
}

// Payments that are recorded while the rates are stored lose nothing and take nothing back.
func TestUpgradeRacesPaymentsOfOldBills(t *testing.T) {
	ctx := context.Background()
	r := newTaxRig(t, nil)
	pay := billing.NewPayService(r.billing, r.prices)
	eleven := decimal.NewFromInt(11)
	for round := range 15 {
		id := r.bill("SENT", "100")
		calls := []func(){}
		for range 2 { // two replicas start together
			calls = append(calls, func() {
				if _, err := r.billing.KeepIssuedTaxRates(ctx, r.prices); err != nil {
					t.Error(err)
				}
			})
		}
		for range 4 {
			calls = append(calls, func() {
				if _, _, err := pay.RecordManualPayment(ctx, id, billing.ManualPayment{Amount: &eleven, Method: "OTHER"}); err != nil {
					t.Error(err)
				}
			})
		}
		together(calls...)
		b, err := r.billing.BillByID(ctx, id)
		if err != nil || len(b.TaxRates) != 1 || len(b.CollectedAmounts) != 4 || !pricing.GetUnpaidAmountBillProductCurrency(b).Equal(decimal.NewFromInt(60)) {
			t.Fatalf("round %d: %+v (%v), want one rate and four payments", round, b, err)
		}
	}
}

// A payment that read an old bill before its rates are stored must not write it back without them: the storing holds the
// lock the payments hold.
func TestUpgradeHoldsPaymentsOfOldBills(t *testing.T) {
	ctx := context.Background()
	r := newTaxRig(t, nil)
	id := r.bill("SENT", "100")
	eleven := decimal.NewFromInt(11)
	whileLocked(t, r.db, "bill", id, func() {
		if n, err := r.billing.KeepIssuedTaxRates(ctx, r.prices); err != nil || n != 1 {
			t.Errorf("stored the rates of %d bills (%v), want 1", n, err)
		}
	}, func() {
		if _, _, err := billing.NewPayService(r.billing, r.prices).RecordManualPayment(ctx, id, billing.ManualPayment{Amount: &eleven, Method: "OTHER"}); err != nil {
			t.Error(err)
		}
	})
	if b, err := r.billing.BillByID(ctx, id); err != nil || len(b.TaxRates) != 1 || len(b.CollectedAmounts) != 1 {
		t.Errorf("%+v (%v), want one rate and one payment", b, err)
	}
}

// orderPayments returns the deposits of the rig, wired to its orders as the API does.
func (r *taxRig) orderPayments() (*payment.AddFundsService, *order.Repo) {
	orders := order.NewRepo(r.db)
	funds := payment.NewAddFundsService(r.billing, r.prices, func(*billing.Gateway) payment.Gateway { return r.gw })
	funds.SetOrderStatusUpdater(orders.BindPaid)
	funds.SetOrderTotal(orders.Owed)
	r.collect.SetOrderStatusUpdater(orders.BindPaid)
	r.collect.SetOrderTotal(orders.Owed)
	return funds, orders
}

func (r *taxRig) order(items string) string {
	r.t.Helper()
	return dataOf(r.t, doAdmin(r.router, &httpx.RequestContext{Sub: "owner"}, http.MethodPost, "/orders/"+taxCustomer, `{"items":[`+items+`]}`))["id"].(string)
}

func (r *taxRig) currency(code string) {
	r.t.Helper()
	for _, table := range []string{"billingProfile", "billingConfiguration"} {
		if _, err := r.db.C(table).SetFields(context.Background(), pgdoc.M{}, pgdoc.M{"currency": code, "baseCurrency": code}, nil); err != nil {
			r.t.Fatal(err)
		}
	}
}

// Two payments opened for one order: the first pays it, the second becomes credit, which is worth no more than a deposit
// of the same money.
func TestSecondPaymentOfAnOrderIsNoCheapCredit(t *testing.T) {
	ctx := context.Background()
	set := func(field, value string) func(*taxRig) {
		return func(r *taxRig) {
			if _, err := r.db.C("order").SetFields(ctx, pgdoc.M{}, pgdoc.M{field: decimalOf(r.t, value)}, nil); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name, currency, items, tax string
		was                        any // the customer's tax setting when the order is made
		change                     func(*taxRig)
		cents                      int64
		credit                     string
	}{
		{"the tax did not change", "USD", `{"netAmount":"100"}`, "10", nil, func(*taxRig) {}, 11000, "100"},
		{"many very small items", "USD", `{"netAmount":"100"}` + strings.Repeat(`,{"netAmount":"0.0045"}`, 1000), "10", nil, func(*taxRig) {}, 11450, "104.09"},
		{"many very small items in yen", "JPY", `{"netAmount":"100"}` + strings.Repeat(`,{"netAmount":"0.44"}`, 1000), "10", nil, func(*taxRig) {}, 55000, "500"},
		{"many small discounts", "USD", `{"netAmount":"100"}` + strings.Repeat(`,{"netAmount":"-0.05"}`, 1100), "0", nil, func(*taxRig) {}, 4500, "40.9"},
		{"an old order with a tax below zero", "USD", `{"netAmount":"145"}`, "14.5", nil, set("taxAmount", "-35"), 14500, "131.81"},
		{"made while the customer paid no tax", "USD", `{"netAmount":"100"}`, "0", pgdoc.M{"disableAutomaticTaxCalculation": true}, func(r *taxRig) {
			r.operator(http.MethodPut, taxTab+taxCustomer, `{"disableAutomaticTaxCalculation":false}`, 200)
		}, 10000, "90.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTaxRig(t, tc.was)
			r.currency(tc.currency)
			funds, orders := r.orderPayments()
			id := r.order(tc.items)
			o, err := orders.Get(ctx, id)
			if err != nil || !o.TaxAmount.Equal(decimalOf(t, tc.tax)) {
				t.Fatalf("the order's tax is %v (%v), want %s", o.TaxAmount, err, tc.tax)
			}
			tc.change(r)
			txns := []string{}
			for range 2 {
				resp, err := funds.AddFunds(ctx, r.customer(), payment.AddFundsRequest{OrderID: id, PaymentGatewayID: "gw"})
				if err != nil || r.gw.lastAmountCents != tc.cents {
					t.Fatalf("charged %d cents (%v), want %d", r.gw.lastAmountCents, err, tc.cents)
				}
				txns = append(txns, resp.TransactionID)
			}
			for _, txn := range txns {
				if _, err := funds.ProcessAddFunds(ctx, txn); err != nil {
					t.Fatal(err)
				}
			}
			// A card charge that loses the order between its price and its settlement.
			r.collect.SetOrderTotal(func(context.Context, string, string) (net, total decimal.Decimal, ok bool, err error) {
				unpaid := *o
				unpaid.ID, unpaid.Status = "", order.OrderStatusCreated
				if cur, err := orders.Get(ctx, id); err != nil || cur.Status != order.StatusPaid {
					t.Errorf("the order is %+v (%v), want it paid", cur, err)
				} else {
					unpaid.NetAmount, unpaid.TaxAmount = cur.NetAmount, cur.TaxAmount
				}
				made, err := orders.Create(ctx, &unpaid)
				if err != nil {
					return net, total, false, err
				}
				return orders.Owed(ctx, made.ID, taxCustomer)
			})
			card, err := r.collect.CollectByCard(ctx, r.customer(), payment.CollectRequest{CardID: "card", OrderID: id})
			if err != nil || card.Metadata["orderNotBound"] != true || r.gw.lastAmountCents != tc.cents {
				t.Fatalf("by card: %+v (%v), charged %d cents", card, err, r.gw.lastAmountCents)
			}
			var credits []pricing.AccountCredit
			if err := r.db.C("accountCredit").Find(ctx, pgdoc.M{}, &credits); err != nil || len(credits) != 2 {
				t.Fatalf("%d credits (%v), want 2", len(credits), err)
			}
			for _, c := range credits {
				if !c.Amount.Equal(decimalOf(t, tc.credit)) {
					t.Errorf("a credit of %s, want %s", c.Amount, tc.credit)
				}
			}
			second, err := r.billing.AccountCreditTransactionByID(ctx, txns[1])
			if err != nil || !second.Amount.Equal(decimalOf(t, tc.credit)) {
				t.Errorf("the transaction says %v (%v), want %s", second.Amount, err, tc.credit)
			}
			if _, err := funds.AddFunds(ctx, r.customer(), payment.AddFundsRequest{Amount: credits[0].Amount, PaymentGatewayID: "gw"}); err != nil || r.gw.lastAmountCents > tc.cents {
				t.Errorf("a deposit of that credit charges %d cents (%v), the payment was %d", r.gw.lastAmountCents, err, tc.cents)
			}
		})
	}
}

// The minimum deposit does not stop the payment of a cheap order, and an order without a price takes the amount the client sends.
func TestPaymentOfACheapAndOfAFreeOrder(t *testing.T) {
	ctx := context.Background()
	r := newTaxRig(t, nil)
	funds, orders := r.orderPayments()
	ten := decimal.NewFromInt(10)
	for _, tc := range []struct {
		items string
		min   int
	}{{`{"netAmount":"10"}`, 20}, {`{"name":"free"}`, 0}} {
		if _, err := r.db.C("thirdPartyIntegration").SetByID(ctx, "gw", pgdoc.M{"config": pgdoc.M{"clientId": "c", "minDeposit": tc.min}}, nil); err != nil {
			t.Fatal(err)
		}
		id := r.order(tc.items)
		resp, err := funds.AddFunds(ctx, r.customer(), payment.AddFundsRequest{OrderID: id, PaymentGatewayID: "gw", Amount: &ten})
		if err != nil || r.gw.lastAmountCents != 1100 {
			t.Fatalf("%s: charged %d cents (%v), want 1100", tc.items, r.gw.lastAmountCents, err)
		}
		if _, err := funds.ProcessAddFunds(ctx, resp.TransactionID); err != nil {
			t.Fatal(err)
		}
		if o, err := orders.Get(ctx, id); err != nil || o.Status != order.StatusPaid {
			t.Errorf("%s: %+v (%v), want it paid", tc.items, o, err)
		}
	}
	if _, err := r.db.C("thirdPartyIntegration").SetByID(ctx, "gw", pgdoc.M{"config": pgdoc.M{"clientId": "c", "minDeposit": 20}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := funds.AddFunds(ctx, r.customer(), payment.AddFundsRequest{PaymentGatewayID: "gw", Amount: &ten}); err == nil {
		t.Error("a deposit below the minimum was taken")
	}
}

// An order is charged what it says, whatever the rates, the customer's settings and the client's amount are by then.
func TestOrderIsChargedItsOwnTotal(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, currency, items string
		change                func(*taxRig)
		cents                 int64
	}{
		{"tax rounded for each item", "USD", `{"name":"a","netAmount":"10.10"},{"name":"b","netAmount":"10.10"}`, func(*taxRig) {}, 2122},
		{"the rate went up", "USD", `{"name":"a","netAmount":"100"}`, func(r *taxRig) {
			r.operator(http.MethodPut, "/admin/tax/low", `{"name":"Low","level":"ALL","accessMode":"SCOPED","rateLevels":[{"level":1,"percentage":20}]}`, 200)
		}, 10500},
		{"the customer pays no tax any more", "USD", `{"name":"a","netAmount":"100"}`, func(r *taxRig) {
			r.operator(http.MethodPut, taxTab+taxCustomer, `{"disableAutomaticTaxCalculation":true}`, 200)
		}, 10500},
		{"a currency without cents", "JPY", `{"name":"a","netAmount":"101"},{"name":"b","netAmount":"101"}`, func(*taxRig) {}, 21200},
		{"an old order with a fraction of a yen", "JPY", `{"name":"a","netAmount":"101"}`, func(r *taxRig) {
			if _, err := r.db.C("order").SetFields(ctx, pgdoc.M{}, pgdoc.M{"taxAmount": decimalOf(r.t, "5.05")}, nil); err != nil {
				r.t.Fatal(err)
			}
		}, 10700},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTaxRig(t, pgdoc.M{"disableAutomaticTaxCalculation": true, "taxRuleId": "low"})
			r.currency(tc.currency)
			funds, orders := r.orderPayments()
			ids := []string{r.order(tc.items), r.order(tc.items)}
			tc.change(r)
			sent := decimal.NewFromInt(3) // not the price of any of them
			byCard, err := r.collect.CollectByCard(ctx, r.customer(), payment.CollectRequest{CardID: "card", OrderID: ids[0], Amount: &sent})
			if err != nil || r.gw.lastAmountCents != tc.cents || byCard.GrossAmount.Shift(2).IntPart() != tc.cents {
				t.Errorf("by card: %+v (%v), charged %d cents, want %d", byCard, err, r.gw.lastAmountCents, tc.cents)
			}
			resp, err := funds.AddFunds(ctx, r.customer(), payment.AddFundsRequest{OrderID: ids[1], PaymentGatewayID: "gw"})
			if err != nil || r.gw.lastAmountCents != tc.cents {
				t.Fatalf("by deposit: %v, charged %d cents, want %d", err, r.gw.lastAmountCents, tc.cents)
			}
			if _, err := funds.ProcessAddFunds(ctx, resp.TransactionID); err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				if o, err := orders.Get(ctx, id); err != nil || o.Status != order.StatusPaid {
					t.Errorf("order %+v (%v), want it paid", o, err)
				}
			}
			if n, err := r.db.C("accountCredit").Count(ctx, pgdoc.M{}); err != nil || n != 0 {
				t.Errorf("%d credits (%v), want none", n, err)
			}
			// The order is paid: the next payment that names it is a deposit of the client's amount and becomes credit.
			again, err := r.collect.CollectByCard(ctx, r.customer(), payment.CollectRequest{CardID: "card", OrderID: ids[0], Amount: &sent})
			if err != nil || !again.Amount.Equal(sent) || again.Metadata["orderNotBound"] != true {
				t.Errorf("paid again: %+v (%v)", again, err)
			}
		})
	}
}
