package platformlife

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/client"
	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// storeRunFixture is a BOM with the store components and the gateway, with the pins a release's BOM gives them: the
// digest-pinned RustFS server image in images.rustfs and the gateway declaration.
func storeRunFixture(t *testing.T) *BOM {
	t.Helper()
	return withStoreGateway(t, embedded(t))
}

// storeRenderInput is renderInput with the MetalLB pool of the store fixture installation.
func storeRenderInput() RenderInput {
	ri := renderInput()
	ri.NetworkPrefix = "10.200.200.0/24"
	ri.Cluster.MetalLBRange = "10.200.200.200-10.200.200.220"
	return ri
}

func storeRunInstallation(t *testing.T) *Installation {
	t.Helper()
	in := validInstallation(t)
	in.ID = inID
	in.Spec.ObjectStore = &ObjectStoreSpec{
		Enabled: true, TenantSizeGiB: 100, InternalCapacityGiB: 50, StorageProfile: "std",
		Host: "s3.example.invalid", GatewayIP: "10.200.200.205", TLSSecretRef: "edge.tls", PathStyle: true,
	}
	return in
}

func TestStoreRootsGeneratedAndSealed(t *testing.T) {
	roots, err := storeRoots(nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, k := range map[string]*S3Key{"tenant": roots.Tenant, "internal": roots.Internal} {
		if len(k.AccessKey) != 20 || len(k.SecretKey) != 64 {
			t.Errorf("%s: access %d chars, secret %d chars", name, len(k.AccessKey), len(k.SecretKey))
		}
	}
	if roots.Tenant.AccessKey == roots.Internal.AccessKey || roots.Tenant.SecretKey == roots.Internal.SecretKey {
		t.Fatal("distinct stores got the same credential")
	}
	// Existing values are kept: a second call generates only what is missing.
	partial := &StoreRoots{Tenant: roots.Tenant}
	next, err := storeRoots(partial)
	if err != nil || next.Tenant != roots.Tenant || next.Internal == nil || next.Internal == roots.Internal {
		t.Fatalf("partial roots: %v %+v", err, next)
	}
	// The store seals every secret key and leaves access keys and nil sets alone.
	var s Store
	sealed := s.seal(Secrets{ID: "pi-1", StoreRoots: roots}, func(v string) string { return "E:" + v })
	if sealed.StoreRoots.Tenant.SecretKey != "E:"+roots.Tenant.SecretKey || sealed.StoreRoots.Tenant.AccessKey != roots.Tenant.AccessKey ||
		sealed.StoreRoots.Internal.SecretKey != "E:"+roots.Internal.SecretKey || roots.Tenant.SecretKey == "E:"+roots.Tenant.SecretKey {
		t.Fatal("roots sealing changed the wrong field or the input")
	}
	if none := s.seal(Secrets{ID: "pi-1"}, func(v string) string { return "E:" + v }); none.StoreRoots != nil {
		t.Fatal("sealing created roots")
	}
	if !sameStoreRoots(roots, &StoreRoots{Tenant: roots.Tenant, Internal: roots.Internal}) || sameStoreRoots(nil, roots) || sameStoreRoots(roots, &StoreRoots{Tenant: roots.Internal}) {
		t.Fatal("sameStoreRoots compared by value wrongly")
	}
}

func TestStoreRootSecretName(t *testing.T) {
	if StoreRootSecretName(objectStoreTenant) != "objectstore-root" || StoreRootSecretName(objectStoreInternal) != "objectstore-internal-root" {
		t.Fatal("root secret names differ from the gateway validation's reserved names")
	}
	b, in := storeRunFixture(t), storeRunInstallation(t)
	ri := renderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	roots, _ := storeRoots(nil)
	s := storeRootSecret(b, ri, "store-green", objectStoreTenant, roots.Tenant)
	if str(s, "metadata", "name") != "objectstore-root" || str(s, "metadata", "namespace") != "store-green" || s["kind"] != "Secret" ||
		str(s, "stringData", storeAccessKeyKey) != roots.Tenant.AccessKey || str(s, "stringData", storeSecretKeyKey) != roots.Tenant.SecretKey ||
		str(s, "metadata", "labels", "proxcloud.io/component") != objectStoreTenant {
		t.Fatalf("root secret %v", s)
	}
}

func TestStoreImageTag(t *testing.T) {
	base := withObjectStores(t, plain(t))
	c := *comp(t, base, ClusterWorkload, objectStoreTenant)
	if _, err := storeImageTag(c); err != errStoreImagePin {
		t.Fatalf("no values accepted: %v", err)
	}
	for _, bad := range []any{map[string]any{"image": "rustfs/rustfs:1.0.7"}, map[string]any{"image": map[string]any{"rustfs": map[string]any{"tag": "1.0.7"}}},
		map[string]any{"image": map[string]any{"rustfs": map[string]any{"tag": "1.0.7@sha256:abc"}}}} {
		c.Values = bad.(map[string]any)
		if _, err := storeImageTag(c); err != errStoreImagePin {
			t.Errorf("accepted %v: %v", bad, err)
		}
	}
	good := "rustfs/rustfs:1.0.7@sha256:" + strings.Repeat("a", 64)
	c.Values = map[string]any{"image": map[string]any{"rustfs": map[string]any{"tag": good}}}
	if got, err := storeImageTag(c); err != nil || got != good {
		t.Fatalf("pinned image: %q %v", got, err)
	}
}

func TestStoreChartValues(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	ri := renderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	v, err := storeChartValues(b, ri, *comp(t, b, ClusterWorkload, objectStoreTenant))
	if err != nil {
		t.Fatal(err)
	}
	if v["fullnameOverride"] != objectStoreTenant || v["replicaCount"] != 1 {
		t.Fatalf("name/replicas: %v %v", v["fullnameOverride"], v["replicaCount"])
	}
	mode := v["mode"].(map[string]any)
	if !reflect.DeepEqual(mode, map[string]any{
		"standalone":  map[string]any{"enabled": true, "existingClaim": map[string]any{"dataClaim": "objectstore-data"}},
		"distributed": map[string]any{"enabled": false},
	}) {
		t.Fatalf("mode %v", mode)
	}
	if _, old := v["existingClaim"]; old || v["secret"].(map[string]any)["existingSecret"] != "objectstore-root" {
		t.Fatalf("claim/secret %v %v", v["existingClaim"], v["secret"])
	}
	if v["serviceAccount"].(map[string]any)["automount"] != false || v["ingress"].(map[string]any)["enabled"] != false {
		t.Fatalf("serviceAccount/ingress %v %v", v["serviceAccount"], v["ingress"])
	}
	if v["nodeSelector"].(map[string]any)[GroupLabel] != GroupSystem || len(v["tolerations"].([]any)) != 0 {
		t.Fatalf("placement %v %v", v["nodeSelector"], v["tolerations"])
	}
	cfg := v["config"].(map[string]any)["rustfs"].(map[string]any)
	// The rustfs 1.0.7 chart reads log_level and obs_environment (templates/configmap.yaml).
	if cfg["obs_log_directory"] != "" || cfg["console_enable"] != "false" || cfg["obs_environment"] != "production" || cfg["log_level"] != storeLogLevel {
		t.Fatalf("config %v", cfg)
	}
	// The init container runs the pinned server image, not the chart's busybox:stable.
	img := v["image"].(map[string]any)
	if !reflect.DeepEqual(img["initImage"], img["rustfs"]) || !strings.Contains(img["initImage"].(map[string]any)["tag"].(string), "@sha256:") {
		t.Fatalf("init image %v", img)
	}
	env := map[string]string{}
	for _, raw := range v["extraEnv"].([]any) {
		m := raw.(map[string]any)
		env[m["name"].(string)] = m["value"].(string)
	}
	for _, k := range []string{"RUSTFS_FTP_ENABLE", "RUSTFS_FTPS_ENABLE", "RUSTFS_SFTP_ENABLE", "RUSTFS_WEBDAV_ENABLE"} {
		if env[k] != "false" {
			t.Errorf("%s = %q", k, env[k])
		}
	}
	if !componentsPinned(v) {
		t.Fatal("image tag lost the digest")
	}
	// Internal store: its own name, claim and root Secret.
	v2, err := storeChartValues(b, ri, *comp(t, b, ClusterWorkload, objectStoreInternal))
	if err != nil || v2["fullnameOverride"] != objectStoreInternal ||
		v2["mode"].(map[string]any)["standalone"].(map[string]any)["existingClaim"].(map[string]any)["dataClaim"] != "objectstore-internal-data" ||
		v2["secret"].(map[string]any)["existingSecret"] != "objectstore-internal-root" {
		t.Fatalf("internal values %v %v", v2, err)
	}
}

func componentsPinned(v map[string]any) bool {
	tag := v["image"].(map[string]any)["rustfs"].(map[string]any)["tag"].(string)
	_, d, ok := strings.Cut(tag, "@")
	return ok && sha256Digest.MatchString(d)
}

func TestGatewayChartValues(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	ri := storeRenderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	v, err := gatewayChartValues(b, *comp(t, b, ClusterWorkload, servicesGateway), ri)
	if err != nil {
		t.Fatal(err)
	}
	if v["enabled"] != true || v["image"] != servicesGatewayDefaultImage || v["address"] != "10.200.200.205" || v["tlsSecretName"] != "edge.tls" ||
		!reflect.DeepEqual(v["tls"], map[string]any{"mode": "internal"}) ||
		!reflect.DeepEqual(v["s3"], map[string]any{"hostname": "s3.example.invalid", "tenantNamespace": "store-green", "internalNamespace": "store-blue", "adminSources": []string{"192.168.33.0/24"}}) {
		t.Fatalf("gateway values %v", v)
	}
	// A separate adminSources list wins over the seed's API sources; a malformed one is refused.
	s2 := *in.Spec.ObjectStore
	s2.AdminSources = []string{"10.9.0.0/24"}
	ri2 := ri
	ri2.ObjectStore = &s2
	v2, err := gatewayChartValues(b, *comp(t, b, ClusterWorkload, servicesGateway), ri2)
	if err != nil || !reflect.DeepEqual(v2["s3"].(map[string]any)["adminSources"], []string{"10.9.0.0/24"}) {
		t.Fatalf("own admin sources: %v %v", v2, err)
	}
	for name, src := range map[string][]string{
		"open /0": {"0.0.0.0/0"}, "host bits": {"192.168.33.5/24"}, "not a CIDR": {"nope"}, "too many": repeatCIDRs(17),
	} {
		s3 := *in.Spec.ObjectStore
		s3.AdminSources = src
		ri3 := ri
		ri3.ObjectStore = &s3
		if _, err := gatewayChartValues(b, *comp(t, b, ClusterWorkload, servicesGateway), ri3); err == nil {
			t.Errorf("admin sources %s accepted", name)
		}
	}
	// Empty adminSources fall back to the seed's API sources; with neither there is nothing to admit.
	s4 := *in.Spec.ObjectStore
	s4.AdminSources = nil
	ri4 := ri
	ri4.ObjectStore, ri4.SeedAPISources = &s4, nil
	if _, err := gatewayChartValues(b, *comp(t, b, ClusterWorkload, servicesGateway), ri4); err == nil {
		t.Error("no admin sources at all accepted")
	}
	for name, edit := range map[string]func(*ObjectStoreSpec){
		"virtual host":   func(s *ObjectStoreSpec) { s.PathStyle = false },
		"other host":     func(s *ObjectStoreSpec) { s.Host = "other.invalid" },
		"bad tls mode":   func(s *ObjectStoreSpec) { s.TLS = &StoreTLS{Mode: "bogus"} },
		"tenant root":    func(s *ObjectStoreSpec) { s.TLSSecretRef = "objectstore-root" },
		"internal root":  func(s *ObjectStoreSpec) { s.TLSSecretRef = "objectstore-internal-root" },
		"tls path":       func(s *ObjectStoreSpec) { s.TLSSecretRef = "a/b" },
		"disabled":       func(s *ObjectStoreSpec) { s.Enabled = false },
		"not path-style": func(s *ObjectStoreSpec) { s.PathStyle = false },
	} {
		s := *in.Spec.ObjectStore
		edit(&s)
		ri2 := ri
		ri2.ObjectStore = &s
		if _, err := gatewayChartValues(b, *comp(t, b, ClusterWorkload, servicesGateway), ri2); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := gatewayChartValues(withObjectStores(t, plain(t)), servicesGatewayComponent(), ri); err == nil || !strings.Contains(err.Error(), "gateway") {
		t.Fatalf("a BOM without the gateway: %v", err)
	}
}

func repeatCIDRs(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("10.%d.0.0/24", i)
	}
	return out
}

func servicesGatewayComponent() Component {
	return Component{Name: servicesGateway, Cluster: ClusterWorkload, Namespace: "platform-edge",
		Chart: Chart{Repo: ownRepo + "charts", Name: servicesGatewayChart, Version: "0.1.0", Digest: "sha256:" + strings.Repeat("1", 64)}}
}

func TestStoreComponentsRenderOnlyWithEnabledStore(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	// Off: Applications refuse the store and gateway components.
	ri := renderInput()
	if _, err := Applications(b.For(Spec{}), ri); err != nil {
		t.Fatalf("applications without the feature selected: %v", err)
	}
	// On: the components render with store values and the enabled gateway.
	ri = storeRenderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	apps, err := Applications(b.For(in.Spec), ri)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, a := range apps {
		got[str(a, "metadata", "name")] = a
	}
	for _, name := range []string{ClusterName + "-objectstore", ClusterName + "-objectstore-internal", ClusterName + "-services-gateway"} {
		if got[name] == nil {
			t.Errorf("no application %s", name)
		}
	}
	if dig(got[ClusterName+"-objectstore"], "spec", "source", "helm", "valuesObject", "secret", "existingSecret") != "objectstore-root" ||
		dig(got[ClusterName+"-services-gateway"], "spec", "source", "helm", "valuesObject", "enabled") != true {
		t.Errorf("rendered values: %v", got)
	}
}

func TestStoreClaimPlan(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	in.LastRunID = "pr-0123456789abcdef"
	route, err := b.storeGateway()
	if err != nil {
		t.Fatal(err)
	}
	op := "44444444-4444-4444-8444-444444444444"
	tenant, internal, j, err := storeClaimPlan(in, route, op)
	if err != nil {
		t.Fatal(err)
	}
	if tenant != (kamajik8s.StoreClaimRequest{Namespace: "store-green", Component: objectStoreTenant, InstallationID: in.ID, Operation: op, SizeGiB: 100}) ||
		internal != (kamajik8s.StoreClaimRequest{Namespace: "store-blue", Component: objectStoreInternal, InstallationID: in.ID, Operation: op, SizeGiB: 50}) {
		t.Fatalf("requests %+v %+v", tenant, internal)
	}
	if j.InstallationID != in.ID || j.RunID != in.LastRunID || j.Operation != op || j.Storage != in.Spec.Storage.Boot ||
		j.Tenant != (StoreClaimReceipt{Namespace: "store-green", SizeGiB: 100}) || j.Internal != (StoreClaimReceipt{Namespace: "store-blue", SizeGiB: 50}) ||
		j.Tenant.Sent || j.Internal.Sent {
		t.Fatalf("journal %+v", j)
	}
	if _, _, _, err := storeClaimPlan(in, route, "not-a-uuid"); err == nil {
		t.Fatal("non-UUID operation accepted")
	}
	for name, edit := range map[string]func(*Installation){
		"no capacity":   func(i *Installation) { i.Spec.ObjectStore.InternalCapacityGiB = 0 },
		"other profile": func(i *Installation) { i.Spec.ObjectStore.StorageProfile = "other" },
		"bad id":        func(i *Installation) { i.ID = "pi-zz" },
		"disabled":      func(i *Installation) { i.Spec.ObjectStore.Enabled = false },
	} {
		bad := *in
		sp := *in.Spec.ObjectStore
		bad.Spec.ObjectStore = &sp
		edit(&bad)
		if _, _, _, err := storeClaimPlan(&bad, route, op); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestStoreClassMatch(t *testing.T) {
	f := newPendingFixture(t)
	if !storeClass(f.inv, f.in.Spec.Storage.Boot) {
		t.Fatal("the fixture's std class does not match")
	}
	for name, edit := range map[string]func(*kamajik8s.VolumeInventory){
		"no class":  func(v *kamajik8s.VolumeInventory) { v.Class = nil },
		"other sub": func(v *kamajik8s.VolumeInventory) { v.Class["parameters"].(map[string]any)["storage"] = "other" },
		"not ext4": func(v *kamajik8s.VolumeInventory) {
			v.Class["parameters"].(map[string]any)["csi.storage.k8s.io/fstype"] = "xfs"
		},
	} {
		inv := *f.inv
		edit(&inv)
		if storeClass(&inv, f.in.Spec.Storage.Boot) {
			t.Errorf("%s accepted", name)
		}
	}
	if storeClass(nil, f.in.Spec.Storage.Boot) {
		t.Fatal("nil inventory matched")
	}
}

func TestObjectStoreProviderBodyGatewayAdminAndTLS(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	in.Spec.ObjectStore.CACert = "-----BEGIN CERTIFICATE-----\nX\n-----END CERTIFICATE-----\n"
	ri := renderInput()
	body := ObjectStoreProviderBody(b, ri, in.Spec.ObjectStore, "AK", "SK")
	cfg := body["config"].(map[string]any)
	if cfg["s3Endpoint"] != "https://s3.example.invalid" || cfg["adminApiUrl"] != "https://s3.example.invalid:9443" {
		t.Fatalf("provider endpoints %v %v", cfg["s3Endpoint"], cfg["adminApiUrl"])
	}
	if cfg["caCert"] != in.Spec.ObjectStore.CACert {
		t.Fatalf("caCert %v", cfg["caCert"])
	}
	noCA := storeRunInstallation(t)
	cfg2 := ObjectStoreProviderBody(b, ri, noCA.Spec.ObjectStore, "AK", "SK")["config"].(map[string]any)
	if _, has := cfg2["caCert"]; has {
		t.Fatal("caCert written without a bundle")
	}
	// Adopting rewrites the endpoints on an old cluster.local row.
	row, err := AdoptProvider([]map[string]any{{"_id": "svc-1", "name": "x", "config": map[string]any{
		"provider": "rustfs", ProviderMarker: ri.ID, "s3Endpoint": "https://old", "adminApiUrl": "http://objectstore-internal.store-blue.svc.cluster.local:9000"}}}, body)
	if err != nil || row["config"].(map[string]any)["adminApiUrl"] != "https://s3.example.invalid:9443" ||
		row["config"].(map[string]any)["s3Endpoint"] != "https://s3.example.invalid" || row["config"].(map[string]any)["caCert"] == nil {
		t.Fatalf("adopted row %v %v", row, err)
	}
}

func TestStoreFencePolicy(t *testing.T) {
	sources := []string{"192.168.33.0/24"}
	ports := func(r map[string]any) []any {
		return r["toPorts"].([]any)[0].(map[string]any)["ports"].([]any)
	}
	internal := StoreFencePolicy("store-blue", objectStoreInternal, "platform-edge", sources)
	if str(internal, "metadata", "name") != "proxcloud-objectstore-ingress" || str(internal, "metadata", "namespace") != "store-blue" ||
		internal["kind"] != "CiliumNetworkPolicy" {
		t.Fatalf("policy %v", internal)
	}
	ingress := internal["spec"].(map[string]any)["ingress"].([]any)
	var sawCIDR, sawHost, sawDb, sawGW bool
	for _, raw := range ingress {
		r := raw.(map[string]any)
		// Every admitted rule is port 9000/TCP only.
		p := ports(r)[0].(map[string]any)
		if p["port"] != "9000" || p["protocol"] != "TCP" {
			t.Fatalf("port %v", p)
		}
		if cs, ok := r["fromCIDRSet"].([]any); ok {
			if cs[0].(map[string]any)["cidr"] != "192.168.33.0/24" {
				t.Fatalf("cidr %v", cs)
			}
			sawCIDR = true
		}
		if es, ok := r["fromEntities"].([]any); ok && es[0] == "host" {
			sawHost = true
		}
		if eps, ok := r["fromEndpoints"].([]any); ok {
			labels := eps[0].(map[string]any)["matchLabels"].(map[string]any)
			if labels["k8s:io.cilium.k8s.namespace.labels.proxcloud.io/platform-role"] == "dbaas" {
				sawDb = true
			}
			if labels["k8s:io.kubernetes.pod.namespace"] == "cnpg-system" {
				t.Fatalf("internal store admits cnpg-system: %v", labels)
			}
			if labels["k8s:io.kubernetes.pod.namespace"] == "platform-edge" {
				sawGW = true
			}
		}
	}
	if !sawCIDR || !sawHost || !sawDb || !sawGW {
		t.Fatalf("internal ingress missing a source (cidr=%v host=%v dbaas=%v gateway=%v): %v", sawCIDR, sawHost, sawDb, sawGW, ingress)
	}
	// Egress keeps only DNS, self and kube-apiserver: no consumer rule.
	egress := internal["spec"].(map[string]any)["egress"].([]any)
	if len(egress) != 3 {
		t.Fatalf("egress %v", egress)
	}
	// The tenant store admits the gateway namespace, the admin sources and the host; never the dbaas selector.
	tenant := StoreFencePolicy("store-green", objectStoreTenant, "platform-edge", sources)
	sawGW = false
	for _, raw := range tenant["spec"].(map[string]any)["ingress"].([]any) {
		r := raw.(map[string]any)
		if eps, ok := r["fromEndpoints"].([]any); ok {
			labels := eps[0].(map[string]any)["matchLabels"].(map[string]any)
			if labels["k8s:io.kubernetes.pod.namespace"] == "platform-edge" {
				sawGW = true
			}
			if labels["k8s:io.cilium.k8s.namespace.labels.proxcloud.io/platform-role"] == "dbaas" {
				t.Fatal("tenant store admits dbaas namespaces")
			}
		}
	}
	if !sawGW {
		t.Fatalf("tenant fence does not admit the gateway: %v", tenant)
	}
	if strings.Contains(fmt.Sprint(tenant["spec"]), "9001") {
		t.Fatal("a port other than 9000 was admitted")
	}
	// No gateway namespace: the tenant store admits only admin sources and the host.
	bare := StoreFencePolicy("store-green", objectStoreTenant, "", sources)
	if n := len(bare["spec"].(map[string]any)["ingress"].([]any)); n != 2 {
		t.Fatalf("tenant fence without a gateway: %d rules", n)
	}
}

func TestObjectStoreProviderBody(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	ri := renderInput()
	body := ObjectStoreProviderBody(b, ri, in.Spec.ObjectStore, "AK", "SK-secret")
	if body["name"] != "Lab Object Storage" || body["type"] != "CLOUD" || body["status"] != "PUBLIC" {
		t.Fatalf("body %v", body)
	}
	cfg := body["config"].(map[string]any)
	if cfg["provider"] != "rustfs" || cfg["s3Endpoint"] != "https://s3.example.invalid" ||
		cfg["adminApiUrl"] != "https://s3.example.invalid:9443" || cfg["attachToNewProjects"] != false ||
		cfg[ProviderMarker] != ri.ID {
		t.Fatalf("config %v", cfg)
	}
	sec := body["secret"].(map[string]any)
	if sec["adminAccessKey"] != "AK" || sec["adminSecretKey"] != "SK-secret" {
		t.Fatalf("secret %v", sec)
	}
	// Adopting the body over a stored row of the same provider adopts by marker.
	row, err := AdoptProvider([]map[string]any{{"_id": "svc-1", "name": "renamed", "config": map[string]any{"provider": "rustfs", ProviderMarker: ri.ID}}}, body)
	if err != nil || row == nil || row["_id"] != "svc-1" {
		t.Fatalf("adopt: %v %v", row, err)
	}
}

func TestFreeSpaceProblem(t *testing.T) {
	in := storeRunInstallation(t)
	defs := []pve.StorageDef{{Storage: "local-lvm", Type: "lvmthin", Content: "images"}}
	// 150 GiB needed, 15% headroom: 176.5 GiB total is the line (150/(1-0.15) = 176.47).
	byNode := map[string][]pve.NodeStorage{"pve1": {{Storage: "local-lvm", Type: "lvmthin", Content: "images", Active: 1, Enabled: 1, Total: 250 << 30, Avail: 200 << 30}}}
	if msg := freeSpaceProblem(in, defs, byNode); msg != "" {
		t.Fatalf("fits: %s", msg)
	}
	byNode["pve1"][0].Avail = 160 << 30
	if msg := freeSpaceProblem(in, defs, byNode); msg == "" {
		t.Fatal("a node without headroom passed")
	}
}

func TestRustfsReady(t *testing.T) {
	pod := func(ns, status string) map[string]any {
		return map[string]any{"metadata": map[string]any{"namespace": ns},
			"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": status}}}}
	}
	if !rustfsReady("store-green", []map[string]any{pod("other", "True"), pod("store-green", "True")}) {
		t.Fatal("a Ready pod was not seen")
	}
	if rustfsReady("store-green", []map[string]any{pod("store-green", "False"), pod("store-blue", "True")}) {
		t.Fatal("an unready store passed")
	}
}

