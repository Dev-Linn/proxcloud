package platformlife

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// rustfsChartArchive is the rustfs 1.0.7 chart the BOM pins, from upstream with the digest the BOM records: once per
// digest, then from the test chart cache (thirdPartyArchive's pattern for a chart in an https:// repository).
func rustfsChartArchive(t *testing.T) string {
	t.Helper()
	const version = "1.0.7"
	digest := "sha256:f4ae63a21922549300fb4ed8a5f60c3068860ab1bb2b26f89e191b898c2dcbe5"
	path, _, err := cachedBlob(chartCacheDir(), digest, func() ([]byte, error) {
		t.Logf("chart cache: pulling rustfs %s (%s) from upstream", version, digest)
		dir := t.TempDir()
		if out, err := exec.Command(helmBin(t), "pull", "rustfs", "--repo", "https://charts.rustfs.com", "--version", version, "-d", dir).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("%v\n%s", err, out)
		}
		return os.ReadFile(filepath.Join(dir, "rustfs-"+version+".tgz"))
	})
	return chartOrSkip(t, "rustfs "+version, path, err)
}

// storeRootSecretKeys are the keys the chart's envFrom turns into RUSTFS_ACCESS_KEY / RUSTFS_SECRET_KEY; the chart's
// own secret.yaml writes the same two names into the Secret it renders (this test asserts it renders none).
func storeRootSecretKeys(t *testing.T, sec map[string]any) map[string]string {
	t.Helper()
	out := map[string]string{}
	data, _ := sec["stringData"].(map[string]any)
	for k, v := range data {
		out[k], _ = v.(string)
	}
	return out
}

