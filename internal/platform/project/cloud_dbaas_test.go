package project

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/providers"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

func TestDbaasSpecFromData(t *testing.T) {
	body := func() map[string]any {
		return map[string]any{
			"name": "orders", "engine": "postgresql", "version": "17",
			"replicas": float64(3), "cpu": float64(2), "memoryGiB": float64(8), "storageGiB": float64(100),
			"allowedCidrs": []any{"10.1.0.0/24"},
		}
	}
	spec, err := dbaasSpecFromData("p1", body())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(spec.ID, "pc-d-") || len(spec.ID) != 13 {
		t.Fatalf("id = %q", spec.ID)
	}
	if spec.DisplayName != "orders" || spec.Engine != "postgresql" || spec.Version != "17" ||
		spec.Replicas != 3 || spec.CPU != 2 || spec.MemoryGiB != 8 || spec.StorageGiB != 100 ||
		len(spec.AllowedCIDRs) != 1 || spec.BetaAck {
		t.Fatalf("spec = %+v", spec)
	}

	// Strict decode: missing/typed-wrong numbers are 400s, not zero values.
	for _, k := range []string{"replicas", "cpu", "memoryGiB", "storageGiB"} {
		d := body()
		delete(d, k)
		if _, err := dbaasSpecFromData("p1", d); err == nil {
			t.Errorf("missing %s must be rejected", k)
		}
		d = body()
		d[k] = "three"
		if _, err := dbaasSpecFromData("p1", d); err == nil {
			t.Errorf("string %s must be rejected", k)
		}
	}
	d := body()
	delete(d, "name")
	if _, err := dbaasSpecFromData("p1", d); err == nil {
		t.Error("missing name must be rejected")
	}
	d = body()
	d["allowedCidrs"] = []any{float64(1)}
	if _, err := dbaasSpecFromData("p1", d); err == nil {
		t.Error("non-string cidr must be rejected")
	}
	// Beta ack is strict: a non-bool is a 400, not a silent false.
	d = body()
	d["beta"] = "true"
	if _, err := dbaasSpecFromData("p1", d); err == nil {
		t.Error("non-bool beta must be rejected")
	}
	d = body()
	d["beta"] = true
	if spec, err := dbaasSpecFromData("p1", d); err != nil || !spec.BetaAck {
		t.Error("bool beta must decode")
	}
}

// TestDisplayNameBounded: the name of a database and of a cluster is a label, trimmed, at most 64 characters and
// without control characters, as a volume's (#661, #667).
func TestDisplayNameBounded(t *testing.T) {
	db := func(name string) (string, error) {
		spec, err := dbaasSpecFromData("p1", map[string]any{"name": name, "engine": "postgresql", "version": "17",
			"replicas": float64(1), "cpu": float64(1), "memoryGiB": float64(1), "storageGiB": float64(1)})
		return spec.DisplayName, err
	}
	cluster := func(name string) (string, error) {
		spec, err := kamajiSpecFromData("p1", map[string]any{"name": name, "version": "1.35.4",
			"nodeGroups": []any{map[string]any{"name": "w", "flavorId": "f", "count": 1}}})
		return spec.DisplayName, err
	}
	for kind, create := range map[string]func(string) (string, error){"database": db, "cluster": cluster} {
		bound := "The " + kind + " name must be at most 64 characters, without control characters"
		for bad, want := range map[string]string{"  ": "name is required", strings.Repeat("x", 65): bound, "a\nb": bound} {
			if _, err := create(bad); err == nil || err.Error() != want {
				t.Errorf("%s: name %q = %v; want %q", kind, bad, err, want)
			}
		}
		for in, want := range map[string]string{"MCP-Test-DB Bad Name": "MCP-Test-DB Bad Name", " orders ": "orders", strings.Repeat("é", 64): strings.Repeat("é", 64)} {
			if got, err := create(in); err != nil || got != want {
				t.Errorf("%s: name %q = %q, %v; want %q", kind, in, got, err, want)
			}
		}
	}
}

