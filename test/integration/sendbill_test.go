//go:build integration

package integration

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

type billMailCapture struct {
	mu   sync.Mutex
	sent []struct {
		key  string
		vars map[string]any
		atts []billing.Attachment
	}
}

func (c *billMailCapture) SendTemplate(ctx context.Context, key string, to []string, vars map[string]any) error {
	return c.SendTemplateWithAttachments(ctx, key, to, vars, nil)
}

func (c *billMailCapture) SendTemplateWithAttachments(_ context.Context, key string, _ []string, vars map[string]any, atts []billing.Attachment) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, struct {
		key  string
		vars map[string]any
		atts []billing.Attachment
	}{key, vars, atts})
	return nil
}

// TestSendBillNumbersAndMails: sending a last-month OPEN bill stamps a sequential INV-<year>-<seq>
// number exactly once, sets sentAt (the issue date) and mails the period + number.
func TestSendBillNumbersAndMails(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD", "defaultConfiguration": true,
		"company": pgdoc.M{"businessName": "Example Cloud Pte. Ltd.", "uen": "202312345A", "gstRegistered": true, "gstRegistrationNumber": "M90312345A"},
		"address": pgdoc.M{"address": "10 Anson Road", "city": "Singapore", "zipCode": "079903", "country": "SG"}})
	repo := billing.NewRepo(db)
	svc := billing.NewBillSendService(repo, pricing.NewRepo(db))
	mails := &billMailCapture{}
	svc.SetNotifier(mails)
	// The pay-by-bank-transfer vars: the BankTransfer gateway's instructions, a 9% tax rate (the
	// mailed amountDue is the unpaid GROSS) and the injected console deep-link resolver.
	mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"name": "Wire", "thirdParty": "BankTransfer", "category": "Payment",
		"config": pgdoc.M{"bankTransferInstructions": "Bank: DBS\nIBAN: SG12 <ACME>"}})
	mustInsert(t, db, "taxRate", pgdoc.M{"name": "GST", "level": "ALL", "rateLevels": []any{pgdoc.M{"level": 1, "percentage": 9}}})
	svc.SetBillLink(func(_ context.Context, p *billing.BillingProfile, b *pricing.Bill) string {
		return "https://console.example/p/proj-" + p.ID + "/billing/history/bills/" + b.ID
	})

	now := time.Date(2026, 9, 1, 0, 0, 30, 0, time.UTC)
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	openBill := func(bpID string) string {
		return mustInsertID(t, db, "bill", pgdoc.M{
			"billingProfileId": bpID, "status": "OPEN", "invoiceCurrency": "USD",
			"billingCycle": pgdoc.M{"startDate": start, "endDate": end},
			"items":        []any{pgdoc.M{"resourceType": "instance", "currency": "USD", "netAmount": decimalOf(t, "10")}},
		})
	}
	profile := &billing.BillingProfile{ID: "bp-1", Currency: "USD", Email: "ann@acme.sg", FirstName: "Ann", LastName: "Lee", Status: billing.StatusActive}
	billID := openBill(profile.ID)

	ok, err := svc.SendBillForProfile(ctx, profile, now)
	if err != nil || !ok {
		t.Fatalf("send: ok=%v err=%v", ok, err)
	}
	var b pricing.Bill
	if found, _ := db.C("bill").Get(ctx, billID, &b); !found {
		t.Fatal("bill vanished")
	}
	if b.Status != pricing.BillStatusSent || b.InvoiceNumber != "INV-2026-000001" || b.SentAt == nil || b.DueAt == nil {
		t.Fatalf("bill after send: status=%s number=%q sentAt=%v dueAt=%v", b.Status, b.InvoiceNumber, b.SentAt, b.DueAt)
	}
	if len(mails.sent) != 1 || mails.sent[0].key != "bill_is_generated" {
		t.Fatalf("mails: %+v", mails.sent)
	}
	v := mails.sent[0].vars
	if v["startDate"] != "2026-08-01" || v["endDate"] != "2026-09-01" || v["invoiceNumber"] != "INV-2026-000001" || v["fullName"] != "Ann Lee" {
		t.Fatalf("mail vars: %v", v)
	}
	if v["amountDue"] != "10.90" || v["currency"] != "USD" || v["issueDate"] != "2026-09-01" || v["dueDate"] != "2026-09-08" || v["itemsCount"] != 1 {
		t.Fatalf("mail money vars: %v", v)
	}
	if v["bankInstructions"] != "Bank: DBS\nIBAN: SG12 <ACME>" || v["bankInstructionsHtml"] != "Bank: DBS<br>IBAN: SG12 &lt;ACME&gt;" {
		t.Fatalf("bank vars: %q / %q", v["bankInstructions"], v["bankInstructionsHtml"])
	}
	if v["billUrl"] != "https://console.example/p/proj-bp-1/billing/history/bills/"+billID {
		t.Fatalf("billUrl: %v", v["billUrl"])
	}
	if s, _ := v["itemsSummaryHtml"].(string); !strings.Contains(s, ">instance<") || !strings.Contains(s, ">10.00<") {
		t.Fatalf("itemsSummaryHtml: %s", s)
	}
	// The invoice PDF rides along — the same statement the console download renders.
	atts := mails.sent[0].atts
	if len(atts) != 1 || atts[0].ContentType != "application/pdf" || !strings.HasSuffix(atts[0].Filename, ".pdf") || !strings.Contains(atts[0].Filename, "INV-2026-000001") || !strings.HasPrefix(string(atts[0].Data), "%PDF") {
		t.Fatalf("attachment: n=%d %+v", len(atts), func() any {
			if len(atts) > 0 {
				return atts[0].Filename
			}
			return nil
		}())
	}

	// Second profile → the next number; the first bill is never renumbered (it is SENT now, so a
	// re-run finds no OPEN bill and leaves it alone).
	p2 := &billing.BillingProfile{ID: "bp-2", Currency: "USD", Email: "bob@acme.sg", Status: billing.StatusActive}
	bill2 := openBill(p2.ID)
	if ok, err := svc.SendBillForProfile(ctx, p2, now); err != nil || !ok {
		t.Fatalf("send 2: ok=%v err=%v", ok, err)
	}
	var b2 pricing.Bill
	_, _ = db.C("bill").Get(ctx, bill2, &b2)
	if b2.InvoiceNumber != "INV-2026-000002" {
		t.Fatalf("second number = %q", b2.InvoiceNumber)
	}
	if ok, _ := svc.SendBillForProfile(ctx, profile, now); ok {
		t.Fatal("re-send must be a no-op for an already-sent bill")
	}
	_, _ = db.C("bill").Get(ctx, billID, &b)
	if b.InvoiceNumber != "INV-2026-000001" {
		t.Fatalf("first bill renumbered: %q", b.InvoiceNumber)
	}

	// Issuer info round-trips from the configuration doc.
	iss, err := repo.IssuerInfo(ctx)
	if err != nil || iss.BusinessName != "Example Cloud Pte. Ltd." || iss.UEN != "202312345A" || !iss.GSTRegistered || iss.ZipCode != "079903" || iss.BaseCurrency != "USD" {
		t.Fatalf("issuer: %+v err=%v", iss, err)
	}
}

