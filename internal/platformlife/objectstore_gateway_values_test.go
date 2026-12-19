package platformlife

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func gatewayPreviewFixture(t *testing.T) (*BOM, *Installation, string) {
	t.Helper()
	overrideCurrent(t, Embedded{SHA256: "no-store", BOM: withoutStores(t, embedded(t))})
	in := validInstallation(t)
	in.ID = inID
	in.Spec.ObjectStore = &ObjectStoreSpec{
		Enabled: true, TenantSizeGiB: 100, InternalCapacityGiB: 50, StorageProfile: "std",
		Host: "s3.example.invalid", GatewayIP: "10.200.200.205", TLSSecretRef: "edge.tls", PathStyle: true,
	}
	return withStoreGateway(t, withoutStores(t, embedded(t))), in, "registry.invalid/platform/gateway@sha256:" + strings.Repeat("a", 64)
}

func TestStoreGatewayValues(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, sb := range []*SandboxSpec{nil, sharedSandbox(), separateSandbox()} {
			b, in, image := gatewayPreviewFixture(t)
			in.Spec.Sandbox = sb
			n := len(b.Components)
			if reverse {
				b.Components[n-3], b.Components[n-2] = b.Components[n-2], b.Components[n-3]
			}
			for _, addr := range []string{"10.200.200.200", "10.200.200.220"} {
				in.Spec.ObjectStore.GatewayIP = addr
				in.Spec.ObjectStore.TenantSizeGiB, in.Spec.ObjectStore.InternalCapacityGiB = 1, 65536
				before, err := json.Marshal([]any{b, in})
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]any{
					"image": image, "address": addr, "tlsSecretName": "edge.tls", "tls": map[string]any{"mode": "internal"},
					"s3": map[string]any{"hostname": "s3.example.invalid", "tenantNamespace": "store-green", "internalNamespace": "store-blue", "adminSources": []string{"192.168.33.0/24"}},
				}
				ns, got, err := storeGatewayValues(b, in, " example.invalid. ", image)
				if err != nil || ns != "platform-edge" || !reflect.DeepEqual(got, want) {
					t.Fatalf("wrong gateway projection (reverse=%v, sandbox=%s): %v", reverse, in.Spec.sandboxMode(), err)
				}
				// Only an explicit future activation may enable the chart. The
				// preview cannot leak a change back into a later render or a PUT.
				got["enabled"] = true
				got["s3"].(map[string]any)["tenantNamespace"] = "store-blue"
				_, again, err := storeGatewayValues(b, in, "example.invalid", image)
				after, marshalErr := json.Marshal([]any{b, in})
				if err != nil || marshalErr != nil || !reflect.DeepEqual(again, want) || !reflect.DeepEqual(before, after) {
					t.Fatal("gateway preview mutated or reused input state")
				}
				if !in.ObjectStoreBlocked() || b.For(in.Spec).Feature(FeatureObjectStore) == nil {
					t.Fatal("preview changed the store lifecycle state or the settings did not select the feature")
				}
			}
		}
	}
}

