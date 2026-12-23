package platformlife

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

const (
	autoscalerPod     = seedNS + "pc-platform/pods/pc-platform-autoscaler-5c9f-x"
	autoscalerPath    = "/apis/apps/v1/namespaces/pc-platform/deployments/pc-platform-autoscaler"
	kamajiNode        = "/api/v1/nodes/pc-platform-kamaji-pve2"
	tenantDeployments = "/apis/apps/v1/deployments/"
)

// size writes the MachineDeployment of group/node as Cluster API reports it: replicas asked for, ready of them there.
// The rest of what a scaling brings (Machines, Nodes) is grow's.
func (p *platform) size(on *fakeSeed, cluster, group, node string, replicas, ready int) {
	name := cluster + "-" + group + "-" + node
	md := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": cluster, nodeGroupLabel: group})
	md["metadata"].(map[string]any)["generation"] = 1
	md["spec"] = map[string]any{"replicas": replicas}
	md["status"] = map[string]any{"observedGeneration": 1, "replicas": replicas, "upToDateReplicas": replicas, "readyReplicas": ready, "availableReplicas": ready}
	path := "/apis/cluster.x-k8s.io/v1beta2/namespaces/" + cluster + "/machinedeployments/" + name
	if a := dig(on.obj(path), "metadata", "annotations"); a != nil {
		md["metadata"].(map[string]any)["annotations"] = a
	}
	on.put(path, md)
}

// limit writes how far the autoscaler may size the kamaji group on node, as the chart does.
func (p *platform) limit(node string, max int) {
	p.seed.obj(capiNS + "machinedeployments/pc-platform-kamaji-" + node)["metadata"].(map[string]any)["annotations"] = map[string]any{kamaji.AnnotationMaxSize: fmt.Sprint(max)}
}

// nodeGroups is what the platform cluster's Application asks for: nil before a run has written it (narrowing).
func (p *platform) nodeGroups() any {
	return dig(p.seed.obj(appsPath+ClusterName), "spec", "source", "helm", "valuesObject", "nodeGroups")
}

// grow adds machine n of the kamaji group on pve2 with its Node, or takes both away again.
func (p *platform) grow(n int, there bool) {
	name := fmt.Sprintf("pc-platform-kamaji-pve2-%d", n)
	if !there {
		p.seed.drop(capiNS + "machines/" + name)
		p.wl.drop("/api/v1/nodes/" + name)
		return
	}
	m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": ClusterName, nodeGroupLabel: groupKamaji, "proxcloud.io/machine-deployment": "pc-platform-kamaji-pve2"})
	m["spec"], m["status"] = map[string]any{"infrastructureRef": map[string]any{"name": name}}, map[string]any{"phase": "Running"}
	p.seed.put(capiNS+"machines/"+name, m)
	node := meta(name, map[string]any{GroupLabel: groupKamaji})
	node["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	p.wl.put("/api/v1/nodes/"+name, node)
}

// scaledPlatform is newPlatform with an installed record and the kamaji group between 1 and 3, of which `runs` run.
func scaledPlatform(t *testing.T, runs int) *platform {
	t.Helper()
	p := newPlatform(t, RunApply)
	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		in.group(groupKamaji).Autoscale = scale(1, 3)
		ref := run.BOM
		in.Status.BOM, in.Status.Clusters = &ref, []ClusterStatus{{Name: ClusterName, KubernetesVersion: "1.36.8"}}
	})
	for _, g := range []string{"system/pve1", "kamaji/pve2", "dbaas/pve3"} {
		group, node, _ := strings.Cut(g, "/")
		p.size(p.seed, ClusterName, group, node, 1, 1)
		m := p.seed.obj(capiNS + "machines/pc-platform-" + group + "-" + node + "-x")
		labels := maps.Clone(m["metadata"].(map[string]any)["labels"].(map[string]any))
		labels[nodeGroupLabel], labels["proxcloud.io/machine-deployment"] = group, "pc-platform-"+group+"-"+node
		m["metadata"].(map[string]any)["labels"] = labels
	}
	p.size(p.seed, ClusterName, groupKamaji, "pve2", runs, runs)
	for n := 2; n <= runs; n++ {
		p.grow(n, true)
	}
	for i, name := range []string{"system-pve1", "kamaji-pve2", "dbaas-pve3"} {
		p.vm(1000+i, name, "running")
	}
	p.upTo(stageCluster)
	return p
}

// vm puts a machine of the platform cluster, <group>-<node>, into Proxmox's list.
func (p *platform) vm(id int, machine, status string) {
	_, in, _ := p.state.snapshot()
	p.pve.templates = append(p.pve.templates, pve.ClusterResource{Type: "qemu", VMID: id, Node: machine[strings.LastIndex(machine, "-")+1:], Name: ClusterName + "-" + machine + "-x", Status: status, MaxMem: 4 << 30, Tags: "pc-platform-" + in.ID})
}

// reach looks until stage id has begun.
func (p *platform) reach(id string) string {
	p.t.Helper()
	for range 10 {
		if end := p.once(); p.stage(id).State != StagePending || !strings.HasPrefix(end, "defer:") {
			return end
		}
	}
	p.t.Fatalf("stage %s is not reached", id)
	return ""
}

func (p *platform) autoscaler(path ...string) any {
	return autoscalerValue(p.seed.obj(appsPath+ClusterName), path...)
}

// An apply with a group above its minimum takes what runs for what is right, in stage cluster and in the wait for the
// nodes, records what it built, and lets the kamaji group shrink at once when no control plane is hosted.
func TestRunTakesTheLiveSize(t *testing.T) {
	p := scaledPlatform(t, 3)
	p.seed.unsynced["pc-platform-cert-manager"] = true // stop after the wait for the nodes
	if end := p.until(5); end != "defer:waiting_workload_platform" || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "pc-platform-cert-manager") {
		t.Fatalf("end %s: %+v\n%+v", end, p.stage(stageCluster), p.stage(stageWorkloadPlatform))
	}
	if p.autoscaler("extraArgs", "scale-down-enabled") != "false" || p.autoscaler("paused") != false || p.autoscaler("enabled") != true {
		t.Fatalf("before the control planes were read: %v", p.autoscaler())
	}
	// One more joins and one goes while the stage waits for the nodes: neither count is the settings'.
	p.seed.unsynced["pc-platform-cilium"] = true
	p.grow(4, true)
	p.grow(2, false)
	delete(p.seed.unsynced, "pc-platform-cert-manager")
	delete(p.seed.unsynced, "pc-platform-cilium")
	if end := p.until(10); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	_, in, _ := p.state.snapshot()
	if c := in.Status.Clusters[0]; !c.Autoscaler || len(c.Autoscale) != 1 || c.Autoscale[groupKamaji] != (AutoscaleStatus{Min: 1, Max: 3, Ready: true, Nodes: "pve2", MemoryMiB: 4096, Cores: 2}) {
		t.Fatalf("the record: %+v", c)
	}
	if p.autoscaler("extraArgs", "scale-down-enabled") != nil || p.autoscaler("extraArgs", "max-graceful-termination-sec") != "1800" {
		t.Fatalf("ready, and the group is still held: %v", p.autoscaler())
	}
	if dig(p.registers[0], "config", "cluster", "controlPlaneRequests") != true {
		t.Errorf("the provider does not give new clusters the requests: %v", dig(p.registers[0], "config", "cluster"))
	}

	// Below the minimum the wait for the nodes holds.
	p.wl.obj(kamajiNode)["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False"}}}
	p.grow(3, false)
	p.grow(4, false)
	p.again(stageWorkloadPlatform)
	if end := p.once(); end != "defer:waiting_workload_platform" || p.stage(stageWorkloadPlatform).Code != CodeNodesTimeout ||
		!strings.Contains(p.stage(stageWorkloadPlatform).Message, "0 nodes of group kamaji are Ready with the label "+GroupLabel+", and it needs 1") {
		t.Fatalf("below the minimum: %s %+v", end, p.stage(stageWorkloadPlatform))
	}

	// Off: the count is rendered, the autoscaler stays, and the record says what was built.
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.group(groupKamaji).Autoscale, in.group(groupKamaji).Count = &Autoscale{}, 1
	})
	p.wl.obj(kamajiNode)["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 1, 1)
	for _, id := range []string{stageCluster, stageWorkloadPlatform, stageRegister, stageDone} {
		p.again(id)
	}
	if end := p.until(10); end != "complete" {
		t.Fatalf("off: %s %+v", end, p.stage(stageCluster))
	}
	_, in, _ = p.state.snapshot()
	if c := in.Status.Clusters[0]; !c.Autoscaler || c.Autoscale[groupKamaji] != (AutoscaleStatus{Min: 1, Max: 1}) || p.autoscaler("enabled") != true ||
		p.autoscaler("extraArgs", "scale-down-enabled") != nil || dig(p.registers[len(p.registers)-2], "config", "cluster", "controlPlaneRequests") != false {
		t.Fatalf("off: %+v, %v", c, p.autoscaler())
	}
	if len(in.autoscaleChanges(nil)) != 0 {
		t.Errorf("a row is left: %+v", in.autoscaleChanges(nil))
	}
}

// A machine CAPMOX gave up on above the group's minimum is a note and the stage waits: the autoscaler removes it. At
// the minimum it ends the run, as in a group of a fixed size.
func TestRunNotesAFailedMachineAboveTheMinimum(t *testing.T) {
	p := scaledPlatform(t, 2)
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 2, 1)
	failed := p.seed.obj(capiNS + "machines/pc-platform-kamaji-pve2-2")
	failed["status"] = map[string]any{"phase": "Failed", "failureMessage": "clone failed: no memory"}
	if end, s := p.once(), p.stage(stageCluster); end != "defer:waiting_cluster" || !strings.Contains(s.Message, "Its group has its minimum on that node without it, and the autoscaler removes it.") ||
		!strings.Contains(s.Message, "4 of 5 machines are Running") || item(s, "pc-platform-kamaji-pve2-2").State != "Failed" {
		t.Fatalf("above the minimum: %s %+v", end, s)
	}
	if _, in, _ := p.state.snapshot(); in.Status.Clusters[0].Autoscale != nil {
		t.Fatalf("recorded before it stands: %+v", in.Status.Clusters[0])
	}
	p.grow(2, false)
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 1, 1)
	if end := p.until(10); end != "complete" {
		t.Fatalf("after the autoscaler removed it: %s %+v", end, p.stage(stageCluster))
	}

	p = scaledPlatform(t, 2)
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 2, 0)
	for _, name := range []string{"pc-platform-kamaji-pve2-x", "pc-platform-kamaji-pve2-2"} {
		p.seed.obj(capiNS + "machines/" + name)["status"] = map[string]any{"phase": "Failed", "failureMessage": "clone failed: no memory"}
	}
	if end := p.once(); end != "fail:"+CodeMachineFailed {
		t.Fatalf("below the minimum: %s %+v", end, p.stage(stageCluster))
	}
}

