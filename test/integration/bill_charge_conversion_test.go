//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/payment"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

func TestScannerContinuesPastBillChargeWithoutCurrencyOrRate(t *testing.T) {
	const missingCurrency = "The charge could not be settled: the charge currency is required."
	const invalidRate = "A positive exchange rate is required for a cross-currency charge."
	for _, tc := range []struct{ name, fields, diagnostic string }{
		{"both omitted", ``, missingCurrency},
		{"currency omitted", `,"exchangeRate":1.25`, missingCurrency},
		{"blank currency", `,"currency":"  ","exchangeRate":1.25`, missingCurrency},
		{"rate omitted", `,"currency":"EUR"`, invalidRate},
		{"zero rate", `,"currency":"EUR","exchangeRate":0`, invalidRate},
		{"negative rate", `,"currency":"EUR","exchangeRate":-1`, invalidRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC()
			db := creditAmountProfile(t)
			mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "gw-card", "name": "Stripe", "thirdParty": "Stripe"})
			billID := mustInsertID(t, db, "bill", pgdoc.M{"status": "SENT", "billingProfileId": "bp-1", "invoiceCurrency": "EUR",
				"items": []any{pgdoc.M{"netAmount": decimalOf(t, "8")}}})
			ten := decimalOf(t, "10")
			charge := depositAmountCharge(t, db, &ten, "", billID)
			body := `{"billId":"` + billID + `","status":"PENDING","billingProfileId":"bp-1","paymentGatewayId":"gw-card","externalId":"pi_fake","amount":10`
			edit := func(fields string) {
				t.Helper()
				if code, out := depositAmountConsoleCall(t, db, http.MethodPut, "/admin/collect-transactions/"+charge, body+fields+`}`); code != http.StatusOK {
					t.Fatalf("edit charge: %d %s", code, out)
				}
			}
			edit(tc.fields)

			mustInsert(t, db, "billingProfile", pgdoc.M{"_id": "bp-2", "status": billing.StatusActive, "currency": "USD"})
			repo := billing.NewRepo(db)
			old := now.Add(-time.Hour)
			sibling, err := repo.SaveCollectTransaction(ctx, &pricing.CollectTransaction{
				Status: pricing.CollectTransactionStatusPending, BillingProfileID: "bp-2", PaymentGatewayID: "gw-card",
				ExternalID: "pi_sibling", Currency: "USD", Amount: &ten, GrossAmount: &ten, CreatedAt: &old,
			})
			if err != nil {
				t.Fatal(err)
			}
			scanner := newBillChargeScanner(db, &fakeGW{})
			assertSibling := func() {
				t.Helper()
				row, err := repo.CollectTransactionByID(ctx, sibling.ID)
				if err != nil || row == nil || row.Status != pricing.CollectTransactionStatusSuccess {
					t.Fatalf("sibling did not settle: %+v, %v", row, err)
				}
				credits, err := repo.AccountCreditsByProfile(ctx, "bp-2")
				if err != nil || len(credits) != 1 {
					t.Fatalf("sibling credits = %d, %v; want one", len(credits), err)
				}
				balance, err := billing.NewBalanceService(repo).CurrentBalance(ctx, "bp-2", now)
				if err != nil || !balance.Equal(ten) {
					t.Fatalf("sibling balance = %s, %v; want 10", balance, err)
				}
			}

			readCharge := func() pgdoc.M {
				t.Helper()
				var doc pgdoc.M
				if found, err := db.C("collectTransaction").Get(ctx, charge, &doc); err != nil || !found {
					t.Fatalf("read edited charge: found=%v, err=%v", found, err)
				}
				return doc
			}
			billBefore, err := repo.BillByID(ctx, billID)
			if err != nil || billBefore == nil {
				t.Fatalf("read sent bill: %v", err)
			}
			before := readCharge()
			assertBillChargeScan(t, scanner, 2)
			after := readCharge()
			if after["status"] != "PENDING" || after["errorMessage"] != tc.diagnostic {
				t.Fatalf("edited charge status=%v, diagnostic=%v; want PENDING with %q", after["status"], after["errorMessage"], tc.diagnostic)
			}
			assertPendingBillChargeRecheck(t, db, charge, tc.diagnostic)
			after = readCharge()
			for _, doc := range []pgdoc.M{before, after} {
				delete(doc, "errorMessage")
				delete(doc, "updatedAt")
			}
			if !reflect.DeepEqual(before, after) {
				t.Error("the rejected charge changed outside the diagnostic and timestamp")
			}
			bill, err := repo.BillByID(ctx, billID)
			if err != nil || !reflect.DeepEqual(billBefore, bill) {
				t.Fatalf("bill changed before correction: %v", err)
			}
			if credits, err := repo.AccountCreditsByProfile(ctx, "bp-1"); err != nil || len(credits) != 0 {
				t.Fatalf("rejected charge created credits: %d, %v", len(credits), err)
			}
			assertSibling()

			// Keep the recorded diagnostic on the edit so the scan has to clear it.
			edit(`,"currency":"EUR","exchangeRate":1.25,"errorMessage":` + strconv.Quote(tc.diagnostic))
			if got := readCharge()["errorMessage"]; got != tc.diagnostic {
				t.Fatalf("repair fixture must retain the diagnostic before scanning: %v", got)
			}
			for pass := 1; pass <= 2; pass++ {
				assertBillChargeScan(t, scanner, 2-pass)
				assertSibling()
				row, err := repo.CollectTransactionByID(ctx, charge)
				if err != nil || row == nil || row.Status != pricing.CollectTransactionStatusSuccess || row.ErrorMessage != "" {
					t.Fatalf("repaired charge, scan %d: want SUCCESS with no diagnostic, err=%v", pass, err)
				}
				if credits, err := repo.AccountCreditsByProfile(ctx, "bp-1"); err != nil || len(credits) != 0 {
					t.Fatalf("repair, scan %d: credits=%d, err=%v; want no credit", pass, len(credits), err)
				}
				assertOneBillCollection(t, repo, billID, charge, decimalOf(t, "8"))
			}
		})
	}
}

