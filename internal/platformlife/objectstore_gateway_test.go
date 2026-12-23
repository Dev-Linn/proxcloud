package platformlife

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Declarations only. This chart and the paired store chart are not shipped
// pins and these fixtures are never pulled or passed to an installer.
func withStoreGateway(t *testing.T, base *BOM) *BOM {
	t.Helper()
	b := withObjectStores(t, base)
	comp(t, b, ClusterWorkload, objectStoreTenant).Namespace = "store-green"
	comp(t, b, ClusterWorkload, objectStoreInternal).Namespace = "store-blue"
	b.Components = append(b.Components, Component{
		Name: "services-gateway", Namespace: "platform-edge", Cluster: ClusterWorkload, Group: GroupSystem,
		Install: InstallApplication, Wave: b.Components[len(b.Components)-1].Wave + 1,
		Chart: Chart{Repo: ownRepo + "charts", Name: "proxcloud-services-gateway", Version: "0.1.0", Digest: "sha256:" + strings.Repeat("1", 64)},
	})
	return b
}

func TestStoreGatewayIsNotAnUnconditionalApplication(t *testing.T) {
	base := withoutStores(t, embedded(t))
	b := withStoreGateway(t, base)
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, sb := range []*SandboxSpec{nil, sharedSandbox(), separateSandbox()} {
		for _, store := range []*ObjectStoreSpec{nil, {}} {
			spec := Spec{Sandbox: sb, ObjectStore: store}
			if got, want := b.For(spec), base.For(spec); !reflect.DeepEqual(got, want) {
				t.Fatalf("a declaration selected the gateway without the store feature enabled, sandbox mode %q", spec.sandboxMode())
			}
		}
		// An enabled store setting selects both stores and the gateway that fronts them.
		spec := Spec{Sandbox: sb, ObjectStore: &ObjectStoreSpec{Enabled: true}}
		got := b.For(spec)
		if got.Feature(FeatureObjectStore) == nil || !slices.ContainsFunc(got.Components, func(c Component) bool { return c.Name == servicesGateway }) {
			t.Fatalf("enabled object storage must select both stores and the gateway, sandbox mode %q", spec.sandboxMode())
		}
	}
	if changes := Classify(base, b); len(changes) != 3 || slices.ContainsFunc(changes, func(c PlanChange) bool {
		return c.Class != ClassAdded || c.Blocking != "" || !strings.Contains(c.Impact, "only when the settings ask for it")
	}) {
		t.Fatal("declaring storage must add the pair and the gateway only as the objectstore feature")
	}
}

