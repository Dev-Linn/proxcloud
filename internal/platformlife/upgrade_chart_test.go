package platformlife

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// machineFacts renders the cluster chart with a values golden and answers what decides whether Cluster API replaces
// a machine, and whether the run's check before the sync (rolloutGate) lets the chart through: the whole
// KubeadmControlPlane and every machine and bootstrap template as rendered, metadata included (the check fails on any
// of them that ArgoCD does not report Synced, a label or an annotation too), and every MachineDeployment's machine
// template. It must stay at least as strict as rolloutGate: a pair that passes here and fails there leaves every
// upgraded platform with an unfinished upgrade.
func machineFacts(t *testing.T, helm, chart, values string) map[string]any {
	t.Helper()
	// Without nodeDeletionTimeoutSeconds (chart 0.1.16; an older chart does not read the value): the check before the
	// sync compares without it as long as the live Application renders none (gateRender), and
	// TestNodeDeletionTimeoutChangesNoMachine shows that the value changes nothing else.
	out, err := exec.Command(helm, "template", ClusterName, chart, "-n", ClusterName, "-f", values, "--set", "nodeDeletionTimeoutSeconds=-1").CombinedOutput()
	if err != nil {
		t.Fatalf("helm template %s -f %s: %v\n%s", chart, values, err, out)
	}
	facts := map[string]any{}
	var templates []string
	for _, o := range yamlObjects(t, out) {
		kind, _ := o["kind"].(string)
		name, _ := o["metadata"].(map[string]any)["name"].(string)
		spec, _ := o["spec"].(map[string]any)
		switch kind {
		case "KubeadmControlPlane":
			facts[kind+" "+name] = o
		case "MachineDeployment":
			facts[kind+" "+name] = spec["template"]
		case "ProxmoxMachineTemplate", "KubeadmConfigTemplate":
			templates = append(templates, kind+" "+name)
			facts[kind+" "+name] = o
		}
	}
	if len(templates) == 0 || len(facts) < len(templates)+2 {
		t.Fatalf("%s renders no control plane, machine deployment or template", chart)
	}
	return facts
}

// clusterChart is the cluster chart at the version a BOM pins: the chart in this tree when that is its version, else
// the published one, by the BOM's digest (pinnedChart: from the registry once, then from the test chart cache).
func clusterChart(t *testing.T, helm string, c Chart) string {
	t.Helper()
	const local = "../../deploy/charts/proxmox-kamaji-cluster"
	if out, err := exec.Command(helm, "show", "chart", local).Output(); err == nil {
		if objs := yamlObjects(t, out); len(objs) == 1 && objs[0]["version"] == c.Version {
			return local
		}
	}
	return pinnedChart(t, c)
}