// The exception above the minimum is for a machine the autoscaler added. The refused replacement of a resize ends the
// run, although the machine it was to replace still makes the minimum.
func TestRunFailsOnARefusedReplacementInAScaledGroup(t *testing.T) {
	const md = "pc-platform-kamaji-pve2"
	p := scaledPlatform(t, 1)
	p.asks(md, "new")
	p.madeFrom(md+"-x", md, "old", "Running")
	p.madeFrom(md+"-2", md, "new", "Provisioning")
	p.refuse(md + "-2")
	if end, s := p.once(), p.stage(stageCluster); end != "fail:"+CodeMachineFailed || !strings.Contains(s.Message, "cannot reserve") {
		t.Fatalf("a replacement: %s: %+v", end, s)
	}
	p = scaledPlatform(t, 1)
	p.asks(md, "new")
	p.madeFrom(md+"-x", md, "new", "Running")
	p.madeFrom(md+"-2", md, "new", "Provisioning")
	p.refuse(md + "-2")
	if end, s := p.once(), p.stage(stageCluster); end != "defer:waiting_cluster" || !strings.Contains(s.Message, "the autoscaler removes it") {
		t.Fatalf("a scale-up: %s: %+v", end, s)
	}
	// The first machine on a node that joined the group is none the autoscaler removes, however many run elsewhere.
	p = scaledPlatform(t, 2)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.group(groupKamaji).Autoscale, in.group(groupKamaji).Nodes = scale(2, 4), []string{"pve2", "pve3"}
	})
	p.size(p.seed, ClusterName, groupKamaji, "pve3", 1, 0)
	p.madeFrom("pc-platform-kamaji-pve3-1", "pc-platform-kamaji-pve3", "new", "Provisioning")
	p.refuse("pc-platform-kamaji-pve3-1")
	if end, s := p.once(), p.stage(stageCluster); end != "fail:"+CodeMachineFailed || !strings.Contains(s.Message, "cannot reserve") {
		t.Fatalf("the first machine of a node: %s: %+v", end, s)
	}
}

// The maximum below what a node runs is refused in stage 1 with the installation as it was, and again before the
// Application is written, when the autoscaler added the machine in between.
func TestRunRefusesAMaximumBelowWhatRuns(t *testing.T) {
	p := scaledPlatform(t, 3)
	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		in.group(groupKamaji).Autoscale = scale(1, 2)
		run.FromPhase = PhaseReady
		run.Stages[0] = Stage{ID: StageValidate, State: StagePending}
	})
	if end, s := p.once(), p.stage(StageValidate); end != "fail:"+CodePreflightFailed || !strings.Contains(s.Message, "Node pve2 runs 3 machines of group kamaji and its share of the new maximum is 2.") {
		t.Fatalf("stage 1: %s %+v", end, s)
	}
	if _, in, _ := p.state.snapshot(); in.Status.Phase != PhaseReady {
		t.Fatalf("a run that wrote nothing left the phase %s", in.Status.Phase)
	}
	// Another node gives the nodes other shares of the same maximum.
	p = scaledPlatform(t, 3)
	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		in.group(groupKamaji).Autoscale, in.group(groupKamaji).Nodes = scale(2, 3), []string{"pve2", "pve3"}
		in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{groupKamaji: {Min: 2, Max: 3, Ready: true, Nodes: "pve2"}}
		run.FromPhase = PhaseReady
		run.Stages[0] = Stage{ID: StageValidate, State: StagePending}
	})
	if end, s := p.once(), p.stage(StageValidate); end != "fail:"+CodePreflightFailed || !strings.Contains(s.Message, "Node pve2 runs 3 machines of group kamaji and its share of the new maximum is 2.") {
		t.Fatalf("stage 1 with another node: %s %+v", end, s)
	}
	if _, in, _ := p.state.snapshot(); in.Status.Phase != PhaseReady {
		t.Fatalf("a run that wrote nothing left the phase %s", in.Status.Phase)
	}
	p = scaledPlatform(t, 3)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(groupKamaji).Autoscale = scale(1, 2) })
	if end := p.once(); end != "fail:"+CodePreflightFailed || p.seed.obj(appsPath+ClusterName) != nil {
		t.Fatalf("stage cluster: %s %+v", end, p.stage(stageCluster))
	}
}

// An apply asks the platform cluster nothing in stage 1 unless the bounds or the nodes of a group change: one that repairs
// it must get on while its API is away, also while the kamaji group waits for its control planes, and while a group is
// switched off. So must a Retry in the middle of a roll.
func TestStageOneReadsTheSiteOnlyForNewBounds(t *testing.T) {
	for _, c := range []struct {
		what  string
		set   *Autoscale
		built AutoscaleStatus
		roll  *RollStatus
		reads bool
	}{
		{"as built", scale(1, 3), AutoscaleStatus{Min: 1, Max: 3, Ready: true, Nodes: "pve2"}, nil, false},
		{"as built and not ready", scale(1, 3), AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve2"}, nil, false},
		{"switched off", &Autoscale{}, AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve2"}, nil, false},
		{"another maximum", scale(1, 4), AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve2"}, nil, true},
		{"another node", scale(1, 3), AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve3"}, nil, true},
		{"another maximum in the middle of a roll", scale(1, 4), AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve2"}, &RollStatus{Step: 2}, false},
	} {
		p := scaledPlatform(t, 1)
		p.mutate(func(run *Run, in *Installation, _ *Secrets) {
			in.group(groupKamaji).Autoscale = c.set
			in.Status.Clusters[0].Autoscaler, in.Status.Clusters[0].Autoscale, in.Status.Clusters[0].Roll = true, map[string]AutoscaleStatus{groupKamaji: c.built}, c.roll
			run.Stages[0] = Stage{ID: StageValidate, State: StagePending}
		})
		p.wl.deny = slices.Repeat([]denial{{status: 503, message: "down"}}, 200)
		p.once()
		if s := p.stage(StageValidate); (s.State != StageDone) != c.reads || (c.reads && !strings.Contains(s.Message, "could not be read")) {
			t.Errorf("%s: %+v", c.what, s)
		}
		_, in, sec := p.state.snapshot()
		plan, err := PlanFor(in, "")
		if err != nil {
			t.Fatal(err)
		}
		plan.NeedAutoscale(in, func() AutoscaleRead {
			seed, wl := RollClients(t.Context(), in, sec)
			return ReadAutoscale(t.Context(), in, seed, wl)
		})
		if (len(plan.Blocking) != 0) != c.reads {
			t.Errorf("%s: the plan blocks with %q", c.what, plan.Blocking)
		}
	}
}

// hosted puts tenant cluster id on the platform cluster: its Application on chart and the Deployment of its control
// plane, without requests.
func (p *platform) hosted(id, chart string) {
	app := meta(id, map[string]any{"app.kubernetes.io/managed-by": "proxcloud"})
	app["spec"] = map[string]any{"destination": map[string]any{"namespace": "pc-p1"}, "source": map[string]any{"chart": "proxmox-kamaji-cluster", "targetRevision": chart,
		"helm": map[string]any{"valuesObject": map[string]any{"kamajiControlPlane": map[string]any{"replicas": 1}, "kept": "by the patch"}}}}
	app["status"] = map[string]any{"health": map[string]any{"status": "Healthy"}}
	p.wl.put(appsPath+id, app)
	p.rolled(id, false, 1)
}

// rolled is the control plane's Deployment as Kamaji and the kubelet have it.
func (p *platform) rolled(id string, requests bool, available int) {
	c := map[string]any{"name": "kube-apiserver"}
	if requests {
		c["resources"] = map[string]any{"requests": map[string]any{"memory": "448Mi"}}
	}
	ns, name := "pc-p1", kamaji.ControlPlaneName(id)
	p.wl.put(tenantDeployments+ns+"."+name, map[string]any{"metadata": map[string]any{"namespace": ns, "name": name, "generation": 1},
		"spec":   map[string]any{"replicas": 1, "template": map[string]any{"spec": map[string]any{"containers": []any{c}}}},
		"status": map[string]any{"observedGeneration": 1, "replicas": 1, "updatedReplicas": 1, "availableReplicas": available}})
}

func (p *platform) requests(id string) bool {
	return dig(p.wl.obj(appsPath+id), "spec", "source", "helm", "valuesObject", "kamajiControlPlane", "resources") != nil
}

// The hosted control planes get their requests in stage 11, one after the other, a dropped patch is written again,
// and only then is the group let go: not by an ordinary apply in between.
func TestRunGivesTheControlPlanesRequests(t *testing.T) {
	ids := []string{"pc-c-1", "pc-c-2", "pc-c-3", "pc-c-4", "pc-c-5"}
	p := scaledPlatform(t, 1)
	for _, id := range ids {
		p.hosted(id, "0.2.0")
	}
	having := func() (n int) {
		for _, id := range ids {
			if p.requests(id) {
				n++
			}
		}
		return n
	}
	p.reach(stageDone)
	for range 3 {
		if end, s := p.once(), p.stage(stageDone); end != "defer:waiting_done" || having() != 1 || len(s.Items) != 5 || item(s, "control-plane/pc-c-2").State != "waiting" {
			t.Fatalf("one at a time: %s, %d patched, %+v", end, having(), s)
		}
	}
	if app := p.wl.obj(appsPath + "pc-c-1"); dig(app, "spec", "source", "helm", "valuesObject", "kept") != "by the patch" ||
		!sameJSON(dig(app, "spec", "source", "helm", "valuesObject", "kamajiControlPlane"), map[string]any{"replicas": 1, "resources": kamaji.ControlPlaneRequests()}) {
		t.Fatalf("the patch: %v", app["spec"])
	}
	// One is through: the next follows, and holds its place until it is available.
	p.rolled("pc-c-1", true, 1)
	if p.once(); having() != 2 || !p.requests("pc-c-2") {
		t.Fatalf("%d patched after one is through", having())
	}
	p.rolled("pc-c-2", true, 0)
	if p.once(); having() != 2 {
		t.Fatalf("%d patched while the second is not available", having())
	}
	p.rolled("pc-c-2", true, 1)
	// A write of the portal took one back.
	dig(p.wl.obj(appsPath+"pc-c-2"), "spec", "source", "helm", "valuesObject", "kamajiControlPlane").(map[string]any)["resources"] = nil
	if p.once(); !p.requests("pc-c-2") {
		t.Fatal("a dropped patch is not written again")
	}
	held := func(what string) {
		t.Helper()
		if _, in, _ := p.state.snapshot(); in.Status.Clusters[0].Autoscale[groupKamaji].Ready || p.autoscaler("extraArgs", "scale-down-enabled") != "false" {
			t.Fatalf("%s: %+v, %v", what, in.Status.Clusters[0], p.autoscaler())
		}
	}
	held("while they are replaced")
	// The operator cancels, and applies again: the group is still held, in the render and in the record.
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.CancelRequested = true })
	p.once()
	p.start(t, "", "")
	if end := p.reach(stageDone); end != "defer:waiting_done" {
		t.Fatalf("the next apply: %s", end)
	}
	held("after an ordinary apply in between")
	for _, id := range ids {
		p.rolled(id, true, 1)
	}
	if end := p.until(10); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(stageDone))
	}
	_, in, _ := p.state.snapshot()
	if !in.Status.Clusters[0].Autoscale[groupKamaji].Ready || p.autoscaler("extraArgs", "scale-down-enabled") != nil {
		t.Fatalf("all are through: %+v, %v", in.Status.Clusters[0], p.autoscaler())
	}
	// The next apply renders it so from the start.
	p.start(t, "", "")
	if end := p.until(5); end != "complete" || p.autoscaler("extraArgs", "scale-down-enabled") != nil {
		t.Fatalf("an apply after: %s, %v", end, p.autoscaler())
	}
}

// One control plane that never comes up with its requests, and one cluster on an older chart, do not fail the run: it
// ends after half an hour without a change, the group stays held, and the stage says for whom.
func TestRunDoesNotFailForAControlPlaneThatStays(t *testing.T) {
	p := scaledPlatform(t, 1)
	p.hosted("pc-c-1", "0.2.0")
	p.hosted("pc-c-old", "0.1.21")
	p.reach(stageDone)
	if end := p.once(); end != "defer:waiting_done" || p.requests("pc-c-old") {
		t.Fatalf("end %s: %+v", end, p.stage(stageDone))
	}
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
		s := &run.Stages[len(run.Stages)-1]
		past := time.Now().Add(-requestsStall - time.Minute)
		s.LastProgressAt = &past
	})
	end, s := p.once(), p.stage(stageDone)
	if _, in, _ := p.state.snapshot(); end != "complete" || in.Status.Clusters[0].Autoscale[groupKamaji].Ready || p.autoscaler("extraArgs", "scale-down-enabled") != "false" ||
		!strings.Contains(s.Message, "1 tenant API servers did not come up with a memory request in 30 minutes: pc-c-1.") || !strings.Contains(s.Message, "older than 0.2.0: pc-c-old.") {
		t.Fatalf("end %s: %+v", end, s)
	}
	// Only the old one left: nothing to wait for.
	p.rolled("pc-c-1", true, 1)
	p.start(t, "", "")
	if end := p.until(3); end != "complete" || !strings.Contains(p.stage(stageDone).Message, "pc-c-old") {
		t.Fatalf("only an old chart is left: %s %+v", end, p.stage(stageDone))
	}
}

