//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/adminapi"
	"github.com/mutex-solutions/proxcloud/internal/platform/audit"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/billingjob"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/org"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
	"github.com/mutex-solutions/proxcloud/internal/platform/user"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

// bpCreateMover stands in for the organization move the create goes through (project.Handler.MoveOrganizationBilling).
type bpCreateMover func(ctx context.Context, orgID, profileID string, write func(ctx context.Context) error) error

// bpCreateCall sends one request to the Admin API router, with the organization move wired to mover when it is not nil.
func bpCreateCall(t *testing.T, db *pgdoc.DB, mover bpCreateMover, method, path, body string) (int, string) {
	t.Helper()
	h := adminapi.NewHandler(db, org.NewRepo(db), user.NewRepo(db), nil,
		audit.NewService(audit.NewRepo(db), slog.Default()), "", "")
	if mover != nil {
		h.SetOrganizationMove(mover)
	}
	r := chi.NewRouter()
	h.Routes(r)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{SigV4KeyID: "pk-test"}))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// bpCreateCounts answers how many organizations, billing profiles and organization memberships are stored.
func bpCreateCounts(t *testing.T, db *pgdoc.DB) [3]int64 {
	t.Helper()
	var n [3]int64
	for i, col := range []string{"organization", "billingProfile", "organization_members"} {
		c, err := db.C(col).Count(context.Background(), pgdoc.M{})
		if err != nil {
			t.Fatal(err)
		}
		n[i] = c
	}
	return n
}

// bpCreateFixture stores a user and an organization with that user as its owner and no billing profile.
func bpCreateFixture(t *testing.T) *pgdoc.DB {
	t.Helper()
	db := freshPG(t)
	mustInsert(t, db, "users", user.User{Sub: "member-sub"})
	mustInsert(t, db, "organization", pgdoc.M{"_id": "org-1", "name": "Org"})
	mustInsert(t, db, "organization_members", pgdoc.M{"organizationId": "org-1", "sub": "member-sub", "roles": []string{"OWNER"}})
	return db
}

// The first create for a new organization on a database with no tables yet, with the organization move wired as cmd/api
// wires it (project.Handler.MoveOrganizationBilling over billingjob.Service.MoveOrganization) and without the tables
// cmd/api's startup makes (chargeJob.Prepare).
func TestAdminAPIProfileCreateFreshDatabaseWithTheMove(t *testing.T) {
	db := freshPG(t)
	mustInsert(t, db, "users", user.User{Sub: "member-sub"})
	orgRepo, billingRepo, users := org.NewRepo(db), billing.NewRepo(db), user.NewRepo(db)
	es := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("dev-key"))
	driver := billingjob.New(billingjob.Deps{DB: db, Billing: billingRepo, ExternalServices: es, Projects: project.NewRepo(db),
		Orgs: orgRepo, Pricing: pricing.NewRepo(db), Engine: pricing.NewEngine(pricing.SystemClock())})
	ph := project.NewHandler(project.NewService(project.NewRepo(db), orgRepo, billingRepo, users, nil), project.NewPolicy(org.NewPolicy(orgRepo)),
		org.NewService(orgRepo, billingRepo, nil), users, audit.NewService(audit.NewRepo(db), slog.Default()), billingRepo, nil, es, nil, nil, "r1")
	ph.SetOrganizationMover(driver.MoveOrganization)
	code, out := bpCreateCall(t, db, ph.MoveOrganizationBilling, http.MethodPost, "/billing_profiles",
		`{"members":[{"sub":"member-sub"}],"first_name":"New","last_name":"Org","email":"a@example.test","currency":"EUR"}`)
	if code != http.StatusOK {
		t.Errorf("first create on a fresh database: %d %s, want 200", code, out)
	}
}

