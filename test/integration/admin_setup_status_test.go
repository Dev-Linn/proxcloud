//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mutex-solutions/proxcloud/deploy/seed"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/admin"
	"github.com/mutex-solutions/proxcloud/internal/platform/billing"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
	"github.com/mutex-solutions/proxcloud/internal/platform/pveflavor"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
	"github.com/mutex-solutions/proxcloud/pkg/textcrypt"
)

type setupStatusStep struct {
	ID, State, Summary string
	Items              []struct{ ID, State, Message string }
}

// setupStatusEnv is a database as the Compose seed leaves it (the billing and platform configuration documents), plus
// the given documents, behind the real admin routes with the database-backed repositories.
func setupStatusEnv(t *testing.T, docs map[string][]pgdoc.M) (*pgdoc.DB, func(method, path, body string) (int, []setupStatusStep)) {
	t.Helper()
	db, do := setupStatusRoutes(t, docs)
	return db, func(method, path, body string) (int, []setupStatusStep) {
		w := do(method, path, body)
		var env struct {
			Data struct {
				Steps []setupStatusStep `json:"steps"`
			} `json:"data"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		return w.Code, env.Data.Steps
	}
}

func setupStatusRoutes(t *testing.T, docs map[string][]pgdoc.M) (*pgdoc.DB, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	ctx := context.Background()
	db := freshPG(t)
	docs["billingConfiguration"] = append(docs["billingConfiguration"], pgdoc.M{"_id": "seed", "baseCurrency": "USD", "defaultConfiguration": true, "promotionCodesEnabled": true})
	docs["platformConfiguration"] = append(docs["platformConfiguration"], pgdoc.M{"_id": "seed", "name": "ProxCloud", "defaultConfiguration": true, "regions": []any{}})
	for table, list := range docs {
		for _, doc := range list {
			if _, err := db.C(table).InsertOne(ctx, doc); err != nil {
				t.Fatal(err)
			}
		}
	}
	const iss, cid = "test-iss", "test-cid"
	esSvc := externalservice.NewService(externalservice.NewRepo(db), textcrypt.New("test-key"))
	h := admin.NewHandler(admin.NewRepo(db), nil, nil, nil, pricing.NewRepo(db), billing.NewRepo(db), nil, nil, nil, esSvc, "", iss, cid)
	h.SetPVEFlavors(pveflavor.New(db))
	h.SetJobsScheduler(true)
	r := chi.NewRouter()
	h.Routes(r)
	return db, func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req = req.WithContext(httpx.WithRC(req.Context(), &httpx.RequestContext{Sub: "admin-sub", Issuer: iss, Azp: cid}))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
}

func setupStatusStates(steps []setupStatusStep) map[string]string {
	out := map[string]string{}
	for _, st := range steps {
		out[st.ID] = st.State
		for _, it := range st.Items {
			out[st.ID+"/"+it.ID] = it.State
		}
	}
	return out
}

func TestAdminSetupStatus_StandaloneObjectStore(t *testing.T) {
	_, call := setupStatusEnv(t, map[string][]pgdoc.M{
		"externalService": {
			{"_id": "a", "name": "West", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{"provider": "ceph-s3"}},
			{"_id": "c", "name": "East", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{"provider": "rustfs"}},
			{"_id": "b", "name": "East", "type": "CLOUD", "status": "PRIVATE", "config": pgdoc.M{"provider": "ceph-s3"}},
		},
	})
	code, steps := call(http.MethodGet, "/admin/setup/status", "")
	got := setupStatusStates(steps)
	if code != 200 || got["catalog/unpriced:a"] != "attention" || got["golive"] != "blocked" {
		t.Fatalf("standalone store: %d %v", code, got)
	}
	var ids []string
	for _, step := range steps {
		for _, item := range step.Items {
			if id, ok := strings.CutPrefix(item.ID, "unpriced:"); ok {
				ids = append(ids, id)
			}
		}
	}
	if strings.Join(ids, ",") != "b,c,a" {
		t.Fatalf("warnings by provider name then ID: %v", ids)
	}
}

func TestAdminSetupStatus_UnpricedProviders(t *testing.T) {
	db, call := setupStatusEnv(t, map[string][]pgdoc.M{
		"externalService": {{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{
			"provider": "proxmox", "region": "lab", "attachToNewProjects": true,
			"network":      pgdoc.M{"defaultZone": "lab", "zones": pgdoc.M{"lab": pgdoc.M{"kind": "simple"}}, "cidrPool": "192.0.2.0/24"},
			"capabilities": pgdoc.M{"detectedAt": "2026-11-01T00:00:00Z"}, "defaultStorageProfile": "std",
			"storageProfiles": pgdoc.M{"std": pgdoc.M{"storages": pgdoc.M{"*": "local-zfs"}}},
			"templates":       pgdoc.M{"debian-13": pgdoc.M{"vmid": 9000, "node": "lab"}},
		}}},
	})
	if code, _ := call(http.MethodPost, "/admin/setup/defaults", applyAllDefaults); code != 200 {
		t.Fatalf("apply: %d", code)
	}
	if _, err := db.C("billingConfiguration").SetByID(context.Background(), "seed", pgdoc.M{
		"company": pgdoc.M{"businessName": "Lab"}, "address": pgdoc.M{"address": "1 Example St", "country": "SG"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	insert := func(table string, doc pgdoc.M) {
		t.Helper()
		if _, err := db.C(table).InsertOne(context.Background(), doc); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want map[string]string) {
		t.Helper()
		code, steps := call(http.MethodGet, "/admin/setup/status", "")
		states := setupStatusStates(steps)
		if code != 200 || states["golive"] != "done" || states["catalog/pricePlan"] != "done" {
			t.Fatalf("status: %d %v", code, states)
		}
		seen := map[string]bool{}
		catalog := "done"
		if len(want) != 0 {
			catalog = "attention"
		}
		if states["catalog"] != catalog || states["managed"] != "todo" {
			t.Fatalf("want catalog %s without managed installation: %v", catalog, states)
		}
		for _, step := range steps {
			for _, item := range step.Items {
				id, ok := strings.CutPrefix(item.ID, "unpriced:")
				if !ok {
					continue
				}
				if step.ID != "catalog" || item.State != "attention" || seen[id] || want[id] == "" ||
					!strings.Contains(item.Message, "Lab "+id) || !strings.Contains(item.Message, want[id]) ||
					!strings.Contains(item.Message, "no price rule for "+want[id]+" in an enabled public plan") || !strings.Contains(item.Message, "private plans") ||
					!strings.Contains(item.Message, "at 0") ||
					strings.Contains(item.Message, "earlier usage in the open billing cycle") != (want[id] != "registry") {
					t.Fatalf("unexpected warning: %+v", item)
				}
				seen[id] = true
			}
		}
		if len(seen) != len(want) {
			t.Fatalf("warnings: got %v, want %v", seen, want)
		}
	}
	check(nil)
	for id, provider := range map[string]string{"k8s": "kamaji", "db": "dbaas", "store": "ceph-s3", "second": "rustfs", "images": "registry", "off": "dbaas"} {
		status := "PUBLIC"
		if id == "off" {
			status = "DISABLED"
		} else if id == "db" || id == "k8s" {
			status = "PRIVATE"
		}
		insert("externalService", pgdoc.M{"_id": id, "name": "Lab " + id, "type": "CLOUD", "status": status, "config": pgdoc.M{"provider": provider, "region": "eu"}})
	}
	want := map[string]string{"k8s": "kubernetes_cluster", "db": "database_cluster", "store": "bucket", "second": "bucket", "images": "registry"}
	check(want)
	if counts := setupDefaultsCounts(t, db); counts["pricePlan"] != 1 || counts["pricePlanRule"] != 7 {
		t.Fatalf("status changed the defaults: %v", counts)
	}
	var plan pricing.PricePlan
	if _, err := db.C("pricePlan").FindOne(context.Background(), pgdoc.M{}, &plan); err != nil || plan.ID == "" {
		t.Fatalf("default plan: %v", err)
	}
	prices := func(attribute, value string) []any {
		return []any{pgdoc.M{"attributeName": attribute, "tiers": []any{pgdoc.M{"value": value}}}}
	}
	for _, plan := range []pgdoc.M{
		{"_id": "disabled", "enabled": false, "accessMode": "PUBLIC"},
		{"_id": "private", "enabled": true, "accessMode": "SCOPED"},
		{"_id": "other", "enabled": true, "accessMode": "PUBLIC", "serviceProviders": []any{pgdoc.M{"serviceId": "elsewhere"}}},
	} {
		insert("pricePlan", plan)
		insert("pricePlanRule", pgdoc.M{"pricePlanId": plan["_id"], "resourceType": "bucket", "timeUnit": "month", "prices": prices("size_gb", "1")})
	}
	check(want)
	for _, typ := range []string{"bucket", "database_cluster", "kubernetes_cluster", "registry"} {
		insert("pricePlanRule", pgdoc.M{"pricePlanId": plan.ID, "resourceType": typ, "timeUnit": "hour", "prices": prices("existence", "1"),
			"filters": []any{pgdoc.M{"attributeName": "region", "operator": "eq", "value": "us"}}})
	}
	check(want)
	insert("pricePlan", pgdoc.M{"_id": "scoped", "enabled": true, "accessMode": "PUBLIC", "serviceProviders": []any{pgdoc.M{"serviceId": "second"}}})
	insert("pricePlanRule", pgdoc.M{"pricePlanId": "scoped", "resourceType": "bucket", "timeUnit": "hour", "prices": prices("EXISTENCE", "0")})
	delete(want, "second")
	check(want)
	insert("pricePlanRule", pgdoc.M{"pricePlanId": plan.ID, "resourceType": "bucket", "timeUnit": "month", "prices": prices("size_gb", "1"),
		"filters": []any{pgdoc.M{"attributeName": "service_id", "operator": "eq", "value": "second"}}})
	check(want)
	insert("pricePlanRule", pgdoc.M{"pricePlanId": plan.ID, "resourceType": "bucket", "timeUnit": "month", "prices": prices("size_gb", "1"),
		"filters": []any{pgdoc.M{"attributeName": "service_id", "operator": "eq", "value": "store"}, pgdoc.M{"attributeName": "region", "operator": "eq", "value": "EU"}}})
	delete(want, "store")
	check(want)
	insert("pricePlanRule", pgdoc.M{"pricePlanId": plan.ID, "resourceType": "registry", "timeUnit": "hour", "prices": prices("size_gb", "0")})
	delete(want, "images")
	check(want)
	insert("pricePlanRule", pgdoc.M{"pricePlanId": plan.ID, "resourceType": "database_cluster", "timeUnit": "hour", "prices": prices("unknown", "1")})
	insert("pricePlanRule", pgdoc.M{"pricePlanId": plan.ID, "resourceType": "database_cluster", "timeUnit": "hour"})
	for _, tiers := range [][]any{{}, {pgdoc.M{}}} {
		insert("pricePlanRule", pgdoc.M{"pricePlanId": plan.ID, "resourceType": "database_cluster", "timeUnit": "hour",
			"prices": []any{pgdoc.M{"attributeName": "vcpus_total", "tiers": tiers}}})
	}
	check(want)
	var card struct{ Rules []pgdoc.M }
	if err := json.Unmarshal(seed.PricePlan, &card); err != nil {
		t.Fatal(err)
	}
	for _, rule := range card.Rules {
		filters, _ := rule["filters"].([]any)
		if rule["resourceType"] == "database_cluster" && len(filters) > 0 {
			rule["pricePlanId"] = plan.ID
			rule["filters"] = append(filters, pgdoc.M{"attributeName": "region", "operator": "eq", "value": "eu"})
			insert("pricePlanRule", rule)
		}
	}
	delete(want, "db")
	check(want)
	insert("pricePlanRule", pgdoc.M{"pricePlanId": plan.ID, "resourceType": "kubernetes_cluster", "timeUnit": "minute", "prices": prices("cp_replicas", "1"),
		"filters": []any{pgdoc.M{"attributeName": "region", "operator": "in", "values": []any{"eu", "ap"}}}})
	check(nil)
}

// A fresh Compose install shows nothing done: the seeded billing and platform rows are not setup work. Seven steps:
// the six of the wizard and the optional managed step.
func TestAdminSetupStatus_FreshCompose(t *testing.T) {
	_, call := setupStatusEnv(t, map[string][]pgdoc.M{})
	code, steps := call(http.MethodGet, "/admin/setup/status", "")
	if code != 200 || len(steps) != 7 {
		t.Fatalf("status: %d %+v", code, steps)
	}
	for id, state := range setupStatusStates(steps) {
		if state == "done" {
			t.Errorf("fresh install: %s is done", id)
		}
	}
	if code, _ := call(http.MethodGet, "/admin/setup/status?serviceId=gone", ""); code != 404 {
		t.Fatalf("unknown provider: %d", code)
	}
}

func TestAdminSetupStatus_DatabasePlanDoesNotPriceProxmoxServers(t *testing.T) {
	_, call := setupStatusEnv(t, map[string][]pgdoc.M{
		"externalService": {
			{"_id": "pve", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{"provider": "proxmox"}},
			{"_id": "db", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{"provider": "dbaas"}},
		},
		"pricePlan": {
			{"_id": "servers", "enabled": true, "accessMode": "PUBLIC", "serviceProviders": []any{pgdoc.M{"serviceId": "pve"}}},
			{"_id": "databases", "enabled": true, "accessMode": "PUBLIC", "serviceProviders": []any{pgdoc.M{"serviceId": "db"}}},
		},
		"pricePlanRule": {{"pricePlanId": "databases", "resourceType": "instance", "timeUnit": "hour"}},
	})
	code, steps := call(http.MethodGet, "/admin/setup/status?serviceId=pve", "")
	if got := setupStatusStates(steps)["catalog/pricePlan"]; code != 200 || got != "todo" {
		t.Fatalf("status %d: catalog/pricePlan = %q, want todo", code, got)
	}
}

// The catalog step reads the database: a public plan scoped to another provider does not price this one, the defaults
// apply turns flavors, quota and region done, and an unscoped public plan with a server rule turns the price plan done.
func TestAdminSetupStatus_CatalogAfterDefaults(t *testing.T) {
	ctx := context.Background()
	db, call := setupStatusEnv(t, map[string][]pgdoc.M{
		"externalService": {
			{"_id": "svc-pve", "name": "lab", "type": "CLOUD", "status": "PUBLIC", "config": pgdoc.M{"provider": "proxmox", "region": "lab", "apiUrl": "https://pve.invalid:8006", "attachToNewProjects": false, "backupStorage": "missing-store"}},
		},
		"pricePlan":     {{"_id": "other", "name": "Other site", "enabled": true, "accessMode": "PUBLIC", "serviceProviders": []any{pgdoc.M{"serviceId": "svc-other"}}}},
		"pricePlanRule": {{"_id": "other-cpu", "pricePlanId": "other", "name": "cpu", "resourceType": "instance", "timeUnit": "hour"}},
	})
	const path = "/admin/setup/status?serviceId=svc-pve"
	code, steps := call(http.MethodGet, path, "")
	got := setupStatusStates(steps)
	if code != 200 || got["catalog/pricePlan"] != "todo" || got["catalog/flavors"] != "todo" || got["connect"] != "done" || got["golive"] != "blocked" {
		t.Fatalf("before the defaults: %d %v", code, got)
	}
	if got["storage/backupStore"] != "attention" {
		t.Fatalf("unknown backup store: %v", got)
	}
	if code, _ := call(http.MethodPost, "/admin/setup/defaults", `{"serviceId":"svc-pve","items":["flavors","quota","region"]}`); code != 200 {
		t.Fatalf("apply: %d", code)
	}
	code, steps = call(http.MethodGet, path, "")
	got = setupStatusStates(steps)
	for _, id := range []string{"catalog/flavors", "catalog/quota", "catalog/region"} {
		if got[id] != "done" {
			t.Errorf("after the defaults, %s: %s", id, got[id])
		}
	}
	if code != 200 || got["catalog/pricePlan"] != "todo" || got["catalog/billingDetails"] != "attention" {
		t.Fatalf("after the defaults: %d %v", code, got)
	}
	for table, doc := range map[string]pgdoc.M{
		"pricePlan":     {"_id": "all", "name": "Everywhere", "enabled": true, "accessMode": "PUBLIC"},
		"pricePlanRule": {"_id": "all-cpu", "pricePlanId": "all", "name": "cpu", "resourceType": "instance", "timeUnit": "hour"},
	} {
		if _, err := db.C(table).InsertOne(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	if _, steps = call(http.MethodGet, path, ""); setupStatusStates(steps)["catalog/pricePlan"] != "done" {
		t.Fatalf("with an unscoped plan: %v", setupStatusStates(steps))
	}
}

// Whether a price rule covers MariaDB databases is asked of the enabled public plans that bill the databases provider,
// also before there is one.
func TestAdminSetupStatus_UnpricedDatabaseEngines(t *testing.T) {
	db, do := setupStatusRoutes(t, map[string][]pgdoc.M{
		"pricePlan": {{"_id": "other", "name": "Other site", "enabled": true, "accessMode": "PUBLIC", "serviceProviders": []any{pgdoc.M{"serviceId": "svc-other"}}},
			{"_id": "all", "name": "Everywhere", "enabled": true, "accessMode": "PUBLIC"}},
		"pricePlanRule": {{"_id": "r1", "pricePlanId": "other", "name": "databases", "resourceType": "database_cluster", "timeUnit": "hour", "prices": []any{pgdoc.M{"attributeName": "vcpus_total", "tiers": []any{pgdoc.M{"value": "0.01"}}}}}},
	})
	answer := func() string {
		w := do(http.MethodGet, "/admin/setup/status", "")
		_, rest, _ := strings.Cut(w.Body.String(), `"unpricedDatabaseEngines":`)
		return strings.TrimRight(strings.TrimSpace(rest), "}")
	}
	if got := answer(); got != `["mariadb"]` {
		t.Fatalf("a plan of another provider: %s", got)
	}
	if _, err := db.C("pricePlanRule").InsertOne(context.Background(), pgdoc.M{"_id": "r2", "pricePlanId": "all", "name": "databases", "resourceType": "database_cluster", "timeUnit": "month",
		"prices": []any{pgdoc.M{"attributeName": "ram_gb_total", "tiers": []any{pgdoc.M{"value": "1"}}}}, "filters": []any{pgdoc.M{"attributeName": "engine", "operator": "eq", "value": "mariadb"}}}); err != nil {
		t.Fatal(err)
	}
	if got := answer(); got != `[]` {
		t.Fatalf("with a rule for MariaDB: %s", got)
	}
}
