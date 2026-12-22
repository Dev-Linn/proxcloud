package billing

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// The content stream is rendered uncompressed so the literal cell strings are greppable.
func renderBill(t *testing.T, bill *pricing.Bill, iss IssuerInfo, rates []pricing.TaxRate) (string, string) {
	t.Helper()
	pdfCompress = false
	t.Cleanup(func() { pdfCompress = true })
	bp := &BillingProfile{
		Company: true, CompanyName: "Acme Pte Ltd", FirstName: "Ann", LastName: "Lee", Email: "ann@acme.sg",
		Address: "1 Raffles Place", City: "Singapore", ZipCode: "048616", Country: "SG", VatCode: "M12345678X",
	}
	data, name, err := BillStatementPDF(bill, bp, iss, rates)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("%PDF")) {
		t.Fatalf("not a PDF: %q", data[:8])
	}
	return string(data), name
}

func sgIssuer() IssuerInfo {
	return IssuerInfo{
		BusinessName: "Example Cloud Pte. Ltd.", UEN: "202312345A", GSTRegistrationNumber: "M90312345A", GSTRegistered: true,
		Address: "10 Anson Road", City: "Singapore", ZipCode: "079903", Country: "SG", BaseCurrency: "SGD",
	}
}

func sampleBill(status pricing.BillStatus) *pricing.Bill {
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	sent := time.Date(2026, 9, 1, 0, 5, 0, 0, time.UTC)
	due := sent.Add(72 * time.Hour)
	minus10 := decimal.RequireFromString("-10")
	b := &pricing.Bill{
		ID: "b1", Status: status, InvoiceCurrency: "SGD",
		BillingCycle: &pricing.BillBillingCycle{StartDate: &start, EndDate: &end},
		Items: []pricing.BillItem{
			{Name: "web-1", ResourceType: "instance", NetAmount: decimal.RequireFromString("100"), CreatedAt: &start, UpdatedAt: &end},
			{Name: "gone", ResourceType: "volume", NetAmount: decimal.Zero}, // zero rows are not printed
		},
		Adjustments: []pricing.BillAdjustment{{Amount: &minus10, Description: "Loyalty discount"}, {Amount: &minus10}},
	}
	if status != pricing.BillStatusOpen {
		b.InvoiceNumber, b.SentAt, b.DueAt = "INV-2026-000007", &sent, &due
	}
	return b
}

var gst9 = []pricing.TaxRate{{Name: "GST", Country: "SG", Level: pricing.TaxAudienceAll, RateLevels: []pricing.TaxLevel{{Level: 1, Percentage: 9}}}}

func TestBillStatementPDF_TaxInvoice(t *testing.T) {
	out, name := renderBill(t, sampleBill(pricing.BillStatusSent), sgIssuer(), gst9)
	if name != "INV-2026-000007.pdf" {
		t.Errorf("filename = %q", name)
	}
	// net = 100 - 10 - 10 = 80; GST 9% = 7.20; total 87.20 — the same helpers settlement uses.
	for _, want := range []string{
		"TAX INVOICE", "INV-2026-000007", "01.09.2026", "04.09.2026", "Example Cloud Pte. Ltd.", "UEN: 202312345A",
		"GST Reg. No.: M90312345A", "Bill to", "Acme Pte Ltd", "Tax ID: M12345678X", "Singapore 048616",
		"web-1", "Loyalty discount", "Adjustment", "-10.00 SGD", "GST 9%", "7.20 SGD", "87.20 SGD", "UEN 202312345A",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("PDF missing %q", want)
		}
	}
	if strings.Contains(out, "gone") || strings.Contains(out, "STATEMENT") {
		t.Error("zero item / statement wording must not render on a tax invoice")
	}
}