// bpCreateFailOn makes every statement of kind ("INSERT" or "SELECT") on table fail with the text "probe failure": for
// SELECT, the table is replaced by a view over a function that raises.
func bpCreateFailOn(t *testing.T, db *pgdoc.DB, kind, table string) {
	t.Helper()
	ctx := context.Background()
	qs := []string{`CREATE FUNCTION probe_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'probe failure'; END $$`,
		`CREATE TRIGGER probe BEFORE INSERT ON "` + table + `" FOR EACH ROW EXECUTE FUNCTION probe_fail()`}
	if kind == "SELECT" {
		qs = []string{`DROP TABLE IF EXISTS "` + table + `"`,
			`CREATE FUNCTION probe_rows() RETURNS TABLE(id text, doc jsonb) LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'probe failure'; END $$`,
			`CREATE VIEW "` + table + `" AS SELECT * FROM probe_rows()`}
	} else if err := db.C(table).Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	for _, q := range qs {
		if _, err := db.Pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
}

// A create that fails in the database answers the package's 400 without the database's words (adminapi.failed): a
// failed write, and a failed read of the member.
func TestAdminAPIProfileCreateFailureHidesTheDatabaseText(t *testing.T) {
	for _, tc := range []struct{ kind, table string }{{"INSERT", "billingProfile"}, {"SELECT", "users"}} {
		t.Run(tc.kind+" "+tc.table, func(t *testing.T) {
			db := bpCreateFixture(t)
			bpCreateFailOn(t, db, tc.kind, tc.table)
			code, out := bpCreateCall(t, db, nil, http.MethodPost, "/billing_profiles",
				`{"members":[{"sub":"member-sub"}],"first_name":"A","last_name":"B"}`)
			if code != http.StatusBadRequest || strings.Contains(out, "SQLSTATE") || strings.Contains(out, "probe failure") {
				t.Errorf("create failing in the database: %d %s, want 400 without the database text", code, out)
			}
		})
	}
}

// A refused create leaves no organization, profile or membership behind.
func TestAdminAPIProfileCreateRefusalWritesNothing(t *testing.T) {
	refuseMove := func(context.Context, string, string, func(context.Context) error) error {
		return httpx.NewError(http.StatusConflict, http.StatusConflict, "Project P: a server would go unbilled")
	}
	for _, tc := range []struct {
		name  string
		mover bpCreateMover
		body  string
		want  int
	}{
		{"malformed body", nil, `{"members":`, http.StatusBadRequest},
		{"unknown organization", nil, `{"organization_id":"org-none","members":[{"sub":"member-sub"}],"first_name":"A","last_name":"B"}`, http.StatusNotFound},
		{"no member", nil, `{"members":[],"first_name":"No","last_name":"Member"}`, http.StatusBadRequest},
		{"two members", nil, `{"members":[{"sub":"member-sub"},{"sub":"member-sub"}],"first_name":"Two","last_name":"Members"}`, http.StatusBadRequest},
		{"unknown member sub", nil, `{"members":[{"sub":"nobody"}],"first_name":"Unknown","last_name":"Sub"}`, http.StatusNotFound},
		{"no member, with an organization", nil, `{"organization_id":"org-1","members":[],"first_name":"A","last_name":"B"}`, http.StatusBadRequest},
		{"move refused", refuseMove, `{"organization_id":"org-1","members":[{"sub":"member-sub"}],"first_name":"A","last_name":"B"}`, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := bpCreateFixture(t)
			before := bpCreateCounts(t, db)
			code, out := bpCreateCall(t, db, tc.mover, http.MethodPost, "/billing_profiles", tc.body)
			if code != tc.want {
				t.Fatalf("create: %d %s, want %d", code, out, tc.want)
			}
			if after := bpCreateCounts(t, db); after != before {
				t.Errorf("organizations, profiles, memberships after a refused create = %v, want %v", after, before)
			}
		})
	}
}