func TestStoreJournalComplete(t *testing.T) {
	f := newPendingFixture(t)
	j := journalFixture(t, f)
	if !storeJournalComplete(j) {
		t.Fatal("a complete journal was refused")
	}
	for name, edit := range map[string]func(*StoreClaimJournal){
		"nil":          func(*StoreClaimJournal) {},
		"not sent":     func(j *StoreClaimJournal) { j.Tenant.Sent = false },
		"no uid":       func(j *StoreClaimJournal) { j.Internal.UID = "" },
		"no resourceV": func(j *StoreClaimJournal) { j.Tenant.ResourceVersion = "" },
	} {
		c := *j
		if name == "nil" {
			if storeJournalComplete(nil) {
				t.Error("nil journal complete")
			}
			continue
		}
		edit(&c)
		if storeJournalComplete(&c) {
			t.Errorf("%s: complete", name)
		}
	}
}

func TestStoreGateNeedsBOMComponents(t *testing.T) {
	in := storeRunInstallation(t)
	// This release's BOM declares the store components: an enabled pair is provisionable and not blocked.
	if !storeComponentsInBOM() || in.ObjectStoreBlocked() {
		t.Fatal("the shipped BOM declares the store components, so an enabled pair is not blocked")
	}
	// A BOM without the store components keeps an enabled pair blocked.
	overrideCurrent(t, Embedded{SHA256: "no-store", BOM: withoutStores(t, embedded(t))})
	if storeComponentsInBOM() || !in.ObjectStoreBlocked() {
		t.Fatal("a BOM without the store components must keep the store block")
	}
	partial := storeRunInstallation(t)
	partial.Status.StoreClaims = &StoreClaimJournal{Tenant: StoreClaimReceipt{Sent: true}}
	if !partial.ObjectStoreBlocked() {
		t.Fatal("a partial journal must block")
	}
	// A disabled block with records is still blocked.
	off := storeRunInstallation(t)
	off.Spec.ObjectStore = &ObjectStoreSpec{}
	off.Status.Components = []ComponentStatus{{Name: objectStoreTenant}}
	if !off.ObjectStoreBlocked() {
		t.Fatal("records without the enabled pair must block")
	}
	// PreserveObjectStore: with the components shipped, an absent block may be turned on; changing a built pair or turning
	// it off still needs the deleteData approval.
	overrideCurrent(t, Embedded{SHA256: "shipped", BOM: embedded(t)})
	s := Spec{ObjectStore: storeRunInstallation(t).Spec.ObjectStore.clone()}
	if err := s.PreserveObjectStore(&Spec{}, nil, false); err != nil {
		t.Fatalf("enabling over an absent block: %v", err)
	}
	changed := *storeRunInstallation(t).Spec.ObjectStore
	changed.TenantSizeGiB = 101
	req := Spec{ObjectStore: &changed}
	if err := req.PreserveObjectStore(&Spec{ObjectStore: storeRunInstallation(t).Spec.ObjectStore.clone()}, built, false); !errors.Is(err, ErrObjectStorePreserved) {
		t.Fatalf("enabled pair changed: %v", err)
	}
}

