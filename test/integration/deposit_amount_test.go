//go:build integration

package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/payment"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// depositAmountConsoleCall is creditConsoleCall with the deposit settle, the charge re-check (card gateway: fakeGW,
// which says succeeded) and the billing repo wired, and the server's panic recoverer, so a crash in a route is a 500
// for the test to assert on.
func depositAmountConsoleCall(t *testing.T, db *pgdoc.DB, method, path, body string) (int, string) {
	t.Helper()
	const iss, cid = "test-iss", "test-cid"
	repo := billing.NewRepo(db)
	gw := func(*billing.Gateway) payment.Gateway { return &fakeGW{} }
	addFunds := payment.NewAddFundsService(repo, pricing.NewRepo(db), gw)
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, addFunds, nil, repo, nil, nil, nil, nil, "r1", iss, cid)
	h.SetCollectChecker(payment.NewTransactionScanner(repo, addFunds, payment.NewCollectService(repo, pricing.NewRepo(db), gw), nil))
	router := chi.NewRouter()
	router.Use(middleware.Recoverer)
	h.Routes(router)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub", Issuer: iss, Azp: cid}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// depositAmountState reads back, through the operator routes, what the profile and the deposit hold.
func depositAmountState(t *testing.T, db *pgdoc.DB) (credits, balance, deposit, transfer string) {
	t.Helper()
	_, credits = creditAdminAPICall(t, db, http.MethodGet, "/account_credits?billing_profile_id=bp-1", "")
	bal, err := billing.NewBalanceService(billing.NewRepo(db)).CurrentBalance(context.Background(), "bp-1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, deposit = depositAmountConsoleCall(t, db, http.MethodGet, "/admin/account-credit-transactions/txn-1", "")
	_, transfer = creditConsoleCall(t, db, http.MethodGet, "/admin/bank-transfer/bt-1", "")
	return credits, bal.String(), deposit, transfer
}

// depositAmountEdit is the operator's record edit of deposit txn-1; amountJSON "" leaves the amount out.
func depositAmountEdit(t *testing.T, db *pgdoc.DB, amountJSON string) {
	t.Helper()
	body := `{"status":"PENDING","billingProfileId":"bp-1","paymentGatewayId":"gw-bank","externalId":"bt-1","currency":"USD"`
	if amountJSON != "" {
		body += `,"amount":` + amountJSON
	}
	if code, out := creditConsoleCall(t, db, http.MethodPut, "/admin/account-credit-transactions/txn-1", body+`}`); code != http.StatusOK {
		t.Fatalf("edit to %q: %d %s", amountJSON, code, out)
	}
}

// depositAmountSeed stores deposit txn-1 of 10 and its bank transfer bt-1, in the transfer status given.
func depositAmountSeed(t *testing.T, transferStatus string) *pgdoc.DB {
	t.Helper()
	db := creditAmountProfile(t)
	mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "gw-bank", "name": "Bank", "thirdParty": "BankTransfer"})
	mustInsert(t, db, "accountCreditTransaction", pgdoc.M{
		"_id": "txn-1", "status": "PENDING", "billingProfileId": "bp-1", "paymentGatewayId": "gw-bank", "externalId": "bt-1",
		"currency": "USD", "amount": decimalOf(t, "10"), "grossAmount": decimalOf(t, "10"),
		"createdAt": time.Now().UTC().Add(-time.Hour), // inside the stuck-transaction scanner's window
	})
	mustInsert(t, db, "bankTransfer", pgdoc.M{
		"_id": "bt-1", "status": transferStatus, "paymentGatewayId": "gw-bank", "accountCreditTransactionId": "txn-1",
		"billingProfileId": "bp-1", "grossAmount": decimalOf(t, "10"), "currency": "USD",
	})
	return db
}

const depositAmountRefusal = "Amount is required and must be positive."

