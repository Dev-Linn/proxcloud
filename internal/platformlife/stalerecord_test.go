package platformlife

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/templateupdates"
)

// restored is a platform on release 0.17.0 (this build's BOM) whose portal database came back from a backup of before
// the upgrade: the record names 0.16.1 and no target, and every live Application carries 0.17.0's charts.
func restored(t *testing.T) (p *platform, old, cur BOMRef) {
	return restoredOf(t, func(t *testing.T) *platform { return newPlatform(t, RunApply) })
}

func restoredOf(t *testing.T, platformOf func(*testing.T) *platform) (p *platform, old, cur BOMRef) {
	t.Helper()
	kept, ok := Lookup(previousSHA256["0.16.1"])
	if !ok {
		t.Fatal("this build does not embed the 0.16.1 BOM")
	}
	p = platformOf(t)
	b := withCurrentBOM(t, func(b *BOM) { b.Release = "0.17.0" })
	old, cur = refOf(kept), refOf(b)
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.BOM = cur })
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("the platform on 0.17.0: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.Status.BOM, in.Status.Etcd = &old, nil
		for i, c := range in.Status.Components {
			in.Status.Components[i].Version = comp(t, kept.BOM, c.Cluster, c.Name).Chart.Version
		}
	})
	return p, old, cur
}