func TestStoreGatewayDeclarations(t *testing.T) {
	for name, change := range map[string]func(*Component){
		"chart under alias": func(c *Component) { c.Name = "edge" },
		"other chart":       func(c *Component) { c.Chart.Name = "other" },
		"other repository":  func(c *Component) { c.Chart.Repo = mirrorRepo },
		"no digest":         func(c *Component) { c.Chart.Digest = "" },
		"moving version":    func(c *Component) { c.Chart.Version = "0.0.0+latest" },
		"unrelated feature": func(c *Component) { c.Feature, c.Group = FeatureSandbox, "" },
		"seed":              func(c *Component) { c.Cluster, c.Group = ClusterSeed, "" },
		"helmchart":         func(c *Component) { c.Cluster, c.Install, c.Group = ClusterSeed, InstallHelmChart, "" },
		"wrong group":       func(c *Component) { c.Group = "dbaas" },
		"stateful":          func(c *Component) { c.Stateful = true },
		"same wave":         func(c *Component) { c.Wave-- },
		"default":           func(c *Component) { c.Namespace = "default" },
		"reserved":          func(c *Component) { c.Namespace = "kube-system" },
		"openshift":         func(c *Component) { c.Namespace = "openshift" },
		"oversized":         func(c *Component) { c.Namespace = strings.Repeat("x", 64) },
		"tenant namespace":  func(c *Component) { c.Namespace = "store-green" },
		"private namespace": func(c *Component) { c.Namespace = "store-blue" },
		"shared workload":   func(c *Component) { c.Namespace = "sandbox-system" },
		"override": func(c *Component) {
			c.Values = map[string]any{"s3": map[string]any{"tenantNamespace": "store-blue"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := withStoreGateway(t, embedded(t))
			change(&b.Components[len(b.Components)-1])
			if err := b.Validate(); err == nil {
				t.Fatal("invalid gateway declaration accepted")
			}
			if route, err := b.storeGateway(); err == nil || route != (storeGatewayRoute{}) {
				t.Fatal("invalid BOM produced a route")
			}
		})
	}
	b := withStoreGateway(t, embedded(t))
	n := len(b.Components)
	b.Components = slices.Delete(b.Components, n-3, n-1)
	if err := b.Validate(); err == nil {
		t.Fatal("an S3 gateway with no stores was accepted")
	}
	// Pending like our other charts: until its tag has published it, in a -dev BOM alone.
	b = withStoreGateway(t, embedded(t))
	b.Release, b.Components[len(b.Components)-1].Chart.Digest = "0.17.0-dev", pendingDigest
	if err := b.Validate(); err != nil {
		t.Errorf("pending in %s: %v", b.Release, err)
	}
	b.Release = "0.17.0"
	if err := b.Validate(); err == nil || !strings.Contains(err.Error(), "services-gateway: digest pending is allowed only in a -dev release") {
		t.Errorf("pending in a release: %v", err)
	}
}

func TestStoreGatewayRequiresUnambiguousRoles(t *testing.T) {
	for name, edit := range map[string]func(*BOM){
		"duplicate gateway": func(b *BOM) {
			c := b.Components[len(b.Components)-1]
			c.Namespace = "second-edge"
			b.Components = append(b.Components, c)
		},
		"gateway alias on seed": func(b *BOM) {
			c := b.Components[len(b.Components)-1]
			c.Name, c.Cluster, c.Group = "other-edge", ClusterSeed, ""
			b.Components = append(b.Components, c)
		},
		"one store": func(b *BOM) {
			n := len(b.Components)
			b.Components = slices.Delete(b.Components, n-2, n-1)
		},
		"mismatched store pins": func(b *BOM) {
			comp(t, b, ClusterWorkload, objectStoreInternal).Chart.Digest = b.TenantCharts.Database.Digest
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := withStoreGateway(t, embedded(t))
			edit(b)
			if got, err := b.storeGateway(); err == nil || got != (storeGatewayRoute{}) {
				t.Fatal("an ambiguous declaration returned a route")
			}
		})
	}
}

func TestStoreGatewayRoles(t *testing.T) {
	base := withoutStores(t, embedded(t))
	full := withStoreGateway(t, base)
	for _, absent := range []*BOM{nil, base, withObjectStores(t, base), full.For(Spec{}), full.For(Spec{Sandbox: sharedSandbox()}), withoutStores(t, full)} {
		if got, err := absent.storeGateway(); err == nil || got != (storeGatewayRoute{}) {
			t.Fatal("an incomplete or unselected gateway produced a route")
		}
	}
	want := storeGatewayRoute{Namespace: "platform-edge", Tenant: "store-green", Internal: "store-blue"}
	for _, reverse := range []bool{false, true} {
		b := withStoreGateway(t, base)
		n := len(b.Components)
		if reverse {
			b.Components[n-3], b.Components[n-2] = b.Components[n-2], b.Components[n-3]
		}
		before := slices.Clone(b.Components)
		for _, selected := range []*BOM{b, b.forFeatures(FeatureObjectStore), b.forFeatures(FeatureObjectStore, FeatureSandbox)} {
			if got, err := selected.storeGateway(); err != nil || got != want {
				t.Fatalf("wrong route (reverse=%v): %+v, %v", reverse, got, err)
			}
		}
		if !reflect.DeepEqual(b.Components, before) {
			t.Fatal("reading the gateway changed the BOM")
		}
		if _, err := Applications(b.forFeatures(FeatureObjectStore), renderInput()); err == nil {
			t.Fatal("a declaration is not enough to render the storage applications")
		}
	}
}
