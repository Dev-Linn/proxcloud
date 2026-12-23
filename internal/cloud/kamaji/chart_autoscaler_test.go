package kamaji

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const clusterChart = "../../../deploy/charts/proxmox-kamaji-cluster"

// renderCluster is `helm template pc-c-1 -n pc-p1` of the chart with one values document, on a cluster that serves
// Cilium's API, as the platform cluster does. The error is what helm printed.
func renderCluster(t *testing.T, values string, args ...string) (string, error) {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	f := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(f, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	args = append([]string{"template", "pc-c-1", clusterChart, "-n", "pc-p1", "-f", f, "--api-versions", "cilium.io/v2"}, args...)
	out, err := exec.Command(helm, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, out)
	}
	return string(out), nil
}

func mustRenderCluster(t *testing.T, values string, args ...string) []map[string]any {
	t.Helper()
	out, err := renderCluster(t, values, args...)
	if err != nil {
		t.Fatal(err)
	}
	return renderedObjects(t, out)
}

// find is the one object of the kind and name, nil when there is none.
func find(objs []map[string]any, kind, name string) map[string]any {
	for _, o := range objs {
		if o["kind"] == kind && digStr(o, "metadata", "name") == name {
			return o
		}
	}
	return nil
}

// everyOldValue sets every value of the chart that existed before 0.2.0 and moves a MachineDeployment, a machine or a
// control plane, for a tenant cluster and for the platform cluster.
const (
	oldGroups = `
machineHealthCheck: {nodeStartupTimeoutSeconds: 1800, maxUnhealthy: 2}
nodeGroups:
  - name: workers
    machineFlavor: s
    machineImageId: "pve1=9210,pve2=9211"
    machineCores: 2
    machineMemoryMiB: 2048
    machineRootVolume: {diskSize: 30}
    machineTags: [proxcloud]
    machineCount: 3
    kubernetesVersions: {pve2: "1.35.9"}
    deleteFirstOn: [pve1]
  - name: sandbox
    machineFlavor: sandbox
    machineImageId: "pve1=9210,pve2=9211"
    machineCores: 4
    machineMemoryMiB: 8192
    machineRootVolume: {diskSize: 60}
    machineTags: [proxcloud, pc-sandbox]
    machineCount: 4
    machinePlacement: {pve1: 1, pve2: 3}
    nodeLabels: {team: a}
    machineLabels: {node-restriction.kubernetes.io/proxcloud-node-group: sandbox}
    taints: [{key: proxcloud.io/sandbox, value: "true", effect: NoSchedule}, {key: proxcloud.io/unsecured, value: "true", effect: NoSchedule}]
    pool: proxcloud-sbx
    addresses: ["192.0.2.64/28"]
    dnsServers: ["1.1.1.1"]
`
	oldTenant = `
kubernetesVersion: "1.36.8"
kamajiControlPlane: {replicas: 3, network: {certSANs: [c.example.com], loadBalancerSourceRanges: [192.0.2.0/24]}}
oidc: {issuerUrl: "https://id.example.com", clientId: k8s}
` + oldGroups
	oldPlatform = `
controlPlane:
  kind: kubeadm
  kubeadm: {endpoint: 192.0.2.10, machineImageId: "pve1=9100", replicas: 3, machineTags: [pc-platform]}
` + oldGroups
)