// The check a release makes of its BOM pairs (docs/ci-release.md, "What a release checks about its BOM pairs"): for
// every previous BOM the classifier lets a platform move from, the cluster chart of this build's BOM, rendered with
// the values this build renders for it, replaces no machine of a platform that the previous release rendered with its
// chart and its values (the goldens of TestRenderGoldenOfPreviousBOMs). The values come from Go, not only from the
// BOM, so a renderer change is caught here as well as a chart change. A pair that fails must not be allowed: the new
// chart version must not list the old one in upgradeFrom, and the platform then stays on its BOM until a release
// rolls machines.
//
// A pair that replaces machines by design (class machines: another Kubernetes version or node image) is held to the
// same comparison at the point where it must hold: this build's chart with the values a run renders before the roll
// begins (step 0: the previous BOM's version, kube-vip and templates) renders exactly what the previous release
// rendered. The run applies the new chart version with step 1 and its gate lets only that step's unit differ, so a
// chart or renderer that changed any other machine object would fail every such upgrade at step 1 with
// unexpected_rollout. The steps after 0 are TestRollRendersOneUnitAtATime's.
func TestUpgradeRollsNoMachine(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	cur := embedded(t)
	prev, err := Previous()
	if err != nil {
		t.Fatal(err)
	}
	chart := clusterChart(t, helm, comp(t, cur, ClusterSeed, ClusterName).Chart)
	plain := machineFacts(t, helm, chart, "testdata/render-cluster-values.golden.yaml")
	checked, rolled := 0, 0
	for _, b := range prev {
		changes := Classify(b.BOM, cur)
		if slices.ContainsFunc(changes, func(c PlanChange) bool { return c.Blocking != "" }) {
			t.Logf("%s: no upgrade from it to %s, so nothing to compare", b.Release, cur.Release)
			continue
		}
		checked++
		want := plain
		if hasMachines(changes) {
			rolled++
			in := renderInput() // the input of both goldens
			in.Cluster.Roll = &Roll{FromVersion: b.Kubernetes.Version, FromKubeVip: b.Images.KubeVip, FromTemplates: in.Templates}
			v, err := ClusterValues(cur, in)
			if err != nil {
				t.Fatalf("%s: step 0 of the roll to %s: %v", b.Release, cur.Release, err)
			}
			values := filepath.Join(t.TempDir(), "step0.yaml")
			if err := os.WriteFile(values, yamlDoc(t, v), 0o600); err != nil {
				t.Fatal(err)
			}
			want = machineFacts(t, helm, chart, values)
			if reflect.DeepEqual(want, plain) {
				t.Errorf("%s to %s is class machines, and step 0 renders the machines of the target: the roll would order nothing", b.Release, cur.Release)
			}
		}
		got := machineFacts(t, helm, clusterChart(t, helm, comp(t, b.BOM, ClusterSeed, ClusterName).Chart), filepath.Join("testdata", "previous", b.Release, "render-cluster-values.golden.yaml"))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("an upgrade from %s to %s would replace machines, or fail the run's rollout check: the cluster chart renders another control plane, machine template or bootstrap template (metadata included).\n"+
				"%s: %v\n%s: %v", b.Release, cur.Release, b.Release, got, cur.Release, want)
		}
	}
	// Today every previous BOM differs from main's in the release line and the product's own charts. When a BOM change
	// refuses them all, the check has nothing left to say, which is correct; it must not go unnoticed while pairs are
	// allowed.
	t.Logf("%d of %d previous BOMs compared, %d of them at step 0 of a roll", checked, len(prev), rolled)
}

// The cluster chart in this tree, when it is a version ahead of the one this build's BOM pins (bumped in a pull
// request, tagged and pinned after it), renders the same machines as the pinned one from the same values: the pin
// that follows starts no rollout on a platform, and the run's rollout check lets it through. Every values fixture: this
// build's (one and three control plane machines) and those of every previous release.
func TestChartInTreeRollsNoMachine(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	const local = "../../deploy/charts/proxmox-kamaji-cluster"
	pinned := clusterChart(t, helm, comp(t, embedded(t), ClusterSeed, ClusterName).Chart)
	if pinned == local {
		t.Skip("the BOM pins the chart in this tree")
	}
	previous, err := filepath.Glob("testdata/previous/*/render-cluster-values.golden.yaml")
	if err != nil || len(previous) == 0 {
		t.Fatalf("previous values fixtures: %v", err)
	}
	for _, values := range append([]string{"testdata/render-cluster-values.golden.yaml", "testdata/render-cluster-values-3cp.golden.yaml"}, previous...) {
		if got, want := machineFacts(t, helm, local, values), machineFacts(t, helm, pinned, values); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the chart in this tree renders another control plane, machine template or bootstrap template than the pinned one.\nin tree: %v\npinned: %v", values, got, want)
		}
	}
}

