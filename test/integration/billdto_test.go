//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/payment"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// TestBillListTypedEndToEnd verifies the bill-DTO wiring against real Postgres: a seeded bill
// (decimal-string money) decodes through billing.Repo.BillsByBillingProfile (encoding/json →
// decimal.Decimal) and maps via billing.ToBillDto to a populated BillDto with money as JSON
// numbers — and the empty case returns an empty slice ({data:[]}, never null).
func TestBillListTypedEndToEnd(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	repo := billing.NewRepo(db)
	cs := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	// empty → empty slice (not nil)
	empty, err := repo.BillsByBillingProfile(ctx, "bp-none")
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty bills: want non-nil empty slice, got %v err=%v", empty, err)
	}

	// seed a bill with one charged item (decimal money, like the live pipeline output)
	netD := decimalOf(t, "6.9454374396006267")
	mustInsert(t, db, "bill", pgdoc.M{
		"billingProfileId": "bp-1", "status": "OPEN", "invoiceCurrency": "USD",
		"billingCycle": pgdoc.M{"startDate": cs, "endDate": cs.AddDate(0, 1, 0)},
		"items": []any{pgdoc.M{
			"name": "instance_traffic", "resourceId": "instance_traffic-x", "resourceType": "instance_traffic",
			"currency": "USD", "netAmount": netD,
		}},
	})

	bills, err := repo.BillsByBillingProfile(ctx, "bp-1")
	if err != nil || len(bills) != 1 {
		t.Fatalf("typed bills: got %d err=%v", len(bills), err)
	}
	if bills[0].Items[0].NetAmount.String() != "6.9454374396006267" {
		t.Fatalf("decimal decode wrong: %s", bills[0].Items[0].NetAmount)
	}

	profile := &billing.BillingProfile{Currency: "USD"}
	dto, err := billing.ToBillDto(profile, &bills[0], nil, "USD", pricing.NewExchanger(nil), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if dto.NetAmount != "6.9454374396006267" {
		t.Fatalf("BillDto.netAmount = %s, want 6.9454374396006267", dto.NetAmount)
	}
	if dto.Status != "OPEN" || dto.InvoiceCurrency != "USD" || len(dto.Items) != 1 {
		t.Fatalf("BillDto passthrough wrong: %+v", dto)
	}
	t.Logf("bill-list typed e2e: net=%s gross=%s", dto.NetAmount, dto.GrossAmount)
}

func TestAdminAPIBillListUsesExactStatusAndReturnsResourceType(t *testing.T) {
	db := freshPG(t)
	for _, bill := range []struct{ status, resourceType, amount string }{
		{"OPEN", "instance_traffic", "2"},
		{"SENT", "volume", "7.5"},
		{"PAID", "instance_traffic", "2"},
	} {
		mustInsert(t, db, "bill", pgdoc.M{
			"_id": "bill-" + bill.status, "status": bill.status,
			"items": []any{pgdoc.M{"resourceType": bill.resourceType, "netAmount": bill.amount}},
		})
	}

	for _, tc := range []struct{ status, want string }{
		{"OPEN", `{"data":[{"id":"bill-OPEN","status":"OPEN","items":[{"resource_type":"instance_traffic","amount":2}]}]}`},
		{"SENT", `{"data":[{"id":"bill-SENT","status":"SENT","items":[{"resource_type":"volume","amount":7.5}]}]}`},
		{"PAID", `{"data":[{"id":"bill-PAID","status":"PAID","items":[{"resource_type":"instance_traffic","amount":2}]}]}`},
		{"paid", `{"data":[]}`},
		{"UNKNOWN", `{"data":[]}`},
	} {
		t.Run(tc.status, func(t *testing.T) {
			code, body := adminAPICall(t, db, http.MethodGet, "/bills?include_items=true&status="+tc.status, "")
			if code != http.StatusOK || body != tc.want+"\n" {
				t.Fatalf("bill list: got %d %s, want 200 %s", code, body, tc.want)
			}
		})
	}
}