// A cluster that never had a group that autoscales gets from this chart, byte for byte, what the published charts gave
// it: moving to 0.2.0 replaces no machine, no control plane pod and no add-on. The sums are of `helm template pc-c-1 -n
// pc-p1 --api-versions cilium.io/v2` (Helm goldenHelm) of the charts 0.1.19 and 0.1.21 as published (archives sha256
// 52da4b33... and 4aa3323f...), which render these documents alike.
func TestChartWithoutAutoscalingIsThePublishedChart(t *testing.T) {
	for name, tc := range map[string]struct{ values, sum string }{
		"tenant":   {oldTenant, "f78cf818edec7cd3c72a8d01b2462e0caaee4ad1899b1c4ed994a5b4367696c7"},
		"platform": {oldPlatform, "3773453434a6ce1bb2eea450b814ba5f1f56db8643fd3550d6adcfacf8a781e4"},
	} {
		out, err := renderCluster(t, tc.values)
		if err != nil {
			t.Fatal(err)
		}
		if sum := fmt.Sprintf("%x", sha256.Sum256([]byte(out))); sum != tc.sum {
			t.Errorf("%s: the render is sha256 %s, the published charts 0.1.19 and 0.1.21 rendered %s\n%s", name, sum, tc.sum, out)
		}
		if explicit, err := renderCluster(t, strings.ReplaceAll(tc.values, "    machineFlavor:", "    autoscale: false\n    machineFlavor:")); err != nil || explicit != out {
			t.Errorf("%s: autoscale: false changes the render (%v)", name, err)
		}
	}
}

const autoscaledGroup = `  - name: burst
    machineFlavor: s
    machineImageId: "pve1=9210,pve2=9211,pve3=9212"
    machineCores: 4
    machineMemoryMiB: 8192
    machineRootVolume: {diskSize: 50}
    machineTags: [proxcloud]
    machineCount: 2
    nodeLabels: {team: a}
    machineLabels: {node-restriction.kubernetes.io/proxcloud-node-group: burst}
    taints: [{key: dedicated, value: burst, effect: NoSchedule}, {key: spot, effect: NoExecute}, {key: proxcloud.io/unsecured, value: "true", effect: NoSchedule}]
    autoscale: true
    machineCountMin: 2
    machineCountMax: 5
`

// asRow is what a MachineDeployment says about its size: spec.replicas (-1 when it has none) and the autoscaler's
// minimum and maximum ("" without the annotations).
type asRow struct {
	replicas int
	min, max string
}

func autoscaleRows(objs []map[string]any) map[string]asRow {
	rows := map[string]asRow{}
	for _, o := range objs {
		if o["kind"] != "MachineDeployment" {
			continue
		}
		row := asRow{replicas: -1}
		if n, ok := dig(o, "spec", "replicas").(int); ok {
			row.replicas = n
		}
		a, _ := dig(o, "metadata", "annotations").(map[string]any)
		row.min, _ = a["cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size"].(string)
		row.max, _ = a["cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size"].(string)
		rows[strings.TrimPrefix(digStr(o, "metadata", "name"), "pc-c-1-")] = row
	}
	return rows
}

// Who owns the replica count of a MachineDeployment: the autoscaler between the node's shares (no spec.replicas, also
// for a share of 0, or a machine added a moment before would be drained), or
// the values (spec.replicas, and minimum = maximum = count while the autoscaler is rendered, so that it still cleans up
// a node of the group and never scales it).
func TestChartAutoscaleShares(t *testing.T) {
	fixed := fmt.Sprintf(placementGroup, "fixed", "pve1=9210,pve2=9211", 1)
	for name, tc := range map[string]struct {
		values string
		want   map[string]asRow
	}{
		"even split": {placementValues(autoscaledGroup), map[string]asRow{
			"burst-pve1": {-1, "1", "2"}, "burst-pve2": {-1, "1", "2"}, "burst-pve3": {-1, "0", "1"}}},
		"max below the nodes": {placementValues(strings.Replace(strings.Replace(autoscaledGroup, "Min: 2", "Min: 1", 1), "Max: 5", "Max: 2", 1)), map[string]asRow{
			"burst-pve1": {-1, "1", "1"}, "burst-pve2": {-1, "0", "1"}, "burst-pve3": {-1, "0", "0"}}},
		"placed": {placementValues(autoscaledGroup + "    machinePlacement: {pve3: 2}\n    machinePlacementMax: {pve3: 4, pve1: 1}\n"), map[string]asRow{
			"burst-pve1": {-1, "0", "1"}, "burst-pve2": {-1, "0", "0"}, "burst-pve3": {-1, "2", "4"}}},
		// More machines run than the new maximum allows: the shares stay at what runs until the nodes have left.
		"shares above min and max": {placementValues(autoscaledGroup + "    machinePlacement: {pve1: 2, pve2: 2}\n    machinePlacementMax: {pve1: 3, pve2: 3, pve3: 2}\n"), map[string]asRow{
			"burst-pve1": {-1, "2", "3"}, "burst-pve2": {-1, "2", "3"}, "burst-pve3": {-1, "0", "2"}}},
		"beside a fixed group": {placementValues(autoscaledGroup + fixed), map[string]asRow{
			"burst-pve1": {-1, "1", "2"}, "burst-pve2": {-1, "1", "2"}, "burst-pve3": {-1, "0", "1"},
			"fixed-pve1": {1, "1", "1"}, "fixed-pve2": {0, "", ""}}},
		"switched off, autoscaler kept": {placementValues(fixed) + "autoscaler: {enabled: true}\n", map[string]asRow{
			"fixed-pve1": {1, "1", "1"}, "fixed-pve2": {0, "", ""}}},
	} {
		if got := autoscaleRows(mustRenderCluster(t, tc.values)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\n got %v\nwant %v", name, got, tc.want)
		}
	}
}