// An apply with a record older than the platform writes nothing: not in the first stage that applies charts, and not
// in a later one a restored run stands at. The upgrade started again then runs through on what is there.
func TestAnApplyWithAnOldRecordPutsNothingBack(t *testing.T) {
	p, old, cur := restored(t)
	writes := p.k8sWrites()
	for _, stage := range []string{stageSeedPlatform, stageCluster, stageWorkloadPlatform} {
		p.start(t, "", "")
		p.upTo(stage)
		if run, _, _ := p.state.snapshot(); run.BOM != old || run.FromBOM != nil {
			t.Fatalf("the apply runs with %+v from %+v, want the record's", run.BOM, run.FromBOM)
		}
		if end := p.once(); end != "fail:"+CodeRecordOutdated || p.k8sWrites() != writes || len(p.appliedRevisions()) != 0 {
			t.Fatalf("at stage %s: %s, applied %v, %d writes", stage, end, p.appliedRevisions(), p.k8sWrites()-writes)
		}
		got := p.stage(stage).Message
		for _, want := range []string{"pc-platform-capi-tenant 0.1.5 (not 0.1.4)", "than release 0.16.1 has", "compare step 1 with what runs", "start the upgrade to 0.17.0 again"} {
			if !strings.Contains(got, want) {
				t.Errorf("at stage %s the message lacks %q: %s", stage, want, got)
			}
		}
	}

	_, in, sec := p.state.snapshot()
	plan, err := PlanFor(in, "")
	if err != nil {
		t.Fatal(err)
	}
	plan.NeedRecord(t.Context(), in, sec, RollSite{})
	if len(plan.Blocking) != 1 || !strings.HasPrefix(plan.Blocking[0], CodeRecordOutdated+": The platform runs newer charts") {
		t.Errorf("the plan blocks an apply with %q", plan.Blocking)
	}
	if up := plan.Upgrade; up == nil || !up.Allowed || up.To != cur {
		t.Fatalf("the way out is not on offer: %+v", plan.Upgrade)
	}

	revisions := func() (out []string) {
		for _, path := range p.seed.paths(appsPath) {
			out = append(out, path+"@"+str(p.seed.obj(path), "spec", "source", "targetRevision"))
		}
		return out
	}
	before := revisions()
	p.start(t, cur.SHA256, plan.Upgrade.Confirm)
	if end := p.until(30); end != "complete" {
		t.Fatalf("the upgrade started again: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	_, in, sec = p.state.snapshot()
	if *in.Status.BOM != cur || in.Status.TargetBOM != nil || version(in, ClusterWorkload, "kamaji-etcd") != "0.19.0" {
		t.Errorf("the record after it: %+v", in.Status)
	}
	if after := revisions(); !slices.Equal(after, before) {
		t.Errorf("the upgrade changed the live charts: %v, before %v", after, before)
	}
	for _, f := range []*fakeSeed{p.seed, p.wl} {
		for _, w := range f.writes {
			if strings.HasPrefix(w, "DELETE ") && !strings.HasSuffix(w, "/"+etcdToolPod) {
				t.Errorf("the upgrade removed something: %s", w)
			}
		}
	}
	if plan, _ = PlanFor(in, ""); len(plan.Blocking) != 0 {
		t.Errorf("the plan of the repaired record: %q", plan.Blocking)
	}
	if plan.NeedRecord(t.Context(), in, sec, RollSite{}); len(plan.Blocking) != 0 {
		t.Errorf("the plan of the repaired record: %q", plan.Blocking)
	}
}

// A portal older than the platform cannot repair the record: the message names the release that wrote the charts. And a
// seed that cannot be read stops the apply before it writes.
func TestAnOldPortalIsToldSo(t *testing.T) {
	p, _, _ := restored(t)
	path := appsPath + "pc-platform-kamaji-etcd"
	app := p.seed.obj(path)
	app["spec"].(map[string]any)["source"].(map[string]any)["targetRevision"] = "0.20.0"
	app["metadata"].(map[string]any)["labels"].(map[string]any)["proxcloud.io/bom-release"] = "0.18.0"
	p.seed.put(path, app)
	p.start(t, "", "")
	if end := p.once(); end != "fail:"+CodeRecordOutdated || !strings.Contains(p.stage(stageSeedPlatform).Message, "Install the ProxCloud release that carries 0.18.0") {
		t.Fatalf("%s: %+v", end, p.stage(stageSeedPlatform))
	}

	p, _, _ = restored(t)
	p.start(t, "", "")
	writes := p.k8sWrites()
	p.seed.deny = []denial{{http.StatusServiceUnavailable, "away"}}
	if end := p.once(); end != "defer:retry_seed_platform" || p.k8sWrites() != writes {
		t.Fatalf("with a seed that cannot be read: %s, %d writes", end, p.k8sWrites()-writes)
	}
}

// The settings of a restored record are as old as the record. When they are smaller than the platform the upgrade that
// repairs the record would delete machines, and with them members of etcd, API servers and databases: the plan and the run
// name them and delete none. With the settings put right it goes through.
func TestTheWayOutTakesNoMachineAway(t *testing.T) {
	p, _, cur := restored(t)
	// Since the backup: two more dbaas machines, another node for that group, and three control planes.
	p.size(p.seed, ClusterName, "dbaas", "pve3", 3, 3)
	p.size(p.seed, ClusterName, "dbaas", "pve9", 1, 1)
	p.size(p.seed, ClusterName, "dbaas", "pve8", 1, 0) // nothing serves there: its node is gone
	kcp := meta("pc-platform-cp", map[string]any{"cluster.x-k8s.io/cluster-name": ClusterName})
	kcp["spec"], kcp["status"] = map[string]any{"replicas": 3}, map[string]any{"readyReplicas": 3}
	p.seed.put(kcpPath, kcp)
	const want = "pc-platform-dbaas-pve3 (runs 3, the settings say 1), pc-platform-dbaas-pve9 (runs 1, the settings say 0), pc-platform-cp (runs 3, the settings say 1)"
	_, in, sec := p.state.snapshot()
	plan := must(PlanFor(in, ""))
	confirm := plan.Upgrade.Confirm
	plan.NeedRecord(t.Context(), in, sec, RollSite{})
	if up := plan.Upgrade; up.Allowed || up.Confirm != "" || len(up.Blocking) != 1 || !strings.Contains(up.Blocking[0], want) {
		t.Errorf("the plan: %+v", up)
	}
	for _, stage := range []string{StageValidate, stageCluster} {
		p.start(t, cur.SHA256, confirm)
		if stage == StageValidate {
			p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.Stages[0].State = StagePending })
		}
		p.upTo(stage)
		writes := p.k8sWrites()
		if end := p.once(); end != "fail:"+CodeUnexpectedRollout || !strings.Contains(p.stage(stage).Message, want) || p.k8sWrites() != writes {
			t.Fatalf("stage %s: %s, %d writes: %+v", stage, end, p.k8sWrites()-writes, p.stage(stage))
		}
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.TargetBOM = nil })
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.group(GroupDBaaS).Nodes, in.group(GroupDBaaS).Count = []string{"pve3", "pve9"}, 4
		in.Spec.Clusters[0].ControlPlane.Replicas = 3
	})
	_, in, sec = p.state.snapshot()
	plan = must(PlanFor(in, ""))
	if plan.NeedRecord(t.Context(), in, sec, RollSite{}); plan.Upgrade.Allowed {
		t.Error("pve3 runs three and would get two") // the share of a node, not the sum
	}
	p.size(p.seed, ClusterName, "dbaas", "pve3", 2, 2)
	p.size(p.seed, ClusterName, "dbaas", "pve9", 2, 2)
	plan = must(PlanFor(in, ""))
	if plan.NeedRecord(t.Context(), in, sec, RollSite{}); !plan.Upgrade.Allowed || plan.Upgrade.Confirm == "" {
		t.Errorf("with the settings put right: %+v", plan.Upgrade)
	}
}