// A create that makes an organization and then fails writes nothing: the organization, the profile and the link go
// in one transaction.
func TestAdminAPIProfileCreateFailedLinkWritesNothing(t *testing.T) {
	db := bpCreateFixture(t)
	before := bpCreateCounts(t, db)
	failMove := func(ctx context.Context, _, _ string, write func(context.Context) error) error {
		if err := write(ctx); err != nil {
			return err
		}
		return errors.New("move failed")
	}
	code, out := bpCreateCall(t, db, failMove, http.MethodPost, "/billing_profiles",
		`{"members":[{"sub":"member-sub"}],"first_name":"New","last_name":"Org"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("create: %d %s, want 400", code, out)
	}
	if after := bpCreateCounts(t, db); after != before {
		t.Errorf("organizations, profiles, memberships after a failed create = %v, want %v", after, before)
	}
}

// bpCreateWithCurrency creates a profile for a new organization on a platform whose base currency is USD and answers
// the db, the answered id and currency, and the stored currency.
func bpCreateWithCurrency(t *testing.T, currency string) (db *pgdoc.DB, id, answered, stored string) {
	t.Helper()
	db = bpCreateFixture(t)
	mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
	body := `{"members":[{"sub":"member-sub"}],"first_name":"No","last_name":"Currency","email":"a@example.test"`
	if currency != "" {
		body += `,"currency":"` + currency + `"`
	}
	code, out := bpCreateCall(t, db, nil, http.MethodPost, "/billing_profiles", body+"}")
	if code != http.StatusOK {
		t.Fatalf("create: %d %s", code, out)
	}
	var env struct {
		Data struct {
			ID       string `json:"id"`
			Currency string `json:"currency"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Currency string `json:"currency"`
	}
	if _, err := db.C("billingProfile").Get(context.Background(), env.Data.ID, &doc); err != nil {
		t.Fatal(err)
	}
	return db, env.Data.ID, env.Data.Currency, doc.Currency
}

// A profile created without a currency gets the platform's base currency.
func TestAdminAPIProfileCreateWithoutCurrencyTakesBaseCurrency(t *testing.T) {
	_, _, answered, stored := bpCreateWithCurrency(t, "")
	if answered != "USD" || stored != "USD" {
		t.Errorf("currency answered %q, stored %q, want USD", answered, stored)
	}
}

// A currency sent with the create is stored as sent.
func TestAdminAPIProfileCreateKeepsCurrencySent(t *testing.T) {
	_, _, answered, stored := bpCreateWithCurrency(t, "EUR")
	if answered != "EUR" || stored != "EUR" {
		t.Errorf("currency answered %q, stored %q, want EUR", answered, stored)
	}
}

// A profile created without a currency takes a credit in the base currency at once, before it is activated.
func TestAdminAPIProfileCreateWithoutCurrencyTakesACredit(t *testing.T) {
	db, id, _, _ := bpCreateWithCurrency(t, "")
	code, out := bpCreateCall(t, db, nil, http.MethodPost, "/account_credits", `{"billing_profile_id":"`+id+`","amount":10}`)
	if code != http.StatusOK {
		t.Errorf("credit of 10 to that profile: %d %s, want 200", code, out)
	}
}

// A currency of spaces is no currency (billing.Repo.getCurrency trims it): the profile gets the base currency and takes
// a credit in it.
func TestAdminAPIProfileCreateBlankCurrencyTakesBaseCurrency(t *testing.T) {
	db, id, _, stored := bpCreateWithCurrency(t, "  ")
	if stored != "USD" {
		t.Errorf("stored currency %q, want USD", stored)
	}
	code, out := bpCreateCall(t, db, nil, http.MethodPost, "/account_credits", `{"billing_profile_id":"`+id+`","amount":10}`)
	if code != http.StatusOK {
		t.Errorf("credit of 10: %d %s, want 200", code, out)
	}
}

// A currency code is folded to upper case; an unknown code is refused and nothing is stored; a PUT follows the same rule.
func TestAdminAPIProfileCurrencyIsKnownAndFolded(t *testing.T) {
	for _, c := range []struct {
		currency string
		code     int
		stored   string
	}{
		{"usd", http.StatusOK, "USD"},
		{"eur", http.StatusOK, "EUR"},
		{"XYZ", http.StatusBadRequest, ""},
		{"US", http.StatusBadRequest, ""},
	} {
		t.Run(c.currency, func(t *testing.T) {
			db := bpCreateFixture(t)
			mustInsert(t, db, "billingConfiguration", pgdoc.M{"baseCurrency": "USD"})
			before := bpCreateCounts(t, db)
			code, out := bpCreateCall(t, db, nil, http.MethodPost, "/billing_profiles",
				`{"members":[{"sub":"member-sub"}],"first_name":"No","last_name":"Currency","currency":"`+c.currency+`"}`)
			if code != c.code {
				t.Fatalf("create with currency %s: %d %s, want %d", c.currency, code, out, c.code)
			}
			if c.code != http.StatusOK {
				if !strings.Contains(out, "currency is not a known currency code") {
					t.Errorf("refusal answer: %s", out)
				}
				if after := bpCreateCounts(t, db); after != before {
					t.Errorf("a refused create stored %v, want %v", after, before)
				}
				return
			}
			if !strings.Contains(out, `"currency":"`+c.stored+`"`) {
				t.Errorf("create answer %s, want currency %s", out, c.stored)
			}
		})
	}
	// A PUT refuses an unknown code and keeps the stored one; a lower-case code is folded.
	db := freshPG(t)
	mustInsert(t, db, "users", user.User{Sub: "member-sub"})
	mustInsert(t, db, "billingProfile", pgdoc.M{"_id": "bp-1", "sub": "member-sub", "currency": "USD", "email": "a@example.test"})
	const body = `{"members":[{"sub":"member-sub"}],"email":"a@example.test"`
	if code, out := adminAPICall(t, db, http.MethodPut, "/billing_profiles/bp-1", body+`,"currency":"XYZ"}`); code != http.StatusBadRequest ||
		!strings.Contains(out, "currency is not a known currency code") {
		t.Errorf("PUT with unknown currency: %d %s, want 400", code, out)
	}
	if code, out := adminAPICall(t, db, http.MethodPut, "/billing_profiles/bp-1", body+`,"currency":"eur"}`); code != http.StatusOK ||
		!strings.Contains(out, `"currency":"EUR"`) {
		t.Errorf("PUT with lower-case currency: %d %s, want 200 and EUR", code, out)
	}
}