// A control plane that does not come up keeps its requests from nobody else: after half an hour the run goes on with the
// next one, and at its end names the one that is stuck.
func TestRunGoesPastAControlPlaneThatStays(t *testing.T) {
	p := scaledPlatform(t, 1)
	for _, id := range []string{"pc-c-1", "pc-c-2", "pc-c-3"} {
		p.hosted(id, "0.2.0")
	}
	p.reach(stageDone)
	p.once()
	stall := func() {
		p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
			past := time.Now().Add(-requestsStall - time.Minute)
			run.Stages[len(run.Stages)-1].LastProgressAt = &past
		})
	}
	stall()
	if end, s := p.once(), p.stage(stageDone); end != "defer:waiting_done" || !p.requests("pc-c-2") || p.requests("pc-c-3") ||
		item(s, "control-plane/pc-c-1").State != "stuck" || item(s, "control-plane/pc-c-2").State != "rolling" {
		t.Fatalf("after pc-c-1 stood for half an hour: %s %+v", end, s)
	}
	if p.once(); p.requests("pc-c-3") {
		t.Fatal("two that move at a time")
	}
	p.rolled("pc-c-2", true, 1)
	if p.once(); !p.requests("pc-c-3") {
		t.Fatal("the third is not reached")
	}
	p.rolled("pc-c-3", true, 1)
	end, s := p.once(), p.stage(stageDone)
	if _, in, _ := p.state.snapshot(); end != "complete" || in.Status.Clusters[0].Autoscale[groupKamaji].Ready || !strings.Contains(s.Message, "in 30 minutes: pc-c-1. The old ones serve") || !strings.HasSuffix(s.Message, " The next apply tries them again.") {
		t.Fatalf("end %s: %+v", end, s)
	}
}

// The separate sandbox cluster: its pinned chart moves to the BOM's when a group of it autoscales, the stage takes the
// live size, the record holds the ceiling, and the provider learns how far the group may grow.
func TestRunScalesTheSandboxCluster(t *testing.T) {
	sb := separateSandbox()
	sb.System.Nodes, sb.Autoscale = []string{"pve1"}, scale(1, 4)
	p := sandboxPlatform(t, RunApply, sb)
	now := time.Now().UTC()
	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		routed(in)
		ref := run.BOM
		in.Status.BOM, in.Status.Clusters = &ref, []ClusterStatus{{Name: ClusterName}}
		in.Status.Sandbox = &SandboxStatus{Placement: SandboxSeparate, NodeRange: sb.NodeRange, ProxyAddress: sb.ProxyAddress, Count: 1, Nodes: []string{"pve1"}, SystemCount: 1, SystemNodes: []string{"pve1"},
			ChartVersion: "0.1.21", BuiltAt: &now}
	})
	machine := func(name string, there bool) {
		path := "/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/machines/" + name
		if !there {
			p.wl.drop(path)
			return
		}
		m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": SandboxClusterName})
		m["status"] = map[string]any{"phase": "Running"}
		p.wl.put(path, m)
	}
	for _, n := range []string{"system", "a", "b"} {
		machine(n, true)
	}
	p.size(p.wl, SandboxClusterName, SandboxSystemGroup, "pve1", 1, 1)
	p.size(p.wl, SandboxClusterName, SandboxGroup, "pve1", 3, 2) // a third is on its way
	p.upTo(stageSeedPlatform)
	if end, s := p.until(4), p.stage(stageWorkloadPlatform); end != "defer:waiting_workload_platform" || !strings.Contains(s.Message, "3 of 4 machines are Running (3 exist). Not settled: sandbox (2 of 3 machines ready)") {
		t.Fatalf("on its way: %s %+v", end, s)
	}
	// A machine more than the maximum has room for: the Application is not written, or Cluster API would cut one at once.
	p.size(p.wl, SandboxClusterName, SandboxGroup, "pve1", 5, 5)
	if end := p.once(); end != "fail:"+CodePreflightFailed || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "Node pve1 runs 5 machines of group sandbox") {
		t.Fatalf("above the maximum: %s %+v", end, p.stage(stageWorkloadPlatform))
	}
	p.again(stageWorkloadPlatform)
	machine("c", true)
	p.size(p.wl, SandboxClusterName, SandboxGroup, "pve1", 3, 3)
	p.size(p.wl, SandboxClusterName, SandboxSystemGroup, "pve1", 1, 0) // of a fixed size: its node need not be Ready here
	if end := p.until(10); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	_, in, _ := p.state.snapshot()
	st, app := in.Status.Sandbox, p.seed.obj(appsPath+SandboxClusterName)
	if want := in2bom(t).TenantCharts.Kubernetes.Version; st.ChartVersion != want || str(app, "spec", "source", "targetRevision") != want {
		t.Errorf("the pinned chart: %s, rendered %s, want %s", st.ChartVersion, str(app, "spec", "source", "targetRevision"), want)
	}
	if st.Count != 4 || !st.Autoscaler || !maps.Equal(st.Autoscale, map[string]AutoscaleStatus{SandboxGroup: {Min: 1, Max: 4, Nodes: "pve1", MemoryMiB: 4096, Cores: 2}}) || in.Status.Clusters[0].Autoscaler {
		t.Errorf("the record: %+v, the platform cluster %+v", st, in.Status.Clusters[0])
	}
	if dig(app, "spec", "source", "helm", "valuesObject", "autoscaler", "extraArgs", "startup-taint") != UnsecuredTaintKey {
		t.Errorf("the sandbox cluster's autoscaler: %v", dig(app, "spec", "source", "helm", "valuesObject", "autoscaler"))
	}
	last := slices.DeleteFunc(slices.Clone(p.sites), func(s *SandboxSite) bool { return s.ReservedMemory != nil })
	if n := last[len(last)-1].Config["maxMachines"]; n != 4 {
		t.Errorf("config.sandbox.maxMachines %v", n)
	}
}