// A seed without ArgoCD, the one of a new installation, answers the list of Applications with 404: nothing is newer there.
func TestASeedWithoutArgoCDIsNotOlder(t *testing.T) {
	p, old, _ := restored(t)
	b, _ := Lookup(old.SHA256)
	_, in, sec := p.state.snapshot()
	seed := must(storedSeed(in, sec))
	p.seed.deny = []denial{{http.StatusNotFound, "the server could not find the requested resource"}}
	if why, err := olderThanLive(t.Context(), seed, in, b.BOM); err != nil || why != "" {
		t.Fatalf("%q, %v", why, err)
	}
}

// The machines of a separate sandbox cluster are on the platform cluster and not on the seed. The upgrade writes their
// sizes at the end of stage 9, and takes none away either.
func TestTheWayOutTakesNoSandboxMachineAway(t *testing.T) {
	p, _, cur := restoredOf(t, func(t *testing.T) *platform {
		sb := separateSandbox()
		sb.System.Nodes = []string{"pve1"}
		p := sandboxPlatform(t, RunApply, sb)
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { routed(in) })
		for _, name := range []string{"pc-sandbox-sandbox-pve1-x", "pc-sandbox-sandbox-system-pve1-x"} {
			m := meta(name, map[string]any{"cluster.x-k8s.io/cluster-name": SandboxClusterName})
			m["status"] = map[string]any{"phase": "Running"}
			p.wl.put("/apis/cluster.x-k8s.io/v1beta2/namespaces/pc-sandbox/machines/"+name, m)
		}
		return p
	})
	p.size(p.wl, SandboxClusterName, SandboxGroup, "pve1", 3, 3) // two more since the backup
	p.size(p.wl, SandboxClusterName, SandboxSystemGroup, "pve1", 1, 1)
	const want = "machines that serve: pc-sandbox-sandbox-pve1 (runs 3, the settings say 1)."
	_, in, sec := p.state.snapshot()
	plan := must(PlanFor(in, ""))
	confirm := plan.Upgrade.Confirm
	if plan.NeedRecord(t.Context(), in, sec, RollSite{}); plan.Upgrade.Allowed || !strings.Contains(strings.Join(plan.Upgrade.Blocking, " "), want) {
		t.Errorf("the plan: %+v", plan.Upgrade)
	}
	size := func() any {
		return dig(p.seed.obj(appsPath+SandboxClusterName), "spec", "source")
	}
	before := jsonOf(size())
	for _, stage := range []string{StageValidate, stageWorkloadPlatform} { // the second: it grew during the run
		p.start(t, cur.SHA256, confirm)
		if stage == StageValidate {
			p.mutate(func(run *Run, _ *Installation, _ *Secrets) { run.Stages[0].State = StagePending })
		}
		p.upTo(stage)
		if end := p.until(30); end != "fail:"+CodeUnexpectedRollout || !strings.Contains(p.stage(stage).Message, want) || jsonOf(size()) != before {
			t.Fatalf("stage %s: %s: %+v", stage, end, p.stage(stage))
		}
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.TargetBOM = nil })
	}
	// The platform cluster does not answer the plan: what the seed says still holds.
	p.size(p.seed, ClusterName, "dbaas", "pve9", 1, 1)
	p.wl.sa = "another"
	plan = must(PlanFor(in, ""))
	if plan.NeedRecord(t.Context(), in, sec, RollSite{}); plan.Upgrade.Allowed || !strings.Contains(strings.Join(plan.Upgrade.Blocking, " "), "pc-platform-dbaas-pve9 (runs 1") {
		t.Errorf("without the platform cluster: %+v", plan.Upgrade)
	}
}

