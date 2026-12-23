package platformlife

// cpmemory.go: the memory of the control plane machines that run, where an upgrade depends on it. The settings can be
// ahead of them: an apply gives a machine a new size, an upgrade does not (rolloutGate).

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// upgradeControlPlaneMiB is the least memory of a control plane machine of the platform cluster for an upgrade. When
// Cilium moves, its agents and its operator list everything again and CRDs change: on two test sites the API server grew
// from 1.3 to 1.86 GB for about a minute. Of two machines of 4 GiB one got through with little page cache left, and the
// other read its own programs from the disk again and again, with no end in ten minutes.
const upgradeControlPlaneMiB = 6144

// controlPlaneMemory is the plan row of an upgrade that the control plane has too little memory for.
const controlPlaneMemory = "controlPlane.memory"

// ReadControlPlaneMiB is the memory of the smallest control plane machine that runs, as it was made; 0 when the seed does
// not say. A machine that is being replaced counts until it is gone.
func ReadControlPlaneMiB(ctx context.Context, in *Installation, sec *Secrets) (least int) {
	seed, err := storedSeed(in, sec)
	if err != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second) // a seed that is down must not hold the page
	defer cancel()
	machines, err := seed.ListCRs(ctx, capiGroup, capiVersion, "machines", ClusterName, clusterSelector)
	if err != nil {
		return 0
	}
	infra, err := seed.ListCRs(ctx, infraGroup, infraVersion, "proxmoxmachines", ClusterName, "")
	if err != nil {
		return 0
	}
	for _, pm := range infra {
		memory, _ := dig(pm, "spec", "memoryMiB").(float64)
		if memory > 0 && (least == 0 || int(memory) < least) && slices.ContainsFunc(machines, func(m map[string]any) bool {
			return ownerOf(m) == ClusterName+"-cp" && str(m, "spec", "infrastructureRef", "name") == str(pm, "metadata", "name")
		}) {
			least = int(memory)
		}
	}
	return least
}

// NeedControlPlaneMemory refuses each move of p that has not started and moves a chart on the platform cluster, while the
// control plane there has too little memory: the settings or the machines that run (read, ReadControlPlaneMiB; 0 = not
// known). It answers with the reason. In the plan it comes after NeedRoll, which decides Allowed again; startApply asks it
// about the move of the settings it holds locked.
func (p *Plan) NeedControlPlaneMemory(in *Installation, read func() int) (reason string) {
	read = sync.OnceValue(read)
	for _, u := range []*Upgrade{p.Upgrade, p.Replacement} { // no wave: the sandbox chart of a separate cluster (featureRows)
		if u == nil || u.InProgress || len(in.Spec.Clusters) == 0 ||
			!slices.ContainsFunc(u.Changes, func(c PlanChange) bool { return c.Cluster == ClusterWorkload && c.Class == ClassChart && c.Wave != nil }) {
			continue
		}
		has, why := in.controlPlaneShort(read())
		if why == "" {
			continue
		}
		reason = controlPlaneMemory + ": " + why
		u.Changes = append(u.Changes, PlanChange{Cluster: ClusterName, Name: controlPlaneMemory, From: memoryText(has), To: gib(upgradeControlPlaneMiB) + " or more", Class: ClassRefused, Blocking: why})
		u.refuse(reason)
	}
	return reason
}

// memoryText is gib, and the exact figure where that would round: 6143 MiB is not 6.0 GiB of 6.
func memoryText(mib int) string {
	if mib%1024 != 0 {
		return fmt.Sprintf("%d MiB", mib)
	}
	return gib(mib)
}

// controlPlaneShort is the memory the control plane has, and why an upgrade does not start with it ("": it does).
func (in *Installation) controlPlaneShort(running int) (has int, why string) {
	want := in.Spec.platformCluster().ControlPlane.MemoryMiB
	if has = want; running > 0 {
		has = min(has, running)
	}
	if has >= upgradeControlPlaneMiB {
		return has, ""
	}
	if running >= upgradeControlPlaneMiB { // lowered in the settings, and no apply has done it
		return has, fmt.Sprintf("The settings give a control plane machine of the platform cluster %s of memory, and an upgrade needs %s. No apply has made that change: the machines have %s. "+
			"Set the memory of the control plane back to %s in step 1 and save. No apply is needed then.", memoryText(has), gib(upgradeControlPlaneMiB), memoryText(running), memoryText(running))
	}
	do := fmt.Sprintf("Set the memory of the control plane to %s or more in step 1, save, and press Apply this release before the upgrade.", gib(upgradeControlPlaneMiB))
	if want >= upgradeControlPlaneMiB {
		do = fmt.Sprintf("The settings say %s, and no apply has given it to the machines yet: press Apply this release before the upgrade, and wait until it is done.", memoryText(want))
	}
	effect := "It replaces the one control plane machine by a new one: the platform's own API is away for about a minute. Customers' clusters and databases keep running, and connections to them can fail for about 10 seconds."
	if len(in.Status.Clusters) > 0 && in.Status.Clusters[0].ControlPlaneReplicas > 1 {
		effect = "It replaces the control plane machines one after the other, and the others are expected to keep the platform's own API."
	}
	why = fmt.Sprintf("A control plane machine of the platform cluster has %s of memory, and an upgrade needs %s. While Cilium moves, the platform's API server needs about half a GiB more for a minute. "+
		"On a test site with 4 GiB the machine then stopped answering and did not recover, and every customer API behind it was away. %s %s The Proxmox node needs room for one machine more of the new size meanwhile.",
		memoryText(cmp.Or(running, has)), gib(upgradeControlPlaneMiB), do, effect)
	if pending := in.Status.TargetBOM; pending != nil {
		why += fmt.Sprintf(" The upgrade to release %s has started and takes no other size of a machine: finish it first, with an apply without a target.", pending.Release)
	}
	return has, why
}

// controlPlaneNote is the Check's warning for settings under that size ("": enough).
func (in *Installation) controlPlaneNote() string {
	if len(in.Spec.Clusters) == 0 {
		return ""
	}
	has := in.Spec.platformCluster().ControlPlane.MemoryMiB
	if has >= upgradeControlPlaneMiB {
		return ""
	}
	return fmt.Sprintf("The control plane of the platform cluster has %s of memory. It installs and runs, and an upgrade of the platform is refused until it has %s. Give it that before the install; on an installed platform an apply replaces the machine for it.",
		memoryText(has), gib(upgradeControlPlaneMiB))
}
