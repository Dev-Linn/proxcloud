package platformlife

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// withoutStores is b with the object store components and their gateway taken out: a BOM of a release that does not
// declare the objectstore feature, on which the declaration fixtures below are built.
func withoutStores(t *testing.T, b *BOM) *BOM {
	t.Helper()
	out := copyBOM(b)
	out.Components = slices.DeleteFunc(out.Components, func(c Component) bool {
		return c.Cluster == ClusterWorkload && (c.Name == objectStoreTenant || c.Name == objectStoreInternal || c.Name == servicesGateway)
	})
	return out
}

// A declaration fixture only: borrow the shape of an existing mirror pin, never fetch or install a chart. The returned
// BOM holds the two stores in fixture namespaces and no gateway (withStoreGateway adds it), whatever the base names.
func withObjectStores(t *testing.T, b *BOM) *BOM {
	t.Helper()
	out := withoutStores(t, b)
	chart := comp(t, b, ClusterWorkload, "cnpg").Chart
	chart.Name, chart.Repo = "rustfs", mirrorRepo
	for _, name := range []string{"objectstore", "objectstore-internal"} {
		out.Components = append(out.Components, Component{Name: name, Feature: "objectstore", Chart: chart,
			Cluster: ClusterWorkload, Install: InstallApplication, Group: GroupSystem, Stateful: true,
			Namespace: name, Wave: b.Components[len(b.Components)-1].Wave + 1})
	}
	return out
}