// A provider without a backup object store has no backups: the list is empty, and taking one is still refused.
func TestDbaasListBackupsWithoutStore(t *testing.T) {
	h, a, p, es, cr := readInvariantFixture(dbaas.EnginePostgreSQL, 1, false)
	w := callReadInvariantAction(t, h, p, es, cr, "LIST_BACKUPS", map[string]any{})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"result":[]`) {
		t.Fatalf("LIST_BACKUPS: %d %s, want 200 with an empty list", w.Code, w.Body.String())
	}
	w = callReadInvariantAction(t, h, p, es, cr, "CREATE_BACKUP", map[string]any{})
	if w.Code != http.StatusBadRequest || a.applies != 0 {
		t.Fatalf("CREATE_BACKUP: %d %s, want 400 and nothing applied", w.Code, w.Body.String())
	}
}

// SET_PARAMETERS takes a JSON number for an int, float or duration setting, and refuses a
// request without a set: an absent key cleared every setting.
func TestDbaasSetParametersData(t *testing.T) {
	for _, c := range []struct {
		name   string
		data   map[string]any
		stored map[string]any // nil: 400 and nothing applied
	}{
		{"no parameters key", map[string]any{}, nil},
		{"null set", map[string]any{"parameters": nil}, nil},
		{"a list", map[string]any{"parameters": []any{}}, nil},
		{"empty set clears", map[string]any{"parameters": map[string]any{}}, map[string]any{}},
		{"strings", map[string]any{"parameters": map[string]any{"max_connections": "200", "shared_buffers": "1GB"}}, map[string]any{"max_connections": "200", "shared_buffers": "1GB"}},
		{"float as number", map[string]any{"parameters": map[string]any{"random_page_cost": 1.1}}, map[string]any{"random_page_cost": "1.1"}},
		{"int as number", map[string]any{"parameters": map[string]any{"max_connections": float64(200)}}, map[string]any{"max_connections": "200"}},
		{"duration as number", map[string]any{"parameters": map[string]any{"log_min_duration_statement": float64(-1)}}, map[string]any{"log_min_duration_statement": "-1"}},
		{"fraction for an int", map[string]any{"parameters": map[string]any{"max_connections": 200.5}}, nil},
		{"number for a size", map[string]any{"parameters": map[string]any{"shared_buffers": float64(17000000)}}, nil},
		{"number not tunable", map[string]any{"parameters": map[string]any{"wal_level": float64(1)}}, nil},
		{"boolean", map[string]any{"parameters": map[string]any{"max_connections": true}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, a, p, es, cr := readInvariantFixture(dbaas.EnginePostgreSQL, 1, false)
			markDatabaseApplied(a.app)
			w := callReadInvariantAction(t, h, p, es, cr, "SET_PARAMETERS", c.data)
			if c.stored == nil {
				if w.Code != http.StatusBadRequest || a.applies != 0 {
					t.Fatalf("%d %s, want 400 and nothing applied", w.Code, w.Body.String())
				}
				return
			}
			if w.Code != http.StatusOK || a.applies != 1 {
				t.Fatalf("%d %s, want 200 and one apply", w.Code, w.Body.String())
			}
			got := readInvariantValues(a.app)[dbaas.EnginePostgreSQL].(map[string]any)["parameters"]
			if !reflect.DeepEqual(got, c.stored) {
				t.Fatalf("stored %v, want %v", got, c.stored)
			}
		})
	}
}

func TestDbaasCIDRs(t *testing.T) {
	out, err := dbaasCIDRs([]any{"10.0.0.0/8", ""}, nil)
	if err != nil || len(out) != 1 || out[0] != "10.0.0.0/8" {
		t.Fatalf("out=%v err=%v", out, err)
	}
	if _, err := dbaasCIDRs([]any{"10.0.0.1"}, nil); err == nil {
		t.Fatal("bare IP must be rejected")
	}
	if _, err := dbaasCIDRs("10.0.0.0/8", nil); err == nil {
		t.Fatal("non-array must be rejected")
	}
	// SET_ALLOWED_CIDRS on Kubernetes 1.36: a new entry with host bits is refused with the form to write; the list
	// the database already has may come back as it is, alone or beside a new canonical entry (the API server keeps a
	// value the Service holds), and is stored unchanged.
	if _, err := dbaasCIDRs([]any{"192.168.0.5/24"}, []any{"10.0.0.0/8"}); err == nil || err.Error() != "allowedCidrs: 192.168.0.5/24 has host bits set: use 192.168.0.0/24" {
		t.Fatalf("a new entry with host bits: %v", err)
	}
	stored := []any{"192.168.0.5/24"}
	if out, err := dbaasCIDRs([]any{"192.168.0.5/24"}, stored); err != nil || len(out) != 1 || out[0] != "192.168.0.5/24" {
		t.Fatalf("the stored list sent back: %v %v", out, err)
	}
	if out, err := dbaasCIDRs([]any{"192.168.0.5/24", "10.0.0.0/8"}, stored); err != nil || len(out) != 2 {
		t.Fatalf("the stored list with one more entry: %v %v", out, err)
	}
	if _, err := dbaasCIDRs([]any{"192.168.0.5/24", "10.1.2.3/8"}, stored); err == nil {
		t.Fatal("a second entry with host bits passed beside the stored one")
	}
}

func TestValidateCustomDomainTLS(t *testing.T) {
	mint := func(dnsName string, notAfter time.Time) (certPEM, keyPEM string) {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(1),
			Subject:      pkix.Name{CommonName: dnsName},
			DNSNames:     []string{dnsName},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     notAfter,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
			string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}))
	}

	good, goodKey := mint("search.example.com", time.Now().Add(24*time.Hour))
	if err := validateCustomDomainTLS("search.example.com", good, goodKey); err != nil {
		t.Fatalf("valid bundle rejected: %v", err)
	}
	if err := validateCustomDomainTLS("other.example.com", good, goodKey); err == nil {
		t.Fatal("cert not covering the domain must be rejected")
	}
	expired, expiredKey := mint("search.example.com", time.Now().Add(-time.Minute))
	if err := validateCustomDomainTLS("search.example.com", expired, expiredKey); err == nil {
		t.Fatal("expired cert must be rejected")
	}
	_, otherKey := mint("search.example.com", time.Now().Add(24*time.Hour))
	if err := validateCustomDomainTLS("search.example.com", good, otherKey); err == nil {
		t.Fatal("mismatched key must be rejected")
	}
	for _, bad := range []string{"", "singlelabel", "UPPER.example.com", "-bad.example.com", "a b.example.com"} {
		if err := validateCustomDomainTLS(bad, good, goodKey); err == nil {
			t.Fatalf("domain %q must be rejected", bad)
		}
	}
	if err := validateCustomDomainTLS("search.example.com", "", ""); err == nil {
		t.Fatal("missing PEM material must be rejected")
	}
}

func TestDbaasSpecFromDataDay2Fields(t *testing.T) {
	d := map[string]any{
		"name": "search", "engine": "opensearch", "version": "3.3.0",
		"replicas": float64(3), "cpu": float64(2), "memoryGiB": float64(8), "storageGiB": float64(100),
		"dashboards": true, "readEndpoint": true,
		"sso":         map[string]any{"connectUrl": "https://idp.example.com/.well-known/openid-configuration", "clientId": "dash"},
		"restoreFrom": map[string]any{"sourceDatabaseId": " pc-d-0abc1234 ", "targetTime": "2026-11-01T09:30:00Z", "backupName": "b1"},
	}
	spec, err := dbaasSpecFromData("p1", d)
	if err != nil {
		t.Fatal(err)
	}
	if !spec.DashboardsEnabled || !spec.ReadEndpoint || spec.SSO["clientId"] != "dash" {
		t.Fatalf("spec = %+v", spec)
	}
	if r := spec.RestoreFrom; r == nil || r.SourceID != "pc-d-0abc1234" || r.TargetTime != "2026-11-01T09:30:00Z" || r.BackupName != "b1" {
		t.Fatalf("restoreFrom = %+v", r)
	}
	for k, v := range map[string]any{"dashboards": "yes", "readEndpoint": "yes", "restoreFrom": "pc-d-1", "sso": []any{}} {
		bad := map[string]any{"name": "x", "engine": "postgresql", "version": "17", "replicas": float64(1), "cpu": float64(1), "memoryGiB": float64(1), "storageGiB": float64(1)}
		bad[k] = v
		if _, err := dbaasSpecFromData("p1", bad); err == nil {
			t.Errorf("%s: malformed value must be rejected", k)
		}
	}
	// SSO needs both halves or nothing.
	if _, err := dbaasSSOFields(map[string]any{"clientId": "dash"}); err == nil {
		t.Error("sso without connectUrl must be rejected")
	}
}

func TestDbaasAccessFromData(t *testing.T) {
	dbs, users, roles, err := dbaasAccessFromData(map[string]any{
		"databases": []any{map[string]any{"name": " orders ", "owner": "alice"}},
		"users": []any{map[string]any{
			"name": "alice", "databases": []any{"orders"}, "roles": []any{"readall"},
		}},
		"roles": []any{map[string]any{"name": "logs", "indexPatterns": []any{"logs-*"}, "actions": []any{"read"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(dbs) != 1 || dbs[0].Name != "orders" || dbs[0].Owner != "alice" {
		t.Fatalf("dbs = %+v", dbs)
	}
	if len(users) != 1 || users[0].Name != "alice" || users[0].Databases[0] != "orders" || users[0].Roles[0] != "readall" {
		t.Fatalf("users = %+v", users)
	}
	if len(roles) != 1 || roles[0].IndexPatterns[0] != "logs-*" || roles[0].Actions[0] != "read" {
		t.Fatalf("roles = %+v", roles)
	}
	for name, body := range map[string]map[string]any{
		"databases not an array": {"databases": "orders"},
		"user not an object":     {"users": []any{"alice"}},
		"grants not names":       {"users": []any{map[string]any{"name": "a", "databases": []any{1}}}},
	} {
		if _, _, _, err := dbaasAccessFromData(body); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
}

func TestDbaasIndexPoliciesFromData(t *testing.T) {
	out, err := dbaasIndexPoliciesFromData(map[string]any{"policies": []any{map[string]any{
		"name": "logs30", "indexPatterns": []any{"logs-*"}, "deleteAfterDays": float64(30), "rolloverGiB": float64(50),
	}}})
	if err != nil || len(out) != 1 || out[0].DeleteAfterDays != 30 || out[0].RolloverGiB != 50 || out[0].IndexPatterns[0] != "logs-*" {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if _, err := dbaasIndexPoliciesFromData(map[string]any{"policies": "all"}); err == nil {
		t.Fatal("non-array must be rejected")
	}
}

// A new database of a version out of support is refused with a reason a client can act on, before any write; the
// service lists the version apart, so that its existing databases can still be restored.
func TestDbaasRetiredVersion(t *testing.T) {
	h, a, p, es, _ := readInvariantFixture(dbaas.EnginePostgreSQL, 1, false)
	w := httptest.NewRecorder()
	h.dbaasCreate(w, httptest.NewRequest(http.MethodPost, "/fixture", nil), nil, p, es, providers.CreateRequest{Type: cloud.TypeDatabaseCluster, Data: map[string]any{
		"name": "fixture", "engine": "postgresql", "version": "14", "replicas": float64(1), "cpu": float64(2), "memoryGiB": float64(4), "storageGiB": float64(20)}})
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"reason":"version_retired"`) || a.applies != 0 || a.secretWrites != 0 {
		t.Fatalf("a new PostgreSQL 14 database: %d %s", w.Code, w.Body.String())
	}

	es.Config["database"] = map[string]any{"engines": map[string]any{"postgresql": map[string]any{"versions": []any{"14", "17"}, "default": "14"}}}
	got := externalServiceDto(es)["databaseEngines"].(map[string]any)["postgresql"]
	want := map[string]any{"versions": []string{"17"}, "retiredVersions": []string{"14"}, "replicas": []any{1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("databaseEngines.postgresql = %v, want %v", got, want)
	}
}