// TestStoreChartValuesRenderRustFS renders the real rustfs 1.0.7 chart with exactly the values storeChartValues
// returns, for both stores: the run owns the data claim and the root Secret, so the chart must render neither.
func TestStoreChartValuesRenderRustFS(t *testing.T) {
	helm := helmBin(t)
	chart := rustfsChartArchive(t)
	b, in := storeRunFixture(t), storeRunInstallation(t)
	ri := storeRenderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	ri.StoreRootSums = map[string]string{objectStoreTenant: "0123456789abcdef", objectStoreInternal: "fedcba9876543210"}
	repository, ref := imageRepository(b.Images.Rustfs)
	pinnedImage := repository + ":" + ref
	for _, component := range []string{objectStoreTenant, objectStoreInternal} {
		c := *comp(t, b, ClusterWorkload, component)
		values, err := storeChartValues(b, ri, c)
		if err != nil {
			t.Fatalf("%s: values: %v", component, err)
		}
		objs := byKindName(t, helm, chart, c.Name, c.Namespace, values)
		var kinds []string
		for key := range objs {
			kinds = append(kinds, key)
			if strings.HasPrefix(key, "PersistentVolumeClaim/") {
				t.Errorf("%s: the chart rendered %s; the run owns the data claim", component, key)
			}
			if strings.HasPrefix(key, "Secret/") {
				t.Errorf("%s: the chart rendered %s; root credentials come from the run's existing Secret", component, key)
			}
		}
		dep := objs["Deployment/"+component]
		if dep == nil {
			t.Fatalf("%s: no Deployment; rendered %v", component, slices.Sorted(slices.Values(kinds)))
		}
		// The chart puts the credential sum on the pod template, so a new root credential rolls the pod.
		if ann, _ := dep["spec"].(map[string]any)["template"].(map[string]any)["metadata"].(map[string]any)["annotations"].(map[string]any); ann["proxcloud.io/root-credential-sum"] != ri.StoreRootSums[component] {
			t.Fatalf("%s: pod template annotations %v", component, ann)
		}
		pod := dep["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		// One data volume, the run's <component>-data; no logs claim.
		vols := pod["volumes"].([]any)
		var claimNames []string
		for _, raw := range vols {
			if pvc, ok := raw.(map[string]any)["persistentVolumeClaim"].(map[string]any); ok {
				claimNames = append(claimNames, fmt.Sprint(pvc["claimName"]))
			}
		}
		if len(vols) != 1 || !slices.Equal(claimNames, []string{component + "-data"}) {
			t.Errorf("%s: volumes %v, want only claimName %s-data", component, vols, component)
		}
		if dig(pod, "nodeSelector", GroupLabel) != GroupSystem {
			t.Errorf("%s: nodeSelector %v, want %s=%s", component, pod["nodeSelector"], GroupLabel, GroupSystem)
		}
		if tol, _ := pod["tolerations"].([]any); len(tol) != 0 {
			t.Errorf("%s: tolerations %v, want none on the system group", component, tol)
		}
		// Init and main containers both run the pinned RustFS digest (the chart default init is busybox).
		for _, raw := range append(pod["initContainers"].([]any), pod["containers"].([]any)...) {
			ctr := raw.(map[string]any)
			if ctr["image"] != pinnedImage || !strings.Contains(pinnedImage, "@sha256:") {
				t.Errorf("%s: container %v image %q, want payload %s", component, ctr["name"], ctr["image"], pinnedImage)
			}
		}
		main := pod["containers"].([]any)[0].(map[string]any)
		var secretRef string
		for _, raw := range main["envFrom"].([]any) {
			if ref, ok := raw.(map[string]any)["secretRef"].(map[string]any); ok {
				secretRef = fmt.Sprint(ref["name"])
			}
		}
		if secretRef != StoreRootSecretName(component) {
			t.Errorf("%s: envFrom secretRef %q, want %s", component, secretRef, StoreRootSecretName(component))
		}
		roots, _ := storeRoots(nil)
		root := roots.Tenant
		if component == objectStoreInternal {
			root = roots.Internal
		}
		sec := storeRootSecret(b, ri, c.Namespace, component, root)
		if got := storeRootSecretKeys(t, sec); got["RUSTFS_ACCESS_KEY"] != root.AccessKey || got["RUSTFS_SECRET_KEY"] != root.SecretKey || len(got) != 2 ||
			storeAccessKeyKey != "RUSTFS_ACCESS_KEY" || storeSecretKeyKey != "RUSTFS_SECRET_KEY" {
			t.Errorf("%s: root Secret keys %v, want RUSTFS_ACCESS_KEY/RUSTFS_SECRET_KEY", component, got)
		}
		cfg := objs["ConfigMap/"+component+"-config"]
		if str(cfg, "data", "RUSTFS_OBS_ENVIRONMENT") != "production" || str(cfg, "data", "RUSTFS_OBS_LOGGER_LEVEL") != storeLogLevel ||
			str(cfg, "data", "RUSTFS_CONSOLE_ENABLE") != "false" || str(cfg, "data", "RUSTFS_OBS_LOG_DIRECTORY") != "" {
			t.Errorf("%s: ConfigMap data %v", component, dig(cfg, "data"))
		}
		svc := objs["Service/"+component+"-svc"]
		if svc == nil || str(svc, "spec", "type") != "ClusterIP" {
			t.Fatalf("%s: Service %s-svc missing or not ClusterIP: %v", component, component, svc)
		}
		ports := map[string]string{}
		for _, raw := range svc["spec"].(map[string]any)["ports"].([]any) {
			p := raw.(map[string]any)
			ports[fmt.Sprint(p["name"])] = fmt.Sprint(p["port"])
		}
		if ports["endpoint"] != "9000" || len(ports) != 2 {
			t.Errorf("%s: Service %s-svc ports %v, want endpoint 9000 (+ console)", component, component, ports)
		}
		if component == objectStoreInternal && !strings.HasPrefix(storeInternalService(c.Namespace), component+"-svc."+c.Namespace+".svc.cluster.local:9000") {
			t.Errorf("internal backup endpoint %q does not name the rendered Service %s-svc", storeInternalService(c.Namespace), component)
		}
	}
}

// TestGatewayChartValuesRenderAgainstStores renders the gateway chart with exactly the values gatewayChartValues
// returns and checks every backend names the Service and port the rustfs chart renders for each store.
func TestGatewayChartValuesRenderAgainstStores(t *testing.T) {
	helm := helmBin(t)
	b, in := storeRunFixture(t), storeRunInstallation(t)
	ri := storeRenderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	gc := *comp(t, b, ClusterWorkload, servicesGateway)
	values, err := gatewayChartValues(b, gc, ri)
	if err != nil {
		t.Fatalf("gateway values: %v", err)
	}
	objs := byKindName(t, helm, "../../deploy/charts/proxcloud-services-gateway", gc.Name, gc.Namespace, values)
	cfg := str(objs["ConfigMap/gateway-"+gc.Name], "data", "haproxy.cfg")
	var servers []string
	for line := range strings.Lines(cfg) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "server ") {
			servers = append(servers, line)
		}
	}
	want := []string{
		"server objectstore objectstore-svc.store-green.svc.cluster.local:9000 check",
		"server objectstore objectstore-svc.store-green.svc.cluster.local:9000 check",
		"server objectstore-internal objectstore-internal-svc.store-blue.svc.cluster.local:9000 check",
	}
	if !slices.Equal(servers, want) {
		t.Fatalf("gateway backends %v, want %v", servers, want)
	}
}