// nodeDeletionTimeoutSeconds (chart 0.1.16) is the one thing the run's check before the sync does not compare while
// the live Application renders none (gateRender), so the chart is held to what that relies on: the value is
// machineTemplate.spec.deletion of the KubeadmControlPlane and template.spec.deletion of every MachineDeployment and
// nothing else. Taken out of the default render, every object is the one a negative value renders, which
// TestChartInTreeRollsNoMachine and TestUpgradeRollsNoMachine compare with the charts before it. Cluster API copies
// that field to the Machines in place and leaves it out of its rollout decision (the chart's templates cite v1.14.4).
func TestNodeDeletionTimeoutChangesNoMachine(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	render := func(set ...string) []map[string]any {
		args := append([]string{"template", ClusterName, "../../deploy/charts/proxmox-kamaji-cluster", "-n", ClusterName, "-f", "testdata/render-cluster-values.golden.yaml"}, set...)
		out, err := exec.Command(helm, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("helm %v: %v\n%s", args, err, out)
		}
		return yamlObjects(t, out)
	}
	with, without := render(), render("--set", "nodeDeletionTimeoutSeconds=-1")
	if len(with) != len(without) {
		t.Fatalf("%d objects with the timeout, %d without", len(with), len(without))
	}
	want := map[string]any{"nodeDeletionTimeoutSeconds": 1800}
	found := map[string]int{}
	for i, o := range with {
		var spec map[string]any
		switch o["kind"] {
		case "KubeadmControlPlane":
			spec, _ = dig(o, "spec", "machineTemplate", "spec").(map[string]any)
		case "MachineDeployment":
			spec, _ = dig(o, "spec", "template", "spec").(map[string]any)
		}
		if spec != nil {
			if !sameJSON(spec["deletion"], want) {
				t.Errorf("%v %s: deletion %v, want %v", o["kind"], str(o, "metadata", "name"), spec["deletion"], want)
			}
			delete(spec, "deletion")
			found[o["kind"].(string)]++
		}
		if !sameJSON(o, without[i]) {
			t.Errorf("%v %s differs in more than the node deletion timeout:\nwith:    %s\nwithout: %s", o["kind"], str(o, "metadata", "name"), jsonOf(o), jsonOf(without[i]))
		}
	}
	if found["KubeadmControlPlane"] != 1 || found["MachineDeployment"] < 3 {
		t.Fatalf("the render has %v", found)
	}
}

