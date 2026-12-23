//go:build integration

package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// The price preview says "no price" only when it read that there is none. A document it cannot read, or a rule that
// cannot rate the resource, is an error: the customer decides on the answer, and high availability has no way back.
func TestPricePreviewTellsNoPriceFromAFailedRead(t *testing.T) {
	r := newQuotaRig(t, pgdoc.M{"servers": 5})
	ctx := context.Background()
	const single, list = "/pricing/p1/service/k8s", "/pricing/p1/service/k8s/types"
	const cluster = `{"resourceId":"a","resourceType":"kubernetes_cluster","values":{"cp_replicas":3}}`
	set := func(coll, id string, fields pgdoc.M, unset ...string) {
		t.Helper()
		if _, err := r.db.C(coll).SetByID(ctx, id, fields, unset); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(name string, code int, one, many string) {
		t.Helper()
		if got, body := r.call(http.MethodPost, single, cluster); got != code || !strings.Contains(body, one) {
			t.Errorf("%s: %d %s, want %d with %s", name, got, body, code, one)
		}
		if got, body := r.call(http.MethodPost, list, `{"billingResources":[`+cluster+`]}`); got != code || !strings.Contains(body, many) {
			t.Errorf("%s, list: %d %s, want %d with %s", name, got, body, code, many)
		}
	}
	none := func(name string) { t.Helper(); expect(name, http.StatusOK, `"billingCycles":[]`, `"data":[]`) }
	priced := func(name string) {
		t.Helper()
		expect(name, http.StatusOK, `"value":21.6`, `"value":21.6`) // 3 replicas, 0.01 an hour, 720 hours
	}

	none("billing is not set up")
	mustInsert(t, r.db, "billingConfiguration", pgdoc.M{"_id": "bc", "baseCurrency": "USD"})
	none("the profile does not exist")
	mustInsert(t, r.db, "billingProfile", pgdoc.M{"_id": "bp1", "currency": "USD"})
	expect("no plan", http.StatusOK, `"billingCycles":[]`, `"billingCycles":[]`)
	mustInsert(t, r.db, "pricePlan", pgdoc.M{"_id": "pp", "accessMode": "PUBLIC", "enabled": true})
	mustInsert(t, r.db, "pricePlanRule", pgdoc.M{"_id": "rule", "pricePlanId": "pp", "timeUnit": "hour", "resourceType": "kubernetes_cluster",
		"prices": []pgdoc.M{{"attributeName": "cp_replicas", "tiers": []pgdoc.M{{"value": "0.01"}}}}})
	priced("priced")

	for _, tc := range []struct {
		coll, id, field string
		broken, whole   any
	}{
		{"billingConfiguration", "bc", "baseCurrency", 5, "USD"},
		{"billingConfiguration", "bc", "settings", "x", nil},
		{"organization", "o1", "name", 5, "o"},
		{"billingProfile", "bp1", "pricePlanConfig", "x", nil},
		{"pricePlan", "pp", "name", 5, nil},
		{"pricePlanRule", "rule", "name", 5, nil},
	} {
		set(tc.coll, tc.id, pgdoc.M{tc.field: tc.broken})
		expect(tc.coll+"."+tc.field, 500, `"errors"`, `"errors"`)
		if tc.whole == nil {
			set(tc.coll, tc.id, nil, tc.field)
		} else {
			set(tc.coll, tc.id, pgdoc.M{tc.field: tc.whole})
		}
		priced("after " + tc.coll + "." + tc.field)
	}
	// A rule that cannot rate one resource of a list says so on that resource and leaves the others their price.
	const unratable = `{"resourceId":"b","resourceType":"kubernetes_cluster","values":{"cp_replicas":"many"}}`
	if code, body := r.call(http.MethodPost, single, unratable); code != 422 || !strings.Contains(body, `"errors"`) {
		t.Errorf("a resource a rule cannot rate: %d %s, want 422", code, body)
	}
	if code, body := r.call(http.MethodPost, list, `{"billingResources":[`+unratable+`,`+cluster+`]}`); code != 200 ||
		!strings.Contains(body, `"resourceId":"b","billingCycles":[],"error":"The price plan cannot rate this resource`) ||
		!strings.Contains(body, `"value":21.6`) {
		t.Errorf("a list with one resource a rule cannot rate: %d %s, want its error and the other's price", code, body)
	}
	if code, body := r.call(http.MethodPost, "/pricing/not-mine/service/k8s/types", `{"billingResources":[]}`); code != 404 {
		t.Errorf("a project that is not the caller's: %d %s, want 404", code, body)
	}
	// A server named by its id alone is rated by its cached flavor. Unreadable is an error, not the price without vCPUs; a
	// server that is not there still gets the fee.
	mustInsert(t, r.db, "pricePlanRule", pgdoc.M{"_id": "fee", "pricePlanId": "pp", "timeUnit": "hour", "resourceType": "instance",
		"prices": []pgdoc.M{{"attributeName": "existence", "tiers": []pgdoc.M{{"value": "0.01"}}}, {"attributeName": "vcpus", "tiers": []pgdoc.M{{"value": "0.01"}}}}})
	mustInsert(t, r.db, "cloudResource", pgdoc.M{"_id": "srv", "type": "SERVER", "projectId": "p1", "region": "r1",
		"data": pgdoc.M{"server": pgdoc.M{"flavor": pgdoc.M{"vcpus": 2, "ram": 1024, "disk": 10}}}})
	server := func(name, id string, code int, want string) {
		t.Helper()
		one := `{"resourceId":"` + id + `","resourceType":"instance"}`
		for path, req := range map[string]string{single: one, list: `{"billingResources":[` + one + `]}`} {
			if got, body := r.call(http.MethodPost, path, req); got != code || !strings.Contains(body, want) {
				t.Errorf("%s, %s: %d %s, want %d with %s", name, path, got, body, code, want)
			}
		}
	}
	server("a server by its id", "srv", 200, `"value":21.6`) // the fee and 2 vCPUs
	server("a server that is not there", "gone", 200, `"value":7.2`)
	set("cloudResource", "srv", pgdoc.M{"region": 5})
	server("a server that cannot be read", "srv", 500, `"errors"`)
	// A plan the profile names is read by its id, not in the list of the public ones.
	set("billingProfile", "bp1", pgdoc.M{"pricePlanConfig": pgdoc.M{"pricePlanIds": []string{"own"}}})
	mustInsert(t, r.db, "pricePlan", pgdoc.M{"_id": "own", "accessMode": "SCOPED", "enabled": true, "name": 5})
	expect("the profile's own plan", 500, `"errors"`, `"errors"`)
}