func TestBillGrossMatchesStoredCollection(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	profile, _ := seedPostpaid(t, f.db, billing.PaymentModePostpaid)
	payer := f.org("payer", map[string]string{"owner": rbac.RoleOwner})
	if ok, err := f.db.C("billingProfile").SetByID(ctx, profile.ID, pgdoc.M{"organizationId": payer}, nil); err != nil || !ok {
		t.Fatalf("set payer: %v, %v", ok, err)
	}
	mustInsert(t, f.db, "taxRate", pgdoc.M{"name": "GST", "level": "ALL", "rateLevels": []any{pgdoc.M{"level": 1, "percentage": 9}}})
	id := mustInsertID(t, f.db, "bill", pgdoc.M{
		"billingProfileId": profile.ID, "status": "SENT", "invoiceCurrency": "USD",
		"items":       []pgdoc.M{{"netAmount": decimalOf(t, "111.17")}},
		"adjustments": []pgdoc.M{{"amount": decimalOf(t, "-11.117")}},
	})
	prices := pricing.NewRepo(f.db)
	gw := &fakeGW{}
	collect := payment.NewCollectService(f.billing, prices, func(*billing.Gateway) payment.Gateway { return gw })
	if paid, err := collect.CollectBillingProfile(ctx, profile); err != nil || paid != 1 || gw.lastAmountCents != 10905 {
		t.Fatalf("paid %d, charged %d cents, want one payment of 10905 cents: %v", paid, gw.lastAmountCents, err)
	}
	var txn pricing.CollectTransaction
	if ok, err := f.db.C("collectTransaction").FindOne(ctx, pgdoc.M{"billId": id, "status": "SUCCESS"}, &txn); err != nil || !ok || txn.GrossAmount == nil || txn.GrossAmount.String() != "109.05" {
		t.Fatalf("stored collection: gross %v, found %v, err %v", txn.GrossAmount, ok, err)
	}
	org.NewBillingHandler(f.orgSvc, f.orgPolicy, f.billing, prices, nil, nil, nil, nil, "", user.NewRepo(f.db), nil).Routes(f.router)
	owner := &httpx.RequestContext{Sub: "owner"}
	path := "/bill/" + profile.ID
	detail := dataOf(t, doAdmin(f.router, owner, http.MethodGet, path+"/"+id, ""))
	var list struct{ Data []billing.BillDto }
	w := doAdmin(f.router, owner, http.MethodGet, path, "")
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Data) != 1 {
		t.Fatalf("bill list: %s (%v)", w.Body, err)
	}
	admin := newAdminRouter(f.db, "iss", "cid", nil)
	op := &httpx.RequestContext{Sub: "operator", Issuer: "iss", Azp: "cid"}
	overview := dataOf(t, doAdmin(admin, op, http.MethodGet, "/admin/bill/"+id, ""))
	if detail["status"] != "PAID" || detail["unpaidGrossAmount"] != 0.0 || detail["netAmount"] != 100.053 {
		t.Fatalf("paid bill: %v", detail)
	}
	if list.Data[0].GrossAmount.String() != txn.GrossAmount.String() || detail["grossAmount"] != 109.05 || overview["totalInvoiceAmount"] != 109.05 {
		t.Errorf("collected %s; list %s, detail %v, operator %v", txn.GrossAmount, list.Data[0].GrossAmount, detail["grossAmount"], overview["totalInvoiceAmount"])
	}
	// The same amount appears again under Payments. Check the invoice total itself.
	pdf := doAdmin(f.router, owner, http.MethodGet, path+"/download/"+id+"/statement", "")
	text := invoiceFirstPage(t, pdf.Body.Bytes())
	_, total, _ := bytes.Cut(text, []byte("(Total)"))
	total, _, _ = bytes.Cut(total, []byte("(Payments)"))
	if !bytes.Contains(total, []byte("("+txn.GrossAmount.StringFixed(2)+" USD)")) {
		t.Errorf("collected %s; PDF total: %s", txn.GrossAmount, total)
	}
}