// SCALE_REPLICAS writes the location's placement for the instances it adds, takes the provider's chart where that has the
// switchover (dbaas.SetInstances) and decides on the chart the database then has, and refuses before anything is written. The replica counts of the engine stay a limit of their own.
func TestDbaasScalePlacement(t *testing.T) {
	for _, tc := range []struct {
		chart, provider string
		offer           []int
		code            int
	}{
		{"0.6.1", "0.6.1", []int{1, 3}, http.StatusConflict}, {"0.5.3", "0.6.2", []int{1, 3}, http.StatusOK},
		{"0.6.2", "0.6.1", []int{1, 3}, http.StatusOK}, {"0.6.2", "0.6.1", []int{1}, http.StatusBadRequest},
	} {
		h, a, p, es, cr := readInvariantFixture(dbaas.EnginePostgreSQL, 1, false)
		old, _ := h.dbaasFor(es)
		cfg := old.Config()
		cfg.ChartVersion, cfg.ZoneKey, cfg.AntiAffinity, cfg.Machines = tc.provider, "kubernetes.io/hostname", dbaas.AntiAffinityPreferred, 1
		cfg.Engines[dbaas.EnginePostgreSQL] = dbaas.EngineOffer{Versions: []string{"fixture"}, Replicas: tc.offer}
		svc := dbaas.NewWithAPI(a, cfg, "service")
		h.dbaasFor = func(*externalservice.ExternalService) (*dbaas.Service, error) { return svc, nil }
		a.app["spec"].(map[string]any)["source"].(map[string]any)["targetRevision"] = tc.chart
		w := callReadInvariantAction(t, h, p, es, cr, "SCALE_REPLICAS", map[string]any{"replicas": float64(3)})
		if w.Code != tc.code || (a.applies == 1) != (tc.code == http.StatusOK) {
			t.Fatalf("chart %s: %d %s, %d applies", tc.chart, w.Code, w.Body, a.applies)
		}
		want := map[string]any{"zoneKey": "kubernetes.io/hostname", "antiAffinity": "preferred"}
		if got := readInvariantValues(a.app)["scheduling"]; tc.code == http.StatusOK && !reflect.DeepEqual(got, want) {
			t.Errorf("scheduling = %v, want %v", got, want)
		} else if tc.code == http.StatusConflict && (got != nil || !strings.Contains(w.Body.String(), "ask your platform operator to move the database")) {
			t.Errorf("refused with %s, scheduling %v", w.Body, got)
		}
	}
}