// TestBankTransferApproveCustomerDepositRoundedToZero: a customer's bank transfer request for 0.004 rounds to 0 and is
// refused at the request, and nothing is stored.
func TestBankTransferApproveCustomerDepositRoundedToZero(t *testing.T) {
	ctx := context.Background()
	db := creditAmountProfile(t)
	mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "gw-bank", "name": "Bank", "thirdParty": "BankTransfer"})
	repo := billing.NewRepo(db)
	amt := decimalOf(t, "0.004")
	_, err := payment.NewAddFundsService(repo, pricing.NewRepo(db), nil).AddFunds(ctx,
		&billing.BillingProfile{ID: "bp-1", Currency: "USD"}, payment.AddFundsRequest{PaymentGatewayID: "gw-bank", Amount: &amt})
	if err == nil || !strings.Contains(err.Error(), depositAmountRefusal) {
		t.Fatalf("customer request of 0.004: %v; want refused with %q", err, depositAmountRefusal)
	}
	if n, _ := db.C("accountCreditTransaction").Count(ctx, pgdoc.M{}); n != 0 {
		t.Errorf("a refused request stored %d transactions", n)
	}
}

// TestBankTransferApproveDepositAmountAboveZero: approving a bank transfer whose pending deposit was edited to an
// amount not above zero (zero, below zero or none) is refused and writes nothing; the operator corrects the amount and approves
// again.
func TestBankTransferApproveDepositAmountAboveZero(t *testing.T) {
	for _, c := range []struct {
		name, amountJSON string // amountJSON "" sends the edit without an amount
		refused          bool
	}{
		{"negative", "-100", true},
		{"zero", "0", true},
		{"minus zero", "-0", true},
		{"no amount", "", true},
		{"small", "0.01", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := depositAmountSeed(t, "PENDING")
			if c.amountJSON == "-100" || c.amountJSON == "0" || c.amountJSON == "-0" {
				// A non-positive amount is refused at the edit itself and the stored amount stays 10.
				if code, out := creditConsoleCall(t, db, http.MethodPut, "/admin/account-credit-transactions/txn-1",
					`{"status":"PENDING","currency":"USD","amount":`+c.amountJSON+`}`); code != http.StatusBadRequest ||
					!strings.Contains(out, depositAmountRefusal) {
					t.Fatalf("edit to %s: %d %s, want 400 %q", c.amountJSON, code, out, depositAmountRefusal)
				}
				// The stored amount is still 10 and approves as before.
				if code, out := depositAmountConsoleCall(t, db, http.MethodPost, "/admin/bank-transfer/bt-1/approve", ""); code != http.StatusOK {
					t.Fatalf("approve after the refused edit: %d %s, want 200", code, out)
				}
				if _, bal, deposit, _ := depositAmountState(t, db); bal != "10" || !strings.Contains(deposit, `"status":"SUCCESS"`) {
					t.Fatalf("after the approve: balance %s, deposit %s; want 10 and SUCCESS", bal, deposit)
				}
				return
			}
			depositAmountEdit(t, db, c.amountJSON)

			code, out := depositAmountConsoleCall(t, db, http.MethodPost, "/admin/bank-transfer/bt-1/approve", "")
			credits, bal, deposit, transfer := depositAmountState(t, db)
			if !c.refused {
				if code != http.StatusOK || !strings.Contains(credits, `"amount":0.01,`) || bal != "0.01" {
					t.Errorf("approve: %d %s; credits %s, balance %s; want 200 and a credit of 0.01", code, out, credits, bal)
				}
				return
			}
			if code != http.StatusBadRequest || !strings.Contains(out, depositAmountRefusal) {
				t.Errorf("approve: %d %s, want 400 %q", code, out, depositAmountRefusal)
			}
			if strings.Contains(credits, `"id"`) || bal != "0" || !strings.Contains(deposit, `"status":"PENDING"`) ||
				!strings.Contains(transfer, `"status":"PENDING"`) {
				t.Errorf("after the refused approval: credits %s, balance %s, deposit %s, transfer %s; "+
					"want no credit, 0, both PENDING", credits, bal, deposit, transfer)
			}

			depositAmountEdit(t, db, "10")
			code, out = depositAmountConsoleCall(t, db, http.MethodPost, "/admin/bank-transfer/bt-1/approve", "")
			credits, bal, deposit, _ = depositAmountState(t, db)
			if code != http.StatusOK || !strings.Contains(credits, `"amount":10,`) || bal != "10" ||
				!strings.Contains(deposit, `"status":"SUCCESS"`) {
				t.Errorf("approve after correcting: %d %s; credits %s, balance %s, deposit %s; want 200, a credit of 10, SUCCESS",
					code, out, credits, bal, deposit)
			}

			code, out = depositAmountConsoleCall(t, db, http.MethodPost, "/admin/bank-transfer/bt-1/approve", "")
			credits, bal, _, _ = depositAmountState(t, db)
			if code != http.StatusConflict || !strings.Contains(out, "Bank transfer is already APPROVED") || bal != "10" ||
				strings.Count(credits, `"id"`) != 1 {
				t.Errorf("second approval: %d %s; credits %s, balance %s; want 409 and still one credit of 10", code, out, credits, bal)
			}
		})
	}
}