// What the guard blocks and what it leaves alone: an upgrade that has begun is refused as the next apply, a second target
// is refused too, and a group of sandboxes that the settings switched off goes by its own switch.
func TestSmallerSettingsBlockEveryUpgrade(t *testing.T) {
	p, _, cur := restored(t)
	p.size(p.seed, ClusterName, "dbaas", "pve9", 1, 1)
	_, in, sec := p.state.snapshot()
	begun := Plan{Target: cur, Upgrade: &Upgrade{To: cur, InProgress: true, Allowed: true, Confirm: "x"}, Replacement: &Upgrade{To: cur, Allowed: true, Confirm: "x"}}
	begun.NeedRecord(t.Context(), in, sec, RollSite{})
	if len(begun.Blocking) != 1 || !strings.HasPrefix(begun.Blocking[0], CodeUnexpectedRollout+": ") || begun.Replacement.Allowed || begun.Replacement.Confirm != "" || len(begun.Upgrade.Blocking) != 0 {
		t.Errorf("begun: %+v, %+v, %+v", begun.Blocking, begun.Upgrade, begun.Replacement)
	}
	p.seed.drop(capiNS + "machinedeployments/pc-platform-dbaas-pve9")
	p.size(p.seed, ClusterName, SandboxGroup, "pve1", 2, 2)
	seed, wl := RollClients(t.Context(), in, sec)
	for _, built := range []bool{true, false} {
		in.Status.Sandbox = nil
		if built {
			in.Status.Sandbox = &SandboxStatus{Placement: SandboxShared}
		}
		if got, err := takesAway(t.Context(), seed, wl, in); err != nil || (len(got) == 0) != built {
			t.Errorf("sandboxes switched off, built by a run %v: %v, %v", built, got, err)
		}
	}
}

// builtFrom gives the MachineDeployment name the machine template that a run with in's settings makes for the node group g.
func (p *platform) builtFrom(in *Installation, g NodeGroup, name string, vmid int) {
	p.seed.obj(capiNS + "machinedeployments/" + name)["spec"].(map[string]any)["template"] = map[string]any{"spec": map[string]any{"infrastructureRef": map[string]any{"name": name + "-0a1b2c3d"}}}
	template := meta(name+"-0a1b2c3d", nil)
	template["spec"] = map[string]any{"template": map[string]any{"spec": map[string]any{"numCores": g.Cores, "memoryMiB": g.MemoryMiB, "storage": in.Spec.Storage.Boot,
		"templateID": vmid, "disks": map[string]any{"bootVolume": map[string]any{"disk": "scsi0", "sizeGb": g.DiskGiB}},
		"network": map[string]any{"networkDevices": []any{map[string]any{"name": "net0", "dnsServers": in.Spec.Network.DNS}}}}}}
	p.seed.put(pmtPath+name+"-0a1b2c3d", template)
}

