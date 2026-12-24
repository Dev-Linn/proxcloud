//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/payment"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

var billingConfigOperator = &httpx.RequestContext{Sub: "op-1", Email: "op@example.com", Issuer: "test-iss", Azp: "test-cid"}

// With several billing configurations, every setting is the default one's, which the console shows and saves. The base
// currency stays the first one's: the stored amounts are in it.
func TestBillingSettingsAreTheDefaultConfigurations(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"_id": "a-first", "baseCurrency": "USD", "promotionCodesEnabled": true,
		"settings": pgdoc.M{"timeUnitLimits": pgdoc.M{"hour": 720}}, "suspensionConfiguration": pgdoc.M{"enabled": false}})
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"_id": "b-default", "defaultConfiguration": true, "baseCurrency": "EUR", "promotionCodesEnabled": false,
		"settings":                          pgdoc.M{"timeUnitLimits": pgdoc.M{"hour": 744}},
		"suspensionConfiguration":           pgdoc.M{"enabled": true, "type": "BALANCE", "suspendedAt": pgdoc.M{"balance": -100}},
		"provisioningSettings":              pgdoc.M{"promotionals": []any{pgdoc.M{"amount": 20, "daysValidity": 30}}},
		"savingsContractNotificationConfig": pgdoc.M{"reminderDaysBeforeExpiry": []int{7}},
	})
	repo := billing.NewRepo(db)
	if cfg, err := repo.SuspensionConfiguration(ctx); err != nil || cfg == nil || !cfg.Enabled {
		t.Errorf("suspension policy %+v %v, want the default configuration's", cfg, err)
	}
	if limits, err := repo.TimeUnitLimits(ctx); err != nil || limits["hour"] != 744 {
		t.Errorf("time unit limits %v %v, want the default configuration's 744", limits, err)
	}
	if p, err := repo.ProvisioningPromotionals(ctx); err != nil || len(p) != 1 {
		t.Errorf("sign-up credits %v %v, want the default configuration's", p, err)
	}
	if d, err := repo.SavingsContractReminderDays(ctx); err != nil || len(d) != 1 {
		t.Errorf("reminder days %v %v, want the default configuration's", d, err)
	}
	base, promo, found, err := repo.Configuration(ctx)
	if err != nil || !found || promo == nil || *promo {
		t.Errorf("promotion codes %v found=%v %v, want the default configuration's off", promo, found, err)
	}
	if base != "USD" {
		t.Errorf("base currency %q, want the first configuration's USD, which the stored amounts are in", base)
	}

	h := newAdminRouter(db, "test-iss", "test-cid", nil)
	if w := doAdmin(h, billingConfigOperator, http.MethodPut, "/admin/billing/configuration/invoice-gateway", `{"invoiceGatewayId":"gw"}`); w.Code != http.StatusOK {
		t.Fatalf("invoice gateway: %d %s", w.Code, w.Body)
	}
	var first, def pgdoc.M
	_, _ = db.C("billingConfiguration").Get(ctx, "a-first", &first)
	_, _ = db.C("billingConfiguration").Get(ctx, "b-default", &def)
	if first["invoiceGatewayId"] != nil || def["invoiceGatewayId"] != "gw" {
		t.Errorf("invoice gateway saved on first=%v default=%v, want the default configuration", first["invoiceGatewayId"], def["invoiceGatewayId"])
	}
}

// The promotion codes switch reads as the redeem does: only a saved false is off.
func TestPromotionCodesSwitchNeverSavedReadsOn(t *testing.T) {
	for name, c := range map[string]struct {
		doc  pgdoc.M
		want string
	}{
		"never saved": {pgdoc.M{"defaultConfiguration": true}, `"promotionCodesEnabled":true`},
		"off":         {pgdoc.M{"defaultConfiguration": true, "promotionCodesEnabled": false}, `"promotionCodesEnabled":false`},
	} {
		t.Run(name, func(t *testing.T) {
			db := freshPG(t)
			mustInsert(t, db, "billingConfiguration", c.doc)
			w := doAdmin(newAdminRouter(db, "test-iss", "test-cid", nil), billingConfigOperator, http.MethodGet, "/admin/billing/configuration/current", "")
			if !strings.Contains(w.Body.String(), c.want) {
				t.Errorf("%d %s, want %s", w.Code, w.Body, c.want)
			}
		})
	}
}