// With GST registered off the issuer is not registered, so the document is a plain INVOICE with no
// GST registration no. — but a tax rate still bills the customer, so its tax line and the total the
// card is charged are printed (the same as settlement charges).
func TestBillStatementPDF_NotGSTRegistered(t *testing.T) {
	iss := sgIssuer()
	iss.GSTRegistered = false
	out, _ := renderBill(t, sampleBill(pricing.BillStatusPaid), iss, gst9)
	if !strings.Contains(out, "INVOICE") || strings.Contains(out, "TAX INVOICE") {
		t.Error("want plain INVOICE title")
	}
	if strings.Contains(out, "GST Reg. No.") {
		t.Error("a non-registered issuer must print no GST reg. no.")
	}
	// net 80.00 + GST 9% 7.20 = 87.20 — the amount the card is charged.
	for _, want := range []string{"GST 9%", "7.20 SGD", "87.20 SGD"} {
		if !strings.Contains(out, want) {
			t.Errorf("PDF missing %q", want)
		}
	}
}

// The issue's example: one bill of net 100 with one 10% rate: the printed total equals the net plus
// tax that the card collect charges (110.00), and the rate's own name labels the line.
func TestBillStatementPDF_TaxMatchesCharge(t *testing.T) {
	iss := sgIssuer()
	iss.GSTRegistered = false
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	bill := &pricing.Bill{ID: "b1", Status: pricing.BillStatusSent, InvoiceCurrency: "SGD",
		BillingCycle: &pricing.BillBillingCycle{StartDate: &start, EndDate: &end},
		Items:        []pricing.BillItem{{Name: "web-1", ResourceType: "instance", NetAmount: decimal.NewFromInt(100)}}}
	vat10 := []pricing.TaxRate{{Name: "VAT", Country: "SG", Level: pricing.TaxAudienceAll, RateLevels: []pricing.TaxLevel{{Level: 1, Percentage: 10}}}}
	out, _ := renderBill(t, bill, iss, vat10)
	for _, want := range []string{"VAT 10%", "10.00 SGD", "110.00 SGD"} {
		if !strings.Contains(out, want) {
			t.Errorf("PDF missing %q", want)
		}
	}
	if got := pricing.CalculateGrossAmount(decimal.NewFromInt(100), vat10); got.StringFixed(0) != "110" {
		t.Fatalf("settlement gross changed: %s", got)
	}

	// No tax rates: no tax line, total is the net.
	out, _ = renderBill(t, bill, iss, nil)
	if strings.Contains(out, "VAT") || !strings.Contains(out, "100.00 SGD") {
		t.Error("with no rates the invoice must print the net total and no tax line")
	}

	// A compounding rate and two additive rates: the lines sum to the tax on the total.
	compound := []pricing.TaxRate{{Name: "VAT", Level: pricing.TaxAudienceAll, RateLevels: []pricing.TaxLevel{{Level: 1, Percentage: 10}, {Level: 2, Percentage: 5}}}}
	out, _ = renderBill(t, bill, iss, compound)
	if !strings.Contains(out, "VAT 15%") || !strings.Contains(out, "15.50 SGD") || !strings.Contains(out, "115.50 SGD") {
		t.Error("compounding rate: want VAT 15%, 15.50 and 115.50")
	}
	two := []pricing.TaxRate{
		{Name: "VAT", Level: pricing.TaxAudienceAll, RateLevels: []pricing.TaxLevel{{Level: 1, Percentage: 10}}},
		{Name: "Levy", Level: pricing.TaxAudienceAll, RateLevels: []pricing.TaxLevel{{Level: 1, Percentage: 5}}},
	}
	// 100.33: VAT 10.03, Levy 5.02, total 115.38 (gross 115.3795 → 115.38); the lines sum to 15.05.
	frac := decimal.RequireFromString("100.33")
	bill.Items[0].NetAmount = frac
	out, _ = renderBill(t, bill, iss, two)
	for _, want := range []string{"VAT 10%", "10.03 SGD", "Levy 5%", "5.02 SGD", "115.38 SGD"} {
		if !strings.Contains(out, want) {
			t.Errorf("two rates: PDF missing %q", want)
		}
	}
	if got := pricing.CalculateGrossAmount(frac, two); got.StringFixed(2) != "115.38" {
		t.Fatalf("two-rate settlement gross: %s", got)
	}

	// A zero-decimal currency: the total is rounded as the card is charged (whole yen).
	bill.InvoiceCurrency = "JPY"
	bill.Items[0].NetAmount = decimal.NewFromInt(100)
	out, _ = renderBill(t, bill, iss, vat10)
	if !strings.Contains(out, "110.00 JPY") {
		t.Error("JPY: want total 110 JPY")
	}
}