// TestDepositCreditHasTwoDecimals: the edit of a pending deposit refuses more than 2 decimals and stores nothing; a
// deposit that was stored with more before that makes a credit of 2, and none when that is zero.
func TestDepositCreditHasTwoDecimals(t *testing.T) {
	t.Run("edit", func(t *testing.T) {
		db := depositAmountSeed(t, "PENDING")
		code, out := creditConsoleCall(t, db, http.MethodPut, "/admin/account-credit-transactions/txn-1",
			`{"status":"PENDING","currency":"USD","amount":10.005}`)
		if code != http.StatusBadRequest || !strings.Contains(out, "at most 2 decimals") {
			t.Errorf("edit to 10.005: %d %s, want 400", code, out)
		}
		if _, _, deposit, _ := depositAmountState(t, db); !strings.Contains(deposit, `"amount":10,`) {
			t.Errorf("after the refused edit: deposit %s, want 10", deposit)
		}
	})
	for _, c := range []struct {
		stored, balance string
		code            int
	}{{"10.005", "10.01", http.StatusOK}, {"0.004", "0", http.StatusBadRequest}} {
		t.Run("stored "+c.stored, func(t *testing.T) {
			db := depositAmountSeed(t, "PENDING")
			if _, err := db.C("accountCreditTransaction").SetFieldsOne(context.Background(), pgdoc.M{"_id": "txn-1"},
				pgdoc.M{"amount": decimalOf(t, c.stored)}, nil); err != nil {
				t.Fatal(err)
			}
			code, out := depositAmountConsoleCall(t, db, http.MethodPost, "/admin/bank-transfer/bt-1/approve", "")
			if _, balance, _, transfer := depositAmountState(t, db); code != c.code || balance != c.balance ||
				strings.Contains(transfer, `"status":"PENDING"`) != (c.code != http.StatusOK) {
				t.Errorf("approve: %d %s, balance %s, transfer %s; want %d and %s", code, out, balance, transfer, c.code, c.balance)
			}
		})
	}
}

// depositAmountScanNote is what the scanner records on a payment whose stored amount makes no credit.
const depositAmountScanNote = depositAmountRefusal

// depositAmountScan runs one pass of the stuck-transaction scanner (card gateway: fakeGW, which says succeeded) and
// reports a panic, which the scheduler would recover from by ending the pass.
func depositAmountScan(t *testing.T, db *pgdoc.DB) (panicked any) {
	t.Helper()
	repo := billing.NewRepo(db)
	gw := func(*billing.Gateway) payment.Gateway { return &fakeGW{} }
	scanner := payment.NewTransactionScanner(repo, payment.NewAddFundsService(repo, pricing.NewRepo(db), gw),
		payment.NewCollectService(repo, pricing.NewRepo(db), gw), nil)
	defer func() { panicked = recover() }()
	_, _ = scanner.Scan(context.Background())
	return nil
}