func TestScannerSettlesLegacySameCurrencyBillChargeWithoutRate(t *testing.T) {
	ctx := t.Context()
	db := creditAmountProfile(t)
	ten := decimalOf(t, "10")
	billID, charge := seedUSDBillCharge(t, db, ten)
	update := func(set pgdoc.M, unset ...string) {
		t.Helper()
		if ok, err := db.C("collectTransaction").SetFieldsOne(ctx, pgdoc.M{"_id": charge}, set, unset); err != nil || !ok {
			t.Fatalf("update fixture: matched=%v, err=%v", ok, err)
		}
	}
	repo := billing.NewRepo(db)
	scanner := newBillChargeScanner(db, &fakeGW{})
	settle := func() *pricing.Bill {
		t.Helper()
		assertBillChargeScan(t, scanner, 1)
		row, err := repo.CollectTransactionByID(ctx, charge)
		if err != nil || row == nil || row.Status != pricing.CollectTransactionStatusSuccess {
			t.Fatalf("charge was not settled: %+v, %v", row, err)
		}
		return assertOneBillCollection(t, repo, billID, charge, ten)
	}
	update(nil, "exchangeRate")
	before := settle()
	got := before.CollectedAmounts[0]
	if got.ExchangeRate != nil {
		t.Fatalf("want the same-currency amount of 10 without a rate: %+v", got)
	}

	// A previous pass wrote the bill but did not finish saving the transaction.
	update(pgdoc.M{"status": "PENDING"}, "currency")
	if deleted, err := db.C("billingConfiguration").DeleteOne(ctx, pgdoc.M{}); err != nil || !deleted {
		t.Fatalf("remove billing configuration before replay: deleted=%v, err=%v", deleted, err)
	}
	if after := settle(); !reflect.DeepEqual(before, after) {
		t.Error("reconciling an already-recorded charge rewrote the bill")
	}
	if credits, err := repo.AccountCreditsByProfile(ctx, "bp-1"); err != nil || len(credits) != 0 {
		t.Fatalf("retry created account credits: %d, %v", len(credits), err)
	}
}