func checkBillCells(t *testing.T, out string, cells ...string) {
	t.Helper()
	for _, cell := range cells {
		var found bool
		_, out, found = strings.Cut(out, "("+cell+")")
		if !found {
			t.Fatalf("missing or out-of-order PDF cell %q", cell)
		}
	}
}

func TestBillStatementPDF_GrossMatchesCollection(t *testing.T) {
	bill := goldenBill(pricing.BillStatusSent, "111.17")
	discount := decimal.RequireFromString("-11.117")
	bill.Adjustments = []pricing.BillAdjustment{{Amount: &discount}}
	// Collection taxes the unpaid net of 100.05. Taxing 100.053 instead gives 109.06.
	collected := pricing.ChargeableAmount(pricing.CalculateGrossAmount(pricing.GetUnpaidAmountBillProductCurrency(bill), gst9), "USD")
	if collected.String() != "109.05" {
		t.Fatalf("collection changed: %s", collected)
	}
	for _, status := range []pricing.BillStatus{pricing.BillStatusOpen, pricing.BillStatusSent, pricing.BillStatusPaid} {
		t.Run(string(status), func(t *testing.T) {
			bill.Status = status
			want, tax := collected.String(), "9.00 USD"
			if status == pricing.BillStatusOpen {
				want, tax = "109.06", "9.01 USD"
			}
			dto, err := ToBillDto(&BillingProfile{Currency: "USD"}, bill, gst9, "USD", pricing.NewExchanger(nil), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if dto.GrossAmount.String() != want || dto.NetAmount.String() != "100.053" {
				t.Errorf("API gross %s, want %s; net %s, want 100.053", dto.GrossAmount, want, dto.NetAmount)
			}
			out, _ := renderBill(t, bill, IssuerInfo{}, gst9)
			checkBillCells(t, out, "GST 9%", tax, "Total", want+" USD")
		})
	}
}

func TestBillStatementPDF_IssuedTaxLinesUseRoundedNet(t *testing.T) {
	bill := goldenBill(pricing.BillStatusSent, "111.17")
	discount := decimal.RequireFromString("-11.115")
	bill.Adjustments = []pricing.BillAdjustment{{Amount: &discount}}
	// The half-cent puts the first tax line on the wrong side of a tie if it uses the raw net.
	rates := []pricing.TaxRate{
		{Name: "VAT", RateLevels: []pricing.TaxLevel{{Level: 1, Percentage: 5}}},
		{Name: "Levy", RateLevels: []pricing.TaxLevel{{Level: 1, Percentage: 4}}},
	}
	out, _ := renderBill(t, bill, IssuerInfo{}, rates)
	checkBillCells(t, out, "VAT 5%", "5.00 USD", "Levy 4%", "4.01 USD", "Total", "109.07 USD")
	out, _ = renderBill(t, bill, IssuerInfo{}, []pricing.TaxRate{{Name: "VAT", RateLevels: []pricing.TaxLevel{{Level: 1, Percentage: 0}}}})
	checkBillCells(t, out, "VAT 0%", "0.00 USD", "Total", "100.06 USD")
}

func TestBillStatementPDF_DifferenceLabelsByStatus(t *testing.T) {
	const usage = "Usage so far minus the rounded items above: this statement only"
	const adjustments = "Total after adjustments minus the rounded lines above"
	const dash = "\x97" // the em dash in cp1252, the encoding of the core font
	for _, tc := range []struct {
		status                       pricing.BillStatus
		usage, adjustments, rounding string
		issued, due                  string
	}{
		{pricing.BillStatusOpen, usage, adjustments, "Rounding", dash, dash},
		{pricing.BillStatusSent, "", adjustments, "Rounding", "01.09.2026", "04.09.2026"},
		{pricing.BillStatusPaid, "", adjustments, "Rounding", "01.09.2026", "04.09.2026"},
	} {
		t.Run(string(tc.status)+"/dates", func(t *testing.T) {
			// The status alone changes, as when an operator sets a sent bill back to OPEN.
			bill := sampleBill(pricing.BillStatusSent)
			bill.Status = tc.status
			out, _ := renderBill(t, bill, sgIssuer(), nil)
			checkBillCells(t, out, "Issue date", tc.issued, "Due date", tc.due, "Billing period")
		})
		t.Run(string(tc.status)+"/usage", func(t *testing.T) {
			bill := sampleBill(tc.status)
			bill.Adjustments = nil
			for range 10 {
				bill.Items = append(bill.Items, pricing.BillItem{Name: "Disk", NetAmount: decimal.RequireFromString("0.0049")})
			}
			if tc.status != pricing.BillStatusOpen {
				pricing.ScaleUpItems(bill)
			}
			out, _ := renderBill(t, bill, sgIssuer(), nil)
			if tc.usage != "" {
				checkBillCells(t, out, tc.usage, "0.05 SGD")
			} else if strings.Contains(out, usage) || strings.Contains(out, "(0.05 SGD)") {
				t.Fatal("issued invoice includes a provisional usage difference")
			}
		})
		t.Run(string(tc.status)+"/adjustments", func(t *testing.T) {
			bill := sampleBill(tc.status)
			discount := decimal.RequireFromString("-1.0045")
			bill.Adjustments = []pricing.BillAdjustment{{Amount: &discount}, {Amount: &discount}, {Amount: &discount}}
			out, _ := renderBill(t, bill, sgIssuer(), gst9)
			checkBillCells(t, out, tc.adjustments, "-0.01 SGD", "GST 9%", "8.73 SGD", "105.72 SGD")
		})
		t.Run(string(tc.status)+"/rounding", func(t *testing.T) {
			bill := sampleBill(tc.status)
			discount := decimal.RequireFromString("-1.004")
			bill.Adjustments = []pricing.BillAdjustment{{Amount: &discount}, {Amount: &discount}}
			out, _ := renderBill(t, bill, sgIssuer(), gst9)
			checkBillCells(t, out, "GST 9%", tc.rounding, "-0.01 SGD", "106.81 SGD")
		})
	}
}

func TestBillStatementPDF_OpenShortSandboxes(t *testing.T) {
	bill := &pricing.Bill{Status: pricing.BillStatusOpen, InvoiceCurrency: "USD", Items: make([]pricing.BillItem, 10000)}
	for i := range bill.Items {
		bill.Items[i] = pricing.BillItem{ProjectID: "one", ResourceType: "sandbox", NetAmount: decimal.RequireFromString("0.0049")}
	}
	out, _ := renderBill(t, bill, IssuerInfo{}, gst9)
	if strings.Contains(out, "(Rounding)") {
		t.Fatal("10,000 short sandboxes should print 49.00 USD of usage and no rounding")
	}
	checkBillCells(t, out, `Sandbox runs below 0.005 each \(10000\)`, "49.00 USD",
		"Subtotal", "49.00 USD", "GST 9%", "4.41 USD", "Total", "53.41 USD")
	if len(bill.Items) != 10000 || bill.Items[0].NetAmount.String() != "0.0049" {
		t.Fatal("rendering changed the open bill")
	}
}

func TestBillStatementPDF_SubCentUsageBoundsRounding(t *testing.T) {
	const label = "Usage so far minus the rounded items above: this statement only"
	// Functions aren't pooled, and sandbox items at or above half a cent round individually.
	for _, tc := range []struct{ kind, amount, difference, subtotal, total, invoice string }{
		{"function", "0.0049", "49.00 USD", "49.00 USD", "53.41 USD", "0.00 USD"},
		{"sandbox", "0.0051", "-49.00 USD", "51.00 USD", "55.59 USD", "109.00 USD"},
	} {
		bill := &pricing.Bill{Status: pricing.BillStatusOpen, InvoiceCurrency: "USD", Items: make([]pricing.BillItem, 10000)}
		for i := range bill.Items {
			bill.Items[i] = pricing.BillItem{ResourceType: tc.kind, NetAmount: decimal.RequireFromString(tc.amount)}
		}
		out, _ := renderBill(t, bill, IssuerInfo{}, gst9)
		if strings.Contains(out, "(Rounding)") {
			t.Fatalf("%s per %s: accumulated usage must not appear as Rounding", tc.amount, tc.kind)
		}
		checkBillCells(t, out, label, tc.difference, "Subtotal", tc.subtotal, "Total", tc.total)

		pricing.ScaleUpItems(bill)
		bill.Status = pricing.BillStatusSent
		out, _ = renderBill(t, bill, IssuerInfo{}, gst9)
		if strings.Contains(out, label) {
			t.Fatal("the provisional usage difference must disappear at issue")
		}
		checkBillCells(t, out, "Total", tc.invoice)
	}
}

func TestBillStatementPDF_SubCentAdjustmentsBoundRounding(t *testing.T) {
	bill := sampleBill(pricing.BillStatusSent)
	discount := decimal.RequireFromString("-0.0049")
	bill.Adjustments = make([]pricing.BillAdjustment, 100)
	for i := range bill.Adjustments {
		bill.Adjustments[i].Amount = &discount
	}
	out, _ := renderBill(t, bill, IssuerInfo{}, gst9)
	checkBillCells(t, out, "Subtotal", "100.00 SGD", "Total after adjustments minus the rounded lines above", "-0.49 SGD",
		"GST 9%", "8.96 SGD", "Total", "108.47 SGD")
	if strings.Contains(out, "(Rounding)") {
		t.Fatal("the discounts add up to exactly 49 cents")
	}
}

func TestBillStatementPDF_RoundingLimit(t *testing.T) {
	// The largest remaining difference is one cent, plus at most half a unit
	// when the currency rounds the charge to whole units.
	bill := &pricing.Bill{Status: pricing.BillStatusOpen, Items: []pricing.BillItem{
		{NetAmount: decimal.RequireFromString("1.494")},
		{NetAmount: decimal.RequireFromString("0.003")},
		{NetAmount: decimal.RequireFromString("0.003")},
	}}
	for currency, limit := range map[string]string{"USD": "0.01", "JPY": "0.51"} {
		bill.InvoiceCurrency = currency
		out, _ := renderBill(t, bill, IssuerInfo{}, nil)
		checkBillCells(t, out, "Rounding", limit+" "+currency)
	}
}

func TestBillStatementPDF_OpenRounding(t *testing.T) {
	bill := &pricing.Bill{Status: pricing.BillStatusOpen, InvoiceCurrency: "USD", Items: []pricing.BillItem{
		{Name: "Server", NetAmount: decimal.RequireFromString("0.012")},
		{Name: "Disk", NetAmount: decimal.RequireFromString("0.004")},
		{Name: "Snapshot", NetAmount: decimal.RequireFromString("0.004")},
	}}
	out, _ := renderBill(t, bill, IssuerInfo{}, nil)
	// The displayed items add up to one cent, but the provisional total is two.
	if strings.Count(out, "(Rounding)") != 1 {
		t.Fatal("want one Rounding line between 0.01 USD of displayed items and the 0.02 USD total")
	}
	checkBillCells(t, out, "Server", "0.01 USD",
		"Subtotal", "0.01 USD", "Rounding", "0.01 USD", "Total", "0.02 USD")
}

func TestBillStatementPDF_NoRoundingWhenLinesAgree(t *testing.T) {
	bill := sampleBill(pricing.BillStatusPaid)
	bill.Adjustments = nil
	out, _ := renderBill(t, bill, sgIssuer(), nil)
	if strings.Contains(out, "Rounding") {
		t.Fatal("unexpected Rounding line for an exact invoice")
	}
}

func TestBillStatementPDF_NegativeItemIsNotRounding(t *testing.T) {
	bill := sampleBill(pricing.BillStatusSent)
	bill.Items[1] = pricing.BillItem{Name: "Correction", NetAmount: decimal.NewFromInt(-2)}
	out, _ := renderBill(t, bill, sgIssuer(), nil)
	if !strings.Contains(out, "Correction") || !strings.Contains(out, "-2.00 SGD") || strings.Contains(out, "Rounding") {
		t.Fatal("the exact -2.00 SGD item must appear under its own name, not as rounding")
	}
}

func TestBillStatementPDF_IssuedRounding(t *testing.T) {
	bill := sampleBill(pricing.BillStatusSent)
	discount := decimal.RequireFromString("-1.004")
	bill.Adjustments = []pricing.BillAdjustment{{Amount: &discount}, {Amount: &discount}}
	out, _ := renderBill(t, bill, sgIssuer(), gst9)
	// 97.992 plus 9% GST rounds to 106.81. The printed discounts and tax give 106.82.
	checkBillCells(t, out, "100.00 SGD", "-1.00 SGD", "-1.00 SGD", "GST 9%", "8.82 SGD",
		"Rounding", "-0.01 SGD", "106.81 SGD")
	if bill.Items[0].NetAmount.String() != "100" || bill.Adjustments[0].Amount.String() != "-1.004" {
		t.Error("rendering changed issued amounts")
	}
}

func TestBillStatementPDF_OpenIsStatement(t *testing.T) {
	out, name := renderBill(t, sampleBill(pricing.BillStatusOpen), sgIssuer(), gst9)
	if name != "Bill-01.08.2026.pdf" {
		t.Errorf("filename = %q", name)
	}
	for _, want := range []string{"STATEMENT", "Provisional", "Invoice no."} {
		if !strings.Contains(out, want) {
			t.Errorf("PDF missing %q", want)
		}
	}
	if strings.Contains(out, "INVOICE") {
		t.Error("an OPEN bill must not be titled an invoice")
	}
}

func TestBillPDFTitle(t *testing.T) {
	cases := []struct {
		status pricing.BillStatus
		gst    bool
		want   string
	}{
		{pricing.BillStatusOpen, true, "STATEMENT"},
		{pricing.BillStatusOpen, false, "STATEMENT"},
		{pricing.BillStatusSent, true, "TAX INVOICE"},
		{pricing.BillStatusPaid, true, "TAX INVOICE"},
		{pricing.BillStatusSent, false, "INVOICE"},
		{pricing.BillStatusPaid, false, "INVOICE"},
	}
	for _, c := range cases {
		if got, _ := billPDFTitle(c.status, c.gst); got != c.want {
			t.Errorf("billPDFTitle(%s,%v)=%q want %q", c.status, c.gst, got, c.want)
		}
	}
}

func TestCollectReceiptPDF(t *testing.T) {
	pdfCompress = false
	t.Cleanup(func() { pdfCompress = true })
	amt := decimal.RequireFromString("87.20")
	now := time.Now().UTC()
	txn := &pricing.CollectTransaction{ID: "txn-1", Currency: "SGD", GrossAmount: &amt, Status: pricing.CollectTransactionStatusSuccess, CreatedAt: &now}
	data, name, err := CollectReceiptPDF(txn, &BillingProfile{FirstName: "Ann", LastName: "Lee", Email: "ann@acme.sg"}, sgIssuer())
	if err != nil || name != "Receipt-txn-1.pdf" {
		t.Fatalf("err=%v name=%q", err, name)
	}
	for _, want := range []string{"RECEIPT", "Example Cloud Pte. Ltd.", "UEN: 202312345A", "txn-1", "87.20 SGD", "Ann Lee"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("receipt missing %q", want)
		}
	}
}
