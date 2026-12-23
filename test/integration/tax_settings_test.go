//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/order"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/payment"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// taxRig is one customer with a card, the site's 10 % tax on everyone and a SCOPED 5 % rate nobody gets by themselves.
type taxRig struct {
	*authzFixture
	t       *testing.T
	prices  *pricing.Repo
	gw      *fakeGW
	collect *payment.CollectService
	admin   http.Handler
	project string
}

const taxCustomer = "bp-tax"

func newTaxRig(t *testing.T, taxConfiguration any) *taxRig {
	f := newAuthzFixture(t)
	orgID := f.org("Example", map[string]string{"owner": rbac.RoleOwner})
	mustInsert(t, f.db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	mustInsert(t, f.db, "thirdPartyIntegration", pgdoc.M{"_id": "gw", "name": "Card", "thirdParty": "Airwallex", "config": pgdoc.M{"clientId": "c"}, "secret": pgdoc.M{"apiKey": "k"}})
	mustInsert(t, f.db, "taxRate", pgdoc.M{"_id": "vat", "name": "VAT", "level": "ALL", "accessMode": "PUBLIC", "rateLevels": []any{pgdoc.M{"level": 1, "percentage": 10}}})
	mustInsert(t, f.db, "taxRate", pgdoc.M{"_id": "low", "name": "Low", "level": "ALL", "accessMode": "SCOPED", "rateLevels": []any{pgdoc.M{"level": 1, "percentage": 5}}})
	bp := pgdoc.M{"_id": taxCustomer, "organizationId": orgID, "status": billing.StatusActive, "currency": "USD", "email": "a@example.test"}
	if taxConfiguration != nil {
		bp["taxConfiguration"] = taxConfiguration
	}
	mustInsert(t, f.db, "billingProfile", bp)
	mustInsert(t, f.db, "creditCard", pgdoc.M{"_id": "card", "billingProfileId": taxCustomer, "tokenId": "tok", "paymentGatewayId": "gw", "tokenExpirationDate": time.Now().UTC().AddDate(1, 0, 0)})
	r := &taxRig{authzFixture: f, t: t, prices: pricing.NewRepo(f.db), gw: &fakeGW{}, admin: newAdminRouter(f.db, "iss", "cid", nil)}
	r.collect = payment.NewCollectService(f.billing, r.prices, func(*billing.Gateway) payment.Gateway { return r.gw })
	org.NewBillingHandler(f.orgSvc, f.orgPolicy, f.billing, r.prices, nil, nil, nil, nil, "", user.NewRepo(f.db), order.NewRepo(f.db)).Routes(f.router)
	r.project = f.payingProject(t, orgID, taxCustomer, "owner")
	return r
}

func (r *taxRig) customer() *billing.BillingProfile {
	r.t.Helper()
	bp, err := r.billing.FindByID(context.Background(), taxCustomer)
	if err != nil || bp == nil {
		r.t.Fatalf("profile: %v, %v", bp, err)
	}
	return bp
}

func (r *taxRig) operator(method, path, body string, want int) string {
	r.t.Helper()
	w := doAdmin(r.admin, &httpx.RequestContext{Sub: "op", Issuer: "iss", Azp: "cid"}, method, path, body)
	if w.Code != want {
		r.t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
	}
	return w.Body.String()
}

func (r *taxRig) bill(status, net string) string {
	return mustInsertID(r.t, r.db, "bill", pgdoc.M{"billingProfileId": taxCustomer, "status": status, "invoiceCurrency": "USD",
		"billingCycle": pgdoc.M{"startDate": time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), "endDate": time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)},
		"items":        []any{pgdoc.M{"resourceType": "instance", "currency": "USD", "netAmount": decimalOf(r.t, net)}}})
}