func TestStoreGatewayValuesRefused(t *testing.T) {
	for name, edit := range map[string]func(*Installation, *ObjectStoreSpec){
		"absent":      func(in *Installation, _ *ObjectStoreSpec) { in.Spec.ObjectStore = nil },
		"disabled":    func(_ *Installation, s *ObjectStoreSpec) { s.Enabled = false },
		"no workload": func(in *Installation, _ *ObjectStoreSpec) { in.Spec.Clusters = nil },
		"two workloads": func(in *Installation, _ *ObjectStoreSpec) {
			in.Spec.Clusters = append(in.Spec.Clusters, in.Spec.Clusters[0])
		},
		"invalid network":    func(in *Installation, _ *ObjectStoreSpec) { in.Spec.Network.Prefix = "invalid" },
		"no tenant capacity": func(_ *Installation, s *ObjectStoreSpec) { s.TenantSizeGiB = 0 },
		"no backup capacity": func(_ *Installation, s *ObjectStoreSpec) { s.InternalCapacityGiB = 0 },
		"tenant too large":   func(_ *Installation, s *ObjectStoreSpec) { s.TenantSizeGiB = 65537 },
		"backup too large":   func(_ *Installation, s *ObjectStoreSpec) { s.InternalCapacityGiB = 65537 },
		"other profile":      func(_ *Installation, s *ObjectStoreSpec) { s.StorageProfile = "other" },
		"virtual host":       func(_ *Installation, s *ObjectStoreSpec) { s.PathStyle = false },
		"different site":     func(_ *Installation, s *ObjectStoreSpec) { s.Host = "s3.other.invalid" },
		"TLS mode":           func(_ *Installation, s *ObjectStoreSpec) { s.TLS = &StoreTLS{Mode: "bogus"} },
		"TLS path":           func(_ *Installation, s *ObjectStoreSpec) { s.TLSSecretRef = "private/fixture" },
		"tenant root":        func(_ *Installation, s *ObjectStoreSpec) { s.TLSSecretRef = "objectstore-root" },
		"internal root":      func(_ *Installation, s *ObjectStoreSpec) { s.TLSSecretRef = "objectstore-internal-root" },
		"TLS ref too long":   func(_ *Installation, s *ObjectStoreSpec) { s.TLSSecretRef = strings.Repeat("a", 254) },
		"outside pool":       func(_ *Installation, s *ObjectStoreSpec) { s.GatewayIP = "10.200.200.221" },
		"IPv6":               func(_ *Installation, s *ObjectStoreSpec) { s.GatewayIP = "2001:db8::2" },
		"loopback":           func(_ *Installation, s *ObjectStoreSpec) { s.GatewayIP = "127.0.0.1" },
		"Argo CD": func(in *Installation, s *ObjectStoreSpec) {
			in.Spec.Access.ArgoCD = &ArgoCDAccess{Address: s.GatewayIP, Sources: []string{"192.0.2.0/24"}}
		},
		"still assigned to Argo CD": func(in *Installation, s *ObjectStoreSpec) { in.Status.ArgoCDURL = "https://" + s.GatewayIP },
		"sandbox": func(in *Installation, s *ObjectStoreSpec) {
			in.Spec.Sandbox = sharedSandbox()
			s.GatewayIP = in.Spec.Sandbox.ProxyAddress
		},
		"still assigned to sandbox": func(in *Installation, s *ObjectStoreSpec) {
			in.Status.Sandbox = &SandboxStatus{Placement: SandboxShared, ProxyAddress: s.GatewayIP}
		},
		"admin source host bits":  func(_ *Installation, s *ObjectStoreSpec) { s.AdminSources = []string{"192.168.33.5/24"} },
		"admin source open":       func(_ *Installation, s *ObjectStoreSpec) { s.AdminSources = []string{"0.0.0.0/0"} },
		"admin source not a CIDR": func(_ *Installation, s *ObjectStoreSpec) { s.AdminSources = []string{"not-a-cidr"} },
		"admin source IPv6":       func(_ *Installation, s *ObjectStoreSpec) { s.AdminSources = []string{"2001:db8::/32"} },
	} {
		t.Run(name, func(t *testing.T) {
			b, in, image := gatewayPreviewFixture(t)
			edit(in, in.Spec.ObjectStore)
			if ns, values, err := storeGatewayValues(b, in, "example.invalid", image); err == nil || ns != "" || values != nil {
				t.Fatal("invalid settings returned a gateway preview")
			}
		})
	}
	b, in, image := gatewayPreviewFixture(t)
	if ns, values, err := storeGatewayValues(b, nil, "example.invalid", image); err == nil || ns != "" || values != nil {
		t.Fatal("no installation supplied")
	}
	for _, incomplete := range []*BOM{nil, withoutStores(t, embedded(t)), b.For(Spec{}), withObjectStores(t, plain(t))} {
		if ns, values, err := storeGatewayValues(incomplete, in, "example.invalid", image); err == nil || ns != "" || values != nil {
			t.Fatal("a missing or filtered declaration returned a preview")
		}
	}
	for _, domain := range []string{"", "invalid", "two..labels", "example.invalid..", "*.example.invalid", "Upper.invalid", strings.Repeat("x", 64) + ".invalid", strings.Repeat("a.", 125) + "b"} {
		in.Spec.ObjectStore.Host = "s3." + strings.TrimSuffix(domain, ".")
		if ns, values, err := storeGatewayValues(b, in, domain, image); err == nil || ns != "" || values != nil {
			t.Fatal("invalid site domain produced a preview")
		}
	}
}

func TestStoreGatewayImageInput(t *testing.T) {
	b, in, pin := gatewayPreviewFixture(t)
	digest := "@sha256:" + strings.Repeat("b", 64)
	for _, image := range []string{pin, "registry.invalid:5000/team/haproxy" + digest, "docker.io/library/haproxy" + digest} {
		if ns, v, err := storeGatewayValues(b, in, "example.invalid", image); err != nil || ns == "" || v["image"] != image {
			t.Fatal("expected the exact release image", err)
		}
	}
	for _, image := range []string{"", "haproxy" + digest, "org/image" + digest, "registry.invalid/image:latest", "registry.invalid/image:3" + digest,
		"registry.invalid:0/image" + digest, "registry.invalid:99999/image" + digest, "registry..invalid/haproxy" + digest, pin + "a", "registry.invalid/haproxy@sha256:short"} {
		if ns, v, err := storeGatewayValues(b, in, "example.invalid", image); err == nil || ns != "" || v != nil {
			t.Fatal("mutable or invalid gateway image accepted")
		}
	}
}
