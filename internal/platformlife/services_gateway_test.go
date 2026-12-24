package platformlife

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Exercise the gateway chart in the regular Go chart-render suite as well
// as its standalone Python tests. No BOM pin, cluster or registry is needed.
func TestServicesGatewayNamespaces(t *testing.T) {
	helm := helmBin(t)
	const chart = "../../deploy/charts/proxcloud-services-gateway"
	render := func(namespace string, args ...string) ([]byte, error) {
		cmd := []string{"template", "edge", chart, "--namespace", namespace}
		return exec.Command(helm, append(cmd, args...)...).CombinedOutput()
	}
	if out, err := render("default"); err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("the disabled gateway rendered resources: %v\n%s", err, out)
	}
	args := []string{"--set", "enabled=true", "--set-string", "address=192.0.2.10,tlsSecretName=edge-tls,s3.hostname=s3.example.invalid,s3.adminSources={192.168.50.0/24}",
		"--set-string", "image=registry.invalid/library/haproxy@sha256:" + strings.Repeat("a", 64)}
	// A gateway and the paired stores cannot own one another's namespaces.
	// Keep the backend service and port fixed and never infer either store
	// from the Helm release namespace.
	for _, tc := range []struct{ gateway, tenant, internal string }{
		{"edge", "", ""}, {"edge", "tenant", "tenant"}, {"edge", "edge", "private"}, {"edge", "tenant", "edge"},
		{"kube-system", "tenant", "private"}, {"edge", "default", "private"}, {"edge", "tenant", "openshift"},
	} {
		set := "s3.tenantNamespace=" + tc.tenant + ",s3.internalNamespace=" + tc.internal
		out, err := render(tc.gateway, append(args, "--set-string", set)...)
		if err == nil || !strings.Contains(strings.ToLower(string(out)), "namespace") {
			t.Fatalf("expected namespace refusal for %+v: %v\n%s", tc, err, out)
		}
	}
	out, err := render("edge", append(args, "--set-string", "s3.tenantNamespace=tenant-store,s3.internalNamespace=private-store")...)
	if err != nil {
		t.Fatalf("render with the store namespaces: %v\n%s", err, out)
	}
	objects := yamlObjects(t, out)
	var servers []string
	for _, o := range objects {
		if str(o, "metadata", "namespace") != "edge" {
			t.Fatal("a gateway resource was placed outside the gateway namespace")
		}
		for line := range strings.Lines(str(o, "data", "haproxy.cfg")) {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "server ") {
				servers = append(servers, line)
			}
		}
	}
	if len(objects) != 9 || len(servers) != 3 || servers[0] != "server objectstore objectstore-svc.tenant-store.svc.cluster.local:9000 check" ||
		servers[2] != "server objectstore-internal objectstore-internal-svc.private-store.svc.cluster.local:9000 check" {
		t.Fatalf("unexpected gateway resources or upstream: %d, %v", len(objects), servers)
	}
}