// shown asserts the total of a bill on every page and document that prints it.
func (r *taxRig) shown(when, id, want string) {
	r.t.Helper()
	owner := &httpx.RequestContext{Sub: "owner"}
	var detail struct {
		Data struct{ GrossAmount decimal.Decimal }
	}
	w := doAdmin(r.router, owner, http.MethodGet, "/bill/"+taxCustomer+"/"+id, "")
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
		r.t.Fatalf("%s: %s", when, w.Body)
	}
	var overview struct {
		Data struct{ TotalInvoiceAmount decimal.Decimal }
	}
	if err := json.Unmarshal([]byte(r.operator(http.MethodGet, "/admin/bill/"+id, "", 200)), &overview); err != nil {
		r.t.Fatal(err)
	}
	if d, o := detail.Data.GrossAmount.String(), overview.Data.TotalInvoiceAmount.String(); d != want || o != want {
		r.t.Errorf("%s: the customer sees %s, the operator %s, want %s", when, d, o, want)
	}
	pdf := doAdmin(r.router, owner, http.MethodGet, "/bill/"+taxCustomer+"/download/"+id+"/statement", "").Body.Bytes()
	r.printed(when+", customer PDF", pdf, want)
	r.printed(when+", operator PDF", []byte(r.operator(http.MethodGet, "/admin/bill/download/"+id, "", 200)), want)
}

func (r *taxRig) printed(what string, pdf []byte, want string) {
	r.t.Helper()
	_, total, _ := bytes.Cut(invoiceFirstPage(r.t, pdf), []byte("(Total)"))
	total, _, _ = bytes.Cut(total, []byte("(Payments)"))
	if amount := decimal.RequireFromString(want).StringFixed(2); !bytes.Contains(total, []byte("("+amount+" USD)")) {
		r.t.Errorf("%s: total %q, want %s", what, total, amount)
	}
}