// The annotations are on the MachineDeployment alone: what the autoscaler must know of a machine it has never seen,
// without the startup taint. No template and no pod template of the MachineDeployment changes, so switching a group
// on, off or to other limits replaces no machine.
func TestChartAutoscaleAnnotations(t *testing.T) {
	options := "    autoscalingOptions: {scaledownunneededtime: 60m, scaledownutilizationthreshold: 0.4, scaledowngpuutilizationthreshold: \"0.5\", scaledownunreadytime: 60m, maxnodeprovisiontime: 45m, maxnodestartuptime: 45m}\n"
	objs := mustRenderCluster(t, placementValues(autoscaledGroup+options))
	md := find(objs, "MachineDeployment", "pc-c-1-burst-pve2")
	const c, o = "capacity.cluster-autoscaler.kubernetes.io/", "cluster.x-k8s.io/autoscaling-options-"
	if got, want := dig(md, "metadata", "annotations"), any(map[string]any{
		"cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size": "1",
		"cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size": "2",
		c + "cpu": "4", c + "memory": "7372Mi", c + "ephemeral-disk": "40960Mi",
		c + "labels":                "node-restriction.kubernetes.io/proxcloud-node-group=burst,proxcloud.io/node-group=burst,team=a,topology.kubernetes.io/region=example,topology.kubernetes.io/zone=pve2",
		c + "taints":                "dedicated=burst:NoSchedule,spot=:NoExecute",
		o + "scaledownunneededtime": "60m", o + "scaledownutilizationthreshold": "0.4", o + "scaledowngpuutilizationthreshold": "0.5",
		o + "scaledownunreadytime": "60m", o + "maxnodeprovisiontime": "45m", o + "maxnodestartuptime": "45m",
	}); !reflect.DeepEqual(got, want) {
		t.Errorf("annotations\n got %v\nwant %v", got, want)
	}

	// The whole of each MachineDeployment's template and every machine and bootstrap template, on and off.
	templates := func(objs []map[string]any) map[string]any {
		got := map[string]any{}
		for _, o := range objs {
			switch o["kind"] {
			case "MachineDeployment":
				got[digStr(o, "metadata", "name")] = dig(o, "spec", "template")
			case "ProxmoxMachineTemplate", "KubeadmConfigTemplate":
				got[o["kind"].(string)+digStr(o, "metadata", "name")] = o
			}
		}
		return got
	}
	off := mustRenderCluster(t, placementValues(strings.Replace(autoscaledGroup, "autoscale: true", "autoscale: false", 1)))
	if a, b := templates(objs), templates(off); !reflect.DeepEqual(a, b) || len(a) != 9 {
		t.Errorf("switching autoscaling on changes a template:\n on %v\noff %v", a, b)
	}
}