// A provider a platform run made has no VerticalPodAutoscaler: turning autoscale on there stopped every later change of the
// database and was billed. It is refused with the reason, for every engine, and nothing is written. A database that has it
// on takes every other change and can switch it off. A provider an operator made is as before.
func TestDbaasAutoscaleOnPlatformProvider(t *testing.T) {
	on := map[string]any{"enabled": true, "maxCpu": float64(8), "maxMemoryGiB": float64(16), "maxStorageGiB": float64(40)}
	stored := map[string]any{"enabled": true, "maxCpu": float64(4), "maxMemoryGi": float64(8), "maxStorageGi": float64(0)}
	for engine, can := range dbaas.Capabilities {
		if !can["SET_AUTOSCALE"] {
			t.Errorf("%s: autoscale is not an action of the engine", engine)
		}
		for _, tc := range []struct {
			name, action string
			platform     bool
			before       any
			data         map[string]any
			code         int
			after        any
		}{
			{"on", "SET_AUTOSCALE", true, nil, on, http.StatusBadRequest, nil},
			{"new ceilings", "SET_AUTOSCALE", true, stored, on, http.StatusBadRequest, stored},
			{"off", "SET_AUTOSCALE", true, stored, map[string]any{"enabled": false}, http.StatusOK, nil},
			{"another change", "RESIZE", true, stored, map[string]any{"cpu": float64(3), "memoryGiB": float64(5)}, http.StatusOK, stored},
			{"operator's provider", "SET_AUTOSCALE", false, nil, on, http.StatusOK,
				map[string]any{"enabled": true, "maxCpu": float64(8), "maxMemoryGi": float64(16), "maxStorageGi": float64(40)}},
		} {
			h, a, p, es, cr := readInvariantFixture(engine, 1, false)
			if tc.platform {
				es.Config["platformInstallationId"] = "pi-0123abcd"
			}
			if tc.before != nil {
				readInvariantValues(a.app)["autoscale"] = tc.before
			}
			markDatabaseApplied(a.app)
			w := callReadInvariantAction(t, h, p, es, cr, tc.action, tc.data)
			if w.Code != tc.code || (a.applies == 1) != (tc.code == http.StatusOK) {
				t.Errorf("%s, %s: %d %s, %d applies, want %d", engine, tc.name, w.Code, w.Body, a.applies, tc.code)
			}
			if got := readInvariantValues(a.app)["autoscale"]; !reflect.DeepEqual(got, tc.after) {
				t.Errorf("%s, %s: stored %v, want %v", engine, tc.name, got, tc.after)
			}
			// The console says the same sentence before the click.
			note, _ := externalServiceDto(es)["databaseAutoscaleRefusal"].(string)
			if (note != "") != tc.platform || tc.code == http.StatusBadRequest && !strings.Contains(w.Body.String(), `"message":"`+note+`"`) {
				t.Errorf("%s, %s: the service list says %q, the answer %s", engine, tc.name, note, w.Body)
			}
		}
	}
}