// The Check rows of an enabled store: the copy warning always; ready, admin and space from what the workload and
// Proxmox report. A read that fails warns; a short board fails the space row.
func TestObjectStoreChecks(t *testing.T) {
	b := storeRunFixture(t)
	in := storeRunInstallation(t)
	seed := newFakeSeed(t, staticCA(t), func() string { return "" })
	seed.sa = wlAdmin
	kc, err := kamajik8s.BuildKubeconfig("wl", seed.url, []byte(seed.caPEM()), wlAdmin)
	if err != nil {
		t.Fatal(err)
	}
	wl, err := kamajik8s.New(kc)
	if err != nil {
		t.Fatal(err)
	}
	pf := Preflight{Installation: in, Workload: wl}
	// No root Secret yet: ready warns (pods unreadable on the fake), admin warns, no CAPI row.
	rows := checkMap(pf.objectStoreChecks(t.Context(), b, in))
	if c := rows["object-store-copy"]; c.Status != CheckWarn || !strings.Contains(c.Message, "no copy outside the host") {
		t.Fatalf("copy row %+v", c)
	}
	if rows["object-store-ready"].Status != CheckWarn || rows["object-store-admin"].Status != CheckWarn {
		t.Fatalf("rows before the store exists: %+v", rows)
	}
	if rows["object-store-admin-sources"].Status != CheckOK {
		t.Fatalf("admin sources row without a site: %+v", rows["object-store-admin-sources"])
	}
	if _, has := rows["object-store-space"]; has {
		t.Fatal("a space row without the CAPI token")
	}
	// Root Secret present, bootstrap not recorded yet: admin warns; once recorded: OK.
	seed.put("/api/v1/namespaces/store-blue/secrets/objectstore-internal-root", map[string]any{"data": map[string]any{storeAccessKeyKey: b64("AK")}})
	if rows = checkMap(pf.objectStoreChecks(t.Context(), b, in)); rows["object-store-admin"].Status != CheckWarn {
		t.Fatalf("admin row before bootstrap: %+v", rows["object-store-admin"])
	}
	in.Status.StoreBootstrapDone = true
	rows = checkMap(pf.objectStoreChecks(t.Context(), b, in))
	if rows["object-store-admin"].Status != CheckOK {
		t.Fatalf("admin row %+v", rows["object-store-admin"])
	}
	// Admin sources overlapping a tenant network fail a row.
	pf.Site = Site{CIDRPool: "192.168.0.0/16"}
	if rows = checkMap(pf.objectStoreChecks(t.Context(), b, in)); rows["object-store-admin-sources"].Status != CheckFail ||
		!strings.Contains(rows["object-store-admin-sources"].Message, "tenants must not reach") {
		t.Fatalf("sources row over the tenant pool: %+v", rows["object-store-admin-sources"])
	}
	pf.Site = Site{}
	// Recorded store inventory omits the planned-fit space row (M1).
	in.Status.StoreClaims = &StoreClaimJournal{}
	rows = checkMap(pf.objectStoreChecks(t.Context(), b, in))
	if _, has := rows["object-store-space"]; has {
		t.Fatal("space row with recorded inventory")
	}
	in.Status.StoreClaims = nil
	// Disabled: no rows at all.
	off := storeRunInstallation(t)
	off.Spec.ObjectStore = nil
	if got := pf.objectStoreChecks(t.Context(), b, off); got != nil {
		t.Fatalf("disabled store rows: %+v", got)
	}
	// A BOM without the gateway route fails one row.
	bare := withObjectStores(t, plain(t))
	rows = checkMap(pf.objectStoreChecks(t.Context(), bare, in))
	if rows["object-store"].Status != CheckFail {
		t.Fatalf("missing route row: %+v", rows)
	}
}

