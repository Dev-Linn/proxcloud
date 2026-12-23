//go:build autoscaler

// Package autoscaler runs the cluster autoscaler as the chart proxmox-kamaji-cluster renders it, with the real Cluster
// API core (its webhook decides what a MachineDeployment without replicas gets) and the real image, in a kind cluster.
// No Proxmox: the test plays the providers and the kubelets (harness_test.go), so a new machine is a Node object.
//
//	go test -tags autoscaler -timeout 60m ./test/autoscaler            # all, one kind cluster after the other
//	go test -tags autoscaler -timeout 30m ./test/autoscaler -run 'TestAutoscaler/1.36'
//
// It needs kind, kubectl, helm and Docker. .github/workflows/autoscaler.yml runs it every night.
package autoscaler

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	release   = "pc-c-1"
	namespace = "pc-p1"
	// full is the minor all scenarios run on; the others start the image with every argument and scale once.
	full = "1.36"
)

// nodeImages are kind v0.33.0's node images, by Kubernetes minor. A new minor of the chart's image map needs one here.
var nodeImages = map[string]string{
	"1.35": "kindest/node:v1.35.8@sha256:07b2536e30b803ed61d1677a79df6115f798ce64c80f9e22f6ed45afd09323c0",
	"1.36": "kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed",
	"1.37": "kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5",
}

// group is one node group's values: two Proxmox nodes, 4 cores and 8 GiB.
func group(name, more string) string {
	return fmt.Sprintf(`  - name: %s
    machineFlavor: s
    machineImageId: "pve1=9210,pve2=9211"
    machineCores: 4
    machineMemoryMiB: 8192
    machineRootVolume: {diskSize: 50}
    machineTags: [proxcloud]
%s
`, name, more)
}

func fixedGroup(name string, pve1, pve2 int) string {
	return group(name, fmt.Sprintf("    machineCount: %d\n    machinePlacement: {pve1: %d, pve2: %d}", pve1+pve2, pve1, pve2))
}

func scaledGroup(name string, min1, min2, max1, max2 int) string {
	return group(name, fmt.Sprintf("    autoscale: true\n    machineCountMin: %d\n    machineCountMax: %d\n    machinePlacement: {pve1: %d, pve2: %d}\n    machinePlacementMax: {pve1: %d, pve2: %d}",
		max(min1+min2, 1), max1+max2, min1, min2, max1, max2))
}

// render is what ArgoCD applies for the values: the chart's Cluster API objects and the autoscaler. The add-ons and the
// CSI are left out, their controllers do not run here.
func (c *cluster) render(name, autoscaler string, groups ...string) []object {
	c.t.Helper()
	values := fmt.Sprintf("kubernetesVersion: %q\nautoscaler:\n%s\nnodeGroups:\n%s", c.version, autoscaler, strings.Join(groups, ""))
	out, err := run(c.t, values, "helm", "template", name, chart, "-n", namespace, "-f", "-")
	if err != nil {
		c.t.Fatal(err)
	}
	var objs []object
	for _, o := range documents(c.t, out) {
		switch o["kind"] {
		case "Cluster", "ProxmoxCluster", "KamajiControlPlane", "MachineDeployment", "ProxmoxMachineTemplate", "KubeadmConfigTemplate",
			"MachineHealthCheck", "ServiceAccount", "Role", "RoleBinding", "Deployment":
			o["metadata"].(object)["namespace"] = namespace
			objs = append(objs, o)
		}
	}
	return objs
}

// Minutes become seconds, nothing else of the chart's arguments changes.
const (
	fast   = "    scale-down-unneeded-time: 20s\n    scale-down-unready-time: 20s\n    scale-down-delay-after-add: 20s\n    scan-interval: 5s\n"
	quick  = "  enabled: true\n  extraArgs:\n" + fast
	paused = "  enabled: true\n  paused: true"
)

func (c *cluster) replicas(md string) int {
	c.t.Helper()
	return number(c.get(capi+"/machinedeployments/"+md), "spec", "replicas")
}

func (c *cluster) size(md string, want int, limit time.Duration, why string) {
	c.t.Helper()
	c.eventually(limit, fmt.Sprintf("%s has %d replicas, all ready: %s", md, want, why), func() string {
		o := c.get(capi + "/machinedeployments/" + md)
		if got, ready := number(o, "spec", "replicas"), max(number(o, "status", "readyReplicas"), 0); got != want || ready != want || max(number(o, "status", "replicas"), 0) != want {
			return fmt.Sprintf("replicas %d, ready %d, status %v", got, ready, o["status"])
		}
		return ""
	})
}