// depositAmountCharge stores a pending card charge of bp-1, paid at the gateway (gross 10), with the amount given (nil:
// none), an hour old.
func depositAmountCharge(t *testing.T, db *pgdoc.DB, amount *decimal.Decimal, orderID, billID string) string {
	t.Helper()
	ten, one, created := decimal.NewFromInt(10), decimal.NewFromInt(1), time.Now().UTC().Add(-time.Hour)
	saved, err := billing.NewRepo(db).SaveCollectTransaction(context.Background(), &pricing.CollectTransaction{
		Status: pricing.CollectTransactionStatusPending, BillingProfileID: "bp-1", PaymentGatewayID: "gw-card",
		ExternalID: "pi_fake", Currency: "USD", Amount: amount, GrossAmount: &ten, ExchangeRate: &one, CreatedAt: &created,
		OrderID: orderID, BillID: billID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return saved.ID
}

// TestDepositRecheckMakesNoCreditNotAboveZero: a deposit whose transfer is already APPROVED and whose amount is
// not above zero is refused by its re-check with the approval's 400 and stays PENDING with no credit; once
// the amount is corrected, the re-check settles it.
func TestDepositRecheckMakesNoCreditNotAboveZero(t *testing.T) {
	for _, c := range []struct{ name, amountJSON string }{{"negative", "-100"}, {"zero", "0"}, {"no amount", ""}} {
		t.Run(c.name, func(t *testing.T) {
			db := depositAmountSeed(t, "APPROVED")
			// An edit refuses a non-positive amount, so the bad stored value is written straight to the row.
			set, unset := pgdoc.M{"amount": decimalOf(t, "-100")}, []string{"amount"}
			if c.name != "no amount" {
				set["amount"], unset = map[string]any{"negative": decimalOf(t, "-100"), "zero": decimal.NewFromInt(0)}[c.name], nil
			}
			if _, err := db.C("accountCreditTransaction").SetFieldsOne(context.Background(), pgdoc.M{"_id": "txn-1"}, set, unset); err != nil {
				t.Fatal(err)
			}
			code, out := depositAmountConsoleCall(t, db, http.MethodGet, "/admin/account-credit-transactions/txn-1/sync", "")
			credits, bal, deposit, _ := depositAmountState(t, db)
			if code != http.StatusBadRequest || !strings.Contains(out, depositAmountRefusal) || strings.Contains(credits, `"id"`) ||
				bal != "0" || !strings.Contains(deposit, `"status":"PENDING"`) {
				t.Errorf("re-check: %d %s; credits %s, balance %s, deposit %s; want 400 %q, no credit, 0, PENDING",
					code, out, credits, bal, deposit, depositAmountRefusal)
			}
			depositAmountEdit(t, db, "10")
			code, out = depositAmountConsoleCall(t, db, http.MethodGet, "/admin/account-credit-transactions/txn-1/sync", "")
			credits, bal, deposit, _ = depositAmountState(t, db)
			if code != http.StatusOK || bal != "10" || !strings.Contains(deposit, `"status":"SUCCESS"`) {
				t.Errorf("re-check after correcting: %d %s; credits %s, balance %s, deposit %s; want 200, 10, SUCCESS",
					code, out, credits, bal, deposit)
			}
		})
	}
}

// TestDepositScanGoesOnPastAmountNotAboveZero: a deposit with no amount whose transfer is APPROVED does not end the
// scanner's pass: another customer's paid card deposit is settled on that pass, and the deposit stays PENDING with
// the reason recorded, pass after pass.
func TestDepositScanGoesOnPastAmountNotAboveZero(t *testing.T) {
	ctx := context.Background()
	db := depositAmountSeed(t, "APPROVED")
	depositAmountEdit(t, db, "")
	mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "gw-card", "name": "Stripe", "thirdParty": "Stripe"})
	mustInsert(t, db, "billingProfile", pgdoc.M{"_id": "bp-2", "status": billing.StatusActive, "currency": "USD"})
	repo := billing.NewRepo(db)
	ten, one, created := decimal.NewFromInt(10), decimal.NewFromInt(1), time.Now().UTC().Add(-time.Hour)
	other, err := repo.SaveCollectTransaction(ctx, &pricing.CollectTransaction{
		Status: pricing.CollectTransactionStatusPending, BillingProfileID: "bp-2", PaymentGatewayID: "gw-card",
		ExternalID: "pi_fake", Currency: "USD", Amount: &ten, GrossAmount: &ten, ExchangeRate: &one, CreatedAt: &created,
	})
	if err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 2; pass++ {
		panicked := depositAmountScan(t, db)
		// The next pass comes 20 minutes later: a deposit left PROCESSING by now is old enough to be released.
		if _, err := db.C("accountCreditTransaction").SetFieldsOne(ctx, pgdoc.M{"_id": "txn-1"},
			pgdoc.M{"updatedAt": time.Now().UTC().Add(-time.Hour)}, nil); err != nil {
			t.Fatal(err)
		}
		otherTxn, _ := repo.CollectTransactionByID(ctx, other.ID)
		dep, _ := repo.AccountCreditTransactionByID(ctx, "txn-1")
		credits, _ := repo.AccountCreditsByProfile(ctx, "bp-1")
		if panicked != nil || otherTxn.Status != pricing.CollectTransactionStatusSuccess || dep.Status != "PENDING" ||
			dep.GatewayMessage != depositAmountScanNote || len(credits) != 0 {
			t.Errorf("pass %d: panic %v; other customer's card deposit %s; deposit %s %q, credits %d; "+
				"want no panic, SUCCESS, PENDING %q, none", pass, panicked, otherTxn.Status, dep.Status, dep.GatewayMessage,
				len(credits), depositAmountScanNote)
		}
	}
}

