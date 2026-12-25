package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutex-solutions/proxcloud/internal/cloud/billingresource"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// The charge reads rules by an exact timeUnit of minute, hour or month: any other value is refused with 400, a case
// variant included.
func TestPricePlanRuleChecksRefuseUnknownTimeUnit(t *testing.T) {
	for _, unit := range []string{"Hour", "day", "HOUR", " hour"} {
		e := validatePricePlanRule(&pricePlanRuleReq{Name: "n", TimeUnit: unit, ResourceType: "instance"})
		if e == nil || e.Status != 400 || e.Msg != "Time unit must be one of minute, hour, month" {
			t.Errorf("timeUnit %q: got %v, want 400 \"Time unit must be one of minute, hour, month\"", unit, e)
		}
	}
}

const pricePlanRuleChecksTypes = "Resource type must be one of instance, instance_traffic, volume, floating_ip, image, " +
	"kubernetes_cluster, database_cluster, bucket, share, server_protection, server_snapshot, sandbox, sandbox_snapshot, function, registry"

// The charge matches a rule's resource type to the resource's ignoring letter case: a type that is no catalog type in
// any letter case (a plural, a name an earlier release used) is refused with 400 naming the types of the catalog.
func TestPricePlanRuleChecksRefuseUnknownResourceType(t *testing.T) {
	for _, typ := range []string{"instances", "k8s", "database", "load_balancer", "INSTANCE_ "} {
		e := validatePricePlanRule(&pricePlanRuleReq{Name: "n", TimeUnit: "hour", ResourceType: typ})
		if e == nil || e.Status != 400 || e.Msg != pricePlanRuleChecksTypes {
			t.Errorf("resourceType %q: got %v, want 400 %q", typ, e, pricePlanRuleChecksTypes)
		}
	}
}

// A rule the charge bills stays writable: a rule stored as "Instance" charges an instance, so "Instance" is accepted
// and stored in the catalog's spelling.
func TestPricePlanRuleChecksAcceptCaseVariantStoredAsCatalogType(t *testing.T) {
	five := decimal.RequireFromString("5")
	rule := pricing.PricePlanRule{ID: "r1", TimeUnit: "hour", ResourceType: "Instance",
		Prices: []pricing.PricePlanRulePrice{{AttributeName: "vcpus", Tiers: []pricing.PriceTier{{Value: &five}}}}}
	res := &pricing.BillingResource{ResourceID: "srv-1", ResourceType: "instance", Values: map[string]any{"vcpus": 2},
		BillingResourceType: pricing.FromAPIResourceType(billingresource.Catalog()[0])}
	results, err := pricing.NewEngine(nil).ApplyPricePlanRules([]pricing.PricePlanRule{rule}, res, "hour")
	if err != nil || pricing.SumNetAmount(results).String() != "10" {
		t.Fatalf("charge of a rule stored as Instance on an instance = %v, %v; want 10", results, err)
	}
	for typ, want := range map[string]string{"Instance": "instance", "KUBERNETES_CLUSTER": "kubernetes_cluster", "Volume": "volume"} {
		req := &pricePlanRuleReq{Name: "n", TimeUnit: "hour", ResourceType: typ}
		if e := validatePricePlanRule(req); e != nil {
			t.Errorf("resourceType %q refused: %d %q", typ, e.Status, e.Msg)
			continue
		}
		if got := req.doc()["resourceType"]; got != want {
			t.Errorf("resourceType %q stored as %v, want %q", typ, got, want)
		}
	}
}

// Every time unit the charge reads and every type of the catalog is accepted.
func TestPricePlanRuleChecksAcceptKnownValues(t *testing.T) {
	for _, unit := range []string{"minute", "hour", "month"} {
		for _, typ := range []string{"instance", "instance_traffic", "volume", "floating_ip", "image", "kubernetes_cluster",
			"database_cluster", "bucket", "share", "server_protection", "server_snapshot", "sandbox", "sandbox_snapshot", "function", "registry"} {
			if e := validatePricePlanRule(&pricePlanRuleReq{Name: "n", TimeUnit: unit, ResourceType: typ}); e != nil {
				t.Errorf("timeUnit %q resourceType %q refused: %v", unit, typ, e)
			}
		}
	}
}

// The rule create and the rule update answer the refusal before any read or write: the handler has no repository, so
// reaching one would panic.
func TestPricePlanRuleChecksCreateAndUpdateStoreNothing(t *testing.T) {
	h := &Handler{}
	ctx := httpx.WithRC(t.Context(), &httpx.RequestContext{SigV4KeyID: "pk-test"})
	call := func(handle http.HandlerFunc, method, body string) (code int, msg string) {
		defer func() {
			if recover() != nil {
				code, msg = 0, "reached the repository"
			}
		}()
		rec := httptest.NewRecorder()
		handle(rec, httptest.NewRequest(method, "/price-plan/rule", strings.NewReader(body)).WithContext(ctx))
		var out struct {
			Errors *httpx.APIError `json:"errors"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out.Errors == nil {
			return rec.Code, ""
		}
		return rec.Code, out.Errors.Message
	}
	for _, c := range []struct {
		name   string
		handle http.HandlerFunc
		method string
		body   string
		want   string
	}{
		{"create Hour", h.pricePlanRuleCreate, http.MethodPost,
			`{"name":"n","timeUnit":"Hour","resourceType":"instance","pricePlanId":"pp-1"}`, "Time unit must be one of minute, hour, month"},
		{"create k8s", h.pricePlanRuleCreate, http.MethodPost,
			`{"name":"n","timeUnit":"hour","resourceType":"k8s","pricePlanId":"pp-1"}`, pricePlanRuleChecksTypes},
		{"update day", h.pricePlanRuleUpdate, http.MethodPut,
			`{"name":"n","timeUnit":"day","resourceType":"instance"}`, "Time unit must be one of minute, hour, month"},
		{"update instances", h.pricePlanRuleUpdate, http.MethodPut,
			`{"name":"n","timeUnit":"hour","resourceType":"instances"}`, pricePlanRuleChecksTypes},
	} {
		if code, msg := call(c.handle, c.method, c.body); code != http.StatusBadRequest || msg != c.want {
			t.Errorf("%s: got %d %q, want 400 %q", c.name, code, msg, c.want)
		}
	}
}