// A stored rule whose time unit or resource type the charge does not know is not cloned, and a refused clone writes and
// deletes nothing.
func TestPricePlanClonesRefuseARuleThatNeverBills(t *testing.T) {
	ctx := context.Background()
	for name, bad := range map[string]pgdoc.M{
		"time unit":     {"timeUnit": "Hour", "resourceType": "instance"},
		"resource type": {"timeUnit": "hour", "resourceType": "INSTANCES"},
	} {
		t.Run(name, func(t *testing.T) {
			db := freshPG(t)
			mustInsert(t, db, "pricePlan", pgdoc.M{"_id": "src", "name": "Src", "enabled": true})
			mustInsert(t, db, "pricePlan", pgdoc.M{"_id": "dst", "name": "Dst", "enabled": true})
			mustInsert(t, db, "pricePlanRule", pgdoc.M{"_id": "r1", "name": "good", "pricePlanId": "src", "timeUnit": "hour", "resourceType": "Instance"})
			mustInsert(t, db, "pricePlanRule", pgdoc.M{"_id": "r2", "name": "bad", "pricePlanId": "src", "timeUnit": bad["timeUnit"], "resourceType": bad["resourceType"]})
			mustInsert(t, db, "pricePlanRule", pgdoc.M{"_id": "r3", "name": "good", "pricePlanId": "dst", "timeUnit": "hour", "resourceType": "instance"})
			for path, body := range map[string]string{
				"/admin/price-plan/clone":      `{"pricePlans":[{"pricePlanId":"src","includeRules":true}]}`,
				"/admin/price-plan/rule/clone": `{"targetPricePlanId":"dst","rules":[{"ruleId":"r1","overwrite":true},{"ruleId":"r2"}]}`,
			} {
				code, out := pricePlanRuleChecksCall(t, db, http.MethodPost, path, body)
				if code != http.StatusBadRequest || !strings.Contains(out, `\"bad\"`) {
					t.Errorf("%s: %d %s, want 400 naming the rule", path, code, out)
				}
				plans, _ := db.C("pricePlan").Count(ctx, nil)
				rules, _ := db.C("pricePlanRule").Count(ctx, nil)
				if kept, _ := db.C("pricePlanRule").Exists(ctx, pgdoc.M{"_id": "r3"}); plans != 2 || rules != 3 || !kept {
					t.Errorf("%s: %d plans, %d rules, overwritten rule kept=%v after a refusal, want 2, 3, true", path, plans, rules, kept)
				}
			}
			// The good rule clones, with the catalog's spelling of its type.
			if code, out := pricePlanRuleChecksCall(t, db, http.MethodPost, "/admin/price-plan/rule/clone",
				`{"targetPricePlanId":"dst","rules":[{"ruleId":"r1","newName":"copy"}]}`); code != http.StatusOK {
				t.Fatalf("clone of a good rule: %d %s", code, out)
			}
			if ok, _ := db.C("pricePlanRule").Exists(ctx, pgdoc.M{"name": "copy", "resourceType": "instance", "timeUnit": "hour"}); !ok {
				t.Error("the copy does not hold the catalog's resource type")
			}
			// Without its rules the plan clones.
			if code, out := pricePlanRuleChecksCall(t, db, http.MethodPost, "/admin/price-plan/clone",
				`{"pricePlans":[{"pricePlanId":"src","includeRules":false}]}`); code != http.StatusOK {
				t.Fatalf("clone without rules: %d %s", code, out)
			}
		})
	}
}