// createStopAPI ends a create at its first cluster write: a spec that gets there was accepted.
type createStopAPI struct {
	*readInvariantAPI
	writes int
}

func (a *createStopAPI) EnsureNamespace(context.Context, string, map[string]string, map[string]string) error {
	a.writes++
	return errors.New("stop")
}

// ListCRs: the cluster has no database running, so a new size has no volume to grow.
func (a *createStopAPI) ListCRs(context.Context, string, string, string, string, string) ([]map[string]any, error) {
	return nil, nil
}

// A size or an instance count that is not a whole number is a 400 and nothing is applied: 1.5 was cut to 1 and answered
// 200. 2.0 is the number 2, as in SET_PARAMETERS.
func TestDbaasSizesAreWholeNumbers(t *testing.T) {
	limits := dbaas.Limits{MaxCPU: 32, MaxMemoryGiB: 128, MaxStorageGiB: 2048}
	const cpu, memory, storage = "cpu must be a whole number from 1 to 32", "memoryGiB must be a whole number from 1 to 128", "storageGiB must be a whole number from 1 to 2048"
	const replicas = "replicas must be a whole number, at least 1"
	const maxCPU, maxMemory, maxStorage = "maxCpu must be a whole number from 1 to 32", "maxMemoryGiB must be a whole number from 1 to 128", "maxStorageGiB must be a whole number from 0 to 2048"
	for _, c := range []struct{ action, data, refusal string }{ // refusal "": accepted
		{"RESIZE", `{"cpu":1.5,"memoryGiB":4}`, cpu},
		{"RESIZE", `{"cpu":2.001,"memoryGiB":4}`, cpu},
		{"RESIZE", `{"cpu":2,"memoryGiB":1.5}`, memory},
		{"RESIZE", `{"cpu":32.5,"memoryGiB":4}`, cpu},
		{"RESIZE", `{"cpu":"2","memoryGiB":4}`, cpu},
		{"RESIZE", `{"cpu":-2,"memoryGiB":4}`, cpu},
		{"RESIZE", `{"memoryGiB":4}`, cpu},
		{"RESIZE", `{"cpu":3.0,"memoryGiB":5.0}`, ""},
		{"RESIZE_STORAGE", `{"storageGiB":30.5}`, storage},
		{"RESIZE_STORAGE", `{"storageGiB":"30"}`, storage},
		{"RESIZE_STORAGE", `{"storageGiB":-30}`, storage},
		{"RESIZE_STORAGE", `{"storageGiB":30.0}`, ""},
		{"SCALE_REPLICAS", `{"replicas":2.5}`, replicas},
		{"SCALE_REPLICAS", `{"replicas":"2"}`, replicas},
		{"SCALE_REPLICAS", `{"replicas":-2}`, replicas},
		{"SCALE_REPLICAS", `{"replicas":0}`, replicas},
		{"SCALE_REPLICAS", `{"replicas":2.0}`, ""},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4.5,"maxMemoryGiB":8,"maxStorageGiB":40}`, maxCPU},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8.5,"maxStorageGiB":40}`, maxMemory},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8,"maxStorageGiB":40.5}`, maxStorage},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8,"maxStorageGiB":0.5}`, maxStorage}, // not "off"
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8,"maxStorageGiB":"40"}`, maxStorage},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8,"maxStorageGiB":""}`, maxStorage},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8,"maxStorageGiB":false}`, maxStorage},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8,"maxStorageGiB":-0.5}`, maxStorage},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8,"maxStorageGiB":-1}`, maxStorage},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8,"maxStorageGiB":40}`, ""},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4.0,"maxMemoryGiB":8,"maxStorageGiB":0}`, ""},
		{"SET_AUTOSCALE", `{"enabled":true,"maxCpu":4,"maxMemoryGiB":8}`, ""},                         // no disk ceiling: the disk leg is off
		{"SET_AUTOSCALE", `{"enabled":false,"maxCpu":1.5,"maxMemoryGiB":"8","maxStorageGiB":-1}`, ""}, // turning it off reads no ceiling
		{"create", `{"replicas":1,"cpu":1.5,"memoryGiB":4,"storageGiB":20}`, "database: " + cpu},
		{"create", `{"replicas":1,"cpu":2,"memoryGiB":4.5,"storageGiB":20}`, "database: " + memory},
		{"create", `{"replicas":1,"cpu":2,"memoryGiB":4,"storageGiB":20.5}`, "database: " + storage},
		{"create", `{"replicas":1,"cpu":-2,"memoryGiB":4,"storageGiB":20}`, "database: " + cpu},
		{"create", `{"replicas":1.5,"cpu":2,"memoryGiB":4,"storageGiB":20}`, replicas},
		{"create", `{"replicas":0,"cpu":2,"memoryGiB":4,"storageGiB":20}`, replicas},
		{"create", `{"replicas":1,"cpu":"2","memoryGiB":4,"storageGiB":20}`, "cpu must be a number"},
		{"create", `{"replicas":1.0,"cpu":2.0,"memoryGiB":4.0,"storageGiB":20.0}`, ""},
	} {
		t.Run(c.action+c.data, func(t *testing.T) {
			h, a, p, es, cr := readInvariantFixture(dbaas.EnginePostgreSQL, 1, false)
			old, _ := h.dbaasFor(es)
			cfg := old.Config()
			cfg.Limits = limits
			readInvariantValues(a.app)["autoscale"] = map[string]any{"enabled": true, "maxCpu": float64(16)}
			api := &createStopAPI{readInvariantAPI: a}
			svc := dbaas.NewWithAPI(api, cfg, es.ID)
			h.dbaasFor = func(*externalservice.ExternalService) (*dbaas.Service, error) { return svc, nil }
			var req cloudActionRequest
			if err := decodeCloudAction(strings.NewReader(`{"data":`+c.data+`}`), cloud.TypeDatabaseCluster, &req); err != nil {
				t.Fatal(err)
			}
			w, accepted := httptest.NewRecorder(), false
			if c.action == "create" {
				maps.Copy(req.Data, map[string]any{"name": "fixture", "engine": "postgresql", "version": "fixture"})
				h.dbaasCreate(w, httptest.NewRequest(http.MethodPost, "/fixture", nil), nil, p, es, providers.CreateRequest{Type: cloud.TypeDatabaseCluster, Data: req.Data})
				accepted = api.writes == 1
			} else {
				w = callReadInvariantAction(t, h, p, es, cr, c.action, req.Data)
				accepted = w.Code == http.StatusOK && a.applies == 1
			}
			if c.refusal == "" {
				if !accepted {
					t.Fatalf("%d %s, want it accepted", w.Code, w.Body)
				}
				v := readInvariantValues(a.app)
				var got, want any
				switch c.action {
				case "RESIZE":
					got, want = v["resources"], map[string]any{"cpu": float64(3), "memoryGi": float64(5)}
				case "RESIZE_STORAGE":
					got, want = v["storage"].(map[string]any)["sizeGi"], float64(30)
				case "SCALE_REPLICAS":
					got, want = v["instances"], float64(2)
				case "SET_AUTOSCALE":
					got = v["autoscale"]
					if req.Data["enabled"] == true {
						disk, _ := req.Data["maxStorageGiB"].(float64) // absent: 0
						want = map[string]any{"enabled": true, "maxCpu": float64(4), "maxMemoryGi": float64(8), "maxStorageGi": disk}
					}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("wrote %v, want %v", got, want)
				}
				return
			}
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"message":"`+c.refusal+`"`) || a.applies+api.writes != 0 {
				t.Fatalf("%d %s, %d applies, %d create writes, want 400 %q and no write", w.Code, w.Body, a.applies, api.writes, c.refusal)
			}
		})
	}
}