// TestBillDatesOverHTTP: the customer's bill list and detail carry the stored instants an issued bill
// was sent and is due, and neither while the bill is open. A bill is created at the start of its cycle
// and sent after its end, so the creation date is never the issue date.
func TestBillDatesOverHTTP(t *testing.T) {
	f := newAuthzFixture(t)
	const bpID = "bp-dates"
	payer := f.org("payer", map[string]string{"owner": rbac.RoleOwner})
	mustInsert(t, f.db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD", "defaultConfiguration": true})
	mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": bpID, "organizationId": payer, "status": billing.StatusActive, "currency": "USD"})

	const sent, due = "2026-06-01T00:30:00Z", "2026-06-08T00:30:00Z"
	type billCase struct {
		status       pricing.BillStatus
		sentAt       string // stored; "" is none
		dueAt        string // stored; "" is none
		wantS, wantD string // answered; "" is no key
	}
	cases := map[string]billCase{
		"bill-open": {status: pricing.BillStatusOpen},
		"bill-sent": {pricing.BillStatusSent, sent, due, sent, due},
		"bill-paid": {pricing.BillStatusPaid, sent, due, sent, due},
		// The credit balance covered it at the send, so it never became due.
		"bill-paid-at-send": {pricing.BillStatusPaid, sent, "", sent, ""},
		// Issued again with nothing left to pay, when the send still kept the due date of the first issue.
		"bill-due-before-sent": {pricing.BillStatusPaid, due, sent, due, ""},
		"bill-due-as-sent":     {pricing.BillStatusSent, sent, sent, sent, sent},
		"bill-due-not-sent":    {pricing.BillStatusSent, "", due, "", due},
		// An operator set a sent bill back to OPEN, or left the status out: the update keeps both instants.
		"bill-reopened":  {pricing.BillStatusOpen, sent, due, "", ""},
		"bill-no-status": {"", sent, due, "", ""},
	}
	for id, c := range cases {
		doc := pgdoc.M{
			"_id": id, "billingProfileId": bpID, "status": string(c.status), "invoiceCurrency": "USD", "items": []any{},
			"createdAt": time.Date(2026, 4, 1, 1, 0, 0, 0, time.UTC),
		}
		for key, stored := range map[string]string{"sentAt": c.sentAt, "dueAt": c.dueAt} {
			if stored == "" {
				continue
			}
			at, err := time.Parse(time.RFC3339, stored)
			if err != nil {
				t.Fatal(err)
			}
			doc[key] = at
		}
		mustInsert(t, f.db, "bill", doc)
	}

	r := chi.NewRouter()
	org.NewBillingHandler(f.orgSvc, f.orgPolicy, f.billing, nil, nil, nil, nil, nil, "", user.NewRepo(f.db), nil).Routes(r)
	get := func(path string, data any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "owner"}))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &struct {
			Data any `json:"data"`
		}{data}); err != nil {
			t.Fatalf("GET %s: %v in %s", path, err, w.Body)
		}
	}

	var list []map[string]any
	get("/bill/"+bpID, &list)
	listed := map[string]map[string]any{}
	for _, bill := range list {
		id, _ := bill["id"].(string)
		listed[id] = bill
	}
	if len(list) != len(cases) || len(listed) != len(cases) {
		t.Fatalf("list has %d bills with %d ids, want %d", len(list), len(listed), len(cases))
	}
	for id, c := range cases {
		var detail map[string]any
		get("/bill/"+bpID+"/"+id, &detail)
		for where, bill := range map[string]map[string]any{"list": listed[id], "detail": detail} {
			if bill["id"] != id {
				t.Errorf("%s: no bill %s, got id %v", where, id, bill["id"])
				continue
			}
			for key, want := range map[string]string{"sentAt": c.wantS, "dueAt": c.wantD} {
				got, present := bill[key]
				if want == "" && present {
					t.Errorf("%s: %s has %s %v, want none", where, id, key, got)
				}
				if want != "" && got != want {
					t.Errorf("%s: %s has %s %v, want %s", where, id, key, got, want)
				}
			}
		}
	}
}