// TestPgdocIncrementConcurrent: N concurrent increments on a fresh counter yield exactly 1..N.
func TestPgdocIncrementConcurrent(t *testing.T) {
	ctx := context.Background()
	col := freshPG(t).C("counters")
	const n = 40
	got := make(chan int64, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := col.Increment(ctx, "invoice-2026", "seq")
			if err != nil {
				t.Error(err)
				return
			}
			got <- v
		}()
	}
	wg.Wait()
	close(got)
	seen := map[int64]bool{}
	for v := range got {
		if v < 1 || v > n || seen[v] {
			t.Fatalf("bad/duplicate counter value %d", v)
		}
		seen[v] = true
	}
	if len(seen) != n {
		t.Fatalf("got %d distinct values, want %d", len(seen), n)
	}
	if v, err := col.Increment(ctx, "invoice-2027", "seq"); err != nil || v != 1 {
		t.Fatalf("fresh counter: %d %v", v, err)
	}
}

// TestHasOverdueBillsFollowsDueDate: a SENT bill is overdue only once its dueAt (the date the
// invoice prints) has passed — not a fixed number of days after it was sent.
func TestHasOverdueBillsFollowsDueDate(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	repo := billing.NewRepo(db)
	now := time.Now().UTC()
	mustInsertID(t, db, "bill", pgdoc.M{"billingProfileId": "bp-1", "status": "SENT",
		"sentAt": now.AddDate(0, 0, -5), "dueAt": now.AddDate(0, 0, 2)})
	if overdue, err := repo.HasOverdueBills(ctx, "bp-1"); err != nil || overdue {
		t.Fatalf("sent 5 days ago, due in 2: overdue=%v err=%v, want false", overdue, err)
	}
	mustInsertID(t, db, "bill", pgdoc.M{"billingProfileId": "bp-1", "status": "SENT",
		"sentAt": now.AddDate(0, 0, -8), "dueAt": now.Add(-time.Hour)})
	if overdue, err := repo.HasOverdueBills(ctx, "bp-1"); err != nil || !overdue {
		t.Fatalf("due an hour ago: overdue=%v err=%v, want true", overdue, err)
	}
}