func TestObjectStoreDeclarations(t *testing.T) {
	base := embedded(t)
	b := withObjectStores(t, base)
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	// Declaring the paired stores adds them to an installed platform only as the objectstore feature: class added,
	// rendered only when the settings ask for it, and never refused.
	from := withoutStores(t, base)
	if changes := Classify(from, b); len(changes) != 2 || changes[0].Class != ClassAdded || changes[1].Class != ClassAdded ||
		!strings.Contains(changes[0].Impact, "only when the settings ask for it") || !strings.Contains(changes[0].Impact, "spec.objectStore") {
		t.Fatalf("upgrade to the objectstore feature: %+v", changes)
	}
	for name, edit := range map[string]func(*Component){
		"unmarked":         func(c *Component) { c.Feature = "" },
		"separate feature": func(c *Component) { c.Feature = "objectstore-internal" },
		"wrong name":       func(c *Component) { c.Name = "other-" + c.Name },
		"seed":             func(c *Component) { c.Cluster = ClusterSeed },
		"helmchart":        func(c *Component) { c.Install = InstallHelmChart },
		"implicit group":   func(c *Component) { c.Group = "" },
		"other group":      func(c *Component) { c.Group = "dbaas" },
		"stateless":        func(c *Component) { c.Stateful = false },
		"unmirrored":       func(c *Component) { c.Chart.Repo = "https://example.org/charts" },
		"own chart":        func(c *Component) { c.Chart.Repo = ownRepo + "charts" },
		"other chart":      func(c *Component) { c.Chart.Name = "other" },
		"moving pin":       func(c *Component) { c.Chart.Version = "0.0.0+latest" },
		"pending":          func(c *Component) { c.Chart.Digest = pendingDigest },
	} {
		t.Run(name, func(t *testing.T) {
			bad := withObjectStores(t, base)
			bad.Release = "0.0.0-dev"
			// Mutate both so that a mismatched pair alone cannot make the test pass.
			for i := len(from.Components); i < len(bad.Components); i++ {
				edit(&bad.Components[i])
			}
			want := "feature"
			if name == "pending" {
				want = "digest pending"
			}
			if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("want an error containing %q, got %v", want, err)
			}
		})
	}
	for name, edit := range map[string]func(*BOM){
		"missing internal":          func(b *BOM) { b.Components = b.Components[:len(b.Components)-1] },
		"missing tenant":            func(b *BOM) { b.Components = slices.Delete(b.Components, len(from.Components), len(from.Components)+1) },
		"shared namespace":          func(b *BOM) { comp(t, b, ClusterWorkload, "objectstore-internal").Namespace = "objectstore" },
		"tenant namespace in use":   func(b *BOM) { comp(t, b, ClusterWorkload, "objectstore").Namespace = "kamaji-system" },
		"internal namespace in use": func(b *BOM) { comp(t, b, ClusterWorkload, "objectstore-internal").Namespace = "kamaji-system" },
		"different pins":            func(b *BOM) { comp(t, b, ClusterWorkload, "objectstore").Chart.Digest = b.TenantCharts.Database.Digest },
	} {
		bad := withObjectStores(t, base)
		edit(bad)
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "feature \"objectstore\"") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestObjectStoreDedicatedNamespaces(t *testing.T) {
	base := embedded(t)
	for _, name := range []string{objectStoreTenant, objectStoreInternal} {
		for _, ns := range []string{"default", "kube-public", "openshift", "cert-manager", "sandbox-system", strings.Repeat("x", 64)} {
			t.Run(name+"/"+ns, func(t *testing.T) {
				b := withObjectStores(t, base)
				comp(t, b, ClusterWorkload, name).Namespace = ns
				if err := b.Validate(); err == nil || !strings.Contains(err.Error(), `feature "objectstore"`) {
					t.Fatal("expected a dedicated workload namespace refusal", err)
				}
			})
		}
	}
	// A namespace name is local to a cluster. The seed-only name does not
	// collide with a workload Application, and a 63-byte label is valid.
	b := withObjectStores(t, base)
	comp(t, b, ClusterWorkload, objectStoreTenant).Namespace = "pc-platform"
	comp(t, b, ClusterWorkload, objectStoreInternal).Namespace = strings.Repeat("x", 63)
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestObjectStoreSelection(t *testing.T) {
	for _, base := range []*BOM{withoutStores(t, plain(t)), withoutStores(t, embedded(t))} {
		b := withObjectStores(t, base)
		for _, sb := range []*SandboxSpec{nil, sharedSandbox(), separateSandbox()} {
			spec, in := Spec{Sandbox: sb}, renderInput()
			if sb != nil {
				in = sandboxRender(sb)
			}
			got, want := b.For(spec), base.For(spec)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(renderAll(t, got, in), renderAll(t, want, in)) {
				t.Fatalf("store declarations changed the BOM or rendering for sandbox mode %q", spec.sandboxMode())
			}
		}
		// Object storage alone selects the two stores and nothing of the sandbox feature.
		var want []string
		for _, c := range b.forFeatures(FeatureObjectStore).Components {
			want = append(want, c.Cluster+"/"+c.Name)
		}
		for _, c := range base.For(Spec{}).Components {
			if !slices.Contains(want, c.Cluster+"/"+c.Name) {
				t.Errorf("object storage alone dropped %s/%s", c.Cluster, c.Name)
			}
		}
		got := b.forFeatures(FeatureObjectStore)
		if len(got.Components) != len(base.For(Spec{}).Components)+2 || got.Feature(FeatureSandbox) != nil {
			t.Error("object storage alone must select both stores, not the sandbox")
		}
		if b.forFeatures(FeatureSandbox, FeatureObjectStore, "db-mariadb") != b {
			t.Error("selecting every feature should return the original BOM")
		}
	}
}

func TestObjectStoreApplications(t *testing.T) {
	b, in := withObjectStores(t, plain(t)), renderInput()
	// Even an unfiltered BOM must not install the chart with defaults before the settings enable the stores.
	if _, err := Applications(b, in); err == nil || !strings.Contains(err.Error(), "rendered only with spec.objectStore enabled") {
		t.Fatalf("render without object store settings: %v", err)
	}
	owners := map[string]bool{}
	for _, name := range []string{"objectstore", "objectstore-internal"} {
		c := comp(t, b, ClusterWorkload, name)
		app, err := renderApplication(b, in, *c, part{pin: c.Group}, owners)
		if err != nil {
			t.Fatal(err)
		}
		if str(app, "metadata", "name") != ClusterName+"-"+name || str(app, "spec", "source", "helm", "releaseName") != name ||
			str(app, "spec", "destination", "namespace") != name || dig(app, "metadata", "finalizers") != nil ||
			dig(app, "spec", "syncPolicy", "automated", "prune") != false || dig(app, "spec", "syncPolicy", "automated", "selfHeal") != true {
			t.Errorf("%s: expected a distinct self-healing application without prune or a finalizer: %v", name, app)
		}
	}
}