// A node taken out of a group of the separate sandbox cluster: its MachineDeployment is deleted once ArgoCD has the new
// settings, and nothing is recorded, and no memory given back, before its machines are gone.
func TestRunRetiresADroppedNodeOfTheSandboxCluster(t *testing.T) {
	sb := separateSandbox()
	sb.System.Nodes, sb.Autoscale = []string{"pve1"}, scale(1, 4)
	p := sandboxPlatform(t, RunApply, sb)
	now := time.Now().UTC()
	had := map[string]AutoscaleStatus{SandboxGroup: {Min: 2, Max: 4, Nodes: "pve1,pve2", MemoryMiB: 4096}}
	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		routed(in)
		ref := run.BOM
		in.Status.BOM, in.Status.Clusters = &ref, []ClusterStatus{{Name: ClusterName}}
		in.Status.Sandbox = &SandboxStatus{Placement: SandboxSeparate, NodeRange: sb.NodeRange, ProxyAddress: sb.ProxyAddress, Count: 4, Nodes: []string{"pve1", "pve2"}, SystemCount: 1, SystemNodes: []string{"pve1"},
			ChartVersion: "0.2.0", BuiltAt: &now, Autoscaler: true, Autoscale: had}
	})
	const ns = "/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/"
	for _, name := range []string{"system", "a", "b"} {
		m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": SandboxClusterName})
		m["status"] = map[string]any{"phase": "Running"}
		p.wl.put(ns+"machines/"+name, m)
	}
	p.size(p.wl, SandboxClusterName, SandboxSystemGroup, "pve1", 1, 1)
	p.size(p.wl, SandboxClusterName, SandboxGroup, "pve1", 1, 1)
	p.size(p.wl, SandboxClusterName, SandboxGroup, "pve2", 1, 1)
	p.upTo(stageSeedPlatform)
	for range 4 {
		p.once()
	}
	_, in, _ := p.state.snapshot()
	if s := p.stage(stageWorkloadPlatform); p.wl.obj(ns+"machinedeployments/pc-sandbox-sandbox-pve2") != nil || !strings.Contains(s.Message, "3 of 2 machines are Running (3 exist)") ||
		!maps.Equal(in.Status.Sandbox.Autoscale, had) || len(p.held()) != 1 || p.held()[0]["pve2"] == 0 {
		t.Fatalf("while pve2 drains: %+v, recorded %+v, %+v", s, in.Status.Sandbox.Autoscale, p.held())
	}
	p.wl.drop(ns + "machines/b")
	p.pve.templates = append(p.pve.templates, pve.ClusterResource{Type: "qemu", VMID: 1001, Node: "pve1", Name: "pc-sandbox-sandbox-pve1-x", Status: "running", MaxMem: 4 << 30, Tags: "pc-platform-" + in.ID})
	if end := p.until(10); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	if _, in, _ := p.state.snapshot(); in.Status.Sandbox.Autoscale[SandboxGroup].Nodes != "pve1" {
		t.Fatalf("the record: %+v", in.Status.Sandbox.Autoscale)
	}
	if last := p.held()[len(p.held())-1]; last["pve2"] != 0 || last["pve1"] != 3*4096 {
		t.Fatalf("held at the end: %v", last)
	}
}

// The databases the plan names as not protected: on a chart that does not annotate their pods, and of an engine whose pods
// have a controller the autoscaler knows. A PostgreSQL keeps its machine whatever its chart.
func TestReadAutoscaleNamesTheUnprotectedDatabases(t *testing.T) {
	p := scaledPlatform(t, 1)
	for id, c := range map[string][2]string{"pc-d-pg": {"postgresql", "0.5.2"}, "pc-d-ferret": {"ferretdb", "0.5.2"}, "pc-d-kafka": {"kafka", "0.5.2"},
		"pc-d-maria": {"mariadb", "0.5.2"}, "pc-d-new": {"mariadb", databaseChartKeepsMachine}} {
		app := meta(id, map[string]any{"app.kubernetes.io/managed-by": "proxcloud"})
		app["spec"] = map[string]any{"source": map[string]any{"chart": "database-cluster", "targetRevision": c[1], "helm": map[string]any{"valuesObject": map[string]any{"engine": c[0]}}}}
		p.wl.put(appsPath+id, app)
	}
	_, in, sec := p.state.snapshot()
	seed, wl := RollClients(t.Context(), in, sec)
	if r := ReadAutoscale(t.Context(), in, seed, wl); r.err != "" || !slices.Equal(r.oldDatabases, []string{"pc-d-maria"}) {
		t.Fatalf("%q, %v", r.err, r.oldDatabases)
	}
}

// scaledRoll is rolling with a target whose cluster chart has the autoscaler, on a platform whose kamaji group
// autoscales: its autoscaler runs.
func scaledRoll(t *testing.T) *platform {
	t.Helper()
	p, _ := rolling(t)
	cur, _ := Current()
	comp(t, cur.BOM, ClusterSeed, ClusterName).Chart.Version = kamaji.AutoscaleChartVersion
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.group(groupKamaji).Autoscale = scale(1, 3)
		in.Status.Clusters[0].Autoscaler = true
		in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{groupKamaji: {Min: 1, Max: 3, Ready: true, Nodes: "pve2"}}
	})
	app := p.seed.obj(appsPath + ClusterName)
	dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)["autoscaler"] = map[string]any{"enabled": true, "paused": false}
	p.pod(true)
	return p
}

// pod is the autoscaler's Deployment and pod on the seed, as ArgoCD and the kubelet have them.
func (p *platform) pod(runs bool) {
	n := 0
	if p.seed.drop(autoscalerPod); runs {
		n = 1
		p.seed.put(autoscalerPod, meta("pc-platform-autoscaler-5c9f-x", nil))
	}
	p.seed.put(autoscalerPath, map[string]any{"metadata": map[string]any{"name": autoscalerDeploy}, "spec": map[string]any{"replicas": n}})
}

// Each row of the pause table, before the first step and before a later one.
func TestRollPausesTheAutoscaler(t *testing.T) {
	const kamajiMD = capiNS + "machinedeployments/pc-platform-kamaji-pve2"
	p := scaledRoll(t)
	look := func(what, message string, paused any, step int) {
		t.Helper()
		end, s := p.once(), p.stage(stageCluster)
		if end != "defer:waiting_cluster" || s.Code != CodeRolloutStalled || !strings.Contains(s.Message, message) || p.autoscaler("paused") != paused || p.rollStep() != step {
			t.Fatalf("%s: %s, step %d, paused %v: %+v", what, end, p.rollStep(), p.autoscaler("paused"), s)
		}
	}
	ready := func(n int) { p.size(p.seed, ClusterName, groupKamaji, "pve2", 1, n) }

	ready(0)
	look("a group on its way", "waits for pc-platform-kamaji-pve2 to settle first", false, 1)
	if d := time.Until(*p.stage(stageCluster).Deadline); d < 59*time.Minute || d > pauseStall {
		t.Errorf("the pause has %v, want an hour", d)
	}
	ready(1)
	p.wl.obj(kamajiNode)["spec"] = map[string]any{"taints": []any{map[string]any{"key": removalTaint}}}
	look("a node being emptied", "the autoscaler is removing node pc-platform-kamaji-pve2", false, 1)
	delete(p.wl.obj(kamajiNode), "spec")
	deadline := *p.stage(stageCluster).Deadline
	look("all settled", "is being paused", true, 1)
	if len(p.seed.patched) != 1 || !strings.Contains(p.seed.patched[0], `{"autoscaler":{"paused":true}}`) || strings.Contains(p.rendered(), "1.35.11") {
		t.Fatalf("the patch: %v, rendered %s", p.seed.patched, p.rendered())
	}
	look("its pod is still there", "waiting for the autoscaler of the platform cluster to stop", true, 1)
	p.seed.drop(autoscalerPod) // evicted, and its Deployment is not at 0 yet: it comes back
	look("between two pods", "waiting for the autoscaler of the platform cluster to stop", true, 1)
	if !p.stage(stageCluster).Deadline.Equal(deadline) {
		t.Error("the hour starts again at every look")
	}
	// A clone failed as it stopped, and no unit is half way: it runs again.
	p.pod(false)
	ready(0)
	look("a group on its way after it stopped", "so it runs again", false, 1)
	p.pod(true)
	ready(1)
	look("all settled again", "is being paused", true, 1)
	p.pod(false)
	// Now the step: rendered with the autoscaler paused, and the stall timer of the roll.
	look("stopped", "Step 1 of 4, controlPlane", true, 1)
	if !strings.HasPrefix(p.rendered(), "cp 1.35.11") || p.autoscaler("paused") != true || time.Until(*p.stage(stageCluster).Deadline) > rollStall {
		t.Fatalf("step 1: rendered %s, deadline %v", p.rendered(), p.stage(stageCluster).Deadline)
	}
	// A unit half way: its group is not settled, and that is the replacement.
	p.machine("pc-platform-cp", "1.35.11")
	p.machine("pc-platform-system-pve1", "1.35.11")
	look("two units", "Step 3 of 4, kamaji@pve2", true, 3)
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 2, 1)
	look("a unit half way", "Step 3 of 4, kamaji@pve2", true, 3)
	ready(1)
	p.machine("pc-platform-kamaji-pve2", "1.35.11")
	p.machine("pc-platform-dbaas-pve3", "1.35.11")
	n := len(p.seed.patched)
	if end := p.until(10); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(stageCluster))
	}
	// The end of the roll started it again, once.
	if p.autoscaler("paused") != false || len(p.seed.patched) != n+1 {
		t.Fatalf("after the roll: %v, patches %v", p.autoscaler(), p.seed.patched)
	}
	if _, in, _ := p.state.snapshot(); in.Status.TenantsBaselineAt != nil {
		t.Errorf("the finished upgrade keeps the time of its note")
	}
	if p.seed.obj(kamajiMD) == nil {
		t.Fatal("the group is gone")
	}
}