// TestSendBillInvoicesShortSandboxes: an OPEN bill as the charge builds it, one item per sandbox, each
// under half a cent, next to an instance. Sent, the sandboxes' sum is one added line; every item
// that was on the bill is what the per-item rounding always made of it; and a second send finds
// no OPEN bill, so nothing is added twice.
func TestSendBillInvoicesShortSandboxes(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD", "defaultConfiguration": true})
	svc := billing.NewBillSendService(billing.NewRepo(db), pricing.NewRepo(db))
	mails := &billMailCapture{}
	svc.SetNotifier(mails)

	now := time.Date(2026, 12, 1, 0, 0, 30, 0, time.UTC)
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	item := func(typ, id, net string) pgdoc.M {
		return pgdoc.M{"name": id, "resourceId": id, "resourceType": typ, "projectId": "proj-a", "currency": "USD",
			"netAmount": decimalOf(t, net), "timeUnits": pgdoc.M{"minute": 2, "hour": 0, "month": 0},
			"appliedPricePlanRules": []any{pgdoc.M{"pricePlanRuleId": "rule", "appliedAmounts": []any{pgdoc.M{"attributeName": "vcpus", "netAmount": decimalOf(t, net)}}}}}
	}
	items := []any{item("instance", "vm-1", "10.004"), item("sandbox", "sbx-long", "1.006")}
	for i := 0; i < 30; i++ {
		items = append(items, item("sandbox", fmt.Sprintf("sbx-%d", i), "0.004"))
	}
	billID := mustInsertID(t, db, "bill", pgdoc.M{"billingProfileId": "bp-1", "status": "OPEN", "invoiceCurrency": "USD",
		"billingCycle": pgdoc.M{"startDate": start, "endDate": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}, "items": items})
	profile := &billing.BillingProfile{ID: "bp-1", Currency: "USD", Email: "ann@acme.sg", Status: billing.StatusActive}

	if ok, err := svc.SendBillForProfile(ctx, profile, now); err != nil || !ok {
		t.Fatalf("send: ok=%v err=%v", ok, err)
	}
	var b pricing.Bill
	if found, _ := db.C("bill").Get(ctx, billID, &b); !found || b.Status != pricing.BillStatusSent {
		t.Fatalf("bill after send: found=%v status=%s", found, b.Status)
	}
	if len(b.Items) != 33 {
		t.Fatalf("%d items, want the 32 that were there and one line", len(b.Items))
	}
	for i, want := range []string{"10", "1.01"} {
		if !b.Items[i].NetAmount.Equal(decimalOf(t, want)) {
			t.Errorf("item %d (%s) sent as %s, want %s", i, b.Items[i].ResourceID, b.Items[i].NetAmount, want)
		}
	}
	for i := 2; i < 32; i++ {
		it := b.Items[i]
		if !it.NetAmount.IsZero() || it.ResourceID != fmt.Sprintf("sbx-%d", i-2) || *it.TimeUnits.Minute != 2 ||
			!it.AppliedPricePlanRules[0].AppliedAmounts[0].NetAmount.Equal(decimalOf(t, "0.004")) {
			t.Fatalf("item %d = %+v, want the sandbox as it was, at 0.00", i, it)
		}
	}
	if line := b.Items[32]; !line.NetAmount.Equal(decimalOf(t, "0.12")) || line.Name != "Sandbox runs below 0.005 each (30)" ||
		line.ResourceType != "sandbox" || line.ProjectID != "proj-a" || line.Currency != "USD" {
		t.Fatalf("line = %+v, want 0.12 for 30 sandboxes", line)
	}
	// 10.00 + 1.01 + 0.12; it was 11.01.
	if len(mails.sent) != 1 || mails.sent[0].vars["amountDue"] != "11.13" {
		t.Fatalf("mails: %+v", mails.sent)
	}

	if ok, _ := svc.SendBillForProfile(ctx, profile, now); ok {
		t.Fatal("re-send must be a no-op for an already-sent bill")
	}
	var again pricing.Bill
	_, _ = db.C("bill").Get(ctx, billID, &again)
	if len(again.Items) != 33 || !again.CalculateTotalAmount().Equal(decimalOf(t, "11.13")) || len(mails.sent) != 1 {
		t.Fatalf("after a second send: %d items, total %s, %d mails", len(again.Items), again.CalculateTotalAmount(), len(mails.sent))
	}
}