// One customer is shown and charged one amount, from the running statement to the paid bill, whatever their Tax tab
// says; a change of the tab moves only what is not issued yet.
func TestTaxSettingsFromEstimateToPaidBill(t *testing.T) {
	ctx := context.Background()
	hundred := decimal.NewFromInt(100)
	for _, tc := range []struct {
		name   string
		config any
		gross  string // of 100 net
	}{
		{"automatic", nil, "110"},
		{"no tax", pgdoc.M{"disableAutomaticTaxCalculation": true}, "100"},
		{"pinned rule", pgdoc.M{"disableAutomaticTaxCalculation": true, "taxRuleId": "low"}, "105"},
		{"pinned rule deleted", pgdoc.M{"disableAutomaticTaxCalculation": true, "taxRuleId": "gone"}, "110"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTaxRig(t, tc.config)
			want := decimal.RequireFromString(tc.gross)
			open := r.bill("OPEN", "100")
			r.shown("open", open, tc.gross)

			// What is paid outside a bill: a deposit by card, one by another gateway, an order.
			txn, err := r.collect.CollectByCard(ctx, r.customer(), payment.CollectRequest{CardID: "card", Amount: &hundred})
			if err != nil || !txn.GrossAmount.Equal(want) || r.gw.lastAmountCents != want.Shift(2).IntPart() {
				t.Errorf("deposit by card: %v (%v), the card was charged %d cents, want %s", txn, err, r.gw.lastAmountCents, want)
			}
			if _, err := r.db.C("accountCredit").DeleteMany(ctx, pgdoc.M{}); err != nil {
				t.Fatal(err) // the deposit must not pay the bill at the send
			}
			funds := payment.NewAddFundsService(r.billing, r.prices, func(*billing.Gateway) payment.Gateway { return r.gw })
			if _, err := funds.AddFunds(ctx, r.customer(), payment.AddFundsRequest{Amount: &hundred, PaymentGatewayID: "gw"}); err != nil || r.gw.lastAmountCents != want.Shift(2).IntPart() {
				t.Errorf("deposit: asked for %d cents (%v), want %s", r.gw.lastAmountCents, err, want)
			}
			o := dataOf(t, doAdmin(r.router, &httpx.RequestContext{Sub: "owner"}, http.MethodPost, "/orders/"+taxCustomer, `{"items":[{"name":"x","netAmount":"100"}]}`))
			if got, _ := json.Marshal(o["taxAmount"]); strings.Trim(string(got), `"`) != want.Sub(hundred).String() {
				t.Errorf("order tax %s, want %s", got, want.Sub(hundred))
			}

			// Issue it, then change the customer's tax settings: the issued bill stays as it is, everywhere.
			mails := &billMailCapture{}
			send := billing.NewBillSendService(r.billing, r.prices)
			send.SetNotifier(mails)
			if ok, err := send.SendBillForProfile(ctx, r.customer(), time.Now().UTC()); err != nil || !ok || len(mails.sent) != 1 {
				t.Fatalf("send: %v, %v, %d mails", ok, err, len(mails.sent))
			}
			if got := mails.sent[0].vars["amountDue"]; got != want.StringFixed(2) {
				t.Errorf("the mail asks for %v, want %s", got, want)
			}
			r.printed("mailed PDF", mails.sent[0].atts[0].Data, tc.gross)
			for _, change := range []string{`{"disableAutomaticTaxCalculation":true}`, `{"disableAutomaticTaxCalculation":true,"taxRuleId":"low"}`, `{"disableAutomaticTaxCalculation":false}`} {
				r.operator(http.MethodPut, "/admin/billing-profile/tax-configuration/"+taxCustomer, change, 200)
				r.shown("issued, then "+change, open, tc.gross)
				if got := string(r.costInfo(t, "owner", r.project)["payableAmount"]); got != tc.gross {
					t.Errorf("issued, then %s: the dashboard asks for %s, want %s", change, got, tc.gross)
				}
			}
			r.operator(http.MethodPut, "/admin/tax/vat", `{"name":"VAT","level":"ALL","accessMode":"PUBLIC","rateLevels":[{"level":1,"percentage":50}]}`, 200)
			r.shown("issued, then the rate changed", open, tc.gross)

			// Pay copies of it each way.
			var issued pgdoc.M
			if _, err := r.db.C("bill").Get(ctx, open, &issued); err != nil {
				t.Fatal(err)
			}
			other := func() string {
				doc := pgdoc.M{}
				for k, v := range issued {
					if k != "id" && k != "_id" {
						doc[k] = v
					}
				}
				return mustInsertID(t, r.db, "bill", doc)
			}
			byDeposit, byHand, byCredit := other(), other(), other()
			if _, err := funds.AddFunds(ctx, r.customer(), payment.AddFundsRequest{BillID: byDeposit, PaymentGatewayID: "gw"}); err != nil || r.gw.lastAmountCents != want.Shift(2).IntPart() {
				t.Errorf("deposit for the bill: asked for %d cents (%v), want %s", r.gw.lastAmountCents, err, want)
			}
			txn, err = r.collect.CollectBill(ctx, r.customer(), open, payment.CollectBillRequest{})
			if err != nil || !txn.GrossAmount.Equal(want) || r.gw.lastAmountCents != want.Shift(2).IntPart() {
				t.Errorf("card: %v (%v), charged %d cents, want %s", txn, err, r.gw.lastAmountCents, want)
			}
			pay := billing.NewPayService(r.billing, r.prices)
			b, txn, err := pay.RecordManualPayment(ctx, byHand, billing.ManualPayment{Method: "OTHER"})
			if err != nil || b.Status != pricing.BillStatusPaid || !txn.GrossAmount.Equal(want) {
				t.Errorf("recorded payment: %v (%v), want %s", txn, err, want)
			}
			mustInsert(t, r.db, "accountCredit", pgdoc.M{"billingProfileId": taxCustomer, "amount": decimalOf(t, "100"), "initialAmount": decimalOf(t, "100"), "currency": "USD", "invoiceCurrency": "USD", "createdAt": time.Now().UTC()})
			b, err = pay.PayBillWithCredits(ctx, r.customer(), byCredit, time.Now().UTC())
			if err != nil || b.Status != pricing.BillStatusPaid || len(b.AppliedAccountCredits) != 1 || !b.AppliedAccountCredits[0].GrossAmount.Equal(want) {
				t.Errorf("paid from credit: %+v (%v), want a gross of %s", b, err, want)
			}
			for _, id := range []string{open, byHand, byCredit} {
				r.shown("paid", id, tc.gross)
			}
		})
	}
}

// A bill issued before bills stored their rates was taxed automatically, also for a customer marked as no-tax: it is
// shown and charged as it was sent.
func TestBillIssuedBeforeTaxSettingsKeepsItsAmount(t *testing.T) {
	r := newTaxRig(t, pgdoc.M{"disableAutomaticTaxCalculation": true})
	sent := r.bill("SENT", "100")
	if _, err := r.db.C("bill").SetByID(context.Background(), sent, pgdoc.M{"sentAt": time.Now().UTC().Add(-time.Hour)}, nil); err != nil {
		t.Fatal(err)
	}
	r.shown("issued before the upgrade", sent, "110")
	if got := string(r.costInfo(t, "owner", r.project)["payableAmount"]); got != "110" {
		t.Errorf("the dashboard asks for %s, want 110", got)
	}
	if _, err := r.collect.CollectBill(context.Background(), r.customer(), sent, payment.CollectBillRequest{}); err != nil || r.gw.lastAmountCents != 11000 {
		t.Errorf("charged %d cents (%v), want 11000", r.gw.lastAmountCents, err)
	}
	r.shown("paid after the upgrade", sent, "110")
	// An operator that issues a bill by hand issues it with the customer's settings, and it keeps them.
	byHand := r.bill("OPEN", "100")
	r.operator(http.MethodPut, "/admin/bill/"+byHand, `{"status":"SENT","invoiceCurrency":"USD","billingProfileId":"`+taxCustomer+`"}`, 200)
	r.operator(http.MethodPut, "/admin/billing-profile/tax-configuration/"+taxCustomer, `{"disableAutomaticTaxCalculation":false}`, 200)
	r.shown("issued by hand", byHand, "100")
}