// The route passes each action's own name to the holds (dbaas/holds.go).
func TestDbaasActionsAreHeld(t *testing.T) {
	for action, data := range map[string]map[string]any{
		"RESTART": {}, "RESIZE": {"cpu": float64(4), "memoryGiB": float64(8)},
		"SET_PARAMETERS": {"parameters": map[string]any{}},
	} {
		h, a, p, es, cr := readInvariantFixture(dbaas.EngineMariaDB, 3, false)
		svc, _ := h.dbaasFor(es)
		svc.Config().Engines[dbaas.EngineMariaDB] = dbaas.EngineOffer{Versions: []string{"11.8", "12.0"}, Replicas: []int{1, 3}}
		readInvariantValues(a.app)["engineVersion"] = "11.8"
		markDatabaseApplied(a.app)
		if w := callReadInvariantAction(t, h, p, es, cr, action, data); w.Code != http.StatusConflict || a.applies != 0 || !strings.Contains(w.Body.String(), "can lose writes") {
			t.Errorf("%s on a replicated MariaDB: %d %s", action, w.Code, w.Body)
		}
		a.app["spec"].(map[string]any)["source"].(map[string]any)["targetRevision"] = "0.6.2"
		if w := callReadInvariantAction(t, h, p, es, cr, action, data); w.Code != http.StatusConflict || a.applies != 0 {
			t.Errorf("%s while the new chart is not applied: %d %s", action, w.Code, w.Body)
		}
		markDatabaseApplied(a.app)
		if w := callReadInvariantAction(t, h, p, es, cr, action, data); w.Code != http.StatusOK || a.applies != 1 {
			t.Errorf("%s on chart 0.6.2: %d %s", action, w.Code, w.Body)
		}
	}
	h, a, p, es, cr := readInvariantFixture(dbaas.EnginePostgreSQL, 3, false)
	svc, _ := h.dbaasFor(es)
	svc.Config().Engines[dbaas.EnginePostgreSQL] = dbaas.EngineOffer{Versions: []string{"17", "18"}}
	readInvariantValues(a.app)["engineVersion"] = "17"
	if w := callReadInvariantAction(t, h, p, es, cr, "UPGRADE", map[string]any{"version": "18"}); w.Code != http.StatusConflict || a.applies != 0 {
		t.Errorf("UPGRADE while an earlier change is not applied: %d %s", w.Code, w.Body)
	}
	markDatabaseApplied(a.app)
	if w := callReadInvariantAction(t, h, p, es, cr, "UPGRADE", map[string]any{"version": "18"}); w.Code != http.StatusOK || a.applies != 1 {
		t.Errorf("UPGRADE: %d %s", w.Code, w.Body)
	}
}