// A roll that ends for a tenant, or for a node without room, starts the autoscaler again: nothing is half way, and the
// tenant may wait for a machine. Retry pauses it again. Any other end leaves it stopped.
func TestRollStartsTheAutoscalerAgainWhenItFailsBetweenUnits(t *testing.T) {
	paused := func(p *platform) *platform {
		p.once()
		p.pod(false)
		if end := p.once(); end != "defer:waiting_cluster" || p.autoscaler("paused") != true {
			t.Fatalf("not paused: %s %v", end, p.autoscaler())
		}
		return p
	}
	overdue := func(p *platform) string {
		p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
			past := time.Now().Add(-time.Second)
			run.Stages[slices.IndexFunc(run.Stages, func(s Stage) bool { return s.ID == stageCluster })].Deadline = &past
		})
		return p.once()
	}
	p := scaledRoll(t)
	tn := newTenants(p)
	paused(p)
	tn.controlPlane(0)
	p.machine("pc-platform-cp", "1.35.11")
	if p.once(); p.stage(stageCluster).Code != CodeTenantsUnhealthy {
		t.Fatalf("a tenant is away: %+v", p.stage(stageCluster))
	}
	if end := overdue(p); end != "fail:"+CodeTenantsUnhealthy || p.autoscaler("paused") != false {
		t.Fatalf("%s, paused %v", end, p.autoscaler("paused"))
	}
	tn.controlPlane(1)
	p.pod(true)
	p.begin(t, "", "")
	if end := p.once(); end != "defer:waiting_cluster" || p.autoscaler("paused") != true || p.rollStep() != 1 {
		t.Fatalf("Retry: %s, step %d, %v", end, p.rollStep(), p.autoscaler())
	}
	p.pod(false)
	if end := p.once(); end != "defer:waiting_cluster" || p.rollStep() != 2 {
		t.Fatalf("Retry goes on: %s, step %d: %+v", end, p.rollStep(), p.stage(stageCluster))
	}

	p = scaledRoll(t)
	p.once()
	p.pod(false)
	p.pve.maxMem = 2 << 30
	if end := p.once(); end != "fail:"+CodeCapacityShort || p.autoscaler("paused") != false {
		t.Fatalf("no room: %s, paused %v", end, p.autoscaler("paused"))
	}

	// A machine added since stage 1: the step's lower maximum would cut one at once, whatever runs there.
	p = scaledRoll(t)
	p.once()
	p.pod(false)
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 4, 4)
	if end := p.once(); end != "fail:"+CodePreflightFailed || p.autoscaler("paused") != false || strings.Contains(p.rendered(), "1.35.11") {
		t.Fatalf("a maximum below what runs: %s, paused %v, rendered %s", end, p.autoscaler("paused"), p.rendered())
	}

	const stays = "The autoscaler of the platform cluster stays paused until Retry or Resume."
	said := func(p *platform) bool { run, _, _ := p.state.snapshot(); return strings.HasSuffix(run.Message, stays) }
	if said(p) {
		t.Error("a run that started the autoscaler again says that it stays paused")
	}
	p = paused(scaledRoll(t))
	if end := overdue(p); end != "fail:"+CodeRolloutStalled || p.autoscaler("paused") != true || !said(p) {
		t.Fatalf("a unit that stalls: %s, paused %v: %+v", end, p.autoscaler("paused"), p.stage(stageCluster))
	}
	// Before the pause nothing is paused, and nothing is said of it.
	p = scaledRoll(t)
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 1, 0)
	p.once()
	if end := overdue(p); end != "fail:"+CodeRolloutStalled || said(p) {
		t.Fatalf("a group that never settled: %s: %+v", end, p.stage(stageCluster))
	}
	// Cancelled in the middle: it stays paused, and the run says so.
	p = paused(scaledRoll(t))
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.CancelRequested = true })
	if p.once(); p.autoscaler("paused") != true || !said(p) {
		t.Fatalf("cancelled: paused %v", p.autoscaler("paused"))
	}
}

// A node that left a group together with an upgrade that replaces the machines: the roll has no step for the machines
// there, which would stay on the old version while the platform is recorded on the new one. The plan and stage 1 refuse
// it, and so does a Retry after the settings changed in the middle, before anything of its step is applied.
func TestRollRefusesANodeThatLeftItsGroup(t *testing.T) {
	built := func(p *platform) {
		p.size(p.seed, ClusterName, groupKamaji, "pve3", 1, 1)
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
			in.group(groupKamaji).Autoscale = scale(1, 4)
			in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{groupKamaji: {Min: 2, Max: 4, Ready: true, Nodes: "pve2,pve3"}}
		})
	}
	const want = "The settings no longer name node group kamaji on node pve3, and its machines are still there"
	p := scaledRoll(t)
	built(p)
	run, in, sec := p.state.snapshot()
	bom, _ := Lookup(run.BOM.SHA256)
	var s RollSite
	s.Seed, s.Workload = RollClients(t.Context(), in, sec)
	if r := ReadRoll(t.Context(), in, bom.BOM, s); !slices.ContainsFunc(r.Blocking, func(b string) bool { return strings.HasPrefix(b, CodePlatformUnhealthy+": "+want) }) {
		t.Fatalf("the plan: %q", r.Blocking)
	}
	before := p.rendered()
	if end := p.once(); end != "fail:"+CodePlatformUnhealthy || !strings.Contains(p.stage(stageCluster).Message, want) || p.rendered() != before || p.rollStep() != 0 || p.autoscaler("paused") != false {
		t.Fatalf("the first step: %s, step %d, rendered %s: %+v", end, p.rollStep(), p.rendered(), p.stage(stageCluster))
	}

	p = scaledRoll(t)
	p.once()
	p.pod(false)
	p.once()
	if p.unit(1); p.rollStep() != 2 {
		t.Fatalf("step %d", p.rollStep())
	}
	built(p)
	before = p.rendered()
	if end := p.once(); end != "fail:"+CodePlatformUnhealthy || p.rendered() != before || p.rollStep() != 2 || p.seed.obj(capiNS+"machinedeployments/pc-platform-kamaji-pve3") == nil {
		t.Fatalf("in the middle: %s, step %d: %+v", end, p.rollStep(), p.stage(stageCluster))
	}
	// The node is put back: Retry goes on.
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(groupKamaji).Nodes = []string{"pve2", "pve3"} })
	p.begin(t, "", "")
	if end := p.once(); end != "defer:waiting_cluster" || p.stage(stageCluster).Code == CodePlatformUnhealthy {
		t.Fatalf("put back: %s: %+v", end, p.stage(stageCluster))
	}
}

// narrowing is scaledPlatform with a built kamaji group and its autoscaler, and settings that give it another maximum or
// other nodes.
func narrowing(t *testing.T, runs int, set func(g *NodeGroup), had AutoscaleStatus) *platform {
	t.Helper()
	p := scaledPlatform(t, runs)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		set(in.group(groupKamaji))
		had.Ready = true
		in.Status.Clusters[0].Autoscaler, in.Status.Clusters[0].Autoscale = true, map[string]AutoscaleStatus{groupKamaji: had}
	})
	app := meta(ClusterName, nil)
	app["spec"] = map[string]any{"source": map[string]any{"helm": map[string]any{"valuesObject": map[string]any{"autoscaler": map[string]any{"enabled": true, "paused": false}}}}}
	p.seed.put(appsPath+ClusterName, app)
	p.limit("pve2", evenShare(had.Max, strings.Count(had.Nodes, ",")+1, 0))
	p.pod(true)
	return p
}

// An apply without a roll that lowers a maximum stops the autoscaler first: a machine it added between the read and
// ArgoCD's sync would be one Cluster API cuts, or one it could never remove again. It runs again once the maximum is synced.
func TestApplyStopsTheAutoscalerForNewLimits(t *testing.T) {
	lower := func(g *NodeGroup) { g.Autoscale = scale(1, 2) }
	had := AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve2"}
	most := func(p *platform) any {
		groups, _ := dig(p.seed.obj(appsPath+ClusterName), "spec", "source", "helm", "valuesObject", "nodeGroups").([]any)
		for _, g := range groups {
			if dig(g, "name") == groupKamaji {
				return dig(g, "machineCountMax")
			}
		}
		return nil
	}
	wait := func(p *platform, message string, paused, max any) {
		t.Helper()
		if end, s := p.once(), p.stage(stageCluster); end != "defer:waiting_cluster" || !strings.Contains(s.Message, message) || p.autoscaler("paused") != paused || most(p) != max {
			t.Fatalf("%s: %s, paused %v, maximum %v: %+v", message, end, p.autoscaler("paused"), most(p), s)
		}
	}
	p := narrowing(t, 2, lower, had)
	wait(p, "New limits of a group: the autoscaler is being paused for them.", true, nil)
	wait(p, "waiting for the autoscaler of the platform cluster to stop", true, nil)
	p.pod(false)
	// Stopped: the maximum is written with the autoscaler still paused, and only ArgoCD's sync of it ends the pause.
	p.seed.unsynced[ClusterName] = true
	wait(p, "Waiting for ArgoCD to sync pc-platform", true, float64(2))
	wait(p, "Waiting for ArgoCD to sync pc-platform", true, float64(2))
	delete(p.seed.unsynced, ClusterName)
	p.seed.drop(appsPath + ClusterName + "/none") // the next apply brings the status up to date
	if end := p.until(10); end != "complete" || p.autoscaler("paused") != false || most(p) != float64(2) {
		t.Fatalf("end %s, paused %v, maximum %v: %+v", end, p.autoscaler("paused"), most(p), p.stage(stageCluster))
	}
	if _, in, _ := p.state.snapshot(); in.Status.Clusters[0].Autoscale[groupKamaji].Max != 2 {
		t.Fatalf("the record: %+v", in.Status.Clusters[0].Autoscale)
	}

	// A machine it added before it stopped: refused with nothing written, and the autoscaler runs again.
	p = narrowing(t, 2, lower, had)
	p.once()
	p.pod(false)
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 3, 3)
	if end := p.once(); end != "fail:"+CodePreflightFailed || p.autoscaler("paused") != false || most(p) != nil {
		t.Fatalf("a machine more: %s, paused %v, maximum %v", end, p.autoscaler("paused"), most(p))
	}

	// Any other end of the run starts it too: no machine is half way.
	for what, end := range map[string]func(run *Run){
		"the deadline": func(run *Run) {
			past := time.Now().Add(-time.Second)
			run.Stages[slices.IndexFunc(run.Stages, func(s Stage) bool { return s.ID == stageCluster })].Deadline = &past
		},
		"a cancel": func(run *Run) { run.CancelRequested = true },
	} {
		p = narrowing(t, 2, lower, had)
		p.once()
		p.mutate(func(run *Run, _ *Installation, _ *Secrets) { end(run) })
		p.once()
		if run, _, _ := p.state.snapshot(); !Terminal(run.State) || p.autoscaler("paused") != false || strings.Contains(run.Message, "stays paused") {
			t.Fatalf("%s: %s %q, paused %v", what, run.State, run.Message, p.autoscaler("paused"))
		}
	}

	// A larger maximum over the same nodes needs no pause.
	p = narrowing(t, 2, func(g *NodeGroup) { g.Autoscale = scale(1, 5) }, had)
	if end := p.until(10); end != "complete" || len(p.seed.patched) != 0 {
		t.Fatalf("a larger maximum: %s, patches %v", end, p.seed.patched)
	}
}

