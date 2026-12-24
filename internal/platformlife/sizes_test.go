package platformlife

import (
	"slices"
	"strings"
	"testing"
)

// The plan names the machines that a saved change gives another size, from what the last run applied.
func TestPlanNamesAnotherMachineSize(t *testing.T) {
	const disk = " GiB disk"
	for name, c := range map[string]struct {
		set  func(in *Installation)
		want map[string][]string // the row: from, to and what the impact says
	}{
		"nothing":                           {func(*Installation) {}, nil},
		"one more":                          {func(in *Installation) { in.group(GroupDBaaS).Count++ }, nil},
		"cores":                             {func(in *Installation) { in.group(GroupDBaaS).Cores = 9 }, map[string][]string{"size/dbaas": {"9 cores, ", "one by one", "A database with one instance is away"}}},
		"memory":                            {func(in *Installation) { in.group(groupKamaji).MemoryMiB = 9217 }, map[string][]string{"size/kamaji": {"cores, 9217 MiB, ", "every customer API is away"}}},
		"memory of a group that also grows": {func(in *Installation) { in.group(groupKamaji).MemoryMiB, in.group(groupKamaji).Count = 9217, 3 }, map[string][]string{"size/kamaji": {"cores, 9217 MiB, ", "every customer API is away"}}},
		"disk":                              {func(in *Installation) { in.group(GroupSystem).DiskGiB = 99 }, map[string][]string{"size/system": {", 99" + disk, "one by one"}}},
		"controlplane":                      {func(in *Installation) { in.Spec.Clusters[0].ControlPlane.MemoryMiB = 12288 }, map[string][]string{"controlPlane.size": {"cores, 12 GiB, ", "own API is away for about a minute", "refused for about 3 to 12 seconds", "machine_failed"}}},
		"three control plane machines": {func(in *Installation) {
			in.Spec.Clusters[0].ControlPlane.Cores, in.Status.Clusters[0].ControlPlaneReplicas = 9, 3
		}, map[string][]string{"controlPlane.size": {"9 cores, ", "one after the other", "about 9 minutes", "Object storage was away for 38 seconds"}}},
		"in an upgrade": {func(in *Installation) {
			in.Status.TargetBOM, in.group(GroupDBaaS).Cores = in.Status.BOM, 9
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			p := builtRun(t, false, c.set)
			_, in, sec := p.state.snapshot()
			plan, err := PlanFor(in, "")
			if err != nil {
				t.Fatal(err)
			}
			plan.NeedRecord(t.Context(), in, sec, RollSite{})
			rows := slices.DeleteFunc(plan.Changes, func(c PlanChange) bool { return c.Name != "controlPlane.size" && !strings.HasPrefix(c.Name, "size/") })
			if len(rows) != len(c.want) {
				t.Fatalf("rows %+v", rows)
			}
			for _, row := range rows {
				says := c.want[row.Name]
				if len(says) == 0 || row.Cluster != ClusterName || row.Stage != stageCluster || row.Class != ClassMachines || row.From == row.To ||
					!strings.HasSuffix(row.From, disk) || !strings.Contains(row.To, says[0]) {
					t.Fatalf("row %+v", row)
				}
				for _, s := range says[1:] {
					if !strings.Contains(row.Impact, s) {
						t.Errorf("no %q in %q", s, row.Impact)
					}
				}
			}
		})
	}
}

// The machines of the sandbox groups are the platform cluster's with placement shared, and pc-sandbox's with separate.
func TestPlanNamesAnotherSandboxMachineSize(t *testing.T) {
	for placement, sb := range map[string]*SandboxSpec{SandboxShared: sharedSandbox(), SandboxSeparate: separateSandbox()} {
		t.Run(placement, func(t *testing.T) {
			p := builtRun(t, false, func(in *Installation) { in.Spec.Sandbox = sb })
			_, in, sec := p.state.snapshot()
			var had []any // as the last run applied them, but for the sandbox machines' cores
			for _, g := range in.Spec.sandboxGroups() {
				had = append(had, map[string]any{"name": g.Name, "machineCount": 1.0, "machineCores": float64(g.Cores), "machineMemoryMiB": float64(g.MemoryMiB), "machineRootVolume": map[string]any{"diskSize": float64(g.DiskGiB)}})
			}
			had[0].(map[string]any)["machineCores"] = 1.0
			cluster, stage := ClusterName, stageCluster
			if placement == SandboxSeparate {
				cluster, stage = SandboxClusterName, stageWorkloadPlatform
				p.seed.put(appsPath+cluster, map[string]any{"metadata": map[string]any{"name": cluster}, "spec": map[string]any{"source": map[string]any{"helm": map[string]any{"valuesObject": map[string]any{"nodeGroups": had}}}}})
			} else {
				values := dig(p.seed.obj(appsPath+cluster), "spec", "source", "helm", "valuesObject").(map[string]any)
				values["nodeGroups"] = append(values["nodeGroups"].([]any), had...)
			}
			plan, err := PlanFor(in, "")
			if err != nil {
				t.Fatal(err)
			}
			plan.NeedRecord(t.Context(), in, sec, RollSite{})
			rows := slices.DeleteFunc(plan.Changes, func(c PlanChange) bool { return !strings.HasPrefix(c.Name, "size/") })
			if len(rows) != 1 || rows[0].Name != "size/"+SandboxGroup || rows[0].Cluster != cluster || rows[0].Stage != stage ||
				!strings.HasPrefix(rows[0].From, "1 cores, ") || !strings.HasPrefix(rows[0].To, "2 cores, ") || !strings.Contains(rows[0].Impact, "Every sandbox that runs on a replaced machine ends.") {
				t.Fatalf("rows %+v", rows)
			}
		})
	}
}