// Machines of another size, store, node template or node than the group was built with need an apply first: stage 7 of an
// upgrade would refuse their templates after the record says that it has started. The plan and stage 1 refuse them for every
// group, also when more machines are saved with them. More machines alone are no reason: the group's MachineDeployment takes them.
func TestUnappliedMachinesHoldAnUpgrade(t *testing.T) {
	p, _ := oneMember(t)
	_, in, sec := p.state.snapshot()
	for _, g := range in.Spec.Clusters[0].NodeGroups {
		p.builtFrom(in, g, ClusterName+"-"+g.Name+"-"+g.Nodes[0], 101)
	}
	// Mode bom: the imports of the target's node image name the templates, the newest of a node.
	target, _ := Lookup(in.Status.TargetBOM.SHA256)
	imported := func(node string, vmid int, age time.Duration) templateupdates.Receipt {
		p.pve.templates = append(p.pve.templates, pve.ClusterResource{VMID: vmid, Node: node, Template: 1, Pool: pve.TemplatePool, Type: "qemu"})
		return templateupdates.Receipt{ID: fmt.Sprint("tu-", node, vmid), Step: templateupdates.StepSucceeded, VMID: vmid, CreatedAt: time.Now().Add(-age),
			Payload: templateupdates.VMPayload{ServiceID: in.ServiceID, Node: node, Digest: target.Kubernetes.NodeImage.Digest}}
	}
	first := []templateupdates.Receipt{imported("pve1", 101, time.Hour), imported("pve2", 101, time.Hour), imported("pve3", 101, time.Hour)}
	newer := slices.Insert(slices.Clone(first), 0, imported("pve2", 9102, time.Minute))
	p.imports.recs = first
	es, _ := p.r.Provider(t.Context(), "")
	site := RollSite{Portal: must(TokenClient(es, sec.CAPI)), Imports: p.imports}
	const kamajiTemplate = pmtPath + ClusterName + "-" + groupKamaji + "-pve2-0a1b2c3d"
	now := time.Now()
	shared := func(in *Installation, built *time.Time) {
		in.Spec.Sandbox = sharedSandbox()
		in.Status.Sandbox = &SandboxStatus{Placement: SandboxShared, BuiltAt: built}
	}
	images := func(in *Installation, vmid int) {
		in.Spec.NodeImage = NodeImage{Mode: ImageTemplates, Templates: map[string]int{"pve1": 101, "pve2": vmid, "pve3": 101}}
	}
	for name, c := range map[string]struct {
		set  func(in *Installation) // on what mode bom built
		want []string               // nil = the upgrade may start
	}{
		"nothing":                       {func(*Installation) {}, nil},
		"more machines":                 {func(in *Installation) { in.group(groupKamaji).Count = 3 }, nil},
		"more memory":                   {func(in *Installation) { in.group(groupKamaji).MemoryMiB = 65536 }, []string{"kamaji on pve2 (built with 8 cores, 32 GiB of memory", "the settings say 8 cores, 64 GiB"}},
		"more memory and more machines": {func(in *Installation) { g := in.group(groupKamaji); g.MemoryMiB, g.Count = 65536, 3 }, []string{"kamaji on pve2"}},
		"less memory":                   {func(in *Installation) { in.group(groupKamaji).MemoryMiB = 16384 }, []string{"kamaji on pve2"}},
		"cores of system":               {func(in *Installation) { in.group(GroupSystem).Cores++ }, []string{"system on pve1"}},
		"the disk of dbaas":             {func(in *Installation) { in.group(GroupDBaaS).DiskGiB++ }, []string{"dbaas on pve3"}},
		"another store":                 {func(in *Installation) { in.Spec.Storage.Boot = "other-lvm" }, []string{"system on pve1", "on other-lvm"}},
		"another node, more machines":   {func(in *Installation) { g := in.group(groupKamaji); g.Nodes, g.Count = []string{"pve2", "pve3"}, 3 }, []string{"kamaji on pve3 (not built there yet)"}},
		"the node templates it has":     {func(in *Installation) { images(in, 101) }, nil},
		"another node template":         {func(in *Installation) { images(in, 202) }, []string{"kamaji on pve2", "from template 101; ", "from template 202)"}},
		"the BOM's image has another template, more machines": {func(in *Installation) { p.imports.recs, in.group(groupKamaji).Count = newer, 2 },
			[]string{"kamaji on pve2", "from template 101; ", "from template 9102)"}},
		"the BOM's image is not imported": {func(*Installation) { p.imports.recs = first[1:] }, []string{"system on pve1", "from a node image that is not imported yet)"}},
		"more memory, its template is gone": {func(in *Installation) { in.group(groupKamaji).MemoryMiB = 65536; p.seed.drop(kamajiTemplate) },
			[]string{"kamaji on pve2 (its machine template pc-platform-kamaji-pve2-0a1b2c3d is gone"}},
		"sandboxes the upgrade builds":  {func(in *Installation) { shared(in, nil) }, nil},
		"built sandboxes on a new node": {func(in *Installation) { shared(in, &now) }, []string{"sandbox on pve1 (not built there yet)"}},
	} {
		_, in, _ := p.state.snapshot()
		template := p.seed.obj(kamajiTemplate)
		c.set(in)
		target := in.Status.TargetBOM
		in.Status.TargetBOM = nil
		plan := must(PlanFor(in, ""))
		plan.NeedRecord(t.Context(), in, sec, site)
		why := strings.Join(plan.Upgrade.Blocking, " ")
		in.Status.TargetBOM = target
		begun := must(PlanFor(in, ""))
		begun.NeedRecord(t.Context(), in, sec, site) // the next apply continues it: held as an apply
		p.imports.recs = first
		p.seed.put(kamajiTemplate, template)
		if len(plan.Blocking) != 0 || plan.Upgrade.Allowed != (c.want == nil) || (plan.Upgrade.Confirm == "") != (c.want != nil) || strings.Join(begun.Blocking, " ") != why {
			t.Errorf("%s: %q, an apply %q, begun %q", name, why, plan.Blocking, begun.Blocking)
		}
		for _, part := range c.want {
			if !strings.Contains(why, part) || !strings.Contains(why, "Press Apply this release before the upgrade") {
				t.Errorf("%s: no %q in %q", name, part, why)
			}
		}
	}

	// Imports that do not answer leave the node image out, not the sizes.
	p.imports.hang = true
	_, slow, _ := p.state.snapshot()
	slow.Status.TargetBOM, slow.group(groupKamaji).MemoryMiB, slow.group(groupKamaji).Count = nil, 65536, 3
	plan := must(PlanFor(slow, ""))
	if plan.NeedRecord(t.Context(), slow, sec, site); plan.Upgrade.Allowed || !strings.Contains(strings.Join(plan.Upgrade.Blocking, " "), "kamaji on pve2 (built with") {
		t.Errorf("imports that hang: %+v", plan.Upgrade)
	}
	p.imports.hang = false

	// The DNS servers of the sandboxes are in their machine template: none in the settings means the platform network's.
	p.sandboxMachine()
	p.builtFrom(in, NodeGroup{Cores: 2, MemoryMiB: 4096, DiskGiB: 40}, ClusterName+"-sandbox-pve1", 101)
	seed, _ := RollClients(t.Context(), in, sec)
	for want, dns := range map[string][]string{"": nil, "with DNS [10.200.200.1]; the settings say 2 cores, 4 GiB of memory and a disk of 40 GiB on local-lvm, from template 101, with DNS [192.0.2.53])": {"192.0.2.53"}} {
		_, in, _ := p.state.snapshot()
		shared(in, &now)
		in.Spec.Sandbox.DNS = dns
		if got, err := unapplied(t.Context(), seed, in, map[string]int{"pve1": 101, "pve2": 101, "pve3": 101}); err != nil || len(got) != min(len(want), 1) || !strings.Contains(strings.Join(got, ""), want) {
			t.Errorf("sandbox DNS %v: %q %v", dns, got, err)
		}
	}
	p.seed.drop(sandboxMD)

	p.mutate(func(run *Run, in *Installation, _ *Secrets) {
		run.Stages[0].State, in.group(GroupSystem).MemoryMiB = StagePending, 8192
	})
	run := func() string { p.only(StageValidate); p.again(StageValidate); return p.once() }
	writes := p.k8sWrites()
	if end := run(); end != "fail:"+CodeUnexpectedRollout || !strings.Contains(p.stage(StageValidate).Message, "system on pve1 (built with") || p.k8sWrites() != writes {
		t.Fatalf("stage 1: %s: %s", end, p.stage(StageValidate).Message)
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(GroupSystem).MemoryMiB = 4096 })
	p.imports.recs = newer
	if end := run(); end != "fail:"+CodeUnexpectedRollout || !strings.Contains(p.stage(StageValidate).Message, "from template 9102") {
		t.Fatalf("stage 1, another template: %s: %s", end, p.stage(StageValidate).Message)
	}
	p.imports.recs = first
	if end := run(); end != "complete" {
		t.Fatalf("stage 1, as built: %s: %s", end, p.stage(StageValidate).Message)
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(GroupSystem).MemoryMiB = 8192 })
	p.r.SkipRolloutGate = true // the way past the comparison is one past this too
	if end := run(); end != "complete" {
		t.Errorf("without the gate: %s: %s", end, fmt.Sprint(p.stage(StageValidate)))
	}
	p.r.SkipRolloutGate = false
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.Status.TargetBOM, in.group(GroupSystem).MemoryMiB = nil, 8192
	})
	p.start(t, "", "") // an apply on the installed release makes the machines
	if end := run(); end != "complete" {
		t.Errorf("an apply: %s: %s", end, fmt.Sprint(p.stage(StageValidate)))
	}
}

// Both parts of an upgrade that replaces machines are held, and the read of the site (NeedRoll) lets neither go again.
func TestARefusalHoldsBothParts(t *testing.T) {
	u := &Upgrade{Allowed: true, Confirm: "x", Parts: []UpgradePart{{ID: PartSeed, Allowed: true, Confirm: "x"}, {Allowed: true, Confirm: "y"}}}
	u.refuse("why")
	for _, id := range []string{PartSeed, ""} {
		if allowed, blocking, confirm := u.part(id); allowed || confirm != "" || !slices.Equal(blocking, []string{"why"}) {
			t.Errorf("part %q: %v %q %q", id, allowed, blocking, confirm)
		}
	}
}