// The chart's schema and defaults accept exactly what storeGatewayValues
// returns (image, address, tlsSecretName, s3 without limits or enabled) and
// the default image is a valid pinned reference. An activation adds enabled.
func TestServicesGatewayPreviewValues(t *testing.T) {
	helm := helmBin(t)
	const chart = "../../deploy/charts/proxcloud-services-gateway"
	raw, err := os.ReadFile(chart + "/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Enabled bool   `yaml:"enabled"`
		Image   string `yaml:"image"`
		S3      struct {
			MaxBodyBytes      int `yaml:"maxBodyBytes"`
			RequestsPerSecond int `yaml:"requestsPerSecond"`
		} `yaml:"s3"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if values.Enabled || !gatewayImagePinned(values.Image) || values.S3.MaxBodyBytes != 64<<20 || values.S3.RequestsPerSecond != 100 {
		t.Fatalf("gateway defaults %+v do not pin a digest image with the preview limits", values)
	}
	image := "registry.invalid/platform/gateway@sha256:" + strings.Repeat("a", 64)
	preview := []string{"--set-string", "image=" + image + ",address=192.0.2.10,tlsSecretName=edge.tls," +
		"s3.hostname=s3.example.invalid,s3.tenantNamespace=store-green,s3.internalNamespace=store-blue,s3.adminSources={192.168.50.0/24}"}
	// What the preview returns renders nothing until activation sets enabled.
	if out, err := exec.Command(helm, append([]string{"template", "platform-edge", chart, "--namespace", "platform-edge"}, preview...)...).CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("preview values alone rendered resources: %v\n%s", err, out)
	}
	out, err := exec.Command(helm, append([]string{"template", "platform-edge", chart, "--namespace", "platform-edge",
		"--set", "enabled=true"}, preview...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("preview values with enabled refused: %v\n%s", err, out)
	}
	cfg := ""
	for _, o := range yamlObjects(t, out) {
		if str(o, "kind") == "ConfigMap" {
			cfg = str(o, "data", "haproxy.cfg")
		}
	}
	if !strings.Contains(cfg, "req.hdr_val(content-length) gt 67108864") || !strings.Contains(cfg, "sc_http_req_rate(0) gt 100") {
		t.Fatalf("chart defaults did not fill the preview's request limits:\n%s", cfg)
	}
	// The pinned default image is used when the preview's image is not overridden.
	out, err = exec.Command(helm, "template", "platform-edge", chart, "--namespace", "platform-edge", "--set", "enabled=true",
		"--set-string", "address=192.0.2.10,tlsSecretName=edge.tls,s3.hostname=s3.example.invalid,s3.tenantNamespace=store-green,s3.internalNamespace=store-blue,s3.adminSources={192.168.50.0/24}").CombinedOutput()
	if err != nil || !strings.Contains(string(out), values.Image) {
		t.Fatalf("pinned default image not rendered: %v\n%s", err, out)
	}
}

// The check behind upgradeFrom of services-gateway (docs/ci-release.md, "What a release checks about its BOM pairs").
// From the chart of every previous BOM to the chart in the tree, with the values a run writes, the ConfigMap changes and
// the Deployment changes in the annotation that rolls its pods and, from 0.3.3, in how a pod stops (a preStop sleep and
// the grace period), and nothing else: the Services with the site's address,
// the certificates and the issuers stay as they are. A previous BOM that pins the version in the tree (0.17.0-rc.1,
// 0.17.0 and 0.17.1) changes nothing.
func TestServicesGatewayMoveChangesOnlyTheConfig(t *testing.T) {
	helm := helmBin(t)
	b, in, ri := storeRunFixture(t), storeRunInstallation(t), storeRenderInput()
	ri.ObjectStore = in.Spec.ObjectStore
	c := *comp(t, b, ClusterWorkload, servicesGateway)
	values, err := gatewayChartValues(b, c, ri)
	if err != nil {
		t.Fatal(err)
	}
	const local = "../../deploy/charts/proxcloud-services-gateway"
	meta, err := os.ReadFile(local + "/Chart.yaml")
	if err != nil {
		t.Fatal(err)
	}
	prev, err := Previous()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, old := range prev {
		for _, o := range old.Components {
			if o.Name != servicesGateway || seen[o.Chart.Version] {
				continue
			}
			seen[o.Chart.Version] = true
			was, is := byKindName(t, helm, pinnedChart(t, o.Chart), c.Name, c.Namespace, values), byKindName(t, helm, local, c.Name, c.Namespace, values)
			if strings.Contains(string(meta), "\nversion: "+o.Chart.Version+"\n") {
				if diff := differing(was, is); len(diff) != 0 || len(is) != len(was) {
					t.Errorf("chart %s as published and in the tree differ in %v (%d and %d objects)", o.Chart.Version, diff, len(was), len(is))
				}
				continue
			}
			config, deployment := "ConfigMap/gateway-"+c.Name, "Deployment/gateway-"+c.Name
			if diff := differing(was, is); !slices.Equal(diff, []string{config, deployment}) || len(is) != len(was) {
				t.Fatalf("chart %s to the tree changes %v, want the config and the pods' annotation alone (%d and %d objects)", o.Chart.Version, diff, len(was), len(is))
			}
			for _, objs := range []map[string]map[string]any{was, is} {
				a := dig(objs[deployment], "spec", "template", "metadata", "annotations").(map[string]any)
				if len(a) != 1 || a["checksum/config"] == nil {
					t.Fatalf("pod annotations %v", a)
				}
			}
			for _, objs := range []map[string]map[string]any{was, is} {
				spec := dig(objs[deployment], "spec", "template", "spec").(map[string]any)
				delete(spec, "terminationGracePeriodSeconds")
				delete(spec["containers"].([]any)[0].(map[string]any), "lifecycle")
			}
			dig(was[deployment], "spec", "template", "metadata").(map[string]any)["annotations"] = dig(is[deployment], "spec", "template", "metadata", "annotations")
			if !sameJSON(was[deployment], is[deployment]) {
				t.Errorf("chart %s to the tree changes the Deployment in more than checksum/config and how a pod stops", o.Chart.Version)
			}
		}
	}
	if !seen["0.3.1"] {
		t.Fatal("no previous BOM pins gateway chart 0.3.1")
	}
}

// A gateway move is a row of the plan only where object storage runs, and the row says what the move cuts.
func TestServicesGatewayMoveInThePlan(t *testing.T) {
	old, ok := Lookup(previousSHA256["0.16.1"])
	if !ok {
		t.Fatal("this build does not embed the 0.16.1 BOM")
	}
	cur := copyBOM(embedded(t))
	c := comp(t, cur, ClusterWorkload, servicesGateway)
	c.Chart.Version, c.UpgradeFrom = "9.9.9", []string{comp(t, old.BOM, ClusterWorkload, servicesGateway).Chart.Version}
	row := func(in *Installation) *PlanChange {
		for _, r := range in.featureRows(Classify(old.BOM, cur), cur) {
			if r.Name == servicesGateway {
				return &r
			}
		}
		return nil
	}
	if r := row(validInstallation(t)); r != nil {
		t.Errorf("a row for a gateway that does not run: %+v", r)
	}
	if r := row(storeRunInstallation(t)); r == nil || r.Class != ClassChart || r.Blocking != "" || !strings.Contains(r.Impact, "30 seconds") {
		t.Errorf("the move with object storage: %+v", r)
	}
	c.UpgradeFrom = nil
	if r := row(validInstallation(t)); r == nil || r.Blocking == "" {
		t.Errorf("a move the release did not check is not refused: %+v", r)
	}
}