func TestBillChargeWaitsForBaseCurrency(t *testing.T) {
	const diagnostic = "The charge could not be settled: the billing base currency is unavailable."
	for _, tc := range []struct {
		name     string
		config   pgdoc.M
		omitRate bool
	}{
		{name: "missing"},
		{name: "read failure", config: pgdoc.M{"baseCurrency": 123}, omitRate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := freshPG(t)
			if tc.config != nil {
				mustInsert(t, db, "billingConfiguration", tc.config)
			}
			mustInsert(t, db, "billingProfile", pgdoc.M{"_id": "bp-1", "status": billing.StatusActive, "currency": "USD"})
			ten := decimalOf(t, "10")
			billID, charge := seedUSDBillCharge(t, db, ten)
			if tc.omitRate {
				if ok, err := db.C("collectTransaction").SetFieldsOne(ctx, pgdoc.M{"_id": charge}, nil, []string{"exchangeRate"}); err != nil || !ok {
					t.Fatalf("remove rate: matched=%v, err=%v", ok, err)
				}
			}
			repo := billing.NewRepo(db)
			if base, err := repo.BaseCurrency(ctx); base != "" || (err != nil) != (tc.config != nil) {
				t.Fatalf("base currency fixture: got %q, err=%v", base, err)
			}
			before, err := repo.BillByID(ctx, billID)
			if err != nil || before == nil {
				t.Fatalf("read sent bill: %v", err)
			}
			scanner := newBillChargeScanner(db, &fakeGW{})
			assertBillChargeScan(t, scanner, 1)
			row, err := repo.CollectTransactionByID(ctx, charge)
			if err != nil || row == nil || row.Status != pricing.CollectTransactionStatusPending || row.ErrorMessage != diagnostic {
				t.Fatalf("want PENDING with %q, got %+v, err=%v", diagnostic, row, err)
			}
			assertPendingBillChargeRecheck(t, db, charge, diagnostic)
			if after, err := repo.BillByID(ctx, billID); err != nil || !reflect.DeepEqual(before, after) {
				t.Fatalf("bill changed before configuration was restored: %v", err)
			}
			if tc.config != nil {
				if deleted, err := db.C("billingConfiguration").DeleteOne(ctx, pgdoc.M{}); err != nil || !deleted {
					t.Fatalf("remove unreadable configuration: deleted=%v, err=%v", deleted, err)
				}
			}
			mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
			assertBillChargeScan(t, scanner, 1)
			assertBillChargeScan(t, scanner, 0)
			row, err = repo.CollectTransactionByID(ctx, charge)
			if err != nil || row == nil || row.Status != pricing.CollectTransactionStatusSuccess || row.ErrorMessage != "" {
				t.Fatalf("charge after restoring base currency: want SUCCESS with no diagnostic, got %+v, err=%v", row, err)
			}
			assertOneBillCollection(t, repo, billID, charge, ten)
			if credits, err := repo.AccountCreditsByProfile(ctx, "bp-1"); err != nil || len(credits) != 0 {
				t.Fatalf("account credits = %d, err=%v; want none", len(credits), err)
			}
		})
	}
}

func TestScannerSettlesAnotherChargeAfterRefusingMissingRate(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	created := now.Add(-time.Hour)
	db := creditAmountProfile(t)
	mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "gw-card", "name": "Stripe", "thirdParty": "Stripe"})
	ten := decimalOf(t, "10")
	bills := make(map[string]string)
	for _, id := range []string{"charge-a", "charge-b"} {
		bills[id] = mustInsertID(t, db, "bill", pgdoc.M{"status": "SENT", "billingProfileId": "bp-1", "invoiceCurrency": "EUR",
			"items": []any{pgdoc.M{"netAmount": ten}}})
		mustInsert(t, db, "collectTransaction", pgdoc.M{"_id": id, "status": "PENDING", "billingProfileId": "bp-1",
			"billId": bills[id], "paymentGatewayId": "gw-card", "externalId": id, "currency": "EUR", "amount": ten,
			"grossAmount": ten, "createdAt": created})
	}
	repo := billing.NewRepo(db)
	var attempted []string
	gw := &billChargeTestGateway{onRetrieve: func(id string) {
		attempted = append(attempted, id)
		if len(attempted) == 2 {
			// Both charges lack a rate. Whichever row is first must be refused before the
			// fixture makes the second a same-currency charge, independent of SQL row order.
			first, err := repo.CollectTransactionByID(ctx, attempted[0])
			if err != nil || first == nil || first.Status != pricing.CollectTransactionStatusPending ||
				first.ErrorMessage != "A positive exchange rate is required for a cross-currency charge." {
				t.Fatalf("first charge was not refused before the second: %+v, %v", first, err)
			}
			if ok, err := db.C("billingConfiguration").SetFieldsOne(ctx, pgdoc.M{}, pgdoc.M{"baseCurrency": "EUR"}, nil); err != nil || !ok {
				t.Fatalf("set base currency for second charge: matched=%v, err=%v", ok, err)
			}
		}
	}}
	scanner := newBillChargeScanner(db, gw).WithNow(func() time.Time { return now })
	assertBillChargeScan(t, scanner, 2)
	if len(attempted) != 2 || attempted[0] == attempted[1] {
		t.Fatalf("want two distinct charge lookups, got %v", attempted)
	}
	second := attempted[1]
	assertOneBillCollection(t, repo, bills[second], second, ten)
}