// TestSendReopenedBillDueDate: an operator sets a sent bill back to OPEN, which keeps its dates, and the
// job sends it again. A send that leaves nothing to pay drops the due date of the first one, for the
// customer's API and PDF too; a send that leaves something to pay writes its own.
func TestSendReopenedBillDueDate(t *testing.T) {
	first := time.Date(2026, 6, 1, 0, 30, 0, 0, time.UTC)
	second := time.Date(2026, 6, 20, 0, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		cover  func(t *testing.T, f *authzFixture, b *pricing.Bill)
		status pricing.BillStatus
		due    string // answered by the API; "" is no key
		pdfDue string
	}{
		{"covered by credit at the second send", func(t *testing.T, f *authzFixture, b *pricing.Bill) {
			mustInsert(t, f.db, "accountCredit", pgdoc.M{"billingProfileId": b.BillingProfileID, "currency": "USD", "invoiceCurrency": "USD",
				"amount": decimalOf(t, "100"), "initialAmount": decimalOf(t, "100")})
		}, pricing.BillStatusPaid, "", "\x97"},
		{"paid before the second send", func(t *testing.T, f *authzFixture, b *pricing.Bill) {
			ten := decimalOf(t, "10")
			b.CollectedAmounts = []pricing.AppliedCollectedCredit{{Currency: "USD", Amount: &ten}}
			if err := f.billing.SaveBillDoc(context.Background(), b); err != nil {
				t.Fatal(err)
			}
		}, pricing.BillStatusPaid, "", "\x97"},
		{"still to pay", func(*testing.T, *authzFixture, *pricing.Bill) {}, pricing.BillStatusSent, "2026-06-27T00:30:00Z", "27.06.2026"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newAuthzFixture(t)
			const bpID, iss, cid = "bp-resend", "https://idp.example", "admin-client"
			payer := f.org("payer", map[string]string{"owner": rbac.RoleOwner})
			mustInsert(t, f.db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD", "defaultConfiguration": true})
			mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": bpID, "organizationId": payer, "status": billing.StatusActive, "currency": "USD"})
			billID := mustInsertID(t, f.db, "bill", pgdoc.M{"billingProfileId": bpID, "status": "OPEN", "invoiceCurrency": "USD",
				"billingCycle": pgdoc.M{"startDate": first.AddDate(0, -1, 0), "endDate": time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)},
				"items":        []any{pgdoc.M{"resourceType": "instance", "currency": "USD", "netAmount": decimalOf(t, "10")}}})
			svc := billing.NewBillSendService(f.billing, pricing.NewRepo(f.db))
			send := func(at time.Time) *pricing.Bill {
				t.Helper()
				if ok, err := svc.SendBillForProfile(ctx, &billing.BillingProfile{ID: bpID, Currency: "USD", Status: billing.StatusActive}, at); err != nil || !ok {
					t.Fatalf("send at %s: ok=%v err=%v", at, ok, err)
				}
				b, err := f.billing.BillByID(ctx, billID)
				if err != nil || b == nil {
					t.Fatalf("bill after the send: %v %v", b, err)
				}
				return b
			}

			b := send(first)
			if b.DueAt == nil || !b.DueAt.Equal(first.AddDate(0, 0, 7)) {
				t.Fatalf("first send: due %v", b.DueAt)
			}
			tc.cover(t, f, b)
			admin := &httpx.RequestContext{Sub: "op-1", Email: "op@example.com", Issuer: iss, Azp: cid}
			w := doAdmin(newAdminRouter(f.db, iss, cid, nil), admin, "PUT", "/admin/bill/"+billID,
				`{"status":"OPEN","invoiceCurrency":"USD","billingProfileId":"`+bpID+`"}`)
			if w.Code != http.StatusOK {
				t.Fatalf("reopen: %d %s", w.Code, w.Body)
			}
			b = send(second)
			if b.Status != tc.status || b.SentAt == nil || !b.SentAt.Equal(second) {
				t.Fatalf("second send: status %s, sent %v", b.Status, b.SentAt)
			}
			if tc.due == "" && b.DueAt != nil {
				t.Errorf("stored due date %v, want none", b.DueAt)
			}

			r := chi.NewRouter()
			org.NewBillingHandler(f.orgSvc, f.orgPolicy, f.billing, nil, nil, nil, nil, nil, "", user.NewRepo(f.db), nil).Routes(r)
			get := func(path string) []byte {
				t.Helper()
				req := httptest.NewRequest(http.MethodGet, path, nil)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "owner"})))
				if w.Code != http.StatusOK {
					t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
				}
				return w.Body.Bytes()
			}
			var detail struct {
				Data map[string]any `json:"data"`
			}
			if err := json.Unmarshal(get("/bill/"+bpID+"/"+billID), &detail); err != nil {
				t.Fatal(err)
			}
			if got, present := detail.Data["dueAt"]; present != (tc.due != "") || present && got != tc.due {
				t.Errorf("the API answers dueAt %v, want %q", got, tc.due)
			}
			text := invoiceFirstPage(t, get("/bill/"+bpID+"/download/"+billID+"/statement"))
			_, due, _ := strings.Cut(string(text), "(Due date)")
			due, _, _ = strings.Cut(due, "(Billing period)")
			if !strings.Contains(due, "("+tc.pdfDue+")") {
				t.Errorf("the PDF's due date is %q, want %q", due, tc.pdfDue)
			}
		})
	}
}

func invoiceFirstPage(t *testing.T, pdf []byte) []byte {
	t.Helper()
	_, stream, _ := bytes.Cut(pdf, []byte("stream\n"))
	page, err := zlib.NewReader(bytes.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	defer page.Close()
	text, err := io.ReadAll(page)
	if err != nil {
		t.Fatal(err)
	}
	return text
}
