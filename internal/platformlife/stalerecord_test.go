package platformlife

import (
	"net/http"
	"slices"
	"strings"
	"testing"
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
	plan.NeedRecord(t.Context(), in, sec)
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
	if plan.NeedRecord(t.Context(), in, sec); len(plan.Blocking) != 0 {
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
	plan.NeedRecord(t.Context(), in, sec)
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
	if plan.NeedRecord(t.Context(), in, sec); plan.Upgrade.Allowed {
		t.Error("pve3 runs three and would get two") // the share of a node, not the sum
	}
	p.size(p.seed, ClusterName, "dbaas", "pve3", 2, 2)
	p.size(p.seed, ClusterName, "dbaas", "pve9", 2, 2)
	plan = must(PlanFor(in, ""))
	if plan.NeedRecord(t.Context(), in, sec); !plan.Upgrade.Allowed || plan.Upgrade.Confirm == "" {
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
	if plan.NeedRecord(t.Context(), in, sec); plan.Upgrade.Allowed || !strings.Contains(strings.Join(plan.Upgrade.Blocking, " "), want) {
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
	if plan.NeedRecord(t.Context(), in, sec); plan.Upgrade.Allowed || !strings.Contains(strings.Join(plan.Upgrade.Blocking, " "), "pc-platform-dbaas-pve9 (runs 1") {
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
	begun.NeedRecord(t.Context(), in, sec)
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