// The health check's guard of a group that autoscales counts from its maximum: a group at one machine whose clone
// failed is repaired, a group that can never have two is not.
func TestChartAutoscaleHealthCheckGuard(t *testing.T) {
	group := func(name string, min, max int) string {
		return fmt.Sprintf(placementGroup, name, "pve1=9210", 1) + fmt.Sprintf("    autoscale: true\n    machineCountMin: %d\n    machineCountMax: %d\n", min, max)
	}
	values := placementValues(group("one", 1, 1)+group("three", 1, 3)+group("nine", 2, 9)) + "machineHealthCheck: {nodeStartupTimeoutSeconds: 1800, maxUnhealthy: 4}\n"
	got := healthChecks(t, helmTemplate(t, "c", "pc-p1", values))
	if want := map[string][2]int{"c-three": {1800, 2}, "c-nine": {1800, 4}}; !reflect.DeepEqual(got, want) {
		t.Errorf("guards %v, want %v", got, want)
	}
}

// ArgoCD prunes and Cluster API scales to what is rendered: values that contradict themselves render nothing.
func TestChartRefusesBadAutoscaleValues(t *testing.T) {
	replace := func(old, new string) string { return strings.Replace(autoscaledGroup, old, new, 1) }
	for name, tc := range map[string]struct{ group, want string }{
		"no min":              {replace("    machineCountMin: 2\n", ""), `node group "burst": machineCountMin must be 1 or more with autoscale`},
		"min 0":               {replace("Min: 2", "Min: 0"), `node group "burst": machineCountMin must be 1 or more with autoscale`},
		"no max":              {replace("    machineCountMax: 5\n", ""), `node group "burst": machineCountMax must be machineCountMin or more`},
		"max below min":       {replace("Max: 5", "Max: 1"), `node group "burst": machineCountMax must be machineCountMin or more`},
		"min shares":          {autoscaledGroup + "    machinePlacement: {pve1: 1}\n", "node group burst: machinePlacement places 1 machines, machineCountMin is 2"},
		"max shares":          {autoscaledGroup + "    machinePlacementMax: {pve1: 2, pve2: 2}\n", "node group burst: machinePlacementMax places 4 machines, machineCountMax is 5"},
		"max below min share": {autoscaledGroup + "    machinePlacement: {pve1: 2}\n    machinePlacementMax: {pve1: 1, pve2: 4}\n", `node group burst: machinePlacementMax of node "pve1" is below its machinePlacement`},
		"max unknown node":    {autoscaledGroup + "    machinePlacementMax: {pve1: 4, pve9: 4}\n", `node group burst: machinePlacementMax names node "pve9"`},
		"max negative":        {autoscaledGroup + "    machinePlacementMax: {pve1: 9, pve2: -1}\n", `node group burst: machinePlacementMax of node "pve2" is negative`},
		"min unknown node":    {autoscaledGroup + "    machinePlacement: {pve9: 4}\n", `node group burst: machinePlacement names node "pve9"`},
		"unknown option":      {autoscaledGroup + "    autoscalingOptions: {scaledowntime: 1m}\n", `node group burst: autoscalingOptions has no option "scaledowntime"`},
	} {
		if out, err := renderCluster(t, placementValues(tc.group)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want a failure with %q\n%.300s", name, err, tc.want, out)
		}
	}
	bad := placementValues(autoscaledGroup) + "autoscaler: {extraArgs: {max-node-provision-time: 25 minutes}}\n"
	if _, err := renderCluster(t, bad); err == nil || !strings.Contains(err.Error(), "max-node-provision-time") {
		t.Errorf("a provision time that is no duration: %v", err)
	}
}

func autoscalerArgs(t *testing.T, objs []map[string]any) (string, []string) {
	t.Helper()
	dep := find(objs, "Deployment", "pc-c-1-autoscaler")
	if dep == nil {
		t.Fatal("no autoscaler is rendered")
	}
	c := dig(dep, "spec", "template", "spec", "containers").([]any)[0].(map[string]any)
	var args []string
	for _, a := range c["args"].([]any) {
		args = append(args, a.(string))
	}
	return c["image"].(string), args
}