// load is a Deployment of the workload cluster whose pods fill a machine each and run only on one group's machines.
func (c *cluster) load(name string, pods int, selector object) {
	c.t.Helper()
	c.loadOf(name, pods, selector, "3", "6Gi")
}

func (c *cluster) loadOf(name string, pods int, selector object, cpu, memory string) {
	c.t.Helper()
	labels := object{"load": name}
	c.apply([]object{{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": object{"name": name, "namespace": "default"}, "spec": object{
		"replicas": pods, "selector": object{"matchLabels": labels}, "template": object{"metadata": object{"labels": labels}, "spec": object{
			"nodeSelector": selector, "terminationGracePeriodSeconds": 0,
			"containers": []any{object{"name": "x", "image": "registry.k8s.io/pause:3.10", "resources": object{"requests": object{"cpu": cpu, "memory": memory, "ephemeral-storage": "1Gi"}}}}}}}}})
}

// autoscalerIsFine waits for the running autoscaler and reads its log: it holds its lease, knows every flag and no
// request of it was refused.
func (c *cluster) autoscalerIsFine() {
	c.t.Helper()
	c.kubectl("-n", namespace, "rollout", "status", "deployment/"+release+"-autoscaler", "--timeout=3m")
	c.eventually(time.Minute, "the autoscaler looks at the cluster", func() string {
		if !strings.Contains(c.log(), "Starting main loop") {
			return "no main loop in its log"
		}
		return ""
	})
}

func (c *cluster) log() string {
	c.t.Helper()
	out := c.kubectl("-n", namespace, "logs", "deployment/"+release+"-autoscaler", "--tail=-1")
	for _, line := range strings.Split(out, "\n") {
		if l := strings.ToLower(line); strings.Contains(l, "is forbidden") || strings.Contains(l, "unauthorized") {
			c.t.Errorf("the autoscaler was refused: %s", line)
		}
	}
	return out
}

func (c *cluster) restarts() int {
	return number(c.get("/api/v1/namespaces/"+namespace+"/pods?labelSelector=app.kubernetes.io%2Fname%3Dcluster-autoscaler"), "items", 0, "status", "containerStatuses", 0, "restartCount")
}

