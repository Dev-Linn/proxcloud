package dbaas

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

// fakeAPI implements K8sAPI in memory, recording op order (create-ordering assertions) and
// modelling the two SSA semantics the real client has: Secret.type is IMMUTABLE (ApplySecret
// hardcodes Opaque — a re-apply onto an operator-minted basic-auth secret must 422) and the
// label set is REPLACED per apply (same-field-manager retraction). ListSecrets* honor the
// label selector — a typo'd sweep selector must fail tests, not silently no-op in prod.
type fakeAPI struct {
	namespaces  map[string]map[string]any
	secrets     map[string]map[string]any // key ns/name → full object
	secretData  map[string]map[string][]byte
	secretTypes map[string]string // key ns/name → Secret.type
	netpols     map[string]map[string]any
	apps        map[string]map[string]any             // key ns/name
	services    map[string]map[string]any             // key ns/name
	vpas        map[string]map[string]any             // key ns/name
	crs         map[string]map[string]map[string]any  // plural → ns/name → object
	pods        map[string]map[string]any             // key ns/name
	logs        map[string]string                     // key ns/pod
	pvcs        map[string]map[string]any             // key ns/name
	refuse      error                                 // what a delete or a patch of a volume claim or a pod answers
	onPatch     func(claim string, dryRun bool) error // runs between the read and the patch of a volume claim; an error is its answer
	ops         []string
	failApply   bool
	failDelete  map[string]bool // secret names whose DeleteSecret fails
}

func newFakeAPI() *fakeAPI {
	return &fakeAPI{
		namespaces:  map[string]map[string]any{},
		secrets:     map[string]map[string]any{},
		secretData:  map[string]map[string][]byte{},
		secretTypes: map[string]string{},
		netpols:     map[string]map[string]any{},
		apps:        map[string]map[string]any{},
		services:    map[string]map[string]any{},
		vpas:        map[string]map[string]any{},
		crs:         map[string]map[string]map[string]any{},
		pods:        map[string]map[string]any{},
		failDelete:  map[string]bool{},
	}
}

func key(ns, name string) string { return ns + "/" + name }

func (f *fakeAPI) EnsureNamespace(_ context.Context, name string, labels, annotations map[string]string) error {
	f.ops = append(f.ops, "ns:"+name)
	l := map[string]any{}
	for k, v := range labels {
		l[k] = v
	}
	meta := map[string]any{"name": name, "labels": l}
	if len(annotations) > 0 { // the real client sends no annotations key without any
		a := map[string]any{}
		for k, v := range annotations {
			a[k] = v
		}
		meta["annotations"] = a
	}
	f.namespaces[name] = map[string]any{"metadata": meta}
	return nil
}
func (f *fakeAPI) ApplyCR(_ context.Context, _, _, plural string, obj map[string]any) error {
	name, ns := digStr(obj, "metadata", "name"), digStr(obj, "metadata", "namespace")
	f.ops = append(f.ops, plural+":"+name)
	if f.crs[plural] == nil {
		f.crs[plural] = map[string]map[string]any{}
	}
	f.crs[plural][key(ns, name)] = obj
	return nil
}
func (f *fakeAPI) GetNamespace(_ context.Context, name string) (map[string]any, error) {
	return f.namespaces[name], nil
}
func (f *fakeAPI) DeleteNamespace(_ context.Context, name string) error {
	f.ops = append(f.ops, "delns:"+name)
	delete(f.namespaces, name)
	return nil
}
func (f *fakeAPI) ApplySecret(_ context.Context, ns, name string, stringData map[string]string, labels, annotations map[string]string) error {
	f.ops = append(f.ops, "secret:"+name)
	k := key(ns, name)
	// The real ApplySecret SSA-applies type Opaque; the apiserver rejects a type change.
	if existing, ok := f.secretTypes[k]; ok && existing != "Opaque" {
		return &kamajik8s.APIError{Status: 422, Message: "Secret.type: field is immutable"}
	}
	obj := f.secrets[k]
	if obj == nil {
		meta := map[string]any{"name": name, "namespace": ns,
			"creationTimestamp": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)}
		obj = map[string]any{"metadata": meta}
		f.secrets[k] = obj
		f.secretData[k] = map[string][]byte{}
	}
	f.secretTypes[k] = "Opaque"
	meta := obj["metadata"].(map[string]any)
	// SSA same-manager semantics: the label/annotation SETS are replaced, absent = retracted.
	l := map[string]any{}
	for lk, lv := range labels {
		l[lk] = lv
	}
	meta["labels"] = l
	a := map[string]any{}
	for ak, av := range annotations {
		a[ak] = av
	}
	meta["annotations"] = a
	for dk, dv := range stringData {
		f.secretData[k][dk] = []byte(dv)
	}
	return nil
}
func (f *fakeAPI) PatchSecretData(_ context.Context, ns, name string, stringData map[string]string) error {
	f.ops = append(f.ops, "patchsecret:"+name)
	k := key(ns, name)
	if _, ok := f.secrets[k]; !ok {
		return &kamajik8s.APIError{Status: 404, Message: "not found"}
	}
	for dk, dv := range stringData {
		f.secretData[k][dk] = []byte(dv)
	}
	return nil
}
func (f *fakeAPI) ApplyNetworkPolicy(_ context.Context, np map[string]any) error {
	name := digStr(np, "metadata", "name")
	ns := digStr(np, "metadata", "namespace")
	f.ops = append(f.ops, "np:"+name)
	f.netpols[key(ns, name)] = np
	return nil
}
func (f *fakeAPI) GetSecretData(_ context.Context, ns, name string) (map[string][]byte, error) {
	d, ok := f.secretData[key(ns, name)]
	if !ok {
		return nil, nil
	}
	return d, nil
}
func (f *fakeAPI) listSecrets(ns, sel string) []map[string]any {
	var out []map[string]any
	for k, obj := range f.secrets {
		if (ns == "" || strings.HasPrefix(k, ns+"/")) && matchesSelector(obj, sel) {
			out = append(out, obj)
		}
	}
	return out
}
func (f *fakeAPI) ListSecrets(_ context.Context, ns, labelSelector string) ([]map[string]any, error) {
	return f.listSecrets(ns, labelSelector), nil
}
func (f *fakeAPI) ListSecretsAllNamespaces(_ context.Context, labelSelector string) ([]map[string]any, error) {
	return f.listSecrets("", labelSelector), nil
}
func (f *fakeAPI) DeleteSecret(_ context.Context, ns, name string) error {
	f.ops = append(f.ops, "delsecret:"+name)
	if f.failDelete[name] {
		return errors.New("transient apiserver error")
	}
	delete(f.secrets, key(ns, name))
	delete(f.secretData, key(ns, name))
	delete(f.secretTypes, key(ns, name))
	return nil
}
func (f *fakeAPI) ApplyApplication(_ context.Context, app map[string]any) error {
	if f.failApply {
		return errors.New("apply failed")
	}
	meta := app["metadata"].(map[string]any)
	name := meta["name"].(string)
	ns := meta["namespace"].(string)
	f.ops = append(f.ops, "app:"+name)
	if meta["creationTimestamp"] == nil {
		meta["creationTimestamp"] = time.Now().UTC().Format(time.RFC3339)
	}
	if old := f.apps[key(ns, name)]; app["status"] == nil && old["status"] != nil {
		app["status"] = old["status"] // ArgoCD's: an apply does not touch it
	}
	f.apps[key(ns, name)] = app
	return nil
}
func (f *fakeAPI) GetApplication(_ context.Context, ns, name string) (map[string]any, error) {
	return f.apps[key(ns, name)], nil
}
func (f *fakeAPI) EndSync(_ context.Context, _, name, startedAt string) error {
	f.ops = append(f.ops, "endsync:"+name+"@"+startedAt)
	return nil
}
func (f *fakeAPI) ListApplications(_ context.Context, ns, labelSelector string) ([]map[string]any, error) {
	var out []map[string]any
	for k, app := range f.apps {
		if !strings.HasPrefix(k, ns+"/") {
			continue
		}
		if !matchesSelector(app, labelSelector) {
			continue
		}
		out = append(out, app)
	}
	return out, nil
}
func (f *fakeAPI) DeleteApplication(_ context.Context, ns, name string) error {
	f.ops = append(f.ops, "delapp:"+name)
	delete(f.apps, key(ns, name))
	return nil
}
func (f *fakeAPI) GetService(_ context.Context, ns, name string) (map[string]any, error) {
	return f.services[key(ns, name)], nil
}

func (f *fakeAPI) GetVPA(_ context.Context, ns, name string) (map[string]any, error) {
	return f.vpas[key(ns, name)], nil
}

// ListCRs serves the generic CR reads (backup lists). Keyed by plural so a test can seed
// backups without modelling every operator's CRD.
func (f *fakeAPI) ListCRs(_ context.Context, _, _, plural, ns, sel string) ([]map[string]any, error) {
	var out []map[string]any
	for k, obj := range f.crs[plural] {
		if strings.HasPrefix(k, ns+"/") && matchesSelector(obj, sel) {
			out = append(out, obj)
		}
	}
	return out, nil
}

// ListPods / PodLogs back the log reads. Pods are seeded per test; a name in failDelete
// doubles as "this pod's log read fails", which is how the partial-failure path is covered.
func (f *fakeAPI) ListPods(_ context.Context, ns, sel string) ([]map[string]any, error) {
	var out []map[string]any
	for k, obj := range f.pods {
		if strings.HasPrefix(k, ns+"/") && matchesSelector(obj, sel) {
			out = append(out, obj)
		}
	}
	return out, nil
}

func (f *fakeAPI) PodLogs(_ context.Context, ns, pod, container string, tail int) (string, error) {
	if f.failDelete[pod] {
		return "", errors.New("container is not running")
	}
	if text, ok := f.logs[key(ns, pod)]; ok {
		return text, nil
	}
	return fmt.Sprintf("log of %s/%s container=%s tail=%d", ns, pod, container, tail), nil
}