func stdStorageClass(resourceVersion string) map[string]any {
	return map[string]any{
		"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
		"metadata":    map[string]any{"name": "std", "uid": "33333333-3333-4333-8333-333333333333", "resourceVersion": resourceVersion},
		"provisioner": csiDriver, "volumeBindingMode": "WaitForFirstConsumer", "reclaimPolicy": "Delete", "allowVolumeExpansion": true,
		"parameters": map[string]any{"storage": "local-lvm", "csi.storage.k8s.io/fstype": "ext4"},
	}
}

// The stores' Secrets, fence and bootstrap at the workload-machinery level: generated root credentials are sealed
// in Secrets, written as Kubernetes Secrets (never logged), the fence policy is applied, and the bootstrap Job's
// ConfigMap precedes the Job. The store components come from a BOM with them declared (BOM1).
func TestStoreRunStages(t *testing.T) {
	overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: storeRunFixture(t)})
	var adminChecks int
	p := newPlatform(t, RunApply)
	p.wl.put("/api/v1/namespaces/platform-edge/secrets/s3-ca", map[string]any{"data": map[string]any{"tls.crt": b64("-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n")}})
	p.r.CheckAdmin = func(_ context.Context, cfg client.ObjectStoreConfig) error {
		if cfg.AdminURL != "https://s3.example.invalid:9444" || cfg.S3Endpoint != "https://s3.example.invalid:9444" || cfg.AdminAccessKey == "" || cfg.AdminSecretKey == "" {
			t.Errorf("admin check config %+v", cfg)
		}
		adminChecks++
		return nil
	}
	p.mutate(func(r *Run, in *Installation, _ *Secrets) {
		in.Spec.ObjectStore = storeRunInstallation(t).Spec.ObjectStore
		r.BOM.SHA256 = "store-bom"
		r.ID, in.LastRunID = "pr-0123456789abcdef", "pr-0123456789abcdef"
	})
	p.upTo(stageWorkloadPlatform)
	// A fresh cluster: only the chart Cilium installs provides the CiliumNetworkPolicy CRD, and only proxmox-csi's
	// the std StorageClass. ArgoCD renders each when its Application is applied, so the fence and the claims can
	// exist only after the Cilium and proxmox-csi waves: the old ordering (before the waves) fails here.
	p.seed.argo = func(app map[string]any) map[string]map[string]any {
		switch str(app, "spec", "source", "chart") {
		case "cilium":
			p.wl.put("/apis/apiextensions.k8s.io/v1/customresourcedefinitions/ciliumnetworkpolicies.cilium.io", map[string]any{
				"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": map[string]any{"name": "ciliumnetworkpolicies.cilium.io"}})
		case "proxmox-csi-plugin":
			p.wl.put("/apis/storage.k8s.io/v1/storageclasses/std", stdStorageClass("rv-1"))
		}
		return nil
	}
	// The store is enabled on a platform that already runs: Kamaji's etcd and a managed database have their volumes.
	// A deleted database left a released volume, and somebody made a volume of another class by hand.
	released, other := storeTestVolume("gone", "pc-db-gone"), storeTestVolume("other", "")
	released["status"] = map[string]any{"phase": "Released"}
	other["spec"].(map[string]any)["storageClassName"] = "manual"
	storeVolumeLists(p, storeTestVolume("etcd", "kamaji-system"), storeTestVolume("tenant", "pc-db-tenant"), released, other)
	end := ""
	for range 30 {
		end = p.once()
		if !strings.HasPrefix(end, "defer:") {
			break
		}
	}
	if end != "complete" {
		t.Fatalf("store apply: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	_, in, sec := p.state.snapshot()
	if sec.StoreRoots == nil || sec.StoreRoots.Tenant == nil || sec.StoreRoots.Internal == nil {
		t.Fatalf("roots not stored: %+v", sec.StoreRoots)
	}
	// The secrets are on the workload: the root pairs only, never a shared backup user (each project has its own
	// limited user, made when its first database needs a backup), never in the run or logs.
	for _, tc := range []struct{ ns, name string }{{"store-green", "objectstore-root"}, {"store-blue", "objectstore-internal-root"}} {
		s := p.wl.obj("/api/v1/namespaces/" + tc.ns + "/secrets/" + tc.name)
		if s == nil || s["data"] == nil {
			t.Errorf("secret %s/%s missing: %v", tc.ns, tc.name, s)
		}
	}
	if p.wl.obj("/api/v1/namespaces/store-blue/secrets/objectstore-backup") != nil {
		t.Error("a shared objectstore-backup Secret was written")
	}
	p.leaks(t, sec.StoreRoots.Tenant.SecretKey, sec.StoreRoots.Internal.SecretKey)
	// The ingress fence is on the cluster for both stores and no bootstrap Job exists.
	if p.wl.obj("/apis/cilium.io/v2/namespaces/store-green/ciliumnetworkpolicies/proxcloud-objectstore-ingress") == nil ||
		p.wl.obj("/apis/cilium.io/v2/namespaces/store-blue/ciliumnetworkpolicies/proxcloud-objectstore-ingress") == nil {
		t.Error("fence policy missing")
	}
	if p.wl.obj("/apis/batch/v1/namespaces/store-blue/jobs/objectstore-bootstrap") != nil ||
		p.wl.obj("/api/v1/namespaces/store-blue/configmaps/objectstore-backup-policy") != nil {
		t.Error("bootstrap Job or ConfigMap still rendered")
	}
	if adminChecks != 1 {
		t.Fatalf("internal store admin check ran %d times", adminChecks)
	}
	if !in.Status.StoreBootstrapDone {
		t.Error("admin check outcome not recorded")
	}
	if !storeJournalComplete(in.Status.StoreClaims) || in.Status.StoreClaims.Tenant.Namespace != "store-green" || in.Status.StoreClaims.Internal.Namespace != "store-blue" {
		t.Errorf("journal %+v", in.Status.StoreClaims)
	}
	// The rustfs provider was registered with the root key in its secret and the attach was not reset by the run.
	var found map[string]any
	for _, body := range p.registers {
		if str(body, "config", "provider") == "rustfs" {
			found = body
		}
	}
	if found == nil || str(found, "config", "s3Endpoint") != "https://s3.example.invalid" || str(found, "config", "adminApiUrl") != "https://s3.example.invalid:9443" || in.Status.Providers == nil || in.Status.Providers.ObjectStorage == "" {
		t.Errorf("object storage provider not registered: %v, ids %+v", found, in.Status.Providers)
	}
	if str(found, "secret", "adminSecretKey") != sec.StoreRoots.Tenant.SecretKey {
		t.Error("provider secret is not the tenant root key")
	}
	// The Databases provider carries the platform-managed backup block: the internal store's in-cluster Service in the
	// BOM's internal namespace, cnpg-backups as the base name each project's own bucket is derived from, no project
	// prefix, path-style, and the internal store's admin credential sealed in the row's secret only (the portal
	// creates each project's bucket and limited backup user with it).
	var dbBody map[string]any
	for _, body := range p.registers {
		if str(body, "config", "provider") == "dbaas" {
			dbBody = body
		}
	}
	if dbBody == nil {
		t.Fatal("the Databases provider was not registered")
	}
	block, _ := dig(dbBody, "config", "database", "backup").(map[string]any)
	if block["endpoint"] != "http://objectstore-internal-svc.store-blue.svc.cluster.local:9000" || block["bucket"] != InternalBucket ||
		block["pathStyle"] != true || block["platformManaged"] != true || block["region"] != storeRegion || block["prefix"] != nil ||
		block["storeNamespace"] != "store-blue" || block["adminApiUrl"] != "https://s3.example.invalid:9444" {
		t.Fatalf("database backup block %v", block)
	}
	if strings.Contains(fmt.Sprint(dbBody["config"]), sec.StoreRoots.Internal.SecretKey) || strings.Contains(fmt.Sprint(dbBody["config"]), sec.StoreRoots.Internal.AccessKey) {
		t.Fatal("the internal store's root key reached the database provider config")
	}
	if str(dbBody, "secret", "backupAdminAccessKey") != sec.StoreRoots.Internal.AccessKey || str(dbBody, "secret", "backupAdminSecretKey") != sec.StoreRoots.Internal.SecretKey {
		t.Fatal("the internal store's admin credential is not sealed on the database provider secret")
	}
	if dig(dbBody, "secret", "backupAccessKey") != nil || dig(dbBody, "secret", "backupSecretKey") != nil {
		t.Fatal("a shared backup user's keys are still on the database provider")
	}
	// And the provider reads that body as a platform-managed backup store: the fence admits the internal store, the
	// policy is the platform one, and a catalog with more engines keeps it.
	var es externalservice.ExternalService
	if raw, _ := json.Marshal(dbBody); json.Unmarshal(raw, &es) != nil {
		t.Fatal("database provider body does not decode")
	}
	dc := es.DbaasConfig()
	if !dc.Backup.PlatformManaged || !dc.Backup.Enabled() || !dc.EgressFence || dc.Validate() != nil || dc.BackupPolicy() != "platform-db-v1" {
		t.Fatalf("built dbaas config: %+v (validate %v)", dc, dc.Validate())
	}
	dc.Engines[dbaas.EngineMariaDB] = dbaas.EngineOffer{Versions: []string{"11.8"}}
	if dc.BackupPolicy() != "platform-db-v1" {
		t.Fatalf("a second engine lost the platform store: %v", dc.Validate())
	}
}

// Without object storage (or before the run generated the limited user's keys) the Databases provider carries no
// backup block, and an operator row's JSON cannot opt into the platform-managed policy.
func TestDatabaseProviderBackupBlockNeedsStoreAndKeys(t *testing.T) {
	b := storeRunFixture(t)
	ri := storeRenderInput()
	keys := &S3Key{AccessKey: "pcintrAK", SecretKey: "secret"}
	for name, tc := range map[string]struct {
		store *ObjectStoreSpec
		keys  *S3Key
		want  bool
	}{
		"store off, keys":   {nil, keys, false},
		"store on, no keys": {&ObjectStoreSpec{Enabled: true}, nil, false},
		"store on, keys":    {&ObjectStoreSpec{Enabled: true}, keys, true},
	} {
		ri.ObjectStore, ri.StoreBackupAdmin = tc.store, tc.keys
		if tc.store != nil {
			tc.store.Host = "s3.example.invalid"
		}
		_, db := ProviderBodies(b, ri, plantKubeconfig)
		has := dig(db, "config", "database", "backup") != nil
		if has != tc.want || (dig(db, "secret", "backupAdminAccessKey") != nil) != tc.want {
			t.Errorf("%s: backup block present = %v, want %v", name, has, tc.want)
		}
	}
	// A BOM whose internal store is in another namespace routes to that namespace's Service.
	b2 := storeRunFixture(t)
	comp(t, b2, ClusterWorkload, objectStoreInternal).Namespace = "other-internal"
	ri.ObjectStore, ri.StoreBackupAdmin = &ObjectStoreSpec{Enabled: true, Host: "s3.example.invalid"}, keys
	_, db := ProviderBodies(b2, ri, plantKubeconfig)
	if got := dig(db, "config", "database", "backup", "endpoint"); got != "http://objectstore-internal-svc.other-internal.svc.cluster.local:9000" {
		t.Fatalf("endpoint for a non-default store namespace = %v", got)
	}
	if got := dig(db, "config", "database", "backup", "storeNamespace"); got != "other-internal" {
		t.Fatalf("storeNamespace for a non-default store namespace = %v", got)
	}
}

// M2: the gateway address is checked against the pool and the addresses other platform Services hold, on both the
// preview and the render path; Validate refuses an address outside the pool or on the gateway/seed/VIP.
func TestStoreGatewayAddressChecks(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	for name, tc := range map[string]struct {
		edit   func(*Installation, *ObjectStoreSpec)
		render bool
	}{
		"outside pool": {func(_ *Installation, s *ObjectStoreSpec) { s.GatewayIP = "10.200.200.221" }, true},
		"IPv6":         {func(_ *Installation, s *ObjectStoreSpec) { s.GatewayIP = "2001:db8::2" }, true},
		"loopback":     {func(_ *Installation, s *ObjectStoreSpec) { s.GatewayIP = "127.0.0.1" }, true},
		"Argo CD": {func(i *Installation, s *ObjectStoreSpec) {
			i.Spec.Access.ArgoCD = &ArgoCDAccess{Address: s.GatewayIP, Sources: []string{"192.0.2.0/24"}}
		}, true},
		"still assigned to Argo CD": {func(i *Installation, s *ObjectStoreSpec) { i.Status.ArgoCDURL = "https://" + s.GatewayIP }, false},
		"sandbox": {func(i *Installation, s *ObjectStoreSpec) {
			i.Spec.Sandbox = sharedSandbox()
			s.GatewayIP = i.Spec.Sandbox.ProxyAddress
		}, true},
		"still assigned to sandbox": {func(i *Installation, s *ObjectStoreSpec) {
			i.Status.Sandbox = &SandboxStatus{Placement: SandboxShared, ProxyAddress: s.GatewayIP}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, in2, image := gatewayPreviewFixture(t)
			tc.edit(in2, in2.Spec.ObjectStore)
			if _, _, err := storeGatewayValues(b, in2, "example.invalid", image); err == nil {
				t.Error("preview accepted the address")
			}
			if !tc.render {
				return // recorded status is checked by the preview only; the render input carries no status
			}
			ri := storeRenderInput()
			s2 := *in.Spec.ObjectStore
			tc.edit(in2, &s2)
			ri.ObjectStore = &s2
			ri.ArgoCD = in2.Spec.Access.ArgoCD
			if sb := in2.Spec.Sandbox; sb != nil {
				ri.Sandbox = &RenderSandbox{Mode: sb.Placement, ProxyAddress: sb.ProxyAddress}
			}
			if _, err := gatewayChartValues(b, *comp(t, b, ClusterWorkload, servicesGateway), ri); err == nil {
				t.Error("render accepted the address")
			}
		})
	}
	// Validate: the gateway address outside the pool and on the API VIP fails the record.
	for name, mut := range map[string]func(*Installation){
		"gateway outside pool": func(i *Installation) { i.Spec.ObjectStore.GatewayIP = "10.200.200.221" },
		"gateway on the VIP":   func(i *Installation) { i.Spec.ObjectStore.GatewayIP = i.Spec.Clusters[0].Endpoint },
		"gateway not IPv4":     func(i *Installation) { i.Spec.ObjectStore.GatewayIP = "not-an-ip" },
		"gateway in network":   func(i *Installation) { i.Spec.ObjectStore.GatewayIP = "10.200.200.1" },
	} {
		t.Run(name, func(t *testing.T) {
			i := storeRunInstallation(t)
			mut(i)
			if err := i.Validate(); err == nil {
				t.Error("Validate accepted the gateway address")
			}
		})
	}
	if err := storeRunInstallation(t).Validate(); err != nil {
		t.Fatalf("fixture must be valid: %v", err)
	}
}

// storeVolumeLists puts the cluster's volume list and the two empty claim lists of the store namespaces.
func storeVolumeLists(p *platform, volumes ...any) {
	list := func(path, kind string, items []any) {
		p.wl.put(path, map[string]any{"apiVersion": "v1", "kind": kind, "metadata": map[string]any{"resourceVersion": "rv-1"}, "items": items})
	}
	list("/api/v1/namespaces/store-green/persistentvolumeclaims", "PersistentVolumeClaimList", []any{})
	list("/api/v1/namespaces/store-blue/persistentvolumeclaims", "PersistentVolumeClaimList", []any{})
	list("/api/v1/persistentvolumes", "PersistentVolumeList", append([]any{}, volumes...))
}

func storeTestVolume(name, ns string) map[string]any {
	spec := map[string]any{"storageClassName": "std", "csi": map[string]any{"driver": csiDriver, "volumeHandle": "lab/pve1/local-lvm/vm-9999-pvc-" + name}}
	phase := "Available"
	if ns != "" {
		phase = "Bound"
		spec["claimRef"] = map[string]any{"namespace": ns, "name": "data-" + name, "uid": "claim-" + name}
	}
	return map[string]any{"metadata": map[string]any{"name": "pvc-" + name, "uid": "pv-" + name, "resourceVersion": "rv-1"}, "spec": spec,
		"status": map[string]any{"phase": phase}}
}

// A store install is refused, with nothing written, beside a volume of a store namespace or one without an owner, which
// a fresh claim could bind. (TestStoreRunStages installs beside the volumes of Kamaji's etcd and of a database.)
func TestStoreClaimsRefuseLeftVolumes(t *testing.T) {
	for name, ns := range map[string]string{"the tenant store": "store-green", "the internal store": "store-blue", "no owner": ""} {
		t.Run(name, func(t *testing.T) {
			overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: storeRunFixture(t)})
			p := newPlatform(t, RunApply)
			p.mutate(func(r *Run, in *Installation, _ *Secrets) {
				in.Spec.ObjectStore = storeRunInstallation(t).Spec.ObjectStore
				r.ID, in.LastRunID = "pr-0123456789abcdef", "pr-0123456789abcdef"
			})
			p.wl.put("/apis/storage.k8s.io/v1/storageclasses/std", map[string]any{
				"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
				"metadata":    map[string]any{"name": "std", "uid": "33333333-3333-4333-8333-333333333333", "resourceVersion": "rv-1"},
				"provisioner": csiDriver, "volumeBindingMode": "WaitForFirstConsumer", "reclaimPolicy": "Delete", "allowVolumeExpansion": true,
				"parameters": map[string]any{"storage": "local-lvm", "csi.storage.k8s.io/fstype": "ext4"}})
			storeVolumeLists(p, storeTestVolume("x", ns))
			run, in, sec := p.state.snapshot()
			x := &acq{r: p.r, run: run, in: in, sec: sec, bom: storeRunFixture(t)}
			seed, _ := x.seed()
			wl, err := x.workload(t.Context(), seed)
			if err != nil {
				t.Fatal(err)
			}
			err = x.storeClaimsStep(t.Context(), wl)
			var se *stageErr
			if !errors.As(err, &se) || se.code != CodeObjectStorePreserved {
				t.Fatalf("not refused: %v", err)
			}
			if _, in, _ := p.state.snapshot(); in.Status.StoreClaims != nil {
				t.Errorf("a refused install left a journal: %+v", in.Status.StoreClaims)
			}
		})
	}
}

