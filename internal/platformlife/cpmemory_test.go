package platformlife

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// sized gives the control plane machine its memory as Cluster API has it on the seed.
func (p *platform) sized(memoryMiB int) {
	p.seed.obj(capiNS + "machines/pc-platform-cp-x")["metadata"].(map[string]any)["labels"] = map[string]any{"cluster.x-k8s.io/cluster-name": ClusterName, "cluster.x-k8s.io/control-plane": ""}
	p.seed.obj(infraNS + "pc-platform-cp-infra")["spec"].(map[string]any)["memoryMiB"] = memoryMiB
}

// An upgrade that moves a chart on the platform cluster is refused while the control plane has less than 6 GiB: in the
// settings, or on the machine that runs. Nothing else is: not an apply, and not an upgrade that has started.
func TestUpgradeNeedsControlPlaneMemory(t *testing.T) {
	p, _ := oneMember(t)
	_, in, sec := p.state.snapshot()
	in.Status.TargetBOM, in.Status.Clusters = nil, []ClusterStatus{{Name: ClusterName}}
	read := func() int { return ReadControlPlaneMiB(t.Context(), in, sec) }
	for name, c := range map[string]struct {
		settings, runs, replicas int // runs 0: the seed does not say
		want                     []string
	}{
		"4 GiB":                        {4096, 4096, 0, []string{"has 4 GiB of memory, and an upgrade needs 6 GiB", "Set the memory of the control plane to 6 GiB or more", "away for about a minute"}},
		"4 GiB, three machines":        {4096, 4096, 3, []string{"one after the other"}},
		"4 GiB, the seed is silent":    {4096, 0, 0, []string{"has 4 GiB of memory"}},
		"raised and not applied":       {8192, 4096, 0, []string{"has 4 GiB of memory", "The settings say 8 GiB, and no apply has given it to the machines yet"}},
		"lowered and not applied":      {4096, 6144, 0, []string{"The settings give a control plane machine of the platform cluster 4 GiB of memory", "the machines have 6 GiB", "back to 6 GiB in step 1 and save"}},
		"lowered, both too small":      {4096, 5120, 0, []string{"A control plane machine of the platform cluster has 5 GiB of memory", "Set the memory of the control plane to 6 GiB or more"}},
		"one MiB short":                {6143, 6143, 0, []string{"has 6143 MiB of memory, and an upgrade needs 6 GiB"}},
		"6 GiB":                        {6144, 6144, 0, nil},
		"6 GiB, the seed is silent":    {6144, 0, 0, nil},
		"more in the settings than it": {8192, 6144, 0, nil},
	} {
		in.Spec.Clusters[0].ControlPlane.MemoryMiB, in.Status.Clusters[0].ControlPlaneReplicas = c.settings, c.replicas
		p.sized(c.runs)
		plan := must(PlanFor(in, ""))
		why := plan.NeedControlPlaneMemory(in, read)
		u := plan.Upgrade
		i := slices.IndexFunc(u.Changes, func(c PlanChange) bool { return c.Name == controlPlaneMemory })
		if len(plan.Blocking) != 0 {
			t.Errorf("%s: an apply is refused: %q", name, plan.Blocking)
		}
		if c.want == nil {
			if why != "" || i >= 0 || !u.Allowed || u.Confirm == "" {
				t.Errorf("%s: refused: %q", name, u.Blocking)
			}
			continue
		}
		if i < 0 || u.Allowed || u.Confirm != "" || !slices.Contains(u.Blocking, why) || why != "controlPlane.memory: "+u.Changes[i].Blocking {
			t.Fatalf("%s: %q, %+v", name, why, u)
		}
		for _, part := range c.want {
			if !strings.Contains(why, part) {
				t.Errorf("%s: no %q in %q", name, part, why)
			}
		}
	}

	in.Spec.Clusters[0].ControlPlane.MemoryMiB = 4096
	p.sized(4096)
	started := must(PlanFor(in, "")).Upgrade.To
	in.Status.TargetBOM = &started
	plan := must(PlanFor(in, ""))
	if why := plan.NeedControlPlaneMemory(in, read); why != "" || !plan.Upgrade.InProgress || !plan.Upgrade.Allowed {
		t.Errorf("an upgrade that has started: %q", why)
	}

	// The move in place of an unfinished one is a new start, and no apply comes between.
	from, _ := Lookup(previousSHA256["0.16.0"])
	unfinished, _ := Lookup(previousSHA256["0.16.1"])
	installed, target := refOf(from), refOf(unfinished)
	in.Status.BOM, in.Status.TargetBOM = &installed, &target
	plan = must(PlanFor(in, ""))
	why := plan.NeedControlPlaneMemory(in, read)
	if !plan.Upgrade.Allowed || plan.Replacement == nil || plan.Replacement.Allowed || !strings.Contains(why, "The upgrade to release 0.16.1 has started") {
		t.Errorf("a replacement: %q, %+v", why, plan.Replacement)
	}

	// A release that moves nothing on the platform cluster.
	in.Status.BOM, in.Status.TargetBOM = &target, nil
	withCurrentBOM(t, func(b *BOM) { *b = *copyBOM(unfinished.BOM); b.Release = "0.16.9" })
	plan = must(PlanFor(in, ""))
	if why := plan.NeedControlPlaneMemory(in, read); why != "" || plan.Upgrade == nil || !plan.Upgrade.Allowed {
		t.Errorf("a move of the release line alone: %q, %+v", why, plan.Upgrade)
	}
}