func (f *fakeAPI) GetCore(_ context.Context, _, ns, name string) (map[string]any, error) {
	return f.pvcs[key(ns, name)], nil
}

// MergePatchCore grows a volume claim as the API server does: not over a revision that is not the current one.
func (f *fakeAPI) MergePatchCore(ctx context.Context, plural, ns, name string, patch map[string]any) error {
	return f.patchCore(ctx, plural, ns, name, patch, false)
}
func (f *fakeAPI) DryRunMergePatchCore(ctx context.Context, plural, ns, name string, patch map[string]any) error {
	return f.patchCore(ctx, plural, ns, name, patch, true)
}
func (f *fakeAPI) patchCore(ctx context.Context, plural, ns, name string, patch map[string]any, dryRun bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.onPatch != nil {
		if err := f.onPatch(name, dryRun); err != nil {
			return err
		}
	}
	if f.refuse != nil {
		return f.refuse
	}
	old := f.pvcs[key(ns, name)]
	if digStr(patch, "metadata", "resourceVersion") != digStr(old, "metadata", "resourceVersion") {
		return &kamajik8s.APIError{Status: 409, Message: "the object has been modified"}
	}
	if dryRun {
		return nil
	}
	size := digStr(patch, "spec", "resources", "requests", "storage")
	f.pvcs[key(ns, name)] = sizedClaim(name, digStr(old, "metadata", "labels", "cnpg.io/cluster"), size, digStr(old, "metadata", "resourceVersion")+"1")
	f.ops = append(f.ops, "patch:"+plural+"/"+name+"="+size)
	return nil
}

func sizedClaim(name, cluster, size, revision string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "uid": "pvc-" + name, "resourceVersion": revision, "labels": map[string]any{"cnpg.io/cluster": cluster}},
		"spec":     map[string]any{"resources": map[string]any{"requests": map[string]any{"storage": size}}},
	}
}

func (f *fakeAPI) DeleteCoreUID(_ context.Context, plural, _, name, uid string) error {
	if f.refuse == nil {
		f.ops = append(f.ops, "del:"+plural+"/"+name+"@"+uid)
	}
	return f.refuse
}

// matchesSelector honours the label selectors the Service actually uses (k=v comma lists).
func matchesSelector(obj map[string]any, sel string) bool {
	if sel == "" {
		return true
	}
	labels, _ := dig(obj, "metadata", "labels").(map[string]any)
	for _, part := range strings.Split(sel, ",") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		if v, _ := labels[kv[0]].(string); v != kv[1] {
			return false
		}
	}
	return true
}

func testConfig() Config {
	return Config{
		Kubeconfig:     "kc",
		Region:         "RegionOne",
		ArgoNamespace:  "argocd",
		ArgoProject:    "proxcloud-dbaas",
		ChartRepo:      "ghcr.io/mutex-solutions/charts",
		ChartName:      "database-cluster",
		ChartVersion:   "0.1.0",
		StorageClasses: []string{"nvme"},
		Limits:         Limits{MaxCPU: 32, MaxMemoryGiB: 128, MaxStorageGiB: 2048},
		Engines: map[string]EngineOffer{
			EnginePostgreSQL: {Versions: []string{"16", "17"}, Default: "17", Replicas: []int{1, 2, 3}},
			EngineMySQL:      {Versions: []string{"8.4"}, Default: "8.4", Replicas: []int{1, 3}},
			EngineMariaDB:    {Versions: []string{"11.8"}, Default: "11.8", Replicas: []int{1, 3}},
			EngineValkey:     {Versions: []string{"9"}, Default: "9", Replicas: []int{1, 3}, Beta: true},
			EngineFerretDB:   {Versions: []string{"2"}, Default: "2", Replicas: []int{1, 2, 3}},
			EngineOpenSearch: {Versions: []string{"3.3.0"}, Default: "3.3.0", Replicas: []int{1, 3}},
			EngineKafka:      {Versions: []string{"4.2.0", "4.3.0"}, Default: "4.3.0", Replicas: []int{1, 3}},
		},
	}
}

func testSpec(engine, version string) DatabaseSpec {
	return DatabaseSpec{
		ID: "pc-d-abc12345", DisplayName: "my db", ProjectID: "p1",
		Engine: engine, Version: version, Replicas: 1,
		CPU: 2, MemoryGiB: 4, StorageGiB: 20,
		AllowedCIDRs: []string{"10.1.0.0/24"},
	}
}