// A missing Cilium CRD or std StorageClass is a wait, not a permanent failure: a fresh cluster answers 404 until the
// provider's wave has synced.
func TestStorePrerequisite404Waits(t *testing.T) {
	overrideCurrent(t, Embedded{SHA256: "store-bom", BOM: storeRunFixture(t)})
	p := newPlatform(t, RunApply)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.Spec.ObjectStore = storeRunInstallation(t).Spec.ObjectStore
	})
	run, in, sec := p.state.snapshot()
	x := &acq{r: p.r, run: run, in: in, sec: sec, bom: storeRunFixture(t)}
	seed, _ := x.seed()
	wl, err := x.workload(t.Context(), seed)
	if err != nil {
		t.Fatal(err)
	}
	var se *stageErr
	// No std StorageClass on the fake: the claims wait for proxmox-csi.
	if err := x.storeClaimsStep(t.Context(), wl); !errors.As(err, &se) || se.kind != kindWait {
		t.Fatalf("claims without a StorageClass: %v", err)
	}
	// No Cilium CRD: the fence waits for Cilium.
	if err := x.storeFence(t.Context(), wl); !errors.As(err, &se) || se.kind != kindWait {
		t.Fatalf("fence without the CRD: %v", err)
	}
}

// Adoption must clear a stored backup block and the internal store's admin credential when the body has no
// database.backup (object storage off, or before the credential exists): an adopted row must not keep a stale store.
func TestAdoptProviderClearsStaleBackupBlock(t *testing.T) {
	b := storeRunFixture(t)
	ri := storeRenderInput()
	ri.ObjectStore, ri.StoreBackupAdmin = &ObjectStoreSpec{Enabled: true, Host: "s3.example.invalid"}, &S3Key{AccessKey: "pcintrAK", SecretKey: "secret"}
	_, on := ProviderBodies(b, ri, plantKubeconfig)
	ri.ObjectStore, ri.StoreBackupAdmin = nil, nil
	_, off := ProviderBodies(b, ri, plantKubeconfig)
	if dig(off, "config", "database", "backup") != nil || dig(off, "secret", "backupAdminAccessKey") != nil {
		t.Fatal("the off body still carries a backup block")
	}
	stored := map[string]any{"_id": "svc-db", "name": str(on, "name"), "status": "PUBLIC",
		"config": map[string]any{"provider": "dbaas", ProviderMarker: ri.ID,
			"database": map[string]any{"lbAddressPool": "services", "backup": map[string]any{"bucket": InternalBucket, "prefix": "projects", "platformManaged": true}}},
		"secret": map[string]any{"kubeconfig": "sealed", "backupAdminAccessKey": "sealed-ak", "backupAdminSecretKey": "sealed-sk"}}
	row, err := AdoptProvider([]map[string]any{stored}, off)
	if err != nil {
		t.Fatal(err)
	}
	if dig(row, "config", "database", "backup") != nil {
		t.Fatalf("stale backup block survived adoption: %v", dig(row, "config", "database"))
	}
	if dig(row, "config", "database", "egressFence") != true {
		t.Fatalf("the rest of the database block was lost: %v", dig(row, "config", "database"))
	}
	// On -> on rewrites the block.
	row, err = AdoptProvider([]map[string]any{stored}, on)
	if err != nil || dig(row, "config", "database", "backup", "manual") == nil && dig(row, "config", "database", "backup", "bucket") != InternalBucket {
		t.Fatalf("backup block not rewritten on adoption: %v %v", dig(row, "config", "database"), err)
	}
}