// A run that failed after ArgoCD had synced its limits recorded none of them: whether the next one narrows them is read
// from the MachineDeployments, in both directions.
func TestNewLimitsAreComparedWithTheLiveOnes(t *testing.T) {
	const pausing = "New limits of a group: the autoscaler is being paused for them."
	run := func(live, recorded int) *platform {
		p := narrowing(t, 2, func(g *NodeGroup) { g.Autoscale = scale(1, 2) }, AutoscaleStatus{Min: 1, Max: recorded, Nodes: "pve2"})
		p.limit("pve2", live)
		return p
	}
	// The record says 2, and the autoscaler builds up to 4: a third machine must meet a run that has written nothing.
	p := run(4, 2)
	if end, s := p.once(), p.stage(stageCluster); end != "defer:waiting_cluster" || s.Message != pausing || p.autoscaler("paused") != true || p.nodeGroups() != nil {
		t.Fatalf("a maximum no run recorded: %s, paused %v, node groups %v: %+v", end, p.autoscaler("paused"), p.nodeGroups(), s)
	}
	p.pod(false)
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 3, 3)
	if end := p.once(); end != "fail:"+CodePreflightFailed || p.autoscaler("paused") != false || p.nodeGroups() != nil {
		t.Fatalf("a machine more: %s, paused %v, node groups %v", end, p.autoscaler("paused"), p.nodeGroups())
	}
	p = run(4, 2)
	p.once()
	p.pod(false)
	if end := p.until(10); end != "complete" || p.autoscaler("paused") != false {
		t.Fatalf("lowered: %s, paused %v: %+v", end, p.autoscaler("paused"), p.stage(stageCluster))
	}
	// The sync is held back: the autoscaler stays paused until the lower maximum is on the cluster.
	p = run(4, 2)
	p.once()
	p.pod(false)
	p.seed.unsynced[ClusterName] = true
	for range 2 {
		if end, s := p.once(), p.stage(stageCluster); end != "defer:waiting_cluster" || p.autoscaler("paused") != true || !strings.Contains(s.Message, "Waiting for ArgoCD to sync pc-platform") {
			t.Fatalf("before the sync: %s, paused %v: %+v", end, p.autoscaler("paused"), s)
		}
	}
	delete(p.seed.unsynced, ClusterName)
	if end := p.until(10); end != "complete" || p.autoscaler("paused") != false {
		t.Fatalf("after the sync: %s, paused %v: %+v", end, p.autoscaler("paused"), p.stage(stageCluster))
	}
	// The record says 3, and 2 is there already.
	p = run(2, 3)
	if end := p.until(10); end != "complete" || p.receipt(stageCluster).PauseStep != 0 {
		t.Fatalf("limits that are there: %s: %+v", end, p.stage(stageCluster))
	}
	if _, in, _ := p.state.snapshot(); in.Status.Clusters[0].Autoscale[groupKamaji].Max != 2 {
		t.Fatalf("the record: %+v", in.Status.Clusters[0].Autoscale)
	}
}

// Setting the old size again after a refused replacement goes with new limits in the same apply: the pause of the
// autoscaler does not wait for the group of the refused machine to settle, which only the sync of these settings brings.
func TestNewLimitsDoNotHoldTheWayBack(t *testing.T) {
	const kamajiMD, dbaasMD = "pc-platform-kamaji-pve2", "pc-platform-dbaas-pve3"
	lower, had := func(g *NodeGroup) { g.Autoscale = scale(1, 2) }, AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve2"}
	move := func(g *NodeGroup) { g.Nodes = []string{"pve3"} }
	for _, c := range []struct {
		what, md string
		set      func(g *NodeGroup)
	}{
		{"a lower maximum, another group refused", dbaasMD, lower},
		{"a lower maximum, the group itself refused", kamajiMD, lower},
		{"another node", kamajiMD, move},
	} {
		t.Run(c.what, func(t *testing.T) {
			p := narrowing(t, 1, c.set, had)
			md := p.seed.obj(capiNS + "machinedeployments/" + c.md)
			md["spec"].(map[string]any)["template"] = map[string]any{"spec": map[string]any{"infrastructureRef": map[string]any{"name": "large"}}}
			md["status"].(map[string]any)["upToDateReplicas"] = 0
			p.madeFrom(c.md+"-x", c.md, "small", "Running")
			p.madeFrom(c.md+"-new", c.md, "large", "Provisioning")
			p.refuse(c.md + "-new")
			if end, s := p.once(), p.stage(stageCluster); end != "defer:waiting_cluster" || p.autoscaler("paused") != true || p.nodeGroups() != nil {
				t.Fatalf("not paused first: %s, paused %v: %+v", end, p.autoscaler("paused"), s)
			}
			p.pod(false)
			p.seed.unsynced[ClusterName] = true
			for range 2 {
				if end, s := p.once(), p.stage(stageCluster); end != "defer:waiting_cluster" || !strings.Contains(s.Message, "Waiting for ArgoCD to sync pc-platform") ||
					p.nodeGroups() == nil || p.autoscaler("paused") != true || p.seed.obj(capiNS+"machinedeployments/"+c.md) == nil {
					t.Fatalf("the settings are not on their way: %s, paused %v: %+v", end, p.autoscaler("paused"), s)
				}
			}
			delete(p.seed.unsynced, ClusterName)
			if _, in, _ := p.state.snapshot(); in.group(groupKamaji).Nodes[0] == "pve3" {
				p.size(p.seed, ClusterName, groupKamaji, "pve3", 1, 1)
				p.madeFrom("pc-platform-kamaji-pve3-x", "pc-platform-kamaji-pve3", "small", "Running")
				p.once() // deletes the MachineDeployment, and its machines drain
				p.unmachine(c.md + "-x")
			} else {
				dig(md, "spec", "template", "spec", "infrastructureRef").(map[string]any)["name"] = "small"
				md["status"].(map[string]any)["upToDateReplicas"] = 1
			}
			p.unmachine(c.md + "-new")
			if end := p.until(10); end != "complete" || p.autoscaler("paused") != false {
				t.Fatalf("the way back: %s, paused %v: %+v", end, p.autoscaler("paused"), p.stage(stageCluster))
			}
		})
	}
}

// New limits narrow a group when one of its MachineDeployments may go above its share: one of a node that left the group
// has none, until its deletion has begun.
func TestNarrows(t *testing.T) {
	g := NodeGroup{Name: groupKamaji, Nodes: []string{"pve2", "pve3"}, Autoscale: scale(2, 5)}
	md := func(node, max, deleted string) map[string]any {
		m := meta("pc-platform-kamaji-"+node, map[string]any{nodeGroupLabel: groupKamaji})
		m["metadata"].(map[string]any)["annotations"] = map[string]any{kamaji.AnnotationMaxSize: max}
		m["metadata"].(map[string]any)["deletionTimestamp"] = deleted
		return m
	}
	for _, c := range []struct {
		what string
		mds  []map[string]any
		want bool
	}{
		{"the shares", []map[string]any{md("pve2", "3", ""), md("pve3", "2", "")}, false},
		{"above one share", []map[string]any{md("pve2", "3", ""), md("pve3", "3", "")}, true},
		{"no autoscaler sizes it", []map[string]any{md("pve2", "", "")}, false},
		{"a node that left", []map[string]any{md("pve2", "3", ""), md("pve1", "1", "")}, true},
		{"a node that left, in deletion", []map[string]any{md("pve2", "3", ""), md("pve1", "1", "2026-12-23T00:00:00Z")}, false},
	} {
		if got := narrows(g, c.mds); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}

// The stage waits for the machines of a node that left an autoscaled group: until they are drained and gone the change is
// not recorded, and the message names what still drains.
func TestApplyWaitsForTheMachinesOfADroppedNode(t *testing.T) {
	p := narrowing(t, 1, func(g *NodeGroup) { g.Autoscale = scale(1, 6) }, AutoscaleStatus{Min: 2, Max: 6, Nodes: "pve2,pve3"})
	p.size(p.seed, ClusterName, groupKamaji, "pve3", 1, 1)
	p.limit("pve3", 3)
	const old = capiNS + "machines/pc-platform-kamaji-pve3-x"
	m := meta("pc-platform-kamaji-pve3-x", map[string]any{"cluster.x-k8s.io/cluster-name": ClusterName, nodeGroupLabel: groupKamaji})
	m["spec"], m["status"] = map[string]any{"infrastructureRef": map[string]any{"name": "pc-platform-kamaji-pve3-x"}}, map[string]any{"phase": "Running"}
	p.seed.put(old, m)
	p.once()
	p.pod(false)
	for range 2 {
		if end, s := p.once(), p.stage(stageCluster); end != "defer:waiting_cluster" || (!strings.Contains(s.Message, "(5 exist)") && !strings.Contains(s.Message, "ArgoCD")) {
			t.Fatalf("while it drains: %s %+v", end, s)
		}
		if _, in, _ := p.state.snapshot(); in.Status.Clusters[0].Autoscale[groupKamaji].Nodes != "pve2,pve3" {
			t.Fatalf("recorded while it drains: %+v", in.Status.Clusters[0].Autoscale)
		}
	}
	if p.seed.obj(capiNS+"machinedeployments/pc-platform-kamaji-pve3") != nil {
		t.Fatal("the MachineDeployment is still there")
	}
	if p.autoscaler("paused") != false {
		t.Fatal("the autoscaler waits for the drain, whose pods may need a machine")
	}
	p.seed.drop(old)
	if end := p.until(10); end != "complete" {
		t.Fatalf("end %s: %+v", end, p.stage(stageCluster))
	}
	if _, in, _ := p.state.snapshot(); in.Status.Clusters[0].Autoscale[groupKamaji].Nodes != "pve2" {
		t.Fatalf("the record: %+v", in.Status.Clusters[0].Autoscale)
	}
}

// held are the writes of config.reservedPlatformMemory, in order.
func (p *platform) held() (out []map[string]int) {
	for _, s := range p.sites {
		if s.ReservedMemory != nil {
			out = append(out, s.ReservedMemory)
		}
	}
	return out
}

// What the groups may add above their minimum is on the Proxmox provider before the Application that lets them, per node
// and for every group; switched off, and by a Remove, it goes. A platform that never had such a group writes nothing.
func TestRunHoldsTheMemoryOfTheMaximum(t *testing.T) {
	held := (*platform).held
	p := scaledPlatform(t, 1)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.group("dbaas").Autoscale, in.group("dbaas").Nodes = scale(2, 5), []string{"pve3", "pve2"}
	})
	_, in, _ := p.state.snapshot()
	kamajiMiB, dbaasMiB := in.group(groupKamaji).MemoryMiB, in.group("dbaas").MemoryMiB
	p.once()
	// kamaji 1 to 3 on pve2; dbaas 2 to 5 is 1 to 3 on pve3 and 1 to 2 on pve2, where its first machine is still to be made:
	// nothing else holds the room of that one.
	if got := held(p); len(got) == 0 || !maps.Equal(got[0], map[string]int{"pve2": 2*kamajiMiB + 2*dbaasMiB, "pve3": 2 * dbaasMiB}) {
		t.Fatalf("held: %v", got)
	}
	p.siteErr = ErrProviderConflict
	p.seed.drop(appsPath + ClusterName)
	p.again(stageCluster)
	if p.once(); p.seed.obj(appsPath+ClusterName) != nil {
		t.Fatal("the maximum is written although its memory is not held")
	}
	p = scaledPlatform(t, 1)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.group(groupKamaji).Autoscale, in.group(groupKamaji).Count = &Autoscale{}, 1
		in.Status.Clusters[0].Autoscaler = true
	})
	p.once()
	if got := held(p); len(got) == 0 || len(got[0]) != 0 {
		t.Fatalf("switched off: %v", got)
	}
	// Lowered from 3 to 2: the autoscaler goes by 3 until the new limits stand, so the room is given back at the end.
	p = narrowing(t, 2, func(g *NodeGroup) { g.Autoscale = scale(1, 2) }, AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve2"})
	p.once()
	if got := held(p); len(got) == 0 || !maps.Equal(got[len(got)-1], map[string]int{"pve2": 2 * kamajiMiB}) {
		t.Fatalf("while the maximum is lowered: %v", got)
	}
	p.pod(false)
	if end := p.until(15); end != "complete" || !maps.Equal(held(p)[len(held(p))-1], map[string]int{"pve2": kamajiMiB}) {
		t.Fatalf("lowered: %s, %v", end, held(p))
	}
	p = newPlatform(t, RunApply)
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" || len(held(p)) != 0 {
		t.Fatalf("a platform without an autoscaler: %s, %v", end, held(p))
	}
	// A run that stopped right after it held the memory left no record; autoscaling was switched off since. The provider says it.
	p = newPlatform(t, RunApply)
	p.upTo(stageSeedPlatform)
	provider := p.r.Provider
	p.r.Provider = func(ctx context.Context, id string) (*externalservice.ExternalService, error) {
		es, err := provider(ctx, id)
		cp := *es
		cp.Config = maps.Clone(es.Config)
		cp.Config["reservedPlatformMemory"] = map[string]any{"pve2": 8192}
		return &cp, err
	}
	if end := p.until(30); end != "complete" || len(held(p)) == 0 || len(held(p)[0]) != 0 {
		t.Fatalf("memory held by a run that left no record: %s, %v", end, held(p))
	}
	p = removal(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.Clusters[0].Autoscaler = true })
	p.only(StageRemoveCluster)
	for _, m := range p.seed.paths(capiNS + "machines/") {
		p.seed.drop(m)
	}
	if end := p.until(8); end != "complete" || len(held(p)) != 1 || len(held(p)[0]) != 0 {
		t.Fatalf("a Remove: %s, %v", end, held(p))
	}
}