func TestAutoscaler(t *testing.T) {
	raw, err := os.ReadFile(chart + "/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Autoscaler struct{ Images map[string]string }
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	minors := slices.Sorted(maps.Keys(values.Autoscaler.Images))
	if !slices.Contains(minors, full) {
		t.Fatalf("no image for Kubernetes %s in %v", full, minors)
	}
	for _, minor := range minors {
		t.Run(minor, func(t *testing.T) {
			image := nodeImages[minor]
			if image == "" {
				t.Fatalf("the chart has an image for Kubernetes %s and this test no node image", minor)
			}
			c := start(t, image)
			if minor == full {
				handover(c)
			}
			boots(c)
			starts(c)
			if minor == full {
				scales(c)
			}
		})
	}
}

// handover: turning autoscaling on keeps the machines a group has, whichever way ArgoCD applies, and no later sync
// puts a count back. Cluster API's webhook does it for a MachineDeployment without replicas. The autoscaler is paused.
func handover(c *cluster) {
	for name, apply := range map[string][]string{
		"client-side": {"apply", "-f", "-"},
		"server-side": {"apply", "--server-side", "--force-conflicts", "--field-manager=argocd-controller", "-f", "-"},
	} {
		sync := func(group string) {
			c.t.Helper()
			if _, err := c.try(jsonList(c.t, c.render(name, paused, group)), apply...); err != nil {
				c.t.Fatal(err)
			}
		}
		pve1, pve2 := name+"-burst-pve1", name+"-burst-pve2"
		expect := func(want1, want2 int, why string) {
			c.t.Helper()
			if got1, got2 := c.replicas(pve1), c.replicas(pve2); got1 != want1 || got2 != want2 {
				c.t.Fatalf("%s, %s: %d and %d replicas, want %d and %d", name, why, got1, got2, want1, want2)
			}
		}
		sync(fixedGroup("burst", 3, 2))
		expect(3, 2, "fixed")
		on := scaledGroup("burst", 1, 0, 5, 3)
		sync(on)
		expect(3, 2, "switched on: the live count stays")
		c.kubectl("-n", namespace, "scale", "machinedeployments.cluster.x-k8s.io/"+pve1, "--replicas=4") // as the autoscaler does
		for range 5 {
			sync(on)
			expect(4, 2, "a sync after a scaling")
		}
		// A share of 0 where a machine was added a moment before: written as limits of 0, never as a count, which would
		// drain it. A new MachineDeployment with that share starts at 0.
		sync(scaledGroup("burst", 1, 0, 5, 0))
		expect(4, 2, "a share of 0 on a node with machines")
		sync(scaledGroup("fresh", 1, 0, 1, 0))
		if got := c.replicas(name + "-fresh-pve2"); got != 0 {
			c.t.Fatalf("%s: a new MachineDeployment with a share of 0 has %d replicas", name, got)
		}
		sync(on)
		expect(4, 2, "its share is back")
		sync(fixedGroup("burst", 4, 2))
		expect(4, 2, "switched off at the live count")
		sync(fixedGroup("burst", 2, 2))
		expect(2, 2, "a fixed count")
		c.mu.Lock()
		c.fixed[pve1], c.fixed[pve2] = 2, 2 // of another cluster in the same namespace: not this autoscaler's
		c.mu.Unlock()
	}
}

// boots: while the first machine of a cluster starts, pods that wait and fit on it (its add-ons) add no second one. From
// 1.36.2 on the autoscaler does not count a machine it did not ask for itself, and the MachineDeployment of the other
// Proxmox node has room to grow. The chart keeps it still while no node is Ready. The one node of kind is Ready, and gets the
// startup taint for that: the autoscaler then takes it for one that is not.
func boots(c *cluster) {
	pve1, pve2, node := release+"-burst-pve1", release+"-burst-pve2", c.name+"-control-plane"
	c.hold(true)
	c.kubectl("taint", "node", node, "proxcloud.io/unsecured=:PreferNoSchedule") // the autoscaler's own pod runs there
	c.loadOf("addons", 2, object{"proxcloud.io/node-group": "burst"}, "100m", "70Mi")
	c.apply(c.render(release, quick+"    startup-taint: proxcloud.io/unsecured\n", scaledGroup("burst", 1, 0, 3, 2)))
	c.autoscalerIsFine()
	expect := func(why string) {
		c.t.Helper()
		if got1, got2 := c.replicas(pve1), c.replicas(pve2); got1 != 1 || got2 != 0 {
			c.t.Fatalf("%s: %d and %d machines, want 1 and 0\n%s", why, got1, got2, c.log())
		}
	}
	for range 12 {
		expect("the first machine is still starting")
		time.Sleep(5 * time.Second)
	}
	c.hold(false)
	c.size(pve1, 1, 3*time.Minute, "the first machine joined")
	c.kubectl("rollout", "status", "deployment/addons", "--timeout=2m")
	expect("the pods that waited run on it")
	c.kubectl("delete", "deployment", "addons")
	c.kubectl("taint", "node", node, "proxcloud.io/unsecured-")
}

// starts: the image of this minor runs on its own minor with every argument the chart and the platform's run write,
// sees its groups and adds a machine.
func starts(c *cluster) {
	c.apply(c.render(release, quick+"    startup-taint: proxcloud.io/unsecured\n    max-graceful-termination-sec: \"1800\"\n    scale-down-enabled: \"false\"\n",
		scaledGroup("burst", 1, 0, 3, 2), fixedGroup("fixed", 1, 0)))
	c.autoscalerIsFine()
	c.size(release+"-fixed-pve1", 1, 3*time.Minute, "a fixed group")
	c.size(release+"-burst-pve1", 1, 3*time.Minute, "the minimum")
	c.mu.Lock()
	c.fixed[release+"-fixed-pve1"], c.fixed[release+"-fixed-pve2"] = 1, 0
	c.mu.Unlock()
	c.load("far", 1, object{"proxcloud.io/node-group": "burst", "topology.kubernetes.io/zone": "pve2"})
	c.size(release+"-burst-pve2", 1, 3*time.Minute, "a pod that only fits on pve2, which had no machine")
	c.kubectl("rollout", "status", "deployment/far", "--timeout=2m")
	if got := c.replicas(release + "-burst-pve1"); got != 1 {
		c.t.Errorf("pve1 has %d machines for a pod of pve2", got)
	}
	c.log()
	if n := c.restarts(); n != 0 {
		c.t.Errorf("the autoscaler restarted %d times", n)
	}
}

func scales(c *cluster) {
	pve1, pve2 := release+"-burst-pve1", release+"-burst-pve2"
	fixed := fixedGroup("fixed", 1, 0)

	// A node that stopped answering keeps its machine, above the minimum too and with nothing on it.
	c.apply(c.render(release, quick, scaledGroup("burst", 1, 0, 5, 2), fixed))
	c.autoscalerIsFine()
	far := strings.TrimSpace(c.kubectl("get", "nodes", "-l", "proxcloud.io/node-group=burst,topology.kubernetes.io/zone=pve2", "-o", "jsonpath={.items[*].metadata.name}"))
	c.ready(far, false)
	c.kubectl("delete", "deployment", "far")
	time.Sleep(90 * time.Second)
	if got := c.replicas(pve2); got != 1 {
		c.t.Fatalf("a node that is not Ready lost its machine: %d replicas\n%s", got, c.log())
	}
	c.ready(far, true)

	// Down: without the pod the machine goes, to zero on a node without a share of the minimum.
	c.size(pve2, 0, 5*time.Minute, "nothing needs it")

	// A raised minimum: the autoscaler adds the machines without a pod that asks for them.
	c.apply(c.render(release, quick, scaledGroup("burst", 1, 2, 5, 2), fixed))
	c.size(pve2, 2, 3*time.Minute, "the minimum was raised")
	c.apply(c.render(release, quick, scaledGroup("burst", 1, 0, 5, 2), fixed))
	c.size(pve2, 0, 5*time.Minute, "the minimum was lowered again")

	// A pod no machine of the group may take adds none, and neither does a full fixed group.
	c.load("nowhere", 1, object{"proxcloud.io/node-group": "burst", "topology.kubernetes.io/zone": "pve9"})
	c.load("fixed", 3, object{"proxcloud.io/node-group": "fixed"})

	// Up to the maximum, not above it.
	c.load("near", 7, object{"proxcloud.io/node-group": "burst", "topology.kubernetes.io/zone": "pve1"})
	c.size(pve1, 5, 5*time.Minute, "seven pods, the maximum is five")
	time.Sleep(20 * time.Second)
	c.size(pve1, 5, time.Second, "still the maximum")
	c.log()

	// A maximum lowered below what runs: the share follows the nodes down, so no apply removes a machine and the
	// autoscaler can always take one more away. Ends at the new maximum.
	c.kubectl("delete", "deployment", "near", "nowhere", "fixed")
	c.eventually(8*time.Minute, "the maximum lowered from 5 to 2 is reached", func() string {
		live := c.replicas(pve1)
		c.apply(c.render(release, quick, scaledGroup("burst", 2, 0, max(live, 2), 0), fixed))
		if live > 2 {
			return fmt.Sprintf("%d machines", live)
		}
		return ""
	})
	c.size(pve1, 2, 3*time.Minute, "the minimum")

	// The autoscaler stops between the cordon and the removal, and the group is switched off meanwhile.
	c.apply(c.render(release, paused, scaledGroup("burst", 2, 0, 2, 0), fixed))
	c.eventually(2*time.Minute, "paused: no autoscaler pod is left", func() string {
		if items, _ := c.get("/api/v1/namespaces/" + namespace + "/pods?labelSelector=app.kubernetes.io%2Fname%3Dcluster-autoscaler")["items"].([]any); len(items) != 0 {
			return fmt.Sprintf("%d pods", len(items))
		}
		return ""
	})
	node := strings.Fields(c.kubectl("get", "nodes", "-l", "proxcloud.io/node-group=burst", "-o", "jsonpath={.items[*].metadata.name}"))[0]
	c.kubectl("cordon", node)
	c.kubectl("taint", "node", node, fmt.Sprintf("ToBeDeletedByClusterAutoscaler=%d:NoSchedule", time.Now().Unix()))
	c.apply(c.render(release, quick, fixedGroup("burst", 2, 0), fixed))
	c.autoscalerIsFine()
	c.eventually(2*time.Minute, "the node left cordoned and tainted takes pods again", func() string {
		// Not its DeletionCandidateOfClusterAutoscaler: that one is PreferNoSchedule, on every idle node.
		return c.kubectl("get", "node", node, "-o", `jsonpath={.spec.unschedulable}{range .spec.taints[?(@.effect=="NoSchedule")]}{.key}{end}`)
	})
	c.size(pve1, 2, time.Minute, "a fixed group again")
	c.log()
}