// thirdPartyReads are the third-party chart moves a release read (thirdPartyMoves in plan.go): upstream's upgrade
// notes for the pair, and the render of TestThirdPartyMoveRenders. A read is one component of one cluster. removed and
// added are what the new chart stops and starts rendering with the run's values (ArgoCD prunes the removed when the
// component is not stateful). A BOM pair whose move of an allow-listed third-party chart is class chart must be one of
// them.
var thirdPartyReads = []thirdPartyRead{
	// A patch: the release notes of v1.21.4 name no breaking item. The render differs in the images, the version labels
	// and one description in the Certificate CRD. One fix can issue a certificate again: the Ingress, Gateway and
	// ListenerSet shims drop a DNS name that is in the Certificate twice. No object of a platform goes through a shim.
	{ClusterSeed, "cert-manager", "cert-manager", "v1.21.3", "v1.21.4", nil, nil},
	{ClusterWorkload, "cert-manager", "cert-manager", "v1.21.3", "v1.21.4", nil, nil},
	// Documentation/operations/upgrade.rst at v1.19.12, "1.19 Upgrade Notes". Network policy: a "**." DNS pattern now
	// matches several labels (a sandbox rule takes one leading "*." alone, network.go), fromRequires and toRequires are
	// refused, toServices with toPorts is stricter and mutual authentication is off by default (no policy of the
	// product uses any of them). Selectors mean the local cluster by default (no Cluster Mesh). Removed: the BGPv1 CRD
	// (MetalLB announces, in L2) and flags the chart wrote itself; kube-proxy replacement stays off. No value of the BOM
	// entry was renamed or removed. upgradeCompatibility "1.18" changes no byte of the render, so the move has no delta.
	{ClusterWorkload, "cilium", "cilium", "1.18.16", "1.19.12", nil, []string{"rbac.authorization.k8s.io/v1 Role kube-system/cilium-operator-ztunnel",
		"rbac.authorization.k8s.io/v1 RoleBinding kube-system/cilium-operator-ztunnel"}},
	// CHANGELOG.md at v0.23.0 (0.22.1 and 0.23.0): the node plugin waits until a disk can be read before it probes it,
	// and no longer formats one that is not ready; the controller reads a store from GET /storage, which wants
	// Datastore.Audit on it (ProxCloudCSI has it). The render differs in two images and the version labels; the
	// sidecars and the StorageClass stay.
	{ClusterWorkload, "proxmox-csi", "proxmox-csi-plugin", "0.5.15", "0.5.17", nil, nil},
	// barman-cloud has no row, and must not get one before its databases keep taking writes through the move (plan.go,
	// thirdPartyRestarts).
	// docs/src/release_notes/v1.30.md at v1.30.2. The render differs in the operator's image, the CRDs (new optional
	// fields), one verb (delete on leases) and the version labels. The operator's new defaults meet no database: its
	// PostgreSQL image is for a cluster without imageName (the database chart always sets one), its PgBouncer image for a
	// Pooler (the chart renders none). Upstream drops support of PostgreSQL 14, which the database chart still offers: the
	// operator's webhook does not refuse it.
	{ClusterWorkload, "cnpg", "cloudnative-pg", "0.29.1", "0.29.2", nil, nil},
	// The releases 26.11.3-edge to 26.12.4-edge. The CRDs gain DataStore.spec.defragmentation, .migration and .exclusive
	// and TenantControlPlane.status.conditions; no field goes, and the one new default (networkProfile {}) meets no
	// object: the provider always writes the field.
	{ClusterWorkload, "kamaji-crds", "kamaji-crds", "26.11.2-edge", "26.12.4-edge", nil, nil},
	// The chart's notes (artifacthub.io/changes of 0.19.0) and CHANGELOG-3.6.md of etcd, 3.6.13 to 3.6.18: a patch step
	// on the same storage version, no flag of the chart changed. The StatefulSet changes in its image and labels alone.
	{ClusterWorkload, "kamaji-etcd", "kamaji-etcd", "0.18.1", "0.19.0", nil, nil},
	// The control plane builder (internal/builders/controlplane/deployment.go) writes the same Deployment for a shared
	// etcd DataStore, so no tenant API server rolls; the konnectivity agent gains --keepalive-time=60s, so the agents in
	// every tenant cluster do. The Role is for the defragmentation CronJob.
	{ClusterWorkload, "kamaji", "kamaji", "26.11.2-edge", "26.12.4-edge", nil, []string{"rbac.authorization.k8s.io/v1 Role kamaji-system/kamaji-manager-role",
		"rbac.authorization.k8s.io/v1 RoleBinding kamaji-system/kamaji-manager-rolebinding"}},
}

type thirdPartyRead struct {
	cluster, component, chart string
	from, to                  string
	removed, added            []string
}

// thirdPartyUpstream is the index digest (the sha256 of the archive) of a version no BOM pins yet: the test takes it
// from upstream, where the chart mirror takes it (deploy/platform/charts-mirror.yaml), until a BOM pins it from the
// mirror. Keyed "<chart>@<version>"; empty while every version of thirdPartyReads is pinned: both come from the chart
// mirror by the BOM's digest.
var thirdPartyUpstream = map[string]struct{ repo, digest string }{}