// Pages of a rule list meet: rows keep their order between requests, also when a row was written in between.
func TestPricePlanRulesPageByLimitAndOffset(t *testing.T) {
	db := freshPG(t)
	mustInsert(t, db, "pricePlan", pgdoc.M{"_id": "p", "name": "P", "enabled": true})
	for _, id := range []string{"r3", "r1", "r5", "r2", "r4"} {
		mustInsert(t, db, "pricePlanRule", pgdoc.M{"_id": id, "name": id, "pricePlanId": "p", "timeUnit": "hour", "resourceType": "instance"})
	}
	var got []string
	for _, offset := range []string{"0", "2", "4"} {
		code, body := pricePlanRuleChecksCall(t, db, http.MethodGet, "/admin/price-plan/p/rule?limit=2&offset="+offset, "")
		var out struct {
			Data   []struct{ ID string }              `json:"data"`
			Paging struct{ Limit, Offset, Total int } `json:"paging"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || code != http.StatusOK || out.Paging.Limit != 2 || out.Paging.Total != 5 {
			t.Fatalf("offset %s: %d %s", offset, code, body)
		}
		for _, r := range out.Data {
			got = append(got, r.ID)
		}
	}
	if want := "r1 r2 r3 r4 r5"; strings.Join(got, " ") != want {
		t.Errorf("pages gave %v, want %s", got, want)
	}
	// The search takes every other parameter as a field to match.
	mustInsert(t, db, "billingProfile", pgdoc.M{"_id": "bp", "email": "a@example.com"})
	w := doAdmin(newAdminRouter(db, "test-iss", "test-cid", nil), billingConfigOperator, http.MethodGet, "/admin/billing-profile/search?email=a@example.com&limit=5&offset=0", "")
	if !strings.Contains(w.Body.String(), `"total":1`) {
		t.Errorf("search with a limit: %d %s, want the profile", w.Code, w.Body)
	}
}

// The missing-card mail carries the limits of the policy that applies to the profile.
func TestMissingCardMailUsesTheProfilesOwnSuspensionPolicy(t *testing.T) {
	ctx := context.Background()
	db := freshPG(t)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD",
		"suspensionConfiguration": pgdoc.M{"enabled": true, "type": "BALANCE", "suspendedAt": pgdoc.M{"balance": -100}}})
	repo := billing.NewRepo(db)
	notes := &captureNotifier{}
	svc := payment.NewCollectService(repo, pricing.NewRepo(db), nil)
	svc.SetNotifier(notes)
	for id, c := range map[string]struct {
		override any // nil = the platform's policy
		want     any
	}{
		"platform": {nil, "-100.00"},
		"own":      {pgdoc.M{"enabled": true, "type": "BALANCE", "suspendedAt": pgdoc.M{"balance": -500}}, "-500.00"},
		"exempt":   {pgdoc.M{"enabled": false}, nil},
	} {
		doc := pgdoc.M{"_id": id, "status": "ACTIVE", "currency": "USD", "email": id + "@example.com"}
		if c.override != nil {
			doc["overwriteSuspension"], doc["suspensionConfiguration"] = true, c.override
		}
		mustInsert(t, db, "billingProfile", doc)
		mustInsert(t, db, "bill", pgdoc.M{"billingProfileId": id, "status": "SENT", "items": []any{pgdoc.M{"netAmount": decimalOf(t, "20")}}})
		bp, err := repo.FindByID(ctx, id)
		if err != nil || bp == nil {
			t.Fatal(err)
		}
		notes.calls = nil
		if _, err := svc.CollectBillingProfile(ctx, bp); err != nil {
			t.Fatal(err)
		}
		if len(notes.calls) != 1 || notes.calls[0].key != "notify_customer_has_no_card" || notes.calls[0].vars["suspendAtBalance"] != c.want {
			t.Errorf("%s: mails %+v, want one with suspendAtBalance %v", id, notes.calls, c.want)
		}
	}
}

func activationFixture(t *testing.T, flow pgdoc.M) (*pgdoc.DB, *billing.Repo, string) {
	t.Helper()
	db := freshPG(t)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD", "defaultConfiguration": true, "autoActivationFlow": flow,
		"provisioningSettings": pgdoc.M{"promotionals": []any{pgdoc.M{"amount": 25, "daysValidity": 30}}}})
	mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "gw1", "thirdParty": "Stripe", "secret": pgdoc.M{"privateKey": "x"}})
	mustInsert(t, db, "billingProfile", pgdoc.M{"_id": "bp", "status": "NEW", "email": "new@example.com"})
	return db, billing.NewRepo(db), "bp"
}

func activationState(t *testing.T, db *pgdoc.DB, repo *billing.Repo, id string) (status string, credits int64) {
	t.Helper()
	bp, err := repo.FindByIDReadOnly(context.Background(), id)
	if err != nil || bp == nil {
		t.Fatalf("profile: %v", err)
	}
	n, err := db.C("promotionalCredit").Count(context.Background(), pgdoc.M{"billingProfileId": id})
	if err != nil {
		t.Fatal(err)
	}
	return bp.Status, n
}

func saveDetails(t *testing.T, repo *billing.Repo, id string) *billing.BillingProfile {
	t.Helper()
	bp, err := repo.FindByIDReadOnly(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := repo.PopulateBillingData(context.Background(), bp, autoActivateInput())
	if err != nil {
		t.Fatalf("save details: %v", err)
	}
	return saved
}

// A profile that must have a card is activated by the card, once, with its sign-up credits.
func TestActivationByCard(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		flow    pgdoc.M
		details bool
		want    string
	}{
		{"required", pgdoc.M{"autoActivationEnabled": true, "paymentMethod": "REQUIRED"}, true, "ACTIVE"},
		{"switch off", pgdoc.M{"autoActivationEnabled": false, "paymentMethod": "REQUIRED"}, true, "NEW"},
		{"no billing details", pgdoc.M{"autoActivationEnabled": true, "paymentMethod": "REQUIRED"}, false, "NEW"},
		{"a deposit is asked for", pgdoc.M{"autoActivationEnabled": true, "paymentMethod": "REQUIRED", "paymentMethodDeposit": "REQUIRED"}, true, "NEW"},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, repo, id := activationFixture(t, c.flow)
			if c.details {
				if saved := saveDetails(t, repo, id); saved.Status != "NEW" || saved.Currency != "USD" {
					t.Fatalf("after the details: status %s currency %q, want NEW and USD", saved.Status, saved.Currency)
				}
			}
			bp, _ := repo.FindByIDReadOnly(ctx, id)
			bp.Currency = "USD"
			svc := payment.NewRegisterCardService(repo, func(*billing.Gateway) payment.Gateway { return &fakeGW{} })
			resp, err := svc.RegisterCard(ctx, bp, payment.RegisterCardRequest{PaymentGatewayID: "gw1"})
			if err != nil {
				t.Fatal(err)
			}
			for range 2 { // a repeated callback mints nothing more
				if _, err := svc.ProcessRegisterCard(ctx, resp.TransactionID); err != nil {
					t.Fatal(err)
				}
			}
			wantCredits := int64(0)
			if c.want == "ACTIVE" {
				wantCredits = 1
			}
			if status, credits := activationState(t, db, repo, id); status != c.want || credits != wantCredits {
				t.Errorf("status %s with %d sign-up credits, want %s with %d", status, credits, c.want, wantCredits)
			}
			if c.want == "ACTIVE" {
				got, _ := repo.FindByIDReadOnly(ctx, id)
				if len(got.ActivationConstraints) != 1 || got.ActivationConstraints[0].Source != billing.SourceCard || got.ActivatedAt == nil {
					t.Errorf("activation record %+v at %v, want one CARD", got.ActivationConstraints, got.ActivatedAt)
				}
			}
			if !c.details { // the card is there already: the details complete it
				if saved := saveDetails(t, repo, id); saved.Status != "ACTIVE" {
					t.Errorf("details after the card: %s, want ACTIVE", saved.Status)
				}
			}
		})
	}
}

// Deposits add up to the minimum; an operator's credit and a refunded deposit do not count.
func TestActivationByDeposit(t *testing.T) {
	ctx := context.Background()
	db, repo, id := activationFixture(t, pgdoc.M{"autoActivationEnabled": true, "paymentMethod": "REQUIRED",
		"paymentMethodDeposit": "REQUIRED", "minimumDepositAmount": 10})
	saveDetails(t, repo, id)
	grant := decimalOf(t, "500")
	mustInsert(t, db, "accountCredit", pgdoc.M{"_id": "grant", "billingProfileId": id, "initialAmount": grant, "amount": grant, "currency": "USD"})
	mustInsert(t, db, "accountCreditTransaction", pgdoc.M{"_id": "refunded", "billingProfileId": id, "status": "REFUNDED"})
	mustInsert(t, db, "accountCredit", pgdoc.M{"_id": "refunded", "billingProfileId": id, "initialAmount": grant, "amount": decimal.Zero, "currency": "USD", "refundedAt": "2026-01-01T00:00:00Z"})

	funds := payment.NewAddFundsService(repo, pricing.NewRepo(db), nil)
	six := decimalOf(t, "6")
	mustInsert(t, db, "accountCreditTransaction", pgdoc.M{"_id": "t1", "status": "PENDING", "billingProfileId": id, "currency": "USD", "amount": six, "grossAmount": six})
	if _, err := funds.ProcessBankTransfer(ctx, "t1", "APPROVED", ""); err != nil {
		t.Fatal(err)
	}
	if status, _ := activationState(t, db, repo, id); status != "NEW" {
		t.Fatalf("after 6 of 10: %s, want NEW", status)
	}
	// The second one is charged to a saved card.
	mustInsert(t, db, "creditCard", pgdoc.M{"_id": "card", "billingProfileId": id, "tokenId": "pm", "paymentGatewayId": "gw1", "tokenExpirationDate": "2099-01-01T00:00:00Z"})
	bp, _ := repo.FindByID(ctx, id)
	collect := payment.NewCollectService(repo, pricing.NewRepo(db), func(*billing.Gateway) payment.Gateway { return &fakeGW{} })
	if _, err := collect.CollectByCard(ctx, bp, payment.CollectRequest{CardID: "card", Amount: &six}); err != nil {
		t.Fatal(err)
	}
	if status, credits := activationState(t, db, repo, id); status != "ACTIVE" || credits != 1 {
		t.Errorf("after 12 of 10: %s with %d sign-up credits, want ACTIVE with 1", status, credits)
	}
}

// Before v0.17.1 a profile that kept waiting after its first save was stored without a currency. It deposits and saves a
// card all the same, and that activates it.
func TestActivationOfAProfileStoredWithoutACurrency(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ name, status, address, want string }{
		{"waiting", "NEW", "1 Main St", "USD"},
		{"no details yet", "NEW", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, repo, id := activationFixture(t, pgdoc.M{"autoActivationEnabled": true, "paymentMethod": "REQUIRED"})
			mustInsert(t, db, "thirdPartyIntegration", pgdoc.M{"_id": "bank", "thirdParty": "BankTransfer"})
			if _, err := db.C("billingProfile").SetByID(ctx, id, pgdoc.M{"address": c.address, "city": "Austin", "country": "US",
				"firstName": "Ann", "lastName": "Lee", "phone": "+14155552671"}, nil); err != nil {
				t.Fatal(err)
			}
			bp, err := repo.FindByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if stored, _ := repo.FindByIDReadOnly(ctx, id); bp.Currency != c.want || stored.Currency != c.want {
				t.Fatalf("currency %q, stored %q, want %q", bp.Currency, stored.Currency, c.want)
			}
			if c.want == "" {
				return
			}
			card := payment.NewRegisterCardService(repo, func(*billing.Gateway) payment.Gateway { return &fakeGW{} })
			if _, err := card.RegisterCard(ctx, bp, payment.RegisterCardRequest{PaymentGatewayID: "gw1"}); err != nil {
				t.Errorf("save a card: %v", err)
			}
			funds, ten := payment.NewAddFundsService(repo, pricing.NewRepo(db), nil), decimalOf(t, "10")
			resp, err := funds.AddFunds(ctx, bp, payment.AddFundsRequest{PaymentGatewayID: "bank", Amount: &ten})
			if err != nil {
				t.Fatalf("deposit: %v", err)
			}
			if _, err := funds.ProcessBankTransfer(ctx, resp.TransactionID, "APPROVED", ""); err != nil {
				t.Fatal(err)
			}
			if status, credits := activationState(t, db, repo, id); status != "ACTIVE" || credits != 1 {
				t.Errorf("after the deposit: %s with %d sign-up credits, want ACTIVE with 1", status, credits)
			}
		})
	}
}

// A settle that died before the activation is completed by the repeated callback.
func TestRepeatedDepositCallbackActivates(t *testing.T) {
	ctx := context.Background()
	db, repo, id := activationFixture(t, pgdoc.M{"autoActivationEnabled": true, "paymentMethod": "REQUIRED"})
	saveDetails(t, repo, id)
	ten := decimalOf(t, "10")
	mustInsert(t, db, "accountCreditTransaction", pgdoc.M{"_id": "t1", "status": "SUCCESS", "billingProfileId": id, "currency": "USD", "amount": ten})
	mustInsert(t, db, "accountCredit", pgdoc.M{"_id": "t1", "billingProfileId": id, "initialAmount": ten, "amount": ten, "currency": "USD"})
	funds := payment.NewAddFundsService(repo, pricing.NewRepo(db), nil)
	for range 2 {
		if _, err := funds.ProcessBankTransfer(ctx, "t1", "APPROVED", ""); err != nil {
			t.Fatal(err)
		}
	}
	if status, credits := activationState(t, db, repo, id); status != "ACTIVE" || credits != 1 {
		t.Errorf("%s with %d sign-up credits, want ACTIVE with 1", status, credits)
	}
}

// A save of the details or of the default card writes only those: what changed on the profile since it was read stays.
func TestBillingDetailsSaveKeepsWhatChangedMeanwhile(t *testing.T) {
	ctx := context.Background()
	for name, save := range map[string]func(*billing.Repo, *billing.BillingProfile) (*billing.BillingProfile, error){
		"details": func(r *billing.Repo, bp *billing.BillingProfile) (*billing.BillingProfile, error) {
			return r.PopulateBillingData(ctx, bp, autoActivateInput())
		},
		"default card": func(r *billing.Repo, bp *billing.BillingProfile) (*billing.BillingProfile, error) {
			return r.SetDefaultCard(ctx, bp, "card")
		},
	} {
		t.Run(name, func(t *testing.T) {
			db, repo, id := activationFixture(t, nil)
			saveDetails(t, repo, id)
			stale, _ := repo.FindByIDReadOnly(ctx, id)
			if _, err := db.C("billingProfile").SetByID(ctx, id, pgdoc.M{"status": "SUSPENDED", "paymentMode": "POSTPAID"}, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := save(repo, stale); err != nil {
				t.Fatal(err)
			}
			if got, _ := repo.FindByIDReadOnly(ctx, id); got.Status != "SUSPENDED" || got.PaymentMode != "POSTPAID" || got.Address == "" {
				t.Errorf("stored status %s, mode %s, address %q, want SUSPENDED, POSTPAID and the address", got.Status, got.PaymentMode, got.Address)
			}
		})
	}
}

// Without the payment-method constraint a card activates nobody, as before.
func TestCardDoesNotActivateWithoutTheConstraint(t *testing.T) {
	ctx := context.Background()
	db, repo, id := activationFixture(t, pgdoc.M{"autoActivationEnabled": true, "paymentMethod": "DISABLED", "billingProfileValidation": "REQUIRED"})
	saveDetails(t, repo, id)
	mustInsert(t, db, "creditCard", pgdoc.M{"billingProfileId": id, "tokenExpirationDate": "2099-01-01T00:00:00Z"})
	repo.ActivateOnPayment(ctx, id, billing.SourceCard)
	if status, _ := activationState(t, db, repo, id); status != "NEW" {
		t.Errorf("status %s, want NEW", status)
	}
}

// The details of a new customer queue one validation; a rejected one comes back with the next save, and the approval
// activates the profile.
func TestActivationByValidation(t *testing.T) {
	db, repo, id := activationFixture(t, pgdoc.M{"billingProfileValidation": "REQUIRED", "paymentMethod": "DISABLED"})
	h := admin.NewHandler(admin.NewRepo(db), nil, user.NewRepo(db), nil, pricing.NewRepo(db), repo, nil, nil, nil, nil, "", "test-iss", "test-cid")
	notes := &captureNotifier{}
	act := billing.NewActivationService(repo, nil, nil)
	act.SetNotifier(notes)
	h.SetActivation(act)
	router := chi.NewRouter()
	h.Routes(router)
	pending := func() []string {
		t.Helper()
		w := doAdmin(router, billingConfigOperator, http.MethodGet, "/admin/billing-profile/validations", "")
		var out struct {
			Data []struct {
				ID             string
				BillingProfile struct{ ID string }
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != http.StatusOK {
			t.Fatalf("queue: %d %s", w.Code, w.Body)
		}
		ids := []string{}
		for _, v := range out.Data {
			if v.BillingProfile.ID != id {
				t.Fatalf("queue entry without its profile: %s", w.Body)
			}
			ids = append(ids, v.ID)
		}
		return ids
	}
	decide := func(validation, status string) {
		t.Helper()
		if w := doAdmin(router, billingConfigOperator, http.MethodPost, "/admin/billing-profile/validations/"+validation+"/status/"+status, ""); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", status, w.Code, w.Body)
		}
	}

	saveDetails(t, repo, id)
	saveDetails(t, repo, id)
	queue := pending()
	if len(queue) != 1 {
		t.Fatalf("queue after two saves: %v, want one entry", queue)
	}
	decide(queue[0], "REJECTED")
	if status, _ := activationState(t, db, repo, id); status != "NEW" || len(pending()) != 0 {
		t.Fatalf("after the rejection: %s, queue %v, want NEW and an empty queue", status, pending())
	}
	saveDetails(t, repo, id)
	if queue = pending(); len(queue) != 1 {
		t.Fatalf("queue after the resubmission: %v, want one entry", queue)
	}
	decide(queue[0], "APPROVED")
	if status, credits := activationState(t, db, repo, id); status != "ACTIVE" || credits != 1 {
		t.Errorf("after the approval: %s with %d sign-up credits, want ACTIVE with 1", status, credits)
	}
	if len(notes.calls) != 1 || notes.calls[0].key != "billing_profile_validated" {
		t.Errorf("mails %+v, want billing_profile_validated", notes.calls)
	}
	saveDetails(t, repo, id)
	if len(pending()) != 0 {
		t.Error("an active profile's save queued a validation")
	}
}