// Tax rates that cannot be read stop the send and the charge. They used to count as no tax.
func TestUnreadableTaxRatesChargeNothing(t *testing.T) {
	ctx := context.Background()
	r := newTaxRig(t, nil)
	open, sent := r.bill("OPEN", "100"), r.bill("SENT", "100")
	mustInsert(t, r.db, "taxRate", pgdoc.M{"name": "broken", "rateLevels": "not a list"})
	if _, err := billing.NewBillSendService(r.billing, r.prices).SendBillForProfile(ctx, r.customer(), time.Now().UTC()); err == nil {
		t.Error("the bill was sent")
	}
	var b pricing.Bill
	if _, err := r.db.C("bill").Get(ctx, open, &b); err != nil || b.Status != pricing.BillStatusOpen {
		t.Errorf("bill %s (%v), want it open for the next run", b.Status, err)
	}
	if _, err := r.collect.CollectBill(ctx, r.customer(), sent, payment.CollectBillRequest{}); err == nil || r.gw.lastAmountCents != 0 {
		t.Errorf("the card was charged %d cents (%v)", r.gw.lastAmountCents, err)
	}
	if _, err := r.collect.CollectAll(ctx); err == nil {
		t.Error("the monthly collect job reports no error")
	}
	if _, _, err := billing.NewPayService(r.billing, r.prices).RecordManualPayment(ctx, sent, billing.ManualPayment{Method: "OTHER"}); err == nil {
		t.Error("a payment was recorded")
	}
}

// Only "no tax" on the Tax tab charges none. A pinned rule that ended, with no automatic rate to stand in, stops the
// bill and the deposit until the operator chooses.
func TestEndedPinnedRuleIsNotNoTax(t *testing.T) {
	ctx := context.Background()
	r := newTaxRig(t, pgdoc.M{"disableAutomaticTaxCalculation": true, "taxRuleId": "low"})
	open := r.bill("OPEN", "100")
	r.operator(http.MethodDelete, "/admin/tax/vat", "", 202)
	r.shown("pinned", open, "105")
	r.operator(http.MethodPut, "/admin/tax/low", `{"name":"Low","level":"ALL","accessMode":"SCOPED","endDate":"2026-01-01T00:00:00Z","endDateEnabled":true}`, 200)

	hundred := decimal.NewFromInt(100)
	funds := payment.NewAddFundsService(r.billing, r.prices, func(*billing.Gateway) payment.Gateway { return r.gw })
	send := billing.NewBillSendService(r.billing, r.prices)
	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, billing.ErrTaxRuleUnresolved) {
			t.Errorf("%s: %v", what, err)
		}
	}
	_, err := send.SendBillForProfile(ctx, r.customer(), time.Now().UTC())
	refused("send", err)
	_, err = r.collect.CollectByCard(ctx, r.customer(), payment.CollectRequest{CardID: "card", Amount: &hundred})
	refused("deposit by card", err)
	_, err = funds.AddFunds(ctx, r.customer(), payment.AddFundsRequest{Amount: &hundred, PaymentGatewayID: "gw"})
	refused("deposit", err)
	if r.gw.lastAmountCents != 0 {
		t.Errorf("charged %d cents", r.gw.lastAmountCents)
	}
	if w := doAdmin(r.router, &httpx.RequestContext{Sub: "owner"}, http.MethodPost, "/orders/"+taxCustomer, `{"items":[{"name":"x","netAmount":"100"}]}`); w.Code != http.StatusConflict {
		t.Errorf("order: %d %s", w.Code, w.Body)
	}
	if body := r.operator(http.MethodPut, "/admin/bill/"+open, `{"status":"SENT","invoiceCurrency":"USD","billingProfileId":"`+taxCustomer+`"}`, 409); !strings.Contains(body, "Tax tab") {
		t.Errorf("the operator is told %s", body)
	}
	var b pricing.Bill
	if _, err := r.db.C("bill").Get(ctx, open, &b); err != nil || b.Status != pricing.BillStatusOpen {
		t.Fatalf("bill %s (%v), want it open for the next run", b.Status, err)
	}
	r.shown("not issued", open, "100") // the pages still open

	r.operator(http.MethodPut, "/admin/billing-profile/tax-configuration/"+taxCustomer, `{"disableAutomaticTaxCalculation":true}`, 200)
	if ok, err := send.SendBillForProfile(ctx, r.customer(), time.Now().UTC()); err != nil || !ok {
		t.Errorf("send after the choice: %v, %v", ok, err)
	}
	r.shown("issued without tax", open, "100")
}