// Stage 7 asks for the room again and holds it under the lock every placement takes: a customer who got it since stage 1
// stops the run before the platform cluster is touched, and one who comes later finds it taken.
func TestRunHoldsTheMemoryUnderThePlaceLock(t *testing.T) {
	p := scaledPlatform(t, 1)
	free, locked, asked := false, 0, 0
	short := []string{"Node pve2 is 4 GiB short."}
	p.r.PlaceLock = func(_ context.Context, id string) (func(), bool, error) {
		if _, in, _ := p.state.snapshot(); id != in.ServiceID {
			t.Errorf("the lock of %q", id)
		}
		if !free {
			return nil, false, nil
		}
		locked++
		return func() { locked-- }, true, nil
	}
	p.r.Capacity = func(context.Context, *Installation) ([]string, error) {
		if asked++; locked != 1 {
			t.Error("the room is read without the lock")
		}
		return short, nil
	}
	write := p.r.SandboxSite
	p.r.SandboxSite = func(ctx context.Context, in *Installation, s *SandboxSite) error {
		if s.ReservedMemory != nil && p.stage(stageCluster).State == StageRunning && locked != 1 {
			t.Error("the memory is held without the lock")
		}
		return write(ctx, in, s)
	}
	before := p.seed.obj(appsPath + ClusterName)
	if end := p.once(); end != "defer:waiting_cluster" || asked != 0 {
		t.Fatalf("another placement runs: %s %+v", end, p.stage(stageCluster))
	}
	free = true
	if end, s := p.once(), p.stage(stageCluster); end != "fail:"+CodeCapacityShort || !strings.Contains(s.Message, short[0]) || len(p.sites) != 0 || !sameJSON(p.seed.obj(appsPath+ClusterName), before) {
		t.Fatalf("the room was taken since stage 1: %s %+v, %v", end, s, p.sites)
	}
	short = nil
	p.again(stageCluster)
	if end := p.until(20); end != "complete" || asked != 2 || locked != 0 {
		t.Fatalf("end %s: read %d times, %d locks left, %+v", end, asked, locked, p.stage(stageCluster))
	}
}

// The look for control planes without requests waits for a cluster create that holds the place lock: that create may have
// read the provider before stage 10 turned the requests on, and its Application comes without them.
func TestRunLooksForControlPlanesAfterTheCreatesThatRun(t *testing.T) {
	p := scaledPlatform(t, 1)
	creating := false
	p.r.PlaceLock = func(context.Context, string) (func(), bool, error) { return func() {}, !creating, nil }
	if end := p.once(); p.stage(stageCluster).Receipt == nil || !p.stage(stageCluster).Receipt.MemoryHeld {
		t.Fatalf("%s: %+v", end, p.stage(stageCluster))
	}
	creating = true
	for range 10 {
		p.once()
	}
	if _, in, _ := p.state.snapshot(); p.stage(stageDone).State != StageWaiting || in.Status.Clusters[0].Autoscale[groupKamaji].Ready {
		t.Fatalf("while a create runs: %+v", p.stage(stageDone))
	}
	p.hosted("pc-c-1", "0.2.0") // what that create made
	creating = false
	if p.once(); !p.requests("pc-c-1") {
		t.Fatalf("the cluster is not found: %+v", p.stage(stageDone))
	}
}

// What is held is memory, not machines: machines that get another size keep the larger of the two until the change stands.
func TestReservedMemoryOfAnotherSize(t *testing.T) {
	in := validInstallation(t)
	g := in.group(groupKamaji)
	g.Nodes, g.Autoscale = []string{"pve2"}, scale(1, 3)
	for _, c := range []struct{ now, built, want int }{{8192, 4096, 3*8192 - 4096}, {4096, 8192, 3*8192 - 4096}, {4096, 4096, 2 * 4096}, {4096, 0, 2 * 4096}} {
		g.MemoryMiB = c.now
		in.Status.Clusters = []ClusterStatus{{Name: ClusterName, Autoscale: map[string]AutoscaleStatus{groupKamaji: {Min: 1, Max: 3, Nodes: "pve2", MemoryMiB: c.built}}}}
		if got := in.reservedMemory(map[string]nodeMemory{"pve2": {running: []string{"pc-platform-kamaji-pve2-x"}}})["pve2"]; got != c.want {
			t.Errorf("from %d to %d MiB: %d held, want %d", c.built, c.now, got, c.want)
		}
		if in.asBuilt(*g) != (c.built == 0 || c.built == c.now) {
			t.Errorf("from %d to %d MiB: as built %v", c.built, c.now, in.asBuilt(*g))
		}
	}
}

// The minimum of a group is there and not each node's share of it: 3 and 1 of a minimum of 4 on two nodes. The node with one
// holds the room of its second.
func TestReservedMemoryGoesByTheNode(t *testing.T) {
	in := validInstallation(t)
	g := in.group(groupKamaji)
	g.Nodes, g.Autoscale, g.MemoryMiB = []string{"pve2", "pve3"}, scale(4, 6), 4096
	name := func(node string) string { return "pc-platform-kamaji-" + node + "-x" }
	got := in.reservedMemory(map[string]nodeMemory{"pve2": {running: []string{name("pve2"), name("pve2"), name("pve2")}}, "pve3": {running: []string{name("pve3")}}})
	if !maps.Equal(got, map[string]int{"pve2": 4096, "pve3": 2 * 4096}) {
		t.Errorf("held: %v", got)
	}
}

// Sandboxes switched off: the group keeps what was built until its machines are gone and the record with them. The off may
// be refused after the memory is written, and the group would go on without it.
func TestReservedMemoryOfADroppedGroup(t *testing.T) {
	in := validInstallation(t)
	in.Spec.Sandbox = &SandboxSpec{Placement: SandboxOff}
	built := map[string]AutoscaleStatus{SandboxGroup: {Min: 1, Max: 4, Nodes: "pve2", MemoryMiB: 4096}}
	for placement, machine := range map[string]string{SandboxShared: "pc-platform-sandbox-pve2-x", SandboxSeparate: "pc-sandbox-sandbox-pve2-x"} {
		in.Status.Clusters, in.Status.Sandbox = []ClusterStatus{{Name: ClusterName}}, &SandboxStatus{Placement: placement}
		if placement == SandboxShared {
			in.Status.Clusters[0].Autoscale = built
		} else {
			in.Status.Sandbox.Autoscale = built
		}
		if got := in.reservedMemory(map[string]nodeMemory{"pve2": {running: []string{machine}}}); got["pve2"] != 3*4096 {
			t.Errorf("%s, with its machine: %v", placement, got)
		}
		if got := in.reservedMemory(map[string]nodeMemory{}); got["pve2"] != 4*4096 {
			t.Errorf("%s, no machine there yet: %v", placement, got)
		}
	}
	in.Status.Clusters, in.Status.Sandbox = []ClusterStatus{{Name: ClusterName}}, nil
	if got := in.reservedMemory(nil); len(got) != 0 {
		t.Errorf("after the off: %v", got)
	}
}