func TestSpecValidate(t *testing.T) {
	cfg := testConfig()
	if err := testSpec(EnginePostgreSQL, "17").Validate(cfg); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
	cases := map[string]DatabaseSpec{}
	s := testSpec(EnginePostgreSQL, "17")
	s.Engine = "oracle"
	cases["unknown engine"] = s
	s = testSpec(EnginePostgreSQL, "99")
	cases["version off catalog"] = s
	s = testSpec(EnginePostgreSQL, "17")
	s.Replicas = 5
	cases["replicas off catalog"] = s
	s = testSpec(EnginePostgreSQL, "17")
	s.CPU = 64
	cases["cpu over limit"] = s
	s = testSpec(EnginePostgreSQL, "17")
	s.StorageGiB = 0
	cases["zero storage"] = s
	s = testSpec(EnginePostgreSQL, "17")
	s.StorageClass = "hdd"
	cases["storage class off allowlist"] = s
	s = testSpec(EnginePostgreSQL, "17")
	s.AllowedCIDRs = []string{"nope"}
	cases["bad cidr"] = s
	s = testSpec(EnginePostgreSQL, "17")
	s.AllowedCIDRs = []string{"10.1.0.7/24"} // Kubernetes 1.36 refuses it in loadBalancerSourceRanges
	cases["cidr with host bits"] = s
	s = testSpec(EngineValkey, "9")
	cases["beta without ack"] = s
	s = testSpec(EnginePostgreSQL, "17")
	s.DashboardsEnabled = true
	cases["dashboards on non-opensearch"] = s
	s = testSpec(EnginePostgreSQL, "17")
	s.ReadEndpoint = true // one instance: the "reader" would be the primary under another name
	cases["read endpoint on a single instance"] = s
	s = testSpec(EngineKafka, "4.3.0")
	s.Replicas = 3
	s.ReadEndpoint = true
	cases["read endpoint on an engine without one"] = s
	s = testSpec(EnginePostgreSQL, "17")
	s.RestoreFrom = &RestoreSource{SourceID: "pc-d-0abc1234"}
	cases["restore without an object store"] = s
	for name, spec := range cases {
		if err := spec.Validate(cfg); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
	// Beta ack lets valkey through.
	vk := testSpec(EngineValkey, "9")
	vk.BetaAck = true
	if err := vk.Validate(cfg); err != nil {
		t.Errorf("beta ack rejected: %v", err)
	}
}

func TestNames(t *testing.T) {
	if NamespaceFor("p1") != "pc-db-p1" {
		t.Fatal("NamespaceFor")
	}
	if LBServiceName("pc-d-x") != "pc-d-x-lb" {
		t.Fatal("LBServiceName")
	}
	if AuthSecretName("pc-d-x") != "pc-d-x-auth" {
		t.Fatal("AuthSecretName")
	}
	if MarkerSecretName("pc-d-x") != "pc-d-x-marker" {
		t.Fatal("MarkerSecretName")
	}
}

// TestBuildValues pins EVERY chart-values key per engine — the chart-drift tripwire (the
// database-cluster chart's values.yaml is the other half of this contract).
func TestBuildValues(t *testing.T) {
	cfg := testConfig()
	for _, engine := range []string{EnginePostgreSQL, EngineMySQL, EngineMariaDB, EngineValkey, EngineFerretDB} {
		spec := testSpec(engine, cfg.Engines[engine].Default)
		spec.StorageClass = "nvme"
		v := BuildValues(cfg, spec)
		want := map[string]any{
			"engine":        engine,
			"engineVersion": cfg.Engines[engine].Default,
			"instances":     1,
		}
		for k, w := range want {
			if v[k] != w {
				t.Errorf("%s: values[%q] = %v, want %v", engine, k, v[k], w)
			}
		}
		res := v["resources"].(map[string]any)
		if res["cpu"] != 2 || res["memoryGi"] != 4 {
			t.Errorf("%s: resources = %v", engine, res)
		}
		st := v["storage"].(map[string]any)
		if st["sizeGi"] != 20 || st["storageClassName"] != "nvme" {
			t.Errorf("%s: storage = %v", engine, st)
		}
		net := v["network"].(map[string]any)
		if len(net) != 1 {
			t.Errorf("%s: network carries only allowedCidrs, got %v", engine, net)
		}
		if cidrs := net["allowedCidrs"].([]any); len(cidrs) != 1 || cidrs[0] != "10.1.0.0/24" {
			t.Errorf("%s: allowedCidrs = %v", engine, net["allowedCidrs"])
		}
		strat := v["proxcloud"].(map[string]any)
		if strat["projectId"] != "p1" || strat["resourceId"] != spec.ID || strat["displayName"] != "my db" {
			t.Errorf("%s: proxcloud = %v", engine, strat)
		}
		// The complete top-level key set — a new key must be added HERE and in the chart.
		for k := range v {
			switch k {
			case "engine", "engineVersion", "instances", "resources", "storage", "network", "proxcloud":
			default:
				t.Errorf("%s: unexpected top-level values key %q", engine, k)
			}
		}
		// No secret-looking material may ever enter values (Application CRs are argocd-readable).
		if strings.Contains(strings.ToLower(fmt.Sprint(v)), "password") {
			t.Errorf("%s: values leak a password-like key", engine)
		}
	}
	// Default storage class stays absent (chart falls back to the cluster default).
	v := BuildValues(cfg, testSpec(EnginePostgreSQL, "17"))
	if _, has := v["storage"].(map[string]any)["storageClassName"]; has {
		t.Error("empty storage class must be omitted")
	}
}

func TestBuildApplication(t *testing.T) {
	cfg := testConfig()
	spec := testSpec(EnginePostgreSQL, "17")
	app := BuildApplication(cfg, spec, "svc-dbaas", "", BuildValues(cfg, spec))
	if digStr(app, "metadata", "name") != spec.ID || digStr(app, "metadata", "namespace") != "argocd" {
		t.Fatal("metadata name/namespace")
	}
	fins, _ := dig(app, "metadata", "finalizers").([]any)
	if len(fins) != 1 || fins[0] != "resources-finalizer.argocd.argoproj.io" {
		t.Fatal("resources-finalizer missing — delete would not cascade")
	}
	if digStr(app, "spec", "project") != "proxcloud-dbaas" {
		t.Fatal("AppProject")
	}
	if digStr(app, "spec", "source", "targetRevision") != "0.1.0" {
		t.Fatal("chart pin fallback")
	}
	if digStr(app, "spec", "destination", "namespace") != "pc-db-p1" {
		t.Fatal("destination namespace")
	}
	labels, _ := dig(app, "metadata", "labels").(map[string]any)
	if labels[LabelProject] != "p1" || labels[LabelService] != "svc-dbaas" || labels[LabelManagedBy] != ManagedByValue {
		t.Fatal("labels")
	}
	// Empty ArgoProject falls back to the guardrail project, never ArgoCD's "default".
	cfg2 := cfg
	cfg2.ArgoProject = ""
	app2 := BuildApplication(cfg2, spec, "svc", "", nil)
	if digStr(app2, "spec", "project") != "proxcloud-dbaas" {
		t.Fatal("ArgoProject fallback")
	}
}

func TestServiceCreateDelete(t *testing.T) {
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	ctx := context.Background()

	// mariadb needs the proxcloud-owned auth secret; ordering = ns+default-deny → marker →
	// auth → Application (marker FIRST: a crash mid-create converges via the sweep).
	spec := testSpec(EngineMariaDB, "11.8")
	data, err := s.CreateDatabase(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	wantOps := []string{"ns:pc-db-p1", "np:proxcloud-default-deny", "secret:" + MarkerSecretName(spec.ID), "secret:" + AuthSecretName(spec.ID), "app:" + spec.ID}
	if got := strings.Join(api.ops, ","); got != strings.Join(wantOps, ",") {
		t.Fatalf("create op order = %s, want %s", got, strings.Join(wantOps, ","))
	}
	if _, has := api.netpols[key("pc-db-p1", "proxcloud-default-deny")]; !has {
		t.Fatal("namespace default-deny must be stamped at ensure time")
	}
	db, _ := data["database"].(map[string]any)
	if db["status"] != "PENDING" || db["engine"] != EngineMariaDB {
		t.Fatalf("initial data = %v", db)
	}

	// postgres does NOT get an auth secret (CNPG mints its own).
	api2 := newFakeAPI()
	s2 := NewWithAPI(api2, testConfig(), "svc-dbaas")
	if _, err := s2.CreateDatabase(ctx, testSpec(EnginePostgreSQL, "17")); err != nil {
		t.Fatal(err)
	}
	if _, has := api2.secrets[key("pc-db-p1", AuthSecretName("pc-d-abc12345"))]; has {
		t.Fatal("postgresql must not get a proxcloud auth secret")
	}

	// Delete removes only the Application; the marker stays (the sweep owns it).
	if err := s.DeleteDatabase(ctx, "p1", spec.ID); err != nil {
		t.Fatal(err)
	}
	if _, alive := api.apps[key("argocd", spec.ID)]; alive {
		t.Fatal("application not deleted")
	}
	if _, has := api.secrets[key("pc-db-p1", MarkerSecretName(spec.ID))]; !has {
		t.Fatal("marker must survive the delete (the sweep owns it)")
	}
}

// Databases made before the prefix changed keep their ids, and everything has to go on working for both shapes.
func TestDatabaseLifeWithEitherIDShape(t *testing.T) {
	const legacy = "std-abcd1234" // the one place the old shape stays: it is what such a database is called
	for _, id := range []string{"pc-d-abcd1234", legacy} {
		t.Run(id, func(t *testing.T) {
			ctx := context.Background()
			api := newFakeAPI()
			s := NewWithAPI(api, testConfig(), "svc-dbaas")
			spec := testSpec(EngineMariaDB, "11.8")
			spec.ID = id
			if _, err := s.CreateDatabase(ctx, spec); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{MarkerSecretName(id), AuthSecretName(id)} {
				if _, has := api.secrets[key("pc-db-p1", name)]; !has || !strings.HasPrefix(name, id+"-") {
					t.Fatalf("secret %s: %v", name, api.secrets)
				}
			}
			if api.apps[key("argocd", id)] == nil || LBServiceName(id) != id+"-lb" {
				t.Fatalf("application or names: %v", api.apps)
			}
			rows, err := s.SyncProvider("r", "p1").List(ctx)
			if err != nil || len(rows) != 1 || rows[0].ExternalID != id {
				t.Fatalf("the sync sees it: %+v %v", rows, err)
			}
			// A restore names its source by id, whichever shape that has.
			if err := (RestoreSource{SourceID: id}).Validate(); err != nil {
				t.Fatalf("restore from %s: %v", id, err)
			}
			if err := s.DeleteDatabase(ctx, "p1", id); err != nil {
				t.Fatal(err)
			}
			if api.apps[key("argocd", id)] != nil {
				t.Fatal("delete")
			}
		})
	}
	for _, id := range []string{"", "not-an-id"} {
		if err := (RestoreSource{SourceID: id}).Validate(); err == nil {
			t.Fatalf("a restore from %q", id)
		}
	}
}

func TestOwnershipGuards(t *testing.T) {
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	ctx := context.Background()
	// A foreign Application (no managed-by label) must refuse delete AND patch.
	api.apps[key("argocd", "pc-d-foreign")] = map[string]any{
		"metadata": map[string]any{"name": "pc-d-foreign", "namespace": "argocd"},
		"spec":     map[string]any{},
	}
	if err := s.DeleteDatabase(ctx, "p1", "pc-d-foreign"); err == nil {
		t.Fatal("delete of unmanaged application must refuse")
	}
	if err := s.PatchDatabaseApp(ctx, "pc-d-foreign", func(map[string]any) error { return nil }); err == nil {
		t.Fatal("patch of unmanaged application must refuse")
	}
}

// A provider without the placement and fence keys applies exactly the namespace and policies it applied before.
// With them the namespace is pinned to the dbaas group, says so in its platform-role label, and gets the egress fence.
func TestEnsureProjectNamespaceStampsOnlyWhenConfigured(t *testing.T) {
	placement := kamajik8s.NamespacePlacement{
		NodeSelector: map[string]string{"node-restriction.kubernetes.io/proxcloud-node-group": "dbaas"},
		Tolerations:  []map[string]any{{"key": "proxcloud.io/node-group", "operator": "Equal", "value": "dbaas", "effect": "NoSchedule"}},
	}
	base := map[string]any{LabelProject: "p1", LabelService: "svc-dbaas", LabelManagedBy: ManagedByValue}
	withRole := map[string]any{LabelProject: "p1", LabelService: "svc-dbaas", LabelManagedBy: ManagedByValue, kamajik8s.LabelPlatformRole: "dbaas"}
	for name, tc := range map[string]struct {
		placement   kamajik8s.NamespacePlacement
		fence       bool
		labels      map[string]any
		annotations any
		ops         string
	}{
		"not configured": {kamajik8s.NamespacePlacement{}, false, base, nil, "ns:pc-db-p1,np:proxcloud-default-deny"},
		"placement": {placement, false, withRole, map[string]any{
			"scheduler.alpha.kubernetes.io/node-selector":      "node-restriction.kubernetes.io/proxcloud-node-group=dbaas",
			"scheduler.alpha.kubernetes.io/defaultTolerations": `[{"effect":"NoSchedule","key":"proxcloud.io/node-group","operator":"Equal","value":"dbaas"}]`,
		}, "ns:pc-db-p1,np:proxcloud-default-deny"},
		"egress fence": {kamajik8s.NamespacePlacement{}, true, base, nil,
			"ns:pc-db-p1,np:proxcloud-default-deny,ciliumnetworkpolicies:" + EgressFencePolicyName},
	} {
		api := newFakeAPI()
		cfg := testConfig()
		cfg.NamespacePlacement, cfg.EgressFence = tc.placement, tc.fence
		if err := NewWithAPI(api, cfg, "svc-dbaas").EnsureProjectNamespace(context.Background(), "p1"); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		meta := api.namespaces["pc-db-p1"]["metadata"].(map[string]any)
		if !reflect.DeepEqual(meta["labels"], tc.labels) || !reflect.DeepEqual(meta["annotations"], tc.annotations) {
			t.Errorf("%s: namespace metadata = %v", name, meta)
		}
		if got := strings.Join(api.ops, ","); got != tc.ops {
			t.Errorf("%s: ops = %s, want %s", name, got, tc.ops)
		}
		if _, has := api.crs["ciliumnetworkpolicies"][key("pc-db-p1", EgressFencePolicyName)]; has != tc.fence {
			t.Errorf("%s: egress fence present = %v", name, has)
		}
	}
}

// The fence admits the platform's internal backup store only, and a provider with a backup store wires the WAL
// archiver into every new PostgreSQL pod: an operator-configured store behind the fence would fill pg_wal, so that
// combination is refused when the provider is built; the platform-managed store is admitted. A platform-managed store
// without the fence still validates.
func TestConfigValidateEgressFenceWithoutBackup(t *testing.T) {
	store := BackupConfig{Endpoint: "http://s3.example.com:9000", Bucket: "dbaas-backups"}
	managed := BackupConfig{PlatformManaged: true, Endpoint: "http://objectstore-internal-svc.platform-store-internal.svc.cluster.local:9000", Bucket: "cnpg-backups", Prefix: "projects", InternalStoreNamespace: "platform-store-internal"}
	for name, tc := range map[string]struct {
		fence  bool
		backup BackupConfig
		ok     bool
	}{
		"neither":                 {false, BackupConfig{}, true},
		"fence":                   {true, BackupConfig{}, true},
		"backup":                  {false, store, true},
		"fence and backup":        {true, store, false},
		"fence and managed store": {true, managed, true},
	} {
		cfg := testConfig()
		cfg.Engines = map[string]EngineOffer{EnginePostgreSQL: {Versions: []string{"17", "18"}}}
		cfg.EgressFence, cfg.Backup = tc.fence, tc.backup
		if err := cfg.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: Validate() = %v, want ok=%v", name, err, tc.ok)
		}
	}
}

var updateGolden = flag.Bool("update", false, "rewrite testdata/egress-fence.golden.json")

// The egress fence is a security control: any change to what a database pod may reach shows up as a diff here.
// After an intended change: go test ./internal/cloud/dbaas -run TestEgressFenceGolden -update
//
// The platform-managed backup store adds TWO egress rules: the internal store's namespace on 9000/TCP (taken from
// the provider's config, never hard-coded), and the CNPG barman-cloud plugin server (cnpg-system, 9090/TCP, kept
// until the lab drill traces whether database pods call it), and nothing else. TestEgressFencePlatformBackup holds
// that shape and that the tenant store and other ports are absent.
func TestEgressFencePlatformBackup(t *testing.T) {
	cfg := platformRetentionFixture()
	cfg.Backup.InternalStoreNamespace = "platform-store-internal"
	p := egressFencePolicy("p1", "svc-dbaas", cfg)
	egress, _ := p["spec"].(map[string]any)["egress"].([]any)
	if len(egress) != 5 {
		t.Fatalf("egress rules = %d, want 5", len(egress))
	}
	wantRule := func(i int, ns, port string) {
		t.Helper()
		rule, _ := egress[i].(map[string]any)
		eps, _ := rule["toEndpoints"].([]any)
		labels, _ := eps[0].(map[string]any)["matchLabels"].(map[string]any)
		ports, _ := rule["toPorts"].([]any)
		if len(eps) != 1 || labels["k8s:io.kubernetes.pod.namespace"] != ns ||
			len(ports) != 1 || len(ports[0].(map[string]any)["ports"].([]any)) != 1 ||
			ports[0].(map[string]any)["ports"].([]any)[0].(map[string]any)["port"] != port ||
			ports[0].(map[string]any)["ports"].([]any)[0].(map[string]any)["protocol"] != "TCP" {
			t.Fatalf("rule %d = %v", i, rule)
		}
	}
	// The internal store's namespace comes from config (a non-default namespace routes too); the barman plugin
	// server is admitted in cnpg-system on 9090 (kept until the lab drill traces whether database pods call it).
	wantRule(3, "platform-store-internal", "9000")
	wantRule(4, "cnpg-system", "9090")
	// Nothing else widens: the default store namespace, the tenant store and every other port stay dropped.
	blob := fmt.Sprint(p)
	for _, bad := range []string{"objectstore-internal", "objectstore ", "objectstore\"}", "9001", "9443", "9444", "rustfs/admin"} {
		if strings.Contains(blob, bad) {
			t.Errorf("fence admits %q: %s", bad, blob)
		}
	}
	// The platform-managed backup path with a configured namespace is admitted behind the fence.
	cfg.EgressFence = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("platform-managed backup with the fence: %v", err)
	}
	// A platform-managed store without a store namespace does not validate.
	cfg.Backup.InternalStoreNamespace = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("platform-managed backup without a store namespace was accepted")
	}
	// The base bucket must leave room for "-<24-hex project id>" within the 63-character S3 limit (38 is the most).
	cfg.Backup.InternalStoreNamespace = "platform-store-internal"
	cfg.Backup.Bucket = strings.Repeat("b", 38)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a 38-character base bucket was refused: %v", err)
	}
	cfg.Backup.Bucket = strings.Repeat("b", 39)
	if err := cfg.Validate(); err == nil {
		t.Fatal("a 39-character base bucket was accepted: its project buckets would pass 63 characters")
	}
}
func TestEgressFenceGolden(t *testing.T) {
	const path = "testdata/egress-fence.golden.json"
	got, err := json.MarshalIndent(egressFencePolicy("p1", "svc-dbaas", testConfig()), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create): %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("the egress fence changed; if intended, rerun with -update.\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// A project that never had a database leaves no namespace behind; finalizeNamespace alone would keep it for good.
func TestRemoveProjectNamespace(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	if err := s.EnsureProjectNamespace(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.FinalizeOrphans(ctx, "p1"); err != nil || pending != 0 {
		t.Fatalf("%d %v", pending, err)
	}
	if _, has := api.namespaces["pc-db-p1"]; !has {
		t.Fatal("the sweep must keep an idle project's namespace")
	}
	if err := s.RemoveProjectNamespace(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if _, has := api.namespaces["pc-db-p1"]; has {
		t.Fatal("teardown removes it")
	}
	// Still in use: it stays.
	if err := s.EnsureProjectNamespace(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	api.apps[key(testConfig().ArgoNamespace, "db")] = map[string]any{"metadata": map[string]any{
		"name": "db", "labels": map[string]any{LabelProject: "p1", LabelManagedBy: ManagedByValue}}}
	if err := s.RemoveProjectNamespace(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if _, has := api.namespaces["pc-db-p1"]; !has {
		t.Fatal("an Application still there keeps the namespace")
	}
}

func TestFinalizeOrphans(t *testing.T) {
	ctx := context.Background()
	mkMarker := func(api *fakeAPI, dbID string, age time.Duration) {
		k := key("pc-db-p1", MarkerSecretName(dbID))
		api.secrets[k] = map[string]any{"metadata": map[string]any{
			"name": MarkerSecretName(dbID), "namespace": "pc-db-p1",
			"creationTimestamp": time.Now().UTC().Add(-age).Format(time.RFC3339),
			"labels":            map[string]any{LabelProject: "p1", LabelService: "svc-dbaas", LabelManagedBy: ManagedByValue},
		}}
	}

	// Fresh marker (inside grace) → pending, untouched.
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	mkMarker(api, "pc-d-new", time.Minute)
	pending, err := s.FinalizeOrphans(ctx, "p1")
	if err != nil || pending != 1 {
		t.Fatalf("grace window: pending=%d err=%v", pending, err)
	}

	// Live Application → skipped, not pending.
	api = newFakeAPI()
	s = NewWithAPI(api, testConfig(), "svc-dbaas")
	mkMarker(api, "pc-d-live", 2*time.Hour)
	api.apps[key("argocd", "pc-d-live")] = map[string]any{"metadata": map[string]any{
		"name": "pc-d-live", "namespace": "argocd",
		"labels": map[string]any{LabelProject: "p1", LabelManagedBy: ManagedByValue},
	}}
	if pending, err = s.FinalizeOrphans(ctx, "p1"); err != nil || pending != 0 {
		t.Fatalf("live app: pending=%d err=%v", pending, err)
	}
	if _, has := api.secrets[key("pc-db-p1", MarkerSecretName("pc-d-live"))]; !has {
		t.Fatal("live database's marker must stay")
	}

	// LB Service still present → cascade in flight → pending.
	api = newFakeAPI()
	s = NewWithAPI(api, testConfig(), "svc-dbaas")
	mkMarker(api, "pc-d-lb", 2*time.Hour)
	api.services[key("pc-db-p1", LBServiceName("pc-d-lb"))] = map[string]any{"metadata": map[string]any{"name": LBServiceName("pc-d-lb")}}
	if pending, err = s.FinalizeOrphans(ctx, "p1"); err != nil || pending != 1 {
		t.Fatalf("lb present: pending=%d err=%v", pending, err)
	}

	// Auth-secret delete failure → marker STAYS (it is the only retry driver), pending.
	api = newFakeAPI()
	s = NewWithAPI(api, testConfig(), "svc-dbaas")
	mkMarker(api, "pc-d-x", 2*time.Hour)
	api.secrets[key("pc-db-p1", AuthSecretName("pc-d-x"))] = map[string]any{"metadata": map[string]any{
		"name": AuthSecretName("pc-d-x"), "namespace": "pc-db-p1"}}
	api.failDelete[AuthSecretName("pc-d-x")] = true
	pending, err = s.FinalizeOrphans(ctx, "p1")
	if pending != 1 || err == nil {
		t.Fatalf("auth delete failure: pending=%d err=%v", pending, err)
	}
	if _, has := api.secrets[key("pc-db-p1", MarkerSecretName("pc-d-x"))]; !has {
		t.Fatal("marker must survive an auth-secret delete failure (retry driver)")
	}

	// Clean orphan → marker + auth reaped, ns GC'd.
	api = newFakeAPI()
	s = NewWithAPI(api, testConfig(), "svc-dbaas")
	api.namespaces["pc-db-p1"] = map[string]any{"metadata": map[string]any{
		"name": "pc-db-p1", "labels": map[string]any{LabelManagedBy: ManagedByValue}}}
	mkMarker(api, "pc-d-x", 2*time.Hour)
	api.secrets[key("pc-db-p1", AuthSecretName("pc-d-x"))] = map[string]any{"metadata": map[string]any{
		"name": AuthSecretName("pc-d-x"), "namespace": "pc-db-p1"}}
	pending, err = s.FinalizeAllOrphans(ctx)
	if err != nil || pending != 0 {
		t.Fatalf("clean orphan: pending=%d err=%v", pending, err)
	}
	if _, has := api.secrets[key("pc-db-p1", MarkerSecretName("pc-d-x"))]; has {
		t.Fatal("finished-cascade marker must be reaped")
	}
	if _, has := api.secrets[key("pc-db-p1", AuthSecretName("pc-d-x"))]; has {
		t.Fatal("auth secret must be reaped with the marker")
	}
	if _, has := api.namespaces["pc-db-p1"]; has {
		t.Fatal("emptied managed namespace must be GC'd")
	}
}

func TestSyncProviderList(t *testing.T) {
	api := newFakeAPI()
	cfg := testConfig()
	s := NewWithAPI(api, cfg, "svc-dbaas")
	ctx := context.Background()
	spec := testSpec(EnginePostgreSQL, "17")
	if _, err := s.CreateDatabase(ctx, spec); err != nil {
		t.Fatal(err)
	}
	app := api.apps[key("argocd", spec.ID)]
	app["status"] = map[string]any{
		"health": map[string]any{"status": "Healthy"},
		"sync":   map[string]any{"status": "Synced"},
	}
	api.services[key("pc-db-p1", LBServiceName(spec.ID))] = map[string]any{
		"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": "10.1.0.5"}}}},
	}
	// A terminating sibling must NOT re-enter the cache.
	api.apps[key("argocd", "pc-d-dying")] = map[string]any{
		"metadata": map[string]any{"name": "pc-d-dying", "namespace": "argocd",
			"deletionTimestamp": "2026-01-01T00:00:00Z",
			"labels":            map[string]any{LabelProject: "p1", LabelManagedBy: ManagedByValue}},
		"spec": map[string]any{},
	}
	rows, err := s.SyncProvider("RegionOne", "p1").List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d (terminating app must be skipped)", len(rows))
	}
	db, _ := rows[0].Data["database"].(map[string]any)
	if db["status"] != "READY" || db["endpoint"] != "10.1.0.5" || db["port"] != 5432 {
		t.Fatalf("data = %v", db)
	}
	if db["engine"] != EnginePostgreSQL || db["version"] != "17" || db["replicas"] != 1 {
		t.Fatalf("spec read-back = %v", db)
	}
	if rows[0].Type != "DATABASE_CLUSTER" || rows[0].ExternalID != spec.ID || rows[0].Region != "RegionOne" {
		t.Fatalf("row = %+v", rows[0])
	}
	// Degraded maps through; missing health = PENDING.
	app["status"] = map[string]any{"health": map[string]any{"status": "Degraded"}}
	rows, _ = s.SyncProvider("RegionOne", "p1").List(ctx)
	if db, _ := rows[0].Data["database"].(map[string]any); db["status"] != "DEGRADED" {
		t.Fatal("Degraded map")
	}
	delete(app, "status")
	rows, _ = s.SyncProvider("RegionOne", "p1").List(ctx)
	if db, _ := rows[0].Data["database"].(map[string]any); db["status"] != "PENDING" {
		t.Fatal("no-health map")
	}
}

// The figure is in the API reference, the guides and a tool description (what the grace does to the rows:
// TestDatabaseRowGraceIsTwoMinutes, test/integration).
func TestSyncProviderVanishGrace(t *testing.T) {
	if (&DatabaseSyncProvider{}).VanishGrace() != 2*time.Minute {
		t.Fatal("the DATABASE_CLUSTER reconcile must have the two-minute vanish grace")
	}
}

// The drill of 0.10.1-rc.2: a database was created while the one database node had no CPU left, and stood at
// PROGRESSING without a word for twelve minutes. The row now carries the scheduler's reason while a pod of the
// database cannot be placed: of this database only, and not once it is ready.
func TestSyncProviderSaysWhyADatabaseIsNotScheduled(t *testing.T) {
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	ctx := context.Background()
	spec := testSpec(EnginePostgreSQL, "17")
	if _, err := s.CreateDatabase(ctx, spec); err != nil {
		t.Fatal(err)
	}
	app := api.apps[key("argocd", spec.ID)]
	app["status"] = map[string]any{"health": map[string]any{"status": "Progressing"}, "sync": map[string]any{"status": "Synced"}}
	pod := func(name, phase, reason, msg string) {
		api.pods[key("pc-db-p1", name)] = map[string]any{"metadata": map[string]any{"name": name, "namespace": "pc-db-p1"},
			"status": map[string]any{"phase": phase, "conditions": []any{map[string]any{"type": "PodScheduled", "status": "False", "reason": reason, "message": msg}}}}
	}
	message := func() any {
		rows, err := s.SyncProvider("RegionOne", "p1").List(ctx)
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows %v, %v", rows, err)
		}
		return rows[0].Data["database"].(map[string]any)["status_message"]
	}
	if got := message(); got != nil {
		t.Fatalf("no pod yet: %v", got)
	}
	// Another database's pod in the same namespace, whose id starts with this one's, is not this database's.
	pod(spec.ID+"0-1-initdb", "Pending", "Unschedulable", "0/4 nodes are available: 4 Insufficient memory.")
	if got := message(); got != nil {
		t.Fatalf("another database's pod: %v", got)
	}
	pod(spec.ID+"-1-initdb", "Pending", "Unschedulable",
		"0/4 nodes are available: 1 Insufficient cpu, 3 node(s) didn't match Pod's node affinity/selector. preemption: 0/4 nodes are available: 4 Preemption is not helpful for scheduling.")
	got, _ := message().(string)
	if !strings.Contains(got, "pod "+spec.ID+"-1-initdb cannot be scheduled (0/4 nodes are available: 1 Insufficient cpu, 3 node(s) didn't match Pod's node affinity/selector.)") ||
		strings.Contains(got, "preemption") {
		t.Fatalf("status_message = %q", got)
	}
	// Whether a node is on its way, or none can come, is not known here: the text promises neither.
	if !strings.Contains(got, "If this location adds nodes by itself, one may be on its way") || !strings.Contains(got, "if that does not help, ask your operator") || strings.Contains(got, "frees it") {
		t.Fatalf("what comes next: %q", got)
	}
	app["status"] = map[string]any{"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "Synced"}}
	if got := message(); got != nil {
		t.Fatalf("a ready database: %v", got)
	}
}

// TestConnectionSecretContract pins the per-engine secret tuple — the chart templates are the
// other half of this contract; a rename on either side must fail here.
func TestConnectionSecretContract(t *testing.T) {
	cases := []struct {
		engine, name, userKey, passKey, dbKey string
		port                                  int
		defUser, defDB                        string
	}{
		// The exposed postgres account is the SUPERUSER (chart sets enableSuperuserAccess); the
		// database name is fixed, not read off that secret.
		{EnginePostgreSQL, "pc-d-1-superuser", "username", "password", "", 5432, "", "app"},
		{EngineFerretDB, "pc-d-1-pg-app", "username", "password", "dbname", 27017, "", ""},
		{EngineMySQL, "pc-d-1-secrets", "", "root", "", 3306, "root", ""},
		{EngineMariaDB, "pc-d-1-auth", "", "password", "", 3306, "app", "app"},
		// valkey's exposed account is the `default` ACL user the chart wires to <id>-auth.
		{EngineValkey, "pc-d-1-auth", "", "password", "", 6379, "default", ""},
		{EngineOpenSearch, "pc-d-1-admin-password", "username", "password", "", 9200, "", ""},
		{EngineKafka, "pc-d-1-auth", "", "password", "", 9094, "pc-d-1-app", ""},
	}
	for _, c := range cases {
		name, uk, pk, dk := ConnectionSecret(c.engine, "pc-d-1")
		if name != c.name || uk != c.userKey || pk != c.passKey || dk != c.dbKey {
			t.Errorf("%s: got (%s,%s,%s,%s)", c.engine, name, uk, pk, dk)
		}
		if Port(c.engine) != c.port {
			t.Errorf("%s: port %d", c.engine, Port(c.engine))
		}
		if DefaultUser(c.engine, "pc-d-1") != c.defUser || DefaultDB(c.engine) != c.defDB {
			t.Errorf("%s: defaults (%s,%s)", c.engine, DefaultUser(c.engine, "pc-d-1"), DefaultDB(c.engine))
		}
	}
	// Databases predating the superuser switch keep working off the scoped app role.
	if n, uk, pk, dk := PriorConnectionSecret(EnginePostgreSQL, "pc-d-1"); n != "pc-d-1-app" || uk != "username" || pk != "password" || dk != "dbname" {
		t.Errorf("postgres fallback = (%s,%s,%s,%s)", n, uk, pk, dk)
	}
	for _, e := range []string{EngineMySQL, EngineMariaDB, EngineValkey, EngineOpenSearch, EngineKafka, EngineFerretDB} {
		if n, _, _, _ := PriorConnectionSecret(e, "pc-d-1"); n != "" {
			t.Errorf("%s must have no fallback, got %s", e, n)
		}
	}
	if !NeedsAuthSecret(EngineMariaDB) || !NeedsAuthSecret(EngineValkey) || !NeedsAuthSecret(EngineKafka) ||
		NeedsAuthSecret(EnginePostgreSQL) || NeedsAuthSecret(EngineMySQL) || NeedsAuthSecret(EngineOpenSearch) {
		t.Fatal("NeedsAuthSecret set")
	}
	if LBServiceNameFor(EngineKafka, "pc-d-1") != "pc-d-1-kafka-external-bootstrap" ||
		LBServiceNameFor(EnginePostgreSQL, "pc-d-1") != "pc-d-1-lb" {
		t.Fatal("LBServiceNameFor")
	}
}

func TestConnectionInfo(t *testing.T) {
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	ctx := context.Background()
	spec := testSpec(EnginePostgreSQL, "17")
	if _, err := s.CreateDatabase(ctx, spec); err != nil {
		t.Fatal(err)
	}
	// Not ready: no secret yet.
	if _, err := s.ConnectionInfo(ctx, "p1", spec.ID); err == nil {
		t.Fatal("expected not-ready before the operator mints the secret")
	}
	// CNPG mints the superuser secret; LB gets its address.
	api.secretData[key("pc-db-p1", spec.ID+"-superuser")] = map[string][]byte{
		"username": []byte("postgres"), "password": []byte("s3cr3t"), "dbname": []byte("postgres"),
	}
	api.secrets[key("pc-db-p1", spec.ID+"-superuser")] = map[string]any{"metadata": map[string]any{"name": spec.ID + "-superuser"}}
	api.services[key("pc-db-p1", LBServiceName(spec.ID))] = map[string]any{
		"status": map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": "10.1.0.9"}}}},
	}
	info, err := s.ConnectionInfo(ctx, "p1", spec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Host != "10.1.0.9" || info.Port != 5432 || info.Username != "postgres" || info.Password != "s3cr3t" || info.DBName != "app" {
		t.Fatalf("info = %+v", info)
	}
	if info.URI != "postgresql://postgres:s3cr3t@10.1.0.9:5432/app" {
		t.Fatalf("uri = %s", info.URI)
	}
}

func TestResetPassword(t *testing.T) {
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	ctx := context.Background()
	spec := testSpec(EngineMariaDB, "11.8")
	if _, err := s.CreateDatabase(ctx, spec); err != nil {
		t.Fatal(err)
	}
	before := string(api.secretData[key("pc-db-p1", AuthSecretName(spec.ID))]["password"])
	pw, err := s.ResetPassword(ctx, "p1", spec.ID, EngineMariaDB)
	if err != nil {
		t.Fatal(err)
	}
	after := string(api.secretData[key("pc-db-p1", AuthSecretName(spec.ID))]["password"])
	if pw == "" || pw == before || after != pw {
		t.Fatalf("reset: before=%q pw=%q after=%q", before, pw, after)
	}
	// The rotation must be a DATA-ONLY patch: the proxcloud ownership labels applied at create
	// survive (an SSA re-apply under the same field manager would retract them).
	auth := api.secrets[key("pc-db-p1", AuthSecretName(spec.ID))]
	if digStr(auth, "metadata", "labels", LabelManagedBy) != ManagedByValue {
		t.Fatal("reset stripped the ownership labels off the proxcloud-owned auth secret")
	}
	if _, err := s.ResetPassword(ctx, "p1", spec.ID, "oracle"); err == nil {
		t.Fatal("unknown engine must refuse")
	}
}

// TestResetPasswordOperatorOwned pins the CNPG case that killed the SSA approach: the app
// secret is OPERATOR-minted with the immutable type kubernetes.io/basic-auth — the rotation
// must merge-patch only the password key (an ApplySecret would 422 on the type), and a
// not-yet-minted secret must read as "not ready", never be SSA-created under the operator.
func TestResetPasswordOperatorOwned(t *testing.T) {
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	ctx := context.Background()
	spec := testSpec(EnginePostgreSQL, "17")
	if _, err := s.CreateDatabase(ctx, spec); err != nil {
		t.Fatal(err)
	}
	// Not minted yet → not-ready, and NO secret may appear as a side effect.
	if _, err := s.ResetPassword(ctx, "p1", spec.ID, EnginePostgreSQL); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("pre-mint reset must be not-ready, got %v", err)
	}
	if _, has := api.secrets[key("pc-db-p1", spec.ID+"-app")]; has {
		t.Fatal("reset must never create the operator's secret")
	}
	// CNPG mints the basic-auth secret.
	k := key("pc-db-p1", spec.ID+"-app")
	api.secrets[k] = map[string]any{"metadata": map[string]any{
		"name": spec.ID + "-app", "namespace": "pc-db-p1",
		"labels": map[string]any{"cnpg.io/cluster": spec.ID},
	}}
	api.secretTypes[k] = "kubernetes.io/basic-auth"
	api.secretData[k] = map[string][]byte{"username": []byte("app"), "password": []byte("old"), "dbname": []byte("app")}
	pw, err := s.ResetPassword(ctx, "p1", spec.ID, EnginePostgreSQL)
	if err != nil {
		t.Fatalf("rotation on a basic-auth secret must merge-patch, not SSA: %v", err)
	}
	if string(api.secretData[k]["password"]) != pw || string(api.secretData[k]["username"]) != "app" {
		t.Fatalf("only the password key may change: %v", api.secretData[k])
	}
	if api.secretTypes[k] != "kubernetes.io/basic-auth" {
		t.Fatal("secret type must be untouched")
	}
	if digStr(api.secrets[k], "metadata", "labels", "cnpg.io/cluster") != spec.ID {
		t.Fatal("operator labels must be untouched")
	}
}

func TestValidateUpgradePath(t *testing.T) {
	ok := [][2]string{{"16", "17"}, {"10.11", "11.4"}, {"8.4", "9.0"}, {"9.6", "10"}, {"2.5", "2.6"}}
	for _, c := range ok {
		if err := ValidateUpgradePath(c[0], c[1]); err != nil {
			t.Errorf("%s→%s must be allowed: %v", c[0], c[1], err)
		}
	}
	bad := [][2]string{{"17", "16"}, {"11.4", "10.11"}, {"17", "17"}, {"10", "9.6"}, {"x", "17"}, {"17", ""}}
	for _, c := range bad {
		if err := ValidateUpgradePath(c[0], c[1]); err == nil {
			t.Errorf("%s→%s must be refused", c[0], c[1])
		}
	}
}

func TestSetChartVersionAndPins(t *testing.T) {
	api := newFakeAPI()
	s := NewWithAPI(api, testConfig(), "svc-dbaas")
	ctx := context.Background()
	spec := testSpec(EnginePostgreSQL, "17")
	if _, err := s.CreateDatabase(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := s.SetChartVersion(ctx, spec.ID, "0.2.0"); err != nil {
		t.Fatal(err)
	}
	pins, err := s.ListDatabasePins(ctx)
	if err != nil || len(pins) != 1 {
		t.Fatalf("pins=%v err=%v", pins, err)
	}
	if pins[0].ChartVersion != "0.2.0" || pins[0].Engine != EnginePostgreSQL || pins[0].ProjectID != "p1" {
		t.Fatalf("pin = %+v", pins[0])
	}
	if err := s.SetChartVersion(ctx, spec.ID, ""); err == nil {
		t.Fatal("empty version must refuse")
	}
	// Never a step back, by the version's order and not by its text, and never to what cannot be compared.
	pin := func() string {
		return digStr(api.apps[key("argocd", spec.ID)], "spec", "source", "targetRevision")
	}
	for _, tc := range []struct {
		to    string
		taken bool
	}{{"0.10.0", true}, {"0.9.0", false}, {"0.10.0-rc.1", false}, {"0.10.0", true},
		{"local-build", false}, {"0.10.x", false}, {"0.11", false}, {">=0.10.0", false}, {"0.1.0", false}, {"v0.10.1", true}, {"0.10.1+build.2", true}} {
		before := pin()
		err := s.SetChartVersion(ctx, spec.ID, tc.to)
		if want := map[bool]string{true: tc.to, false: before}[tc.taken]; (err == nil) != tc.taken || !tc.taken && !isConflict(err) || pin() != want {
			t.Errorf("from %s to %s: %v, now %s", before, tc.to, err, pin())
		}
	}
	// A pin that names no version counts as the one ArgoCD resolved it to; without that the database stays where it is.
	app := api.apps[key("argocd", spec.ID)]
	for _, tc := range []struct {
		compared, revision, to string
		taken                  bool
	}{{"0.6.x", "0.6.3", "0.6.2", false}, {"0.6.x", "0.6.3", "0.6.3", true}, {"0.6.x", "", "0.7.0", false}, {"0.5.x", "0.5.9", "0.7.0", false}} {
		dig(app, "spec", "source").(map[string]any)["targetRevision"] = "0.6.x"
		app["status"] = map[string]any{"sync": map[string]any{"revision": tc.revision, "comparedTo": map[string]any{"source": map[string]any{"targetRevision": tc.compared}}}}
		err := s.SetChartVersion(ctx, spec.ID, tc.to)
		if want := map[bool]string{true: tc.to, false: "0.6.x"}[tc.taken]; (err == nil) != tc.taken || !tc.taken && !isConflict(err) || pin() != want {
			t.Errorf("0.6.x, resolved to %q for %s, to %s: %v, now %s", tc.revision, tc.compared, tc.to, err, pin())
		}
		app = api.apps[key("argocd", spec.ID)]
	}
	// The patch re-applies FULL metadata (finalizer survives).
	fins, _ := dig(app, "metadata", "finalizers").([]any)
	if len(fins) != 1 {
		t.Fatal("patch dropped the resources-finalizer")
	}
}

// revisionAPI is an API server that counts an object's revisions and refuses a write over an older one.
type revisionAPI struct{ copyReadAPI }

func (a revisionAPI) ApplyApplication(ctx context.Context, app map[string]any) error {
	meta := app["metadata"].(map[string]any)
	live, _ := a.apps[key(digStr(meta, "namespace"), digStr(meta, "name"))]["metadata"].(map[string]any)
	if rv := digStr(meta, "resourceVersion"); rv != "" && (rv != digStr(live, "resourceVersion") || digStr(meta, "uid") != digStr(live, "uid")) {
		return &kamajik8s.APIError{Status: 409, Message: "the object has been modified"}
	}
	meta["uid"], meta["resourceVersion"] = "u", digStr(live, "resourceVersion")+"1"
	return a.fakeAPI.ApplyApplication(ctx, app)
}

// A change writes the whole spec back. One that read the database before another replica moved it to a newer chart is
// refused, without a backup store and on each kind of one: it would take the chart back.
func TestStaleChangeDoesNotUndoAnother(t *testing.T) {
	platform := platformRetentionFixture()
	own := platformRetentionFixture()
	own.Backup.PlatformManaged = false
	for name, cfg := range map[string]Config{"no store": testConfig(), "an operator's store": own, "the platform's store": platform} {
		api, spec := newFakeAPI(), testSpec(EngineMariaDB, "11.8")
		cfg.ChartVersion = "0.6.2"
		s := NewWithAPI(revisionAPI{copyReadAPI{api}}, cfg, "svc")
		if _, err := s.CreateDatabase(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		resize := func(meanwhile func()) error {
			return s.PatchDatabaseAction(t.Context(), spec.ID, "RESIZE", func(values map[string]any) error {
				meanwhile()
				values["resources"] = map[string]any{"cpu": 4, "memoryGi": 8}
				return nil
			})
		}
		err := resize(func() {
			if err := s.SetChartVersion(t.Context(), spec.ID, "0.7.0"); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		})
		app := func() map[string]any { return api.apps[key("argocd", spec.ID)] }
		if !isConflict(err) || digStr(app(), "spec", "source", "targetRevision") != "0.7.0" {
			t.Errorf("%s: the stale resize: %v, now chart %s", name, err, digStr(app(), "spec", "source", "targetRevision"))
		}
		if err := resize(func() {}); err != nil || digStr(app(), "spec", "source", "targetRevision") != "0.7.0" {
			t.Errorf("%s: the resize again: %v", name, err)
		}
	}
}

// A sync that waits for the database to be healthy does not read a newer spec, so a change ends it, once the change is
// stored. An unchanged spec must not: ArgoCD does not repeat an ended sync of the same spec.
func TestPatchEndsTheRunningSync(t *testing.T) {
	for _, tc := range []struct {
		name, phase string
		cpu         int
		fail        bool
		want        []string
	}{
		{"a change under a running sync", "Running", 4, false, []string{"app:pc-d-1a2b3c4d", "endsync:pc-d-1a2b3c4d@2026-12-22T10:00:00Z"}},
		{"nothing changed", "Running", 2, false, []string{"app:pc-d-1a2b3c4d"}},
		{"no sync runs", "Succeeded", 4, false, []string{"app:pc-d-1a2b3c4d"}},
		{"the change is refused", "Running", 4, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, spec := newFakeAPI(), testSpec(EnginePostgreSQL, "17")
			spec.ID, spec.CPU = "pc-d-1a2b3c4d", 2
			s := NewWithAPI(copyReadAPI{api}, testConfig(), "svc-dbaas")
			if _, err := s.CreateDatabase(t.Context(), spec); err != nil {
				t.Fatal(err)
			}
			api.apps[key("argocd", spec.ID)]["status"] = map[string]any{"operationState": map[string]any{"phase": tc.phase, "startedAt": "2026-12-22T10:00:00Z"}}
			api.ops, api.failApply = nil, tc.fail
			err := s.PatchDatabaseValues(t.Context(), spec.ID, func(values map[string]any) error {
				values["resources"].(map[string]any)["cpu"] = tc.cpu
				return nil
			})
			if (err != nil) != tc.fail || !slices.Equal(api.ops, tc.want) {
				t.Fatalf("%v: %v, want %v", err, api.ops, tc.want)
			}
		})
	}
}

// ArgoCD starts no delete while a sync runs, and the sync of a database that never gets healthy does not end by itself:
// the delete ends it, after the Application is marked deleted (before, ArgoCD could start the next one). The sweep does it
// again for one that is still there.
func TestDeleteEndsTheRunningSync(t *testing.T) {
	for phase, end := range map[string][]string{"Running": {"endsync:pc-d-1@2026-12-22T10:00:00Z"}, "Succeeded": nil, "": nil} {
		api := newFakeAPI()
		s := NewWithAPI(api, testConfig(), "svc-dbaas")
		labels := map[string]any{LabelProject: "p1", LabelService: "svc-dbaas", LabelManagedBy: ManagedByValue}
		app := map[string]any{
			"metadata": map[string]any{"name": "pc-d-1", "namespace": "argocd", "labels": labels},
			"status":   map[string]any{"operationState": map[string]any{"phase": phase, "startedAt": "2026-12-22T10:00:00Z"}},
		}
		api.apps[key("argocd", "pc-d-1")] = app
		if err := s.DeleteDatabase(t.Context(), "p1", "pc-d-1"); err != nil || !slices.Equal(api.ops, append([]string{"delapp:pc-d-1"}, end...)) {
			t.Errorf("delete, sync %q: %v (%v)", phase, api.ops, err)
		}

		api.ops = nil
		app["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-22T10:05:00Z"
		api.apps[key("argocd", "pc-d-1")] = app
		api.secrets[key("pc-db-p1", MarkerSecretName("pc-d-1"))] = map[string]any{"metadata": map[string]any{
			"name": MarkerSecretName("pc-d-1"), "namespace": "pc-db-p1", "creationTimestamp": "2026-12-22T09:00:00Z", "labels": labels}}
		if n, err := s.FinalizeAllOrphans(t.Context()); err != nil || n != 1 || !slices.Equal(api.ops, end) {
			t.Errorf("sweep, sync %q: %d pending, %v (%v)", phase, n, api.ops, err)
		}
	}
}

// The row carries the live wait of a planned restart, which a platform upgrade sets on a database that keeps its chart, and
// how many instances are ready beside the number asked for: a scale-up that is not there yet is no high availability.
func TestSyncProviderShutdownWait(t *testing.T) {
	for engine, cluster := range map[string]string{EnginePostgreSQL: "", EngineFerretDB: "-pg", EngineMySQL: ""} {
		api := newFakeAPI()
		s := NewWithAPI(api, testConfig(), "svc-dbaas")
		spec := testSpec(engine, testConfig().Engines[engine].Default)
		if _, err := s.CreateDatabase(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		read := func(field string) any {
			rows, err := s.SyncProvider("RegionOne", "p1").List(t.Context())
			if err != nil || len(rows) != 1 {
				t.Fatalf("rows %v, %v", rows, err)
			}
			return rows[0].Data["database"].(map[string]any)[field]
		}
		if wait, ready := read("shutdown_wait_seconds"), read("replicas_ready"); wait != nil || ready != nil {
			t.Errorf("%s, no Cluster read: %v, %v ready", engine, wait, ready)
		}
		name := spec.ID + cluster
		api.crs["clusters"] = map[string]map[string]any{key("pc-db-p1", name): {
			"metadata": map[string]any{"name": name}, "spec": map[string]any{"smartShutdownTimeout": 180.0}}}
		cluster := api.crs["clusters"][key("pc-db-p1", name)]
		for _, ready := range []float64{0, 1} {
			if ready > 0 {
				cluster["status"] = map[string]any{"readyInstances": ready}
			}
			wait, got := read("shutdown_wait_seconds"), read("replicas_ready")
			if engine == EngineMySQL && (wait != nil || got != nil) || engine != EngineMySQL && (wait != 180.0 || got != ready) {
				t.Errorf("%s: wait %v, %v ready, want %v", engine, wait, got, ready)
			}
		}
		if got := read("replicas"); got != spec.Replicas {
			t.Errorf("%s: %v replicas asked for, want %d", engine, got, spec.Replicas)
		}
	}
}

// TestStorageClassNeverCapacity pins the storage rule: the capacity tier (HDD NFS) is never
// offered to a database — a spec naming it is rejected even when the provider config lists it.
func TestStorageClassNeverCapacity(t *testing.T) {
	for name, want := range map[string]bool{
		"capacity": true, "capacity-nfs": true, "capacity-": true,
		"nvme": false, "capacitor": false, "my-capacity": false, "": false,
	} {
		if got := CapacityClass(name); got != want {
			t.Errorf("CapacityClass(%q) = %v, want %v", name, got, want)
		}
	}
	cfg := testConfig()
	cfg.StorageClasses = []string{"nvme", "capacity", "capacity-nfs"}
	for _, class := range []string{"capacity", "capacity-nfs"} {
		spec := testSpec(EnginePostgreSQL, "17")
		spec.StorageClass = class
		if err := spec.Validate(cfg); err == nil {
			t.Errorf("storage class %q must be rejected even when allow-listed", class)
		}
	}
	spec := testSpec(EnginePostgreSQL, "17")
	spec.StorageClass = "nvme"
	if err := spec.Validate(cfg); err != nil {
		t.Errorf("nvme rejected: %v", err)
	}
}

// TestBuildValuesNetworkAndScheduling pins the MetalLB address pool and the zone spread key:
// addressPool rides network.*, zoneKey rides scheduling.* — both only when configured, so the
// chart defaults (any auto-assign pool, topology.kubernetes.io/zone) stand otherwise.
func TestBuildValuesNetworkAndScheduling(t *testing.T) {
	cfg := testConfig()
	spec := testSpec(EnginePostgreSQL, "17")
	v := BuildValues(cfg, spec)
	if _, has := v["scheduling"]; has {
		t.Errorf("no scheduling config → no scheduling block, got %v", v["scheduling"])
	}
	if _, has := v["network"].(map[string]any)["addressPool"]; has {
		t.Error("no pool configured → no addressPool key")
	}

	cfg.LBAddressPool = "dbaas-services"
	cfg.ZoneKey = "kubernetes.io/hostname"
	cfg.NodeSelector = map[string]string{"node-role": "database"}
	cfg.Tolerations = []map[string]any{{"key": "dedicated", "operator": "Equal", "value": "database", "effect": "NoSchedule"}}
	spec.ReadEndpoint = true
	spec.Replicas = 3
	v = BuildValues(cfg, spec)
	net := v["network"].(map[string]any)
	if net["addressPool"] != "dbaas-services" || net["readEndpoint"] != true {
		t.Errorf("network = %v", net)
	}
	for _, banned := range []string{"networkId", "subnetId", "memberSubnetId"} {
		if _, has := net[banned]; has {
			t.Errorf("network.%s must not exist: nothing is placed on a tenant network", banned)
		}
	}
	sch := v["scheduling"].(map[string]any)
	if sch["zoneKey"] != "kubernetes.io/hostname" {
		t.Errorf("scheduling.zoneKey = %v", sch["zoneKey"])
	}
	if sel := sch["nodeSelector"].(map[string]any); sel["node-role"] != "database" {
		t.Errorf("nodeSelector = %v", sel)
	}
	if tol := sch["tolerations"].([]any); len(tol) != 1 {
		t.Errorf("tolerations = %v", tol)
	}
}

// TestCreateDatabaseNeedsNoTenantNetwork drives create end to end with a pool configured: no
// network leg, the Application carries the pool, marker first.
func TestCreateDatabaseNeedsNoTenantNetwork(t *testing.T) {
	api := newFakeAPI()
	cfg := testConfig()
	cfg.LBAddressPool = "dbaas-services"
	s := NewWithAPI(api, cfg, "svc-dbaas")
	spec := testSpec(EnginePostgreSQL, "17")
	if _, err := s.CreateDatabase(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	app := api.apps[key("argocd", spec.ID)]
	if got := digStr(app, "spec", "source", "helm", "valuesObject", "network", "addressPool"); got != "dbaas-services" {
		t.Fatalf("addressPool on the Application = %q", got)
	}
}

// TestFinalizeReapsDatabaseSecrets: a deleted database leaves nothing behind — its backup
// credentials, customer-user passwords and BYO certificate go with the marker, while a sibling
// database's secrets (which share the namespace) are untouched.
func TestFinalizeReapsDatabaseSecrets(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI()
	cfg := testConfig()
	cfg.Backup = BackupConfig{Endpoint: "http://s3.example.com:9000", Bucket: "b", AccessKey: "a", SecretKey: "s"}
	s := NewWithAPI(api, cfg, "svc-dbaas")
	s.finalizeGrace = 0
	gone, kept := testSpec(EnginePostgreSQL, "17"), testSpec(EnginePostgreSQL, "17")
	kept.ID = "pc-d-keep0001"
	for _, spec := range []DatabaseSpec{gone, kept} {
		if _, err := s.CreateDatabase(ctx, spec); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{UserSecretName(spec.ID, "alice_b"), CustomTLSSecretName(spec.ID)} {
			if err := api.ApplySecret(ctx, "pc-db-p1", name, map[string]string{"k": "v"},
				map[string]string{LabelProject: "p1", LabelService: "svc-dbaas", LabelManagedBy: ManagedByValue}, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, has := api.secrets[key("pc-db-p1", BackupSecretName(gone.ID))]; !has {
		t.Fatal("create must write the backup credential Secret")
	}
	delete(api.apps, key("argocd", gone.ID)) // the delete cascade finished
	if _, err := s.FinalizeOrphans(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{MarkerSecretName(gone.ID), BackupSecretName(gone.ID), UserSecretName(gone.ID, "alice_b"), CustomTLSSecretName(gone.ID)} {
		if _, has := api.secrets[key("pc-db-p1", name)]; has {
			t.Errorf("secret %s outlived its database", name)
		}
	}
	for _, name := range []string{MarkerSecretName(kept.ID), BackupSecretName(kept.ID), UserSecretName(kept.ID, "alice_b"), CustomTLSSecretName(kept.ID)} {
		if _, has := api.secrets[key("pc-db-p1", name)]; !has {
			t.Errorf("sibling secret %s must stay", name)
		}
	}
}

// The settings of mysql and mariadb that are read as a fraction of a second are offered as "float" too.
func TestFractionalSecondsAreOfferedAsFloat(t *testing.T) {
	for _, c := range []struct{ engine, name, fraction string }{
		{EngineMySQL, "long_query_time", "0.5"},
		{EngineMariaDB, "long_query_time", "0.5"},
		{EngineMariaDB, "max_statement_time", "0.25"},
	} {
		if err := ValidateParameters(c.engine, map[string]string{c.name: c.fraction}); err != nil {
			t.Errorf("%s %s=%s rejected: %v", c.engine, c.name, c.fraction, err)
		}
		for _, p := range ParamsFor(c.engine) {
			if p.Name == c.name && p.Kind != "float" {
				t.Errorf("%s %s is offered as %q, want float", c.engine, c.name, p.Kind)
			}
		}
	}
}

// A numeric value is a plain decimal, and an int or a duration a whole one. strconv.ParseFloat
// alone took NaN, 1_0 (as 10), 1e-400 (as 0), an exponent, hex and a fraction for an int.
func TestValidateParametersNumbers(t *testing.T) {
	pg, my, kafka := EnginePostgreSQL, EngineMySQL, EngineKafka
	for _, c := range []struct {
		engine, name, value string
		ok                  bool
	}{
		{pg, "max_connections", "200", true},
		{pg, "log_min_duration_statement", "-1", true},
		{pg, "statement_timeout", "0", true},
		{pg, "statement_timeout", "100", true},
		{pg, "random_page_cost", "1.1", true},
		{pg, "random_page_cost", "4", true},
		{pg, "autovacuum_vacuum_scale_factor", "0.05", true},
		{my, "long_query_time", "0.5", true},
		{kafka, "log.retention.ms", "604800000", true},
		{pg, "work_mem", "4MB", true},
		{pg, "work_mem", "1.5MB", true},
		{pg, "work_mem", "65536", true},

		{pg, "random_page_cost", "NaN", false},
		{pg, "random_page_cost", "nan", false},
		{pg, "autovacuum_vacuum_scale_factor", "Infinity", false},
		{pg, "random_page_cost", "1_0", false},
		{pg, "autovacuum_vacuum_scale_factor", "1e-400", false},
		{pg, "random_page_cost", "1e0", false},
		{pg, "random_page_cost", "0x1p1", false},
		{pg, "random_page_cost", "+2", false},
		{pg, "autovacuum_vacuum_scale_factor", ".5", false},
		{pg, "random_page_cost", "2.", false},
		{pg, "max_connections", "200.5", false},
		{pg, "max_connections", "200.0", false},
		{pg, "autovacuum_max_workers", "2.5", false},
		{pg, "statement_timeout", "1.5", false},
		{my, "wait_timeout", "28800.5", false},
		{kafka, "log.retention.ms", "1e10", false},
		{pg, "work_mem", "NaNMB", false},
		{pg, "work_mem", "1_0MB", false},
		{pg, "work_mem", "1e1MB", false},
		{pg, "max_connections", "0100", false},
		{pg, "max_connections", "0999", false},
		{pg, "random_page_cost", "01.5", false},
		{pg, "work_mem", "010MB", false},
	} {
		err := ValidateParameters(c.engine, map[string]string{c.name: c.value})
		if (err == nil) != c.ok {
			t.Errorf("%s %s=%q: err=%v, want ok=%v", c.engine, c.name, c.value, err, c.ok)
		}
	}
}

func TestValidateParameters(t *testing.T) {
	if err := ValidateParameters(EnginePostgreSQL, map[string]string{"max_connections": "200", "shared_buffers": "1GB"}); err != nil {
		t.Fatalf("valid set rejected: %v", err)
	}
	for name, params := range map[string]map[string]string{
		"not tunable (operator-owned)": {"wal_level": "logical"},
		"out of range":                 {"max_connections": "1"},
		"injection":                    {"work_mem": "4MB\n[mysqld]\nlog_bin=OFF"},
		"not a size":                   {"shared_buffers": "lots"},
		"not a fraction":               {"random_page_cost": "fast"},
		"fraction out of range":        {"autovacuum_vacuum_scale_factor": "1.5"},
	} {
		if err := ValidateParameters(EnginePostgreSQL, params); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}
	// The two fractional settings are offered as "float", so a client that types by kind sends 1.1 and not 1.
	if err := ValidateParameters(EnginePostgreSQL, map[string]string{"random_page_cost": "1.1", "autovacuum_vacuum_scale_factor": "0.05"}); err != nil {
		t.Fatalf("fractions rejected: %v", err)
	}
	for _, p := range ParamsFor(EnginePostgreSQL) {
		if (p.Name == "random_page_cost" || p.Name == "autovacuum_vacuum_scale_factor") && p.Kind != "float" {
			t.Errorf("%s is offered as %q, want float", p.Name, p.Kind)
		}
	}
	if err := ValidateParameters(EngineFerretDB, map[string]string{"max_connections": "200"}); err == nil {
		t.Error("ferretdb has no tunables")
	}
	if !ParametersNeedRestart(EnginePostgreSQL, map[string]string{"max_connections": "200"}) ||
		ParametersNeedRestart(EnginePostgreSQL, map[string]string{"work_mem": "8MB"}) {
		t.Error("restart flag")
	}
}

// A size below 1 on a provider without a maximum is not "1..1": that reads as if only 1 were allowed.
func TestSpecValidateLimitText(t *testing.T) {
	cfg := testConfig()
	cfg.Limits = Limits{}
	s := testSpec(EnginePostgreSQL, "17")
	s.CPU = 0
	if err := s.Validate(cfg); err == nil || err.Error() != "database: cpu must be a whole number, at least 1" {
		t.Fatalf("no maximum: %v", err)
	}
	s.CPU = 64
	if err := s.Validate(cfg); err != nil {
		t.Fatalf("no maximum, 64 CPUs: %v", err)
	}
	cfg.Limits.MaxCPU = 8
	if err := s.Validate(cfg); err == nil || err.Error() != "database: cpu must be a whole number from 1 to 8" {
		t.Fatalf("maximum 8: %v", err)
	}
	// A size that may be 0 (the autoscale storage ceiling: 0 turns the disk leg off) read "0..0" without a maximum.
	if got := LimitText("maxStorageGiB", 0, 0); got != "maxStorageGiB must be a whole number, at least 0" {
		t.Fatalf("minimum 0, no maximum: %s", got)
	}
	if got := LimitText("maxStorageGiB", 0, 500); got != "maxStorageGiB must be a whole number from 0 to 500" {
		t.Fatalf("minimum 0, maximum 500: %s", got)
	}
}

// The create names the form to write for an allow-list entry with host bits (Kubernetes 1.36 refuses the entry in
// the Service's loadBalancerSourceRanges).
func TestValidateNamesTheCanonicalCIDR(t *testing.T) {
	s := testSpec(EnginePostgreSQL, "17")
	s.AllowedCIDRs = []string{"10.1.0.0/24", "192.168.0.5/24"}
	if err := s.Validate(testConfig()); err == nil || !strings.Contains(err.Error(), "allowedCidrs: 192.168.0.5/24 has host bits set: use 192.168.0.0/24") {
		t.Fatalf("got %v", err)
	}
}