// The autoscaler's objects: when they are rendered, whose kubeconfig they read, what they may do and what they run.
func TestChartAutoscalerObjects(t *testing.T) {
	count := func(objs []map[string]any) (n int) {
		for _, o := range objs {
			if digStr(o, "metadata", "name") == "pc-c-1-autoscaler" {
				n++
			}
		}
		return n
	}
	kubeadm := "controlPlane: {kind: kubeadm, kubeadm: {endpoint: 192.0.2.10, machineImageId: \"pve1=9100\", machineTags: [pc-platform]}}\n"
	fixed := placementValues(fmt.Sprintf(placementGroup, "fixed", "pve1=9210", 1))
	for name, tc := range map[string]struct {
		values string
		want   int
	}{
		"no group autoscales": {fixed, 0},
		"a group autoscales":  {placementValues(autoscaledGroup), 5},
		"kept":                {fixed + "autoscaler: {enabled: true}\n", 5},
		"on the seed":         {placementValues(autoscaledGroup) + kubeadm, 4}, // which runs no Cilium
	} {
		if got := count(mustRenderCluster(t, tc.values)); got != tc.want {
			t.Errorf("%s: %d objects, want %d", name, got, tc.want)
		}
	}
	noCilium := renderedObjects(t, helmTemplate(t, "pc-c-1", "pc-p1", placementValues(autoscaledGroup)))
	if count(noCilium) != 4 {
		t.Errorf("a cluster that does not serve Cilium's API gets %d objects, want 4: it would refuse the policy", count(noCilium))
	}

	objs := mustRenderCluster(t, placementValues(strings.Replace(autoscaledGroup, "name: burst", "name: zeta", 1)+autoscaledGroup))
	if got, want := dig(find(objs, "Role", "pc-c-1-autoscaler"), "rules"), any([]any{
		map[string]any{"apiGroups": []any{"cluster.x-k8s.io"}, "resources": []any{"machinedeployments", "machinesets", "machines", "machinepools"}, "verbs": []any{"get", "list", "watch", "update"}},
		map[string]any{"apiGroups": []any{"cluster.x-k8s.io"}, "resources": []any{"machinedeployments/scale"}, "verbs": []any{"get", "patch", "update"}},
		map[string]any{"apiGroups": []any{"infrastructure.cluster.x-k8s.io"}, "resources": []any{"proxmoxmachinetemplates"}, "verbs": []any{"get", "list", "watch"}},
	}); !reflect.DeepEqual(got, want) { // no delete: machines leave through Cluster API's drain
		t.Errorf("rules\n got %v\nwant %v", got, want)
	}
	binding := find(objs, "RoleBinding", "pc-c-1-autoscaler")
	if digStr(binding, "roleRef", "name") != "pc-c-1-autoscaler" || !reflect.DeepEqual(binding["subjects"], []any{map[string]any{"kind": "ServiceAccount", "name": "pc-c-1-autoscaler", "namespace": "pc-p1"}}) {
		t.Errorf("binding %v", binding)
	}

	dep := find(objs, "Deployment", "pc-c-1-autoscaler")
	pod, _ := dig(dep, "spec", "template").(map[string]any)
	if got := dig(pod, "metadata", "annotations", "proxcloud.io/autoscaled-groups"); got != "burst,zeta" {
		t.Errorf("the pod names the groups %v, want them sorted", got)
	}
	if dig(dep, "spec", "replicas") != 1 || digStr(dep, "spec", "strategy", "type") != "Recreate" || digStr(pod, "spec", "serviceAccountName") != "pc-c-1-autoscaler" {
		t.Errorf("deployment %v", dep["spec"])
	}
	if got, want := dig(pod, "spec", "securityContext"), any(map[string]any{"runAsNonRoot": true, "runAsUser": 65532, "runAsGroup": 65532, "fsGroup": 65532,
		"seccompProfile": map[string]any{"type": "RuntimeDefault"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("pod security context %v", got)
	}
	container := dig(pod, "spec", "containers").([]any)[0].(map[string]any)
	if got, want := container["securityContext"], any(map[string]any{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "capabilities": map[string]any{"drop": []any{"ALL"}}}); !reflect.DeepEqual(got, want) {
		t.Errorf("container security context %v", got)
	}
	if got, want := container["resources"], any(map[string]any{"requests": map[string]any{"cpu": "20m", "memory": "128Mi"}, "limits": map[string]any{"memory": "1Gi"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("resources %v", got)
	}
	for _, probe := range []string{"livenessProbe", "readinessProbe"} {
		if dig(container, probe, "httpGet", "path") != "/health-check" || dig(container, probe, "httpGet", "port") != 8085 {
			t.Errorf("%s %v", probe, container[probe])
		}
	}
	image, args := autoscalerArgs(t, objs)
	if want := []string{
		"--cloud-provider=clusterapi", "--kubeconfig=/etc/workload/kubeconfig", "--clusterapi-cloud-config-authoritative",
		"--node-group-auto-discovery=clusterapi:namespace=pc-p1,clusterName=pc-c-1",
		"--cordon-node-before-terminating=true", "--daemonset-eviction-for-occupied-nodes=false", "--enforce-node-group-min-size=true",
		"--expander=least-waste,random", "--logtostderr=true", "--max-node-provision-time=25m", "--scale-down-unready-enabled=false", "--scale-up-from-zero=false", "--skip-nodes-with-custom-controller-pods=false",
		"--skip-nodes-with-local-storage=false", "--skip-nodes-with-system-pods=true", "--stderrthreshold=info", "--v=4",
	}; !slices.Equal(args, want) {
		t.Errorf("arguments\n got %q\nwant %q", args, want)
	}
	if !strings.HasPrefix(image, "registry.k8s.io/autoscaling/cluster-autoscaler:v1.35.") { // the chart's default version
		t.Errorf("image %s", image)
	}

	policy := find(objs, "CiliumNetworkPolicy", "pc-c-1-autoscaler")
	port := func(p string, protocols ...string) []any {
		var ports []any
		for _, proto := range protocols {
			ports = append(ports, map[string]any{"port": p, "protocol": proto})
		}
		return []any{map[string]any{"ports": ports}}
	}
	if got, want := policy["spec"], any(map[string]any{
		"endpointSelector": map[string]any{"matchLabels": dig(pod, "metadata", "labels")},
		"ingress":          []any{map[string]any{}},
		"egress": []any{
			map[string]any{"toEndpoints": []any{map[string]any{"matchLabels": map[string]any{"k8s:io.kubernetes.pod.namespace": "kube-system", "k8s:k8s-app": "kube-dns"}}}, "toPorts": port("53", "UDP", "TCP")},
			map[string]any{"toEndpoints": []any{map[string]any{}}, "toPorts": port("6443", "TCP")},
			map[string]any{"toEntities": []any{"kube-apiserver"}, "toPorts": port("6443", "TCP")},
		},
	}); !reflect.DeepEqual(got, want) {
		t.Errorf("policy\n got %v\nwant %v", got, want)
	}

	// The kubeconfig of the cluster it watches, by where the control plane is.
	volume := func(objs []map[string]any) any {
		return dig(find(objs, "Deployment", "pc-c-1-autoscaler"), "spec", "template", "spec", "volumes").([]any)[0].(map[string]any)["secret"]
	}
	if got, want := volume(objs), any(map[string]any{"secretName": AdminKubeconfigSecretName("pc-c-1"), "items": []any{map[string]any{"key": "admin.svc", "path": "kubeconfig"}}}); !reflect.DeepEqual(got, want) {
		t.Errorf("kamaji kubeconfig %v, want %v", got, want)
	}
	if got, want := volume(mustRenderCluster(t, placementValues(autoscaledGroup)+kubeadm)), any(map[string]any{"secretName": "pc-c-1-kubeconfig", "items": []any{map[string]any{"key": "value", "path": "kubeconfig"}}}); !reflect.DeepEqual(got, want) {
		t.Errorf("kubeadm kubeconfig %v, want %v", got, want)
	}

	// Paused: the object stays, without a pod.
	paused := mustRenderCluster(t, placementValues(autoscaledGroup)+"autoscaler: {paused: true}\n")
	if got := dig(find(paused, "Deployment", "pc-c-1-autoscaler"), "spec", "replicas"); got != 0 {
		t.Errorf("paused: %v replicas", got)
	}
}

// A group switched on or off restarts the autoscaler, whose start takes the taint and the cordon off a node it had not
// finished removing; other limits do not restart it.
func TestChartAutoscalerRestartsWithTheSwitch(t *testing.T) {
	template := func(values string) any {
		return dig(find(mustRenderCluster(t, values), "Deployment", "pc-c-1-autoscaler"), "spec", "template")
	}
	on := template(placementValues(autoscaledGroup) + "autoscaler: {enabled: true}\n")
	if off := template(placementValues(strings.Replace(autoscaledGroup, "autoscale: true", "autoscale: false", 1)) + "autoscaler: {enabled: true}\n"); reflect.DeepEqual(on, off) {
		t.Error("the autoscaler does not restart when its last group is switched off")
	}
	if limits := template(placementValues(strings.Replace(autoscaledGroup, "Max: 5", "Max: 9", 1)) + "autoscaler: {enabled: true}\n"); !reflect.DeepEqual(on, limits) {
		t.Error("a new maximum restarts the autoscaler")
	}
}

// The image follows the cluster's minor through the map, each entry pinned by digest and of its own minor, and falls
// back to the first release of a minor the map does not know.
func TestChartAutoscalerImageAndProvisionTime(t *testing.T) {
	images, _ := dig(chartValues(t), "autoscaler", "images").(map[string]any)
	if len(images) == 0 {
		t.Fatal("no images")
	}
	for minor, image := range images {
		got, _ := autoscalerArgs(t, mustRenderCluster(t, placementValues(autoscaledGroup)+fmt.Sprintf("kubernetesVersion: %q\n", minor+".9")))
		if got != image || !strings.HasPrefix(got, "registry.k8s.io/autoscaling/cluster-autoscaler:v"+minor+".") || !strings.Contains(got, "@sha256:") {
			t.Errorf("Kubernetes %s runs %s, the map says %v", minor, got, image)
		}
	}
	if got, _ := autoscalerArgs(t, mustRenderCluster(t, placementValues(autoscaledGroup)+"kubernetesVersion: v1.99.3\n")); got != "registry.k8s.io/autoscaling/cluster-autoscaler:v1.99.0" {
		t.Errorf("a minor that is not in the map runs %s", got)
	}

	// The autoscaler gives a machine up before the health check would make it again.
	for _, tc := range []struct {
		startup     int
		value, want string
	}{{0, "", "25m"}, {900, "", "600s"}, {1800, "", "25m"}, {1799, "", "1499s"}, {400, "", "300s"}, {3600, "1h10m5s", "3300s"}, {7200, "1h10m5s", "1h10m5s"}} {
		values := placementValues(autoscaledGroup) + fmt.Sprintf("machineHealthCheck: {nodeStartupTimeoutSeconds: %d}\n", tc.startup)
		if tc.value != "" {
			values += "autoscaler: {extraArgs: {max-node-provision-time: " + tc.value + "}}\n"
		}
		if _, args := autoscalerArgs(t, mustRenderCluster(t, values)); !slices.Contains(args, "--max-node-provision-time="+tc.want) {
			t.Errorf("health check %d s, value %q: %q, want %s", tc.startup, tc.value, args, tc.want)
		}
	}

	// What the platform's run writes: more arguments, and one the chart sets.
	_, args := autoscalerArgs(t, mustRenderCluster(t, placementValues(autoscaledGroup)+
		"autoscaler: {extraArgs: {startup-taint: proxcloud.io/unsecured, max-graceful-termination-sec: \"1800\", scale-down-enabled: \"false\"}}\n"))
	for _, want := range []string{"--startup-taint=proxcloud.io/unsecured", "--max-graceful-termination-sec=1800", "--scale-down-enabled=false", "--expander=least-waste,random"} {
		if !slices.Contains(args, want) {
			t.Errorf("no %s in %q", want, args)
		}
	}
}

func chartValues(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(clusterChart + "/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return renderedObjects(t, string(raw))[0]
}

// Cluster API waits for a machine's drain and for its volumes to be detached without a limit: a limit would delete the
// VM while a disk is still attached to it. Nothing the chart renders may set one.
func TestChartSetsNoDrainOrDetachTimeout(t *testing.T) {
	for name, values := range map[string]string{"tenant": oldTenant, "platform": oldPlatform, "autoscaled": placementValues(autoscaledGroup)} {
		out, err := renderCluster(t, values)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"nodeDrainTimeout", "nodeVolumeDetachTimeout"} {
			if strings.Contains(out, field) {
				t.Errorf("%s sets %s", name, field)
			}
		}
	}
}

// kamajiControlPlane.resources: requests on the three containers next to the API server's OIDC arguments, and with
// more than one replica a spread over the machines, in the one restart the requests cost. A machine that holds a control
// plane is not the autoscaler's to remove, however many replicas it has.
func TestChartControlPlaneResources(t *testing.T) {
	spec := func(values string) map[string]any {
		s, _ := find(mustRenderCluster(t, values), "KamajiControlPlane", "pc-c-1-kamaji-cp")["spec"].(map[string]any)
		return s
	}
	const resources = "resources: {apiServer: {requests: {cpu: 100m, memory: 448Mi}}, controllerManager: {requests: {cpu: 25m, memory: 128Mi}}, scheduler: {requests: {cpu: 10m, memory: 64Mi}}}"
	requests := func(cpu, memory string) any {
		return map[string]any{"requests": map[string]any{"cpu": cpu, "memory": memory}}
	}
	const oidc = "oidc: {issuerUrl: \"https://id.example.com\", clientId: k8s}\n"

	plain, three := spec(oidc), spec("kamajiControlPlane: {replicas: 3, "+resources+"}\n"+oidc)
	if plain["deployment"] != nil || plain["controllerManager"] != nil || plain["scheduler"] != nil || dig(plain, "apiServer", "resources") != nil {
		t.Errorf("without resources: %v", plain)
	}
	if !reflect.DeepEqual(dig(three, "apiServer", "resources"), requests("100m", "448Mi")) ||
		!reflect.DeepEqual(dig(three, "controllerManager", "resources"), requests("25m", "128Mi")) ||
		!reflect.DeepEqual(dig(three, "scheduler", "resources"), requests("10m", "64Mi")) {
		t.Errorf("resources: %v", three)
	}
	if args := dig(three, "apiServer", "extraArgs"); args == nil || !reflect.DeepEqual(args, dig(plain, "apiServer", "extraArgs")) {
		t.Errorf("the requests change the API server's arguments: %v", args)
	}
	keep := map[string]any{"annotations": map[string]any{"cluster-autoscaler.kubernetes.io/safe-to-evict": "false"}}
	if got, want := three["deployment"], any(map[string]any{"podAdditionalMetadata": keep, "topologySpreadConstraints": []any{
		map[string]any{"maxSkew": 1, "topologyKey": "kubernetes.io/hostname", "whenUnsatisfiable": "ScheduleAnyway"}}}); !reflect.DeepEqual(got, want) {
		t.Errorf("spread %v, want %v", got, want)
	}
	one := spec("kamajiControlPlane: {replicas: 1, " + resources + "}\n")
	if !reflect.DeepEqual(one["deployment"], map[string]any{"podAdditionalMetadata": keep}) || dig(one, "apiServer", "extraArgs") != nil || !reflect.DeepEqual(dig(one, "apiServer", "resources"), requests("100m", "448Mi")) {
		t.Errorf("one replica without OIDC: %v", one)
	}
	if noRequests := spec("kamajiControlPlane: {replicas: 3}\n"); noRequests["deployment"] != nil {
		t.Errorf("three replicas without requests get %v: a restart nobody asked for", noRequests["deployment"])
	}
}