// noClusters is a database cluster on which the operator has nothing.
type noClusters struct{ dbaas.K8sAPI }

func (noClusters) ListCRs(context.Context, string, string, string, string, string) ([]map[string]any, error) {
	return nil, nil
}

// REBUILD_INSTANCE names the instance, is there for the CloudNativePG engines alone, and passes the refusals of
// dbaas.RebuildInstance on.
func TestDbaasRebuildInstance(t *testing.T) {
	for _, tc := range []struct {
		engine string
		data   map[string]any
		code   int
		text   string
	}{
		{dbaas.EnginePostgreSQL, map[string]any{}, http.StatusBadRequest, "instance is required"},
		{dbaas.EngineMariaDB, map[string]any{"instance": "x-1"}, http.StatusBadRequest, "does not support REBUILD_INSTANCE"},
		{dbaas.EnginePostgreSQL, map[string]any{"instance": "x-1"}, http.StatusConflict, "has no instance x-1"},
	} {
		h, a, p, es, cr := readInvariantFixture(tc.engine, 3, false)
		old, _ := h.dbaasFor(es)
		svc := dbaas.NewWithAPI(noClusters{a}, old.Config(), "service")
		h.dbaasFor = func(*externalservice.ExternalService) (*dbaas.Service, error) { return svc, nil }
		if w := callReadInvariantAction(t, h, p, es, cr, "REBUILD_INSTANCE", tc.data); w.Code != tc.code || !strings.Contains(w.Body.String(), tc.text) || a.applies != 0 {
			t.Errorf("%s %v: %d %s", tc.engine, tc.data, w.Code, w.Body)
		}
	}
}

// RESIZE_STORAGE passes the size and the refusals of dbaas.ResizeStorage on.
func TestDbaasResizeStorage(t *testing.T) {
	for size, tc := range map[float64]struct {
		code, applies int
		text          string
	}{
		0:  {http.StatusBadRequest, 0, "storageGiB must be"},
		20: {http.StatusBadRequest, 0, "storage can only grow (currently 20 GiB)"},
		40: {http.StatusOK, 1, "RESIZING"},
	} {
		h, a, p, es, cr := readInvariantFixture(dbaas.EnginePostgreSQL, 3, false)
		old, _ := h.dbaasFor(es)
		svc := dbaas.NewWithAPI(noClusters{a}, old.Config(), "service")
		h.dbaasFor = func(*externalservice.ExternalService) (*dbaas.Service, error) { return svc, nil }
		if w := callReadInvariantAction(t, h, p, es, cr, "RESIZE_STORAGE", map[string]any{"storageGiB": size}); w.Code != tc.code || !strings.Contains(w.Body.String(), tc.text) || a.applies != tc.applies {
			t.Errorf("%v GiB: %d %s, %d applies", size, w.Code, w.Body, a.applies)
		}
	}
}