// The profile is written whole when the customer saves their details, picks a card or is activated.
func TestProfileWriteKeepsTaxSettings(t *testing.T) {
	r := newTaxRig(t, pgdoc.M{"disableAutomaticTaxCalculation": true, "taxRuleId": "low"})
	if _, err := r.billing.Update(context.Background(), r.customer()); err != nil {
		t.Fatal(err)
	}
	if c := r.customer().TaxConfiguration; c == nil || !c.DisableAutomaticTaxCalculation || c.TaxRuleID != "low" {
		t.Errorf("tax settings after a write of the profile: %+v", c)
	}
}

func TestTaxRateSaveAndPinGuards(t *testing.T) {
	r := newTaxRig(t, nil)
	mustInsert(t, r.db, "taxRate", pgdoc.M{"_id": "window", "name": "Old", "country": "DE", "level": "ALL", "accessMode": "PUBLIC", "state": "S",
		"startDate": "2026-01-01T00:00:00Z", "startDateEnabled": true, "endDate": "2027-01-01T00:00:00Z", "endDateEnabled": true,
		"rateLevels": []any{pgdoc.M{"level": 1, "percentage": 10}, pgdoc.M{"level": 2, "percentage": 5}}})
	stored := func() pgdoc.M {
		t.Helper()
		var d pgdoc.M
		if _, err := r.db.C("taxRate").Get(context.Background(), "window", &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	levels := func() string { b, _ := json.Marshal(stored()["rateLevels"]); return string(b) }
	was := levels()
	// What the console's form sends when its country is emptied: no window, and here no levels either.
	r.operator(http.MethodPut, "/admin/tax/window", `{"name":"New","level":"BUSINESS_ONLY","accessMode":"SCOPED"}`, 200)
	d := stored()
	if d["name"] != "New" || d["level"] != "BUSINESS_ONLY" || d["accessMode"] != "SCOPED" || d["country"] != nil || d["state"] != "S" {
		t.Errorf("saved: %v", d)
	}
	if d["startDate"] != "2026-01-01T00:00:00Z" || d["startDateEnabled"] != true || d["endDate"] != "2027-01-01T00:00:00Z" || d["endDateEnabled"] != true || levels() != was {
		t.Errorf("a save that does not name the window and the levels changed them: %v", d)
	}
	// Named, they change; null clears.
	r.operator(http.MethodPut, "/admin/tax/window", `{"name":"New","level":"ALL","accessMode":"PUBLIC","endDate":null,"endDateEnabled":false,"rateLevels":[{"level":1,"percentage":7}]}`, 200)
	if d = stored(); d["endDate"] != nil || d["endDateEnabled"] != false || d["startDateEnabled"] != true || levels() == was {
		t.Errorf("a save that names the end and the levels: %v", d)
	}

	const tab = "/admin/billing-profile/tax-configuration/" + taxCustomer
	r.operator(http.MethodPut, tab, `{"disableAutomaticTaxCalculation":true,"taxRuleId":"unknown"}`, 400)
	r.operator(http.MethodPut, tab, `{"disableAutomaticTaxCalculation":true,"taxRuleId":"vat"}`, 200)
	r.operator(http.MethodDelete, "/admin/tax/vat", "", 400)                                           // a PUBLIC rate, pinned
	r.operator(http.MethodPut, tab, `{"disableAutomaticTaxCalculation":false,"taxRuleId":"vat"}`, 200) // as the console sends it: not used
	r.operator(http.MethodDelete, "/admin/tax/vat", "", 202)
}
