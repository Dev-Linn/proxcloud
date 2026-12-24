//go:build integration

package integration

import (
	"context"
	"log/slog"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/mcp"
	"github.com/mutex-solutions/proxcloud/internal/platform/project"
)

// TestDisabledProjectRefusalClaimsNoDebt: what a DISABLED project refuses, over REST and MCP, is answered with one sentence
// that is true whatever holds it on the billing side, or nothing any more. It said "suspended for an unpaid balance" to a new
// customer who owed nothing. An operator's disable keeps its own sentence.
func TestDisabledProjectRefusalClaimsNoDebt(t *testing.T) {
	f := newSuspendedFixture(t)
	ctx := context.Background()
	mustInsert(t, f.db, "organization", pgdoc.M{"_id": "o-nobp", "name": "no profile"})
	mustInsert(t, f.db, "organization_members", pgdoc.M{"organizationId": "o-nobp", "sub": suspendedSub, "roles": []string{"OWNER"}})
	mustInsert(t, f.db, "billingProfile", pgdoc.M{"_id": "bp-skip", "organizationId": "o1", "status": billing.StatusSkip})

	router := chi.NewRouter()
	router.Route("/api/v1", f.h.Routes)
	agent := mcp.New(slog.Default(), nil, "https://id.example.test/realms/clients", "https://id.example.test/realms/master", "https://api.example.test")
	agent.SetRoot(router)
	agent.Routes(router)

	const (
		held     = `{"errors":{"code":409,"message":"This project is suspended or not active: nothing can be created or started until it is active. Open or reload the project in the console and check Billing for missing billing details, a missing payment method, unpaid bills or a low balance, or contact your platform operator. You can still read, stop and delete its resources."}}` + "\n"
		operator = `{"errors":{"code":409,"message":"This project was suspended by your platform operator: nothing can be created or started until they enable it again. Contact your operator. You can still read, stop and delete its resources."}}` + "\n"
	)
	check := func(t *testing.T, doc pgdoc.M, want string) {
		t.Helper()
		doc["status"] = project.StatusDisabled
		_, neverOpened := doc["services"] // no service yet, so no resource to act on either
		f.seed(t, doc)
		mustInsert(t, f.db, "cloudResource", pgdoc.M{"_id": "v1", "projectId": "p1", "serviceId": "dns", "externalId": "v1", "type": cloud.TypeVolume})
		for _, c := range []struct{ name, path, body string }{
			{"create", "/project/p1/cloud", `{"type":"VOLUME","data":{"sizeGiB":1}}`},
			{"action", "/project/p1/cloud/v1/action", `{"action":"ATTACH"}`},
			{"upload", "/project/p1/cloud/v1/upload-bucket-file?objectName=x", "x"},
			{"new S3 key", "/project/p1/s3-keys", `{"name":"k"}`},
			{"rotate S3 credentials", "/project/p1/s3-credentials/rotate", ""},
			{"rotate S3 key", "/project/p1/s3-keys/k1/rotate", ""},
		} {
			if neverOpened && c.name == "action" {
				continue
			}
			if code, body := f.do(http.MethodPost, c.path, c.body); code != http.StatusConflict || body != want {
				t.Errorf("%s: %d %s, want 409 %s", c.name, code, body, want)
			}
		}
		for tool, args := range map[string]map[string]any{
			"create_volume": {"id": "p1", "data": map[string]any{"sizeGiB": 1}},
			"attach_volume": {"id": "p1", "resourceId": "v1"},
		} {
			if neverOpened && tool == "attach_volume" {
				continue
			}
			if text := callBucketMCP(t, router, suspendedSub, tool, args, true); text+"\n" != "HTTP 409: "+want {
				t.Errorf("MCP %s: %s, want HTTP 409: %s", tool, text, want)
			}
		}
		if got := f.stored(t).Status; got != project.StatusDisabled {
			t.Errorf("a refusal left the project %s", got)
		}
	}
	for _, c := range []struct {
		name string
		doc  pgdoc.M
		want string
	}{
		{"new customer: the organization's profile NEW", pgdoc.M{"organizationId": "o2"}, held},
		{"its own profile NEW", pgdoc.M{"billingProfileId": "bp-new-o1"}, held},
		{"no paying profile", pgdoc.M{"organizationId": "o-nobp"}, held},
		{"profile SKIP", pgdoc.M{"billingProfileId": "bp-skip"}, held},
		{"nothing holds it: made by the admin API, never opened", pgdoc.M{"services": []any{}}, held},
		{"nothing holds it: moved to an ACTIVE profile", pgdoc.M{"billingProfileId": "bp-active"}, held},
		{"nothing holds it: activation not finished", pgdoc.M{}, held},
		{"unpaid balance: profile SUSPENDED", pgdoc.M{"organizationId": "o3"}, held},
		{"operator, profile ACTIVE", pgdoc.M{"disabledByOperator": true}, operator},
		{"operator, profile NEW", pgdoc.M{"organizationId": "o2", "disabledByOperator": true}, operator},
	} {
		t.Run(c.name, func(t *testing.T) { check(t, c.doc, c.want) })
	}

	// The operator asks for a payment method (REQUIRED) and the customer has none: complete billing details leave the profile
	// NEW, and he owes nothing either.
	t.Run("a payment method REQUIRED and missing", func(t *testing.T) {
		if _, err := f.db.C("billingConfiguration").SetByID(ctx, "default", pgdoc.M{"autoActivationFlow": pgdoc.M{
			"autoActivationEnabled": true, "kyc": billing.ConstraintDisabled, "paymentMethod": billing.ConstraintRequired,
			"billingProfileValidation": billing.ConstraintDisabled}}, nil); err != nil {
			t.Fatal(err)
		}
		bills := billing.NewRepo(f.db)
		bp, err := bills.FindByID(ctx, "bp-new")
		if err != nil || bp == nil {
			t.Fatal(bp, err)
		}
		if err := billing.NewActivationService(bills, nil, nil).Activate(ctx, bp, billing.SourceFillingBillingDetails); err != nil || bp.Status != billing.StatusNew {
			t.Fatalf("%s %v, want the profile still NEW", bp.Status, err)
		}
		check(t, pgdoc.M{"organizationId": "o2"}, held)
	})

	t.Run("billing not configured", func(t *testing.T) {
		if _, err := f.db.C("billingConfiguration").DeleteMany(ctx, pgdoc.M{}); err != nil {
			t.Fatal(err)
		}
		check(t, pgdoc.M{"organizationId": "o2"}, held)
	})
}