// A rustfs row adopted with a body that carries no caCert (the trust moved to a public certificate) loses the pinned
// CA; one with a caCert takes it. The database backup block carries the same trust.
func TestAdoptProviderOwnsCACert(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	ri := renderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	with := *in.Spec.ObjectStore
	with.CACert = "-----BEGIN CERTIFICATE-----\nINTERNAL\n"
	pinned := ObjectStoreProviderBody(b, ri, &with, "AK", "SK")
	without := *in.Spec.ObjectStore
	without.CACert = ""
	public := ObjectStoreProviderBody(b, ri, &without, "AK", "SK")
	cfg := map[string]any{ProviderMarker: ri.ID}
	for k, v := range pinned["config"].(map[string]any) {
		cfg[k] = v
	}
	stored := map[string]any{"_id": "svc-s3", "name": str(pinned, "name"), "status": "PUBLIC", "config": cfg}
	row, err := AdoptProvider([]map[string]any{stored}, public)
	if err != nil {
		t.Fatal(err)
	}
	if v := dig(row, "config", "caCert"); v != nil {
		t.Fatalf("stale caCert survived adoption: %v", v)
	}
	row, err = AdoptProvider([]map[string]any{row}, pinned)
	if err != nil || dig(row, "config", "caCert") != with.CACert {
		t.Fatalf("caCert not written on adoption: %v %v", dig(row, "config", "caCert"), err)
	}
	ri.ObjectStore, ri.StoreBackupAdmin = &with, &S3Key{AccessKey: "pcintrAK", SecretKey: "secret"}
	if _, db := ProviderBodies(b, ri, plantKubeconfig); dig(db, "config", "database", "backup", "caCert") != with.CACert {
		t.Fatalf("backup block trust: %v", dig(db, "config", "database", "backup"))
	}
}

// The store chart's pod carries a sum of its root credential, so a new credential rolls the pod (RustFS reads the
// Secret only at start); the sum changes with the key and never contains it.
func TestStoreChartValuesRootSum(t *testing.T) {
	b, in := storeRunFixture(t), storeRunInstallation(t)
	ri := renderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	one, two := &S3Key{AccessKey: "pcroot1", SecretKey: "secret-one"}, &S3Key{AccessKey: "pcroot1", SecretKey: "secret-two"}
	sum := func(k *S3Key) string {
		ri.StoreRootSums = map[string]string{objectStoreTenant: storeRootSum(k)}
		v, err := storeChartValues(b, ri, *comp(t, b, ClusterWorkload, objectStoreTenant))
		if err != nil {
			t.Fatal(err)
		}
		return v["podAnnotations"].(map[string]any)["proxcloud.io/root-credential-sum"].(string)
	}
	a, c := sum(one), sum(two)
	if a == "" || a == c || len(a) != 16 {
		t.Fatalf("sums %q %q", a, c)
	}
	if strings.Contains(a, "secret") || a == storeRootSum(nil) {
		t.Fatalf("sum leaks or is empty: %q", a)
	}
}