// The autoscaler runs again as soon as the last unit is done: a component of stage 9 may wait for a machine only it adds.
// A Retry after such a failure finds the roll done, and starts it as well where something left it paused.
func TestRollStartsTheAutoscalerWithItsLastUnit(t *testing.T) {
	p := scaledRoll(t)
	p.once()
	p.pod(false)
	p.once()
	component := p.seed.obj(appsPath + "pc-platform-cert-manager")["status"].(map[string]any)
	p.seed.unsynced["pc-platform-cert-manager"] = true // the status stays as it is here: a pod waits for a machine
	component["health"] = map[string]any{"status": "Progressing"}
	for _, owner := range []string{"pc-platform-cp", "pc-platform-system-pve1", "pc-platform-kamaji-pve2", "pc-platform-dbaas-pve3"} {
		p.machine(owner, "1.35.11")
	}
	stuck := func(what string) {
		t.Helper()
		if end := p.until(5); end != "defer:waiting_workload_platform" || p.rollStep() != 5 || p.autoscaler("paused") != false {
			t.Fatalf("%s: end %s, step %d, %v: %+v", what, end, p.rollStep(), p.autoscaler(), p.stage(stageCluster))
		}
		p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
			past := time.Now().Add(-time.Second)
			run.Stages[slices.IndexFunc(run.Stages, func(s Stage) bool { return s.ID == stageWorkloadPlatform })].Deadline = &past
		})
		if end := p.once(); end != "fail:"+CodeComponentUnhealthy {
			t.Fatalf("%s: end %s: %+v", what, end, p.stage(stageWorkloadPlatform))
		}
	}
	stuck("a component of stage 9 that waits")
	if err := patchAutoscaler(t.Context(), must(p.seedClient(t)), map[string]any{"paused": true}); err != nil {
		t.Fatal(err)
	}
	p.begin(t, "", "")
	stuck("Retry")
	component["health"] = map[string]any{"status": "Healthy"}
	p.begin(t, "", "")
	if end := p.until(5); end != "complete" || p.autoscaler("paused") != false {
		t.Fatalf("end %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
}

// A minimum raised after a roll began, or with it, is above what runs, and the autoscaler that would add the machine is
// stopped: the roll goes on with the machines there are, and the autoscaler reaches the minimum once it runs again.
func TestRollDoesNotWaitForANewMinimum(t *testing.T) {
	p := scaledRoll(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(groupKamaji).Autoscale = scale(2, 3) })
	p.vm(1001, "kamaji-pve2", "running")
	p.once()
	p.pod(false)
	p.once()
	// A machine of the group that is away still holds it.
	node := p.wl.obj(kamajiNode)
	ready := node["status"]
	node["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False"}}}
	p.machine("pc-platform-cp", "1.35.11")
	if p.once(); p.rollStep() != 1 || p.stage(stageCluster).Code != CodeNodesTimeout || !strings.Contains(p.stage(stageCluster).Message, "0 nodes of group kamaji are Ready with the label "+GroupLabel+", and it needs 1.") {
		t.Fatalf("the one machine is away: step %d, %+v", p.rollStep(), p.stage(stageCluster))
	}
	node["status"] = ready
	for _, owner := range []string{"pc-platform-system-pve1", "pc-platform-kamaji-pve2", "pc-platform-dbaas-pve3"} {
		p.machine(owner, "1.35.11")
	}
	if end := p.until(10); end != "complete" || p.autoscaler("paused") != false {
		t.Fatalf("end %s, paused %v: %+v\n%+v", end, p.autoscaler("paused"), p.stage(stageCluster), p.stage(stageWorkloadPlatform))
	}
	_, in, _ := p.state.snapshot()
	if in.Status.Clusters[0].Autoscale[groupKamaji].Min != 2 {
		t.Fatalf("the record: %+v", in.Status.Clusters[0].Autoscale)
	}
	// Until then nothing but the hold keeps the room of the machine that is still to be made.
	if mib, held := in.group(groupKamaji).MemoryMiB, p.held(); len(held) == 0 || held[len(held)-1]["pve2"] != 2*mib {
		t.Fatalf("held with one of 2 to 3 machines of %d MiB: %v", mib, held)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func (p *platform) seedClient(t *testing.T) (*kamajik8s.Client, error) {
	t.Helper()
	run, in, sec := p.state.snapshot()
	return (&acq{run: run, in: in, sec: sec}).seed()
}

// A tenant made after the note of the upgrade does not hold the roll: with the autoscaler stopped it may wait for a
// machine nobody adds. One made before it does, and so does every tenant under a note an earlier release took.
func TestTenantGateSkipsWhatIsNewer(t *testing.T) {
	p, _ := rolling(t)
	tn := newTenants(p)
	p.once()
	_, in, _ := p.state.snapshot()
	at := in.Status.TenantsBaselineAt
	if at == nil || in.Status.TenantsDownBefore == nil {
		t.Fatalf("the note has no time: %+v", in.Status)
	}
	made := func(when time.Time) {
		for _, path := range []string{appsPath + "pc-c-c4287fff", appsPath + "pc-d-64a9ba58", "/apis/kamaji.clastix.io/v1alpha1/tenantcontrolplanes/k1", "/apis/postgresql.cnpg.io/v1/clusters/d1"} {
			p.wl.obj(path)["metadata"].(map[string]any)["creationTimestamp"] = when.UTC().Format(time.RFC3339)
		}
	}
	tn.controlPlane(0)
	tn.instance("")
	made(at.Add(-time.Hour))
	if p.unit(1); p.rollStep() != 1 || p.stage(stageCluster).Code != CodeTenantsUnhealthy {
		t.Fatalf("made before the note: step %d, %+v", p.rollStep(), p.stage(stageCluster))
	}
	made(at.Add(time.Hour))
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.TenantsBaselineAt = nil })
	if p.once(); p.rollStep() != 1 {
		t.Fatalf("a note without a time: step %d", p.rollStep())
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.TenantsBaselineAt = at })
	if p.once(); p.rollStep() != 2 {
		t.Fatalf("made after the note: step %d, %+v", p.rollStep(), p.stage(stageCluster))
	}
	// An operator is no tenant: it holds the run whenever it was made.
	tn.kamaji(0)
	if p.unit(2); p.rollStep() != 2 {
		t.Fatalf("an operator that is away: step %d", p.rollStep())
	}
}

// The plan of a roll counts what runs of an autoscaled group, and blocks while the autoscaler sizes one.
func TestReadRollReadsTheLiveSize(t *testing.T) {
	p := scaledPlatform(t, 3)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{groupKamaji: {Min: 1, Max: 3, Ready: true, Nodes: "pve2"}}
	})
	_, in, sec := p.state.snapshot()
	cur, _ := Current()
	read := func() RollRead {
		var s RollSite
		s.Seed, s.Workload = RollClients(t.Context(), in, sec)
		r := ReadRoll(t.Context(), in, cur.BOM, s)
		r.Blocking = slices.DeleteFunc(r.Blocking, func(b string) bool { return !strings.HasPrefix(b, CodePlatformUnhealthy) })
		return r
	}
	r := read()
	if len(r.Blocking) != 0 || !maps.Equal(r.Machines, map[string]int{"kamaji/pve2": 3}) {
		t.Fatalf("settled: %+v", r)
	}
	r.DeleteFirst = []string{"kamaji/pve2"}
	rows := rollRows(in, cur.BOM, cur.BOM, r)
	i := slices.IndexFunc(rows, func(c PlanChange) bool { return c.Name == "roll/kamaji@pve2" })
	j := slices.IndexFunc(rows, func(c PlanChange) bool { return c.Name == "roll-vm/kamaji@pve2" })
	if !strings.HasPrefix(rows[i].Impact, "Each tenant API server with a pod on this machine") || !strings.HasPrefix(rows[j].To, "3 new VM on pve2") ||
		!strings.Contains(rows[i].Impact, "Tenant API servers from this machine may be away until its replacement has joined, not only for a restart.") {
		t.Fatalf("the rows: %+v\n%+v", rows[i], rows[j])
	}
	p.size(p.seed, ClusterName, groupKamaji, "pve2", 4, 3)
	p.seed.obj(capiNS + "machines/pc-platform-kamaji-pve2-3")["status"] = map[string]any{"phase": "Provisioning"}
	if r = read(); len(r.Blocking) != 1 || r.Blocking[0] != CodePlatformUnhealthy+": Group kamaji is being scaled (3 of 4 machines ready). Read the plan again when it has settled." {
		t.Fatalf("being scaled: %q", r.Blocking)
	}
	// Fewer than the minimum: on their way when a run has built it, and no reason to wait when none has, since nothing but
	// this roll writes it.
	p = scaledPlatform(t, 1)
	_, in, sec = p.state.snapshot()
	in.group(groupKamaji).Autoscale = scale(2, 3)
	for least, want := range map[int]int{1: 0, 2: 1} {
		in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{groupKamaji: {Min: least, Max: 3, Ready: true, Nodes: "pve2"}}
		if r = read(); len(r.Blocking) != want || (want == 1 && !strings.Contains(r.Blocking[0], "Group kamaji is being scaled (1 of 2 machines ready).")) {
			t.Fatalf("a minimum of 2 with %d built, 1 runs: %q", least, r.Blocking)
		}
	}
}

// The live state names what runs of each group, for a console that offers it as the fixed size.
func TestLiveNamesTheGroupsSizes(t *testing.T) {
	p := scaledPlatform(t, 3)
	_, in, sec := p.state.snapshot()
	if l := Live(t.Context(), in, sec); l.Groups != nil {
		t.Fatalf("a platform without an autoscaler: %v", l.Groups)
	}
	in.Status.Clusters[0].Autoscaler = true
	if l := Live(t.Context(), in, sec); !maps.Equal(l.Groups, map[string]int{"system": 1, "kamaji": 3, "dbaas": 1}) {
		t.Fatalf("groups %v", l.Groups)
	}
}