// The start of an upgrade decides with the settings it holds locked: the ones the route read a moment before can be others.
// Neither those nor a small machine that runs lets the record say that the upgrade has started.
func TestStartNeedsControlPlaneMemory(t *testing.T) {
	p, _ := oneMember(t)
	for name, c := range map[string]struct {
		settings, runs int
		starts         bool
	}{
		"lowered since the route read them": {4096, 6144, false},
		"raised and not applied":            {6144, 4096, false},
		"6 GiB":                             {6144, 6144, true},
	} {
		_, in, _ := p.state.snapshot()
		in.Status.TargetBOM, in.Spec.Clusters[0].ControlPlane.MemoryMiB = nil, c.settings
		up := must(PlanFor(in, "")).Upgrade
		err := startApply(&Run{}, in, up.To.SHA256, up.Confirm, "", SeedBackup{}, RollRead{ControlPlaneMiB: c.runs})
		var refused *UpgradeRefused
		if c.starts != (err == nil) || c.starts != (in.Status.TargetBOM != nil) || (!c.starts && (!errors.As(err, &refused) || !strings.HasPrefix(refused.Reasons[0], controlPlaneMemory+": "))) {
			t.Errorf("%s: %v, the target %v", name, err, in.Status.TargetBOM)
		}
	}
}

// Both parts of an upgrade that replaces machines start it, so both are refused.
func TestControlPlaneMemoryHoldsBothParts(t *testing.T) {
	in := &Installation{Spec: Spec{Clusters: []ClusterSpec{{ControlPlane: Machine{MemoryMiB: 4096}}}}}
	u := &Upgrade{Allowed: true, Changes: []PlanChange{{Cluster: ClusterWorkload, Name: "platform", Class: ClassChart, Wave: new(int)}},
		Parts: []UpgradePart{{ID: PartSeed, Allowed: true, Confirm: "x"}, {ID: "platform", Allowed: true, Confirm: "y"}}}
	p := &Plan{Upgrade: u}
	why := p.NeedControlPlaneMemory(in, func() int { return 0 })
	for _, part := range u.Parts {
		if part.Allowed || part.Confirm != "" || !slices.Equal(part.Blocking, []string{why}) {
			t.Errorf("part %s: %+v", part.ID, part)
		}
	}
	// The sandbox chart of a separate cluster has no wave: it moves nothing on the platform cluster.
	p = &Plan{Upgrade: &Upgrade{Allowed: true, Changes: []PlanChange{{Cluster: ClusterWorkload, Name: "sandbox", Class: ClassChart}}}}
	if why := p.NeedControlPlaneMemory(in, func() int { return 0 }); why != "" || !p.Upgrade.Allowed {
		t.Errorf("a move of the separate sandbox cluster alone: %q", why)
	}
}

// What the etcd check counts on: an upgrade does not leave stage 7 before the machines that the settings add run.
func TestUpgradeWaitsForAddedMachines(t *testing.T) {
	p, _ := oneMember(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(groupKamaji).Count = 2 })
	p.only(stageCluster)
	p.again(stageCluster)
	if end := p.until(5); !strings.HasPrefix(end, "defer:") || !strings.Contains(p.stage(stageCluster).Message, "4 of 5 machines are Running") {
		t.Errorf("%s: %+v", end, p.stage(stageCluster))
	}
}