// The check a release makes of every allow-listed third-party chart move, as TestUpgradeRollsNoMachine does of the
// cluster chart: every row a BOM pair allows for a third-party chart on thirdPartyMoves is a move the release read
// (thirdPartyReads), and each read move renders with the values a run gives the component's Application, the installed
// chart with those of the BOM that pins it and the new one with this BOM's (thirdPartyDeltas is their difference), at the
// BOM's Kubernetes version (the chart's values schema and kubeVersion pass) and stops and starts rendering exactly the
// objects the release named, never a CRD among the stopped, and changes no field the API server holds immutable
// (immutableFields): such a sync never succeeds. For cert-manager, also: every CRD stays at the one version v1, served
// and stored.
// Render only: ArgoCD's server-side apply of the CRDs, the hooks and the rolling update are what the lab drill shows.
func TestThirdPartyMoveRenders(t *testing.T) {
	cur := embedded(t)
	prev, err := Previous()
	if err != nil {
		t.Fatal(err)
	}
	boms := []*BOM{cur}
	for _, b := range prev {
		boms = append(boms, b.BOM)
		for _, c := range Classify(b.BOM, cur) {
			if c.Class != ClassChart || c.Name == etcdCPU { // not a component's move
				continue
			}
			target := compBOM(cur, c.Cluster, c.Name)
			if ownPackage(target.Chart.Repo) {
				continue
			}
			if !slices.ContainsFunc(thirdPartyReads, func(m thirdPartyRead) bool {
				return m.cluster == c.Cluster && m.component == c.Name && m.from == c.From && m.to == c.To
			}) {
				t.Errorf("%s to %s moves %s/%s (%s) from %s to %s, which no release read: add the move to thirdPartyReads", b.Release, cur.Release, c.Cluster, c.Name, target.Chart.Name, c.From, c.To)
			}
		}
	}
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	// The file with the values b's Application of the component gets.
	valuesFile := func(b *BOM, m thirdPartyRead) string {
		appName := m.component
		if m.cluster == ClusterWorkload {
			appName = ClusterName + "-" + m.component
		}
		apps, err := Applications(b.For(Spec{}), renderInput())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(apps, func(a map[string]any) bool { return str(a, "metadata", "name") == appName })
		if i < 0 {
			t.Fatalf("release %s renders no Application %s for the read move %s/%s", b.Release, appName, m.cluster, m.component)
		}
		if got := str(apps[i], "spec", "source", "chart"); got != m.chart {
			t.Fatalf("Application %s is chart %s, the read names %s", appName, got, m.chart)
		}
		values := dig(apps[i], "spec", "source", "helm", "valuesObject")
		if values == nil {
			values = map[string]any{}
		}
		v := filepath.Join(t.TempDir(), appName+".yaml")
		if err := os.WriteFile(v, yamlDoc(t, values), 0o600); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, m := range thirdPartyReads {
		installed := slices.IndexFunc(boms, func(b *BOM) bool {
			return slices.ContainsFunc(b.Components, func(c Component) bool {
				return c.Cluster == m.cluster && c.Name == m.component && c.Chart.Version == m.from
			})
		})
		if installed < 0 {
			t.Fatalf("no BOM pins %s/%s at %s", m.cluster, m.component, m.from)
		}
		v, vOld := valuesFile(cur, m), valuesFile(boms[installed], m)
		from, to := thirdPartyArchive(t, boms, m.chart, m.from), thirdPartyArchive(t, boms, m.chart, m.to)
		ns := compBOM(cur, m.cluster, m.component).Namespace
		old, now := thirdPartyRender(t, helm, from, m.component, ns, m.from, vOld, cur.Kubernetes.Version, m.chart == "cert-manager"),
			thirdPartyRender(t, helm, to, m.component, ns, m.to, v, cur.Kubernetes.Version, m.chart == "cert-manager")
		var removed, added []string
		for k := range old {
			if now[k] == nil {
				removed = append(removed, k)
			} else if was, is := immutableFields(old[k]), immutableFields(now[k]); !reflect.DeepEqual(was, is) {
				t.Errorf("%s/%s %s to %s changes an immutable field of %s: %s to %s", m.cluster, m.component, m.from, m.to, k, jsonOf(was), jsonOf(is))
			}
		}
		for k := range now {
			if old[k] == nil {
				added = append(added, k)
			}
		}
		slices.Sort(removed)
		slices.Sort(added)
		if data, _ := now["v1 ConfigMap cnpg-system/cnpg-controller-manager-config"]["data"].(map[string]any); m.component == "cnpg" && data["ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES"] != "true" {
			t.Errorf("the operator's ConfigMap has %#v: without the string \"true\" the move restarts every database", data)
		}
		// ArgoCD prunes what a chart stops rendering, helm.sh/resource-policy: keep or not (it reads that as Delete=false
		// alone), and deleting a CRD deletes every object of its kind. No read sanctions that.
		for _, k := range removed {
			if strings.Contains(k, " CustomResourceDefinition ") {
				t.Errorf("%s/%s %s to %s stops rendering %s: ArgoCD would prune it with every object of its kind", m.cluster, m.component, m.from, m.to, k)
			}
		}
		if !slices.Equal(removed, m.removed) || !slices.Equal(added, m.added) {
			t.Errorf("%s/%s %s to %s with %s: removed %q, added %q; the release read removed %q, added %q", m.cluster, m.component, m.from, m.to, filepath.Base(v), removed, added, m.removed, m.added)
		}
	}
}

// immutableFields are the fields of o an update may not change, for the kinds the allow-listed charts render.
func immutableFields(o map[string]any) []any {
	switch o["kind"] {
	case "Deployment", "DaemonSet":
		return []any{dig(o, "spec", "selector")}
	case "StatefulSet":
		return []any{dig(o, "spec", "selector"), dig(o, "spec", "serviceName"), dig(o, "spec", "podManagementPolicy"), dig(o, "spec", "volumeClaimTemplates")}
	case "RoleBinding", "ClusterRoleBinding":
		return []any{o["roleRef"]}
	case "StorageClass":
		return []any{o["provisioner"], o["parameters"], o["reclaimPolicy"], o["volumeBindingMode"]}
	case "Service":
		return []any{dig(o, "spec", "clusterIP")}
	}
	return nil
}

// thirdPartyArchive is the archive of chart at version: from the chart mirror by the digest a BOM pins, else from
// upstream with its index digest in thirdPartyUpstream. Either way once, then from the test chart cache.
func thirdPartyArchive(t *testing.T, boms []*BOM, chart, version string) string {
	t.Helper()
	for _, b := range boms {
		for _, c := range b.Components {
			if c.Chart.Name == chart && c.Chart.Version == version {
				return pinnedChart(t, c.Chart)
			}
		}
	}
	up, ok := thirdPartyUpstream[chart+"@"+version]
	if !ok {
		t.Fatalf("no BOM pins %s %s, and thirdPartyUpstream names no digest for it", chart, version)
	}
	return upstreamChart(t, Chart{Repo: up.repo, Name: chart, Version: version, Digest: up.digest})
}

// thirdPartyRender renders chart with values at Kubernetes version kube, by object (objectKey), with the release name
// name and in namespace ns (the Application's releaseName and destination). With v1CRDs (the cert-manager chart, whose
// CRDs are one version v1 and served and stored) it fails on a CRD that is not, and on a render with no CRD.
func thirdPartyRender(t *testing.T, helm, chart, name, ns, version, values, kube string, v1CRDs bool) map[string]map[string]any {
	t.Helper()
	out, err := exec.Command(helm, "template", name, chart, "-n", ns, "-f", values, "--kube-version", kube).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template %s %s -f %s --kube-version %s: %v\n%s", name, version, filepath.Base(values), kube, err, out)
	}
	objs, crds := map[string]map[string]any{}, 0
	for _, o := range yamlObjects(t, out) {
		objs[objectKey(o)] = o
		if o["kind"] != "CustomResourceDefinition" {
			continue
		}
		crds++
		versions, _ := dig(o, "spec", "versions").([]any)
		var v map[string]any
		if len(versions) == 1 {
			v, _ = versions[0].(map[string]any)
		}
		if v1CRDs && (v["name"] != "v1" || v["served"] != true || v["storage"] != true) {
			t.Errorf("%s %s: CRD %s has versions %v, want v1 alone, served and stored", name, version, str(o, "metadata", "name"), versions)
		}
	}
	if v1CRDs && crds == 0 {
		t.Fatalf("%s %s renders no CRD with %s: crds.enabled is gone from the values", name, version, filepath.Base(values))
	}
	if len(objs) == 0 {
		t.Fatalf("%s %s renders no object with %s", name, version, filepath.Base(values))
	}
	return objs
}