type billChargeTestGateway struct {
	fakeGW
	onRetrieve func(string)
}

func (g *billChargeTestGateway) RetrievePaymentIntent(ctx context.Context, id string) (payment.PaymentIntentResult, error) {
	g.onRetrieve(id)
	return g.fakeGW.RetrievePaymentIntent(ctx, id)
}

func seedUSDBillCharge(t *testing.T, db *pgdoc.DB, amount decimal.Decimal) (billID, chargeID string) {
	t.Helper()
	mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "gw-card", "name": "Stripe", "thirdParty": "Stripe"})
	billID = mustInsertID(t, db, "bill", pgdoc.M{"status": "SENT", "billingProfileId": "bp-1", "invoiceCurrency": "USD",
		"items": []any{pgdoc.M{"netAmount": amount}}})
	return billID, depositAmountCharge(t, db, &amount, "", billID)
}

func newBillChargeScanner(db *pgdoc.DB, gateway payment.Gateway) *payment.TransactionScanner {
	repo, prices := billing.NewRepo(db), pricing.NewRepo(db)
	gw := func(*billing.Gateway) payment.Gateway { return gateway }
	return payment.NewTransactionScanner(repo, payment.NewAddFundsService(repo, prices, gw), payment.NewCollectService(repo, prices, gw), nil)
}

func assertBillChargeScan(t *testing.T, scanner *payment.TransactionScanner, want int) {
	t.Helper()
	if count, err := scanner.Scan(t.Context()); err != nil || count != want {
		t.Fatalf("scan count=%d, err=%v; want %d, nil", count, err, want)
	}
}

func assertPendingBillChargeRecheck(t *testing.T, db *pgdoc.DB, charge, diagnostic string) {
	t.Helper()
	code, out := depositAmountConsoleCall(t, db, http.MethodGet, "/admin/collect-transactions/"+charge+"/sync", "")
	var response struct {
		Data billing.CollectTransactionDto `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &response); err != nil || code != http.StatusOK ||
		response.Data.ID != charge || response.Data.Status != "PENDING" || response.Data.ErrorMessage != diagnostic {
		t.Fatalf("operator re-check: HTTP %d, charge %q, status %q, diagnostic %q, decode error %v; want 200, %q, PENDING, %q",
			code, response.Data.ID, response.Data.Status, response.Data.ErrorMessage, err, charge, diagnostic)
	}
}

func assertOneBillCollection(t *testing.T, repo *billing.Repo, billID, charge string, amount decimal.Decimal) *pricing.Bill {
	t.Helper()
	bill, err := repo.BillByID(t.Context(), billID)
	if err != nil || bill == nil || bill.Status != pricing.BillStatusPaid || len(bill.CollectedAmounts) != 1 {
		t.Fatalf("want PAID with one collection: %+v, %v", bill, err)
	}
	if got := bill.CollectedAmounts[0]; got.CollectTransactionID != charge || got.Amount == nil || !got.Amount.Equal(amount) {
		t.Fatalf("want one collection of %s from %s, got %+v", amount, charge, got)
	}
	return bill
}