// depositAmountBill is the status of the bill given, "" when there is none.
func depositAmountBill(t *testing.T, db *pgdoc.DB, billID string) string {
	t.Helper()
	if billID == "" {
		return ""
	}
	bill, err := billing.NewRepo(db).BillByID(context.Background(), billID)
	if err != nil || bill == nil {
		t.Fatalf("bill %s: %v", billID, err)
	}
	return string(bill.Status)
}

// TestCardChargeAmountNotAboveZeroStaysPending: a card charge paid at the gateway whose stored amount is not above zero
// settles nothing, on each path that settles a charge: the scanner leaves it PENDING with the reason recorded and the
// bill as it was; once the amount is corrected, the operator's re-check settles it (a credit, or the bill paid).
func TestCardChargeAmountNotAboveZeroStaysPending(t *testing.T) {
	for _, kind := range []string{"deposit", "order", "paid bill", "unpaid bill"} {
		for _, amt := range []string{"0", "-5", ""} {
			t.Run(kind+" "+amt, func(t *testing.T) {
				ctx := context.Background()
				db := creditAmountProfile(t)
				mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "gw-card", "name": "Stripe", "thirdParty": "Stripe"})
				var amount *decimal.Decimal
				if amt != "" {
					d := decimalOf(t, amt)
					amount = &d
				}
				orderID, billID, billBefore := "", "", ""
				switch kind {
				case "order":
					orderID = "order-1"
				case "paid bill":
					mustInsert(t, db, "bill", pgdoc.M{"_id": "bill-1", "status": "PAID", "billingProfileId": "bp-1", "invoiceCurrency": "USD"})
					billID, billBefore = "bill-1", "PAID"
				case "unpaid bill":
					mustInsert(t, db, "bill", pgdoc.M{"_id": "bill-1", "status": "SENT", "billingProfileId": "bp-1", "invoiceCurrency": "USD",
						"items": []any{pgdoc.M{"netAmount": decimalOf(t, "10")}}})
					billID, billBefore = "bill-1", "SENT"
				}
				// What a settle leaves when the charge is paid: a credit, or for an unpaid bill the bill PAID.
				wantCredits, wantBill := 1, ""
				if kind == "unpaid bill" {
					wantCredits, wantBill = 0, "PAID"
				}
				id := depositAmountCharge(t, db, amount, orderID, billID)
				repo := billing.NewRepo(db)
				panicked := depositAmountScan(t, db)
				charge, _ := repo.CollectTransactionByID(ctx, id)
				credits, _ := repo.AccountCreditsByProfile(ctx, "bp-1")
				if panicked != nil || charge.Status != pricing.CollectTransactionStatusPending ||
					charge.ErrorMessage != depositAmountScanNote || len(credits) != 0 || depositAmountBill(t, db, billID) != billBefore {
					t.Errorf("scan: panic %v; charge %s %q, credits %d, bill %q; want no panic, PENDING %q, none, the bill as it was",
						panicked, charge.Status, charge.ErrorMessage, len(credits), depositAmountBill(t, db, billID), depositAmountScanNote)
				}
				ten := decimalOf(t, "10")
				charge.Amount = &ten
				if _, err := repo.SaveCollectTransaction(ctx, charge); err != nil {
					t.Fatal(err)
				}
				code, out := depositAmountConsoleCall(t, db, http.MethodGet, "/admin/collect-transactions/"+id+"/sync", "")
				credits, _ = repo.AccountCreditsByProfile(ctx, "bp-1")
				if code != http.StatusOK || !strings.Contains(out, `"status":"SUCCESS"`) || len(credits) != wantCredits ||
					(wantBill != "" && depositAmountBill(t, db, billID) != wantBill) {
					t.Errorf("re-check after correcting: %d %s; credits %d, bill %q; want 200, SUCCESS, %d credit(s), bill %q",
						code, out, len(credits), depositAmountBill(t, db, billID), wantCredits, wantBill)
				}
			})
		}
	}
}

