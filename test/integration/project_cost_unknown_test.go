//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/payment"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/rbac"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// costInfo reads a project's cost-info as sub: the data object, field by field as sent.
func (f *authzFixture) costInfo(t *testing.T, sub, projectID string) map[string]json.RawMessage {
	t.Helper()
	status, body := f.do(sub, http.MethodGet, "/project/"+projectID+"/cost-info", "")
	var reply struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &reply); status != http.StatusOK || err != nil || reply.Data == nil {
		t.Fatalf("GET cost-info: %d %s (%v)", status, body, err)
	}
	return reply.Data
}

// payingProject makes an enabled project whose own billing profile is bpID.
func (f *authzFixture) payingProject(t *testing.T, orgID, bpID, member string) string {
	t.Helper()
	p, err := f.projects.Insert(context.Background(), &project.Project{
		Name: "costs of " + bpID, Status: project.StatusEnabled, OrganizationID: orgID, BillingProfileID: bpID,
		Memberships: []project.Membership{{Sub: member, Role: project.RoleMember}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return p.ID
}

var (
	billFields     = []string{"projects", "billingProfileCostInfo", "currentMonthCosts", "lastMonthCosts", "proratedMonthEndCosts", "forecastedMonthEndCosts", "forecastApproximate", "forecastApproximateReasons", "forecastUnratedTypes"}
	costInfoFields = append([]string{"currency", "balance", "accountCredit", "promotionalCredits", "dueAmount", "payableAmount", "payableCurrency"}, billFields...)
)

// storedBills is the stored bills as JSON.
func storedBills(t *testing.T, f *authzFixture, ids []string) string {
	t.Helper()
	var out strings.Builder
	for _, id := range ids {
		var doc pgdoc.M
		if found, err := f.db.C("bill").Get(context.Background(), id, &doc); err != nil || !found {
			t.Fatalf("bill %s: found = %v, err = %v", id, found, err)
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(raw)
	}
	return out.String()
}

// A figure the caller may not read, or that could not be read, is left out of the project cost response. One that was
// read and is zero is 0 (#1134).
func TestProjectCostLeavesOutWhatWasNotRead(t *testing.T) {
	f := newAuthzFixture(t)
	ctx := context.Background()
	orgID := f.org("Example", map[string]string{"owner": rbac.RoleOwner})
	if _, err := f.orgs.InsertRole(ctx, &org.Role{
		OrganizationID: orgID, Name: "READER", Permissions: []string{rbac.ProjectCloudResourceRead},
	}); err != nil {
		t.Fatal(err)
	}
	f.person("reader")
	if _, err := f.orgs.AddMember(ctx, orgID, "reader", "READER"); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, f.db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	for _, bp := range []string{"clear", "owes", "bad-bills", "bad-credit", "bad-promo"} {
		mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": bp, "currency": "USD"})
	}
	month := time.Now().UTC()
	mustInsert(t, f.db, "bill", pgdoc.M{"billingProfileId": "owes", "status": "OPEN",
		"billingCycle": pgdoc.M{"startDate": time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)},
		"items":        []pgdoc.M{{"netAmount": 50, "resourceType": "instance", "resourceId": "srv", "projectId": "another"}}})
	mustInsert(t, f.db, "bill", pgdoc.M{"billingProfileId": "bad-bills", "status": "SENT", "items": "not a list"})
	mustInsert(t, f.db, "accountCredit", pgdoc.M{"billingProfileId": "bad-credit", "amount": pgdoc.M{"not": "a number"}})
	mustInsert(t, f.db, "promotionalCredit", pgdoc.M{"billingProfileId": "bad-promo", "expirationDate": month.AddDate(1, 0, 0), "remainingAmount": pgdoc.M{"not": "a number"}})

	without := func(drop ...string) []string {
		return slices.DeleteFunc(slices.Clone(costInfoFields), func(k string) bool { return slices.Contains(drop, k) })
	}
	for _, tc := range []struct {
		name, sub, profile string
		want               []string // the fields sent
		log                string
	}{
		{name: "everything read, nothing owed", sub: "owner", profile: "clear", want: costInfoFields},
		{name: "everything read, another project's usage", sub: "owner", profile: "owes", want: costInfoFields},
		{name: "no billing permission", sub: "reader", profile: "owes", want: []string{"currency"}},
		{name: "bills unreadable", sub: "owner", profile: "bad-bills",
			want: []string{"currency", "accountCredit", "promotionalCredits"}, log: "read bills"},
		{name: "account credit unreadable", sub: "owner", profile: "bad-credit", want: without("accountCredit", "balance"), log: "read account credit"},
		{name: "promotional credit unreadable", sub: "owner", profile: "bad-promo", want: without("promotionalCredits", "balance"), log: "read promotional credit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			pid := f.payingProject(t, orgID, tc.profile, tc.sub)

			data := f.costInfo(t, tc.sub, pid)
			got, want := slices.Sorted(maps.Keys(data)), slices.Sorted(slices.Values(tc.want))
			if !slices.Equal(got, want) {
				t.Fatalf("fields sent:\n got %v\nwant %v", got, want)
			}
			if !strings.Contains(logs.String(), tc.log) || (tc.log == "" && strings.Contains(logs.String(), "project cost")) {
				t.Errorf("log: want %q in %s", tc.log, &logs)
			}
			if _, read := data["projects"]; !read {
				return
			}
			// Read, and nothing billed to this project: every one of its figures is a real zero, its breakdowns are empty.
			for _, k := range []string{"currentMonthCosts", "lastMonthCosts", "forecastedMonthEndCosts", "proratedMonthEndCosts", "payableAmount"} {
				if string(data[k]) != "0" {
					t.Errorf("%s = %s, want 0", k, data[k])
				}
			}
			var projects map[string]map[string]json.RawMessage
			if err := json.Unmarshal(data["projects"], &projects); err != nil || projects[pid] == nil {
				t.Fatalf("projects = %s (%v)", data["projects"], err)
			}
			if own := projects[pid]; string(own["currentMonthCosts"]) != "0" || string(own["currentMonthCostsByType"]) != "{}" || string(own["topResourcePrices"]) != "[]" {
				t.Errorf("this project's costs = %s, want zeros", data["projects"])
			}
		})
	}
}

// The billing profile summary leaves out a figure it could not read, as the project cost overview does (#1169).
func TestBillingSummaryLeavesOutWhatWasNotRead(t *testing.T) {
	f := newAuthzFixture(t)
	orgID := f.org("Example", map[string]string{"owner": rbac.RoleOwner})
	mustInsert(t, f.db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	for _, bp := range []string{"clear", "bad-bills", "bad-credit", "bad-promo"} {
		mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": bp, "currency": "USD"})
	}
	mustInsert(t, f.db, "bill", pgdoc.M{"billingProfileId": "bad-bills", "status": "SENT", "items": "not a list"})
	mustInsert(t, f.db, "accountCredit", pgdoc.M{"billingProfileId": "bad-credit", "amount": pgdoc.M{"not": "a number"}})
	mustInsert(t, f.db, "promotionalCredit", pgdoc.M{"billingProfileId": "bad-promo", "expirationDate": time.Now().UTC().AddDate(1, 0, 0), "remainingAmount": pgdoc.M{"not": "a number"}})

	figures := []string{"balance", "accountCredit", "promotionalCredit", "currentMonthUsage"}
	for profile, missing := range map[string][]string{
		"clear":      nil,
		"bad-bills":  {"balance", "currentMonthUsage"},
		"bad-credit": {"balance", "accountCredit"},
		"bad-promo":  {"balance", "promotionalCredit"},
	} {
		t.Run(profile, func(t *testing.T) {
			status, body := f.do("owner", http.MethodGet, "/project/"+f.payingProject(t, orgID, profile, "owner")+"/billing", "")
			var reply struct {
				Data map[string]json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal([]byte(body), &reply); status != http.StatusOK || err != nil {
				t.Fatalf("GET billing: %d %s (%v)", status, body, err)
			}
			for _, k := range figures {
				want := "0" // read, and nothing there
				if slices.Contains(missing, k) {
					want = ""
				}
				if got := string(reply.Data[k]); got != want {
					t.Errorf("%s = %q, want %q (empty means left out)", k, got, want)
				}
			}
		})
	}
}

// payableAmount is what is left to pay, with tax, on the issued bills of the paying profile: the sum of the unpaid
// amounts the bill pages show for them, and what the card is charged for them (#1131). The net due amount keeps open
// bills and leaves the tax out, so that balance = credits - due.
func TestProjectCostPayableIsWhatTheBillsShowAndCollectionTakes(t *testing.T) {
	ctx := context.Background()
	type M = pgdoc.M
	bill := func(status string, nets ...string) M {
		items := []any{}
		for _, n := range nets {
			items = append(items, M{"resourceType": "instance", "resourceId": "srv", "netAmount": n})
		}
		return M{"status": status, "items": items}
	}
	with := func(b M, key string, v any) M { b[key] = v; return b }
	level := func(l, pct int) M { return M{"level": l, "percentage": pct} }
	rate := func(name string, levels ...any) M { return M{"name": name, "level": "ALL", "rateLevels": levels} }

	for _, tc := range []struct {
		name, currency string
		rates          []M
		bills          []M
		payable, due   string
	}{
		{name: "tax, issued bills only", currency: "USD", rates: []M{rate("VAT", level(1, 10))},
			bills: []M{bill("SENT", "512"), bill("OPEN", "42.5"), bill("PAID", "806.86")}, payable: "563.2", due: "554.5"},
		// Taxed and rounded bill by bill (0.05, 0.05, 36.34), the net first (33.335 is 33.34). One sum of them is 36.45.
		{name: "each bill is rounded as it is charged", currency: "USD", rates: []M{rate("GST", level(1, 9))},
			bills: []M{bill("SENT", "0.05"), bill("SENT", "0.05"), bill("SENT", "33.335")}, payable: "36.44", due: "33.44"},
		{name: "two rates, one of two levels", currency: "USD", rates: []M{rate("GST", level(1, 5), level(2, 10)), rate("City", level(1, 2))},
			bills: []M{bill("SENT", "99.99")}, payable: "117.49", due: "99.99"},
		{name: "partly paid, by credit, promotion and card", currency: "USD", rates: []M{rate("VAT", level(1, 10))},
			bills: []M{with(with(with(with(bill("SENT", "100"), "appliedAccountCredits", []any{M{"amount": "10"}}),
				"appliedPromotionalCredits", []any{M{"amount": "5.55"}}), "collectedAmounts", []any{M{"amount": "20"}}),
				"adjustments", []any{M{"amount": "-4.45", "type": "SAVINGS_CONTRACT"}})}, payable: "66", due: "60"},
		{name: "whole-unit currency", currency: "JPY", rates: []M{rate("CT", level(1, 10))},
			bills: []M{bill("SENT", "1234"), bill("SENT", "1233")}, payable: "2713", due: "2467"},
		{name: "a bill paid past its total takes nothing off the others", currency: "USD",
			bills: []M{bill("SENT", "20"), with(bill("SENT", "5"), "collectedAmounts", []any{M{"amount": "8"}})}, payable: "20", due: "17"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthzFixture(t)
			orgID := f.org("Example", map[string]string{"owner": rbac.RoleOwner})
			mustInsert(t, f.db, "billingConfiguration", M{"baseCurrency": tc.currency})
			mustInsert(t, f.db, "thirdPartyIntegration", M{"_id": "gw", "name": "Card", "thirdParty": "Airwallex", "config": M{"clientId": "c"}, "secret": M{"apiKey": "k"}})
			for _, r := range tc.rates {
				mustInsert(t, f.db, "taxRate", r)
			}
			// Another profile of the same organization: none of its debt may show.
			for _, bp := range []string{"payer", "stranger"} {
				mustInsert(t, f.db, "billingProfile", M{"_id": bp, "organizationId": orgID, "status": billing.StatusActive, "currency": tc.currency})
			}
			mustInsert(t, f.db, "bill", with(bill("SENT", "7777"), "billingProfileId", "stranger"))
			mustInsert(t, f.db, "creditCard", M{"_id": "card", "billingProfileId": "payer", "tokenId": "tok", "paymentGatewayId": "gw", "tokenExpirationDate": time.Now().UTC().AddDate(1, 0, 0)})
			ids := []string{}
			for _, b := range tc.bills {
				b["billingProfileId"], b["invoiceCurrency"] = "payer", tc.currency
				ids = append(ids, mustInsertID(t, f.db, "bill", b))
			}
			stored := storedBills(t, f, ids)

			pid := f.payingProject(t, orgID, "payer", "owner")
			data := f.costInfo(t, "owner", pid)
			for k, want := range map[string]string{
				"payableAmount": tc.payable, "payableCurrency": `"` + tc.currency + `"`, "currency": `"` + tc.currency + `"`,
				"dueAmount": tc.due, "balance": "-" + tc.due,
			} {
				if got := string(data[k]); got != want {
					t.Errorf("%s = %s, want %s", k, got, want)
				}
			}
			if after := storedBills(t, f, ids); after != stored {
				t.Errorf("the read changed a stored bill:\n%s\n%s", stored, after)
			}

			// The bill pages, over HTTP.
			r := chi.NewRouter()
			org.NewBillingHandler(f.orgSvc, f.orgPolicy, f.billing, pricing.NewRepo(f.db), nil, nil, nil, nil, "", user.NewRepo(f.db), nil).Routes(r)
			req := httptest.NewRequest(http.MethodGet, "/bill/payer", nil)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "owner"})))
			var list struct {
				Data []struct {
					ID     string          `json:"id"`
					Unpaid decimal.Decimal `json:"unpaidGrossAmount"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &list); w.Code != http.StatusOK || err != nil || len(list.Data) != len(ids) {
				t.Fatalf("bill list: %d %s (%v)", w.Code, w.Body, err)
			}
			shown := decimal.Zero
			for _, b := range list.Data {
				if b.Unpaid.IsPositive() {
					shown = shown.Add(b.Unpaid)
				}
			}
			// The charge, bill by bill.
			profile, err := f.billing.FindByID(ctx, "payer")
			if err != nil {
				t.Fatal(err)
			}
			collect := payment.NewCollectService(f.billing, pricing.NewRepo(f.db), func(*billing.Gateway) payment.Gateway { return &fakeGW{} })
			charged := decimal.Zero
			for i, b := range tc.bills {
				if b["status"] != "SENT" {
					continue
				}
				txn, err := collect.CollectBill(ctx, profile, ids[i], payment.CollectBillRequest{})
				if err != nil {
					if strings.Contains(err.Error(), "no unpaid amount") {
						continue
					}
					t.Fatal(err)
				}
				charged = charged.Add(*txn.GrossAmount)
			}
			if want := decimal.RequireFromString(tc.payable); !shown.Equal(want) || !charged.Equal(want) {
				t.Errorf("the bill pages show %s, the card is charged %s, want both %s", shown, charged, want)
			}
			if got := string(f.costInfo(t, "owner", pid)["payableAmount"]); got != "0" {
				t.Errorf("payableAmount after the charge = %s, want 0", got)
			}
		})
	}
}

// The net figures are in the base currency and the payable one is in the profile's. Without a rate between the two the
// payable amount is left out, and its currency says why; an unreadable tax rate leaves out that amount alone.
func TestProjectCostNamesTheCurrencyOfEachFigure(t *testing.T) {
	f := newAuthzFixture(t)
	orgID := f.org("Example", map[string]string{"owner": rbac.RoleOwner})
	mustInsert(t, f.db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	for id, currency := range map[string]string{"dollars": "USD", "euros": "EUR", "euros-clear": "EUR", "blank": ""} {
		mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": id, "currency": currency})
		if id != "euros-clear" {
			mustInsert(t, f.db, "bill", pgdoc.M{"billingProfileId": id, "status": "SENT", "items": []pgdoc.M{{"netAmount": 50}}})
		}
	}
	check := func(name, profile string, want map[string]string) {
		t.Run(name, func(t *testing.T) {
			data := f.costInfo(t, "owner", f.payingProject(t, orgID, profile, "owner"))
			for k, v := range want {
				if got := string(data[k]); got != v {
					t.Errorf("%s = %q, want %q (empty means left out)", k, got, v)
				}
			}
		})
	}
	check("no rate", "euros", map[string]string{"currency": `"USD"`, "dueAmount": "50", "payableAmount": "", "payableCurrency": `"EUR"`})
	check("nothing to pay needs no rate", "euros-clear", map[string]string{"currency": `"USD"`, "dueAmount": "0", "payableAmount": "0", "payableCurrency": `"EUR"`})
	check("a profile without a currency", "blank", map[string]string{"payableAmount": "50", "payableCurrency": `"USD"`})
	mustInsert(t, f.db, "taxRate", pgdoc.M{"name": "VAT", "level": "ALL", "rateLevels": "not a list"})
	check("tax rates unreadable", "dollars", map[string]string{"dueAmount": "50", "payableAmount": ""})
}