// TestDepositScanGoesOnPastAnUnsettleableCharge: a stored card charge whose currency is blank (an operator's edit that
// left currency and exchangeRate out) cannot be converted and panics the settle; the scan pass goes on to the next
// record and the operator's re-check answers 400 naming the record instead of 500. Once corrected, the re-check settles it.
func TestDepositScanGoesOnPastAnUnsettleableCharge(t *testing.T) {
	ctx := context.Background()
	db := creditAmountProfile(t)
	mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "gw-card", "name": "Stripe", "thirdParty": "Stripe"})
	mustInsert(t, db, "bill", pgdoc.M{"_id": "bill-1", "status": "SENT", "billingProfileId": "bp-1", "invoiceCurrency": "USD",
		"items": []any{pgdoc.M{"netAmount": decimalOf(t, "10")}}})
	ten := decimalOf(t, "10")
	id := depositAmountCharge(t, db, &ten, "", "bill-1")
	if _, err := db.C("collectTransaction").SetFieldsOne(ctx, pgdoc.M{"_id": id}, pgdoc.M{"currency": ""}, []string{"exchangeRate"}); err != nil {
		t.Fatal(err)
	}
	ten2 := decimalOf(t, "10")
	good := depositAmountCharge(t, db, &ten2, "", "")
	panicked := depositAmountScan(t, db)
	charge, _ := billing.NewRepo(db).CollectTransactionByID(ctx, id)
	okCharge, _ := billing.NewRepo(db).CollectTransactionByID(ctx, good)
	if panicked != nil || charge.Status != pricing.CollectTransactionStatusPending || charge.ErrorMessage == "" ||
		okCharge.Status != pricing.CollectTransactionStatusSuccess {
		t.Errorf("scan: panic %v; bad charge %s %q, good charge %s; want no panic, bad PENDING with a reason, good SUCCESS",
			panicked, charge.Status, charge.ErrorMessage, okCharge.Status)
	}
	code, out := depositAmountConsoleCall(t, db, http.MethodGet, "/admin/collect-transactions/"+id+"/sync", "")
	if code != http.StatusOK || !strings.Contains(out, "could not be settled") || !strings.Contains(out, `"status":"PENDING"`) {
		t.Errorf("re-check of the bad charge: %d %s, want 200 with PENDING and the reason", code, out)
	}
	one := decimalOf(t, "1")
	if _, err := db.C("collectTransaction").SetFieldsOne(ctx, pgdoc.M{"_id": id},
		pgdoc.M{"currency": "USD", "exchangeRate": one}, nil); err != nil {
		t.Fatal(err)
	}
	code, out = depositAmountConsoleCall(t, db, http.MethodGet, "/admin/collect-transactions/"+id+"/sync", "")
	if bill := depositAmountBill(t, db, "bill-1"); code != http.StatusOK || bill != "PAID" {
		t.Errorf("re-check after correcting: %d %s, bill %s; want 200 and PAID", code, out, bill)
	}
}
