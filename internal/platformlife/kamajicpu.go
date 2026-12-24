package platformlife

// kamajicpu.go: whether the machines that run the customers' control planes have CPU to spare. During an upgrade Cilium
// restarts there and API servers start beside the ones they replace, and what is short then is taken from the API servers
// that serve.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

const (
	// kamajiBusyPercent is the use of its cores above which a machine is called short. On test sites at about 70 percent
	// customers noticed an upgrade, and on those with time to spare they did not; nothing in between was measured.
	kamajiBusyPercent = 50
	// kamajiCPUMinutes is how much of the last hour must be recorded: the first minutes of a new machine say nothing.
	kamajiCPUMinutes = 30
)

// kamajiCPU is what each running machine of the group kamaji used of its cores in the last hour, by Proxmox's own record,
// which needs no more than the VM.Audit the CAPI token lists the VMs with; busy are those above kamajiBusyPercent.
func kamajiCPU(ctx context.Context, capi *pve.Client, in *Installation) (all, busy []string, err error) {
	vms, err := capi.ClusterResources(ctx, "vm")
	if err != nil {
		return nil, nil, err
	}
	for _, vm := range vms {
		if vm.Type != "qemu" || vm.Status != "running" || vm.NodeDown || !strings.HasPrefix(vm.Name, ClusterName+"-"+groupKamaji+"-") || !hasTag(vm.Tags, "pc-platform-"+in.ID) {
			continue
		}
		use, minutes, err := capi.VMCPULastHour(ctx, vm.Node, vm.VMID)
		if err != nil {
			return nil, nil, fmt.Errorf("VM %d on %s: %w", vm.VMID, vm.Node, err)
		}
		if minutes < kamajiCPUMinutes {
			continue
		}
		percent := int(use*100 + 0.5)
		text := fmt.Sprintf("%s used %d%% of its %g cores", vm.Name, percent, vm.MaxCPU)
		if all = append(all, text); percent > kamajiBusyPercent {
			busy = append(busy, text)
		}
	}
	slices.Sort(all)
	slices.Sort(busy)
	return all, busy, nil
}

// kamajiShort says what busy machines mean for an upgrade and what to do.
func kamajiShort(busy []string) string {
	return fmt.Sprintf("The machines of the group kamaji have too little CPU for the customers' clusters on them: in the last hour %s. Above %d%% an upgrade can take the API of clusters there away: "+
		"on test sites at about 70%% requests failed for up to 79 seconds. Before the upgrade give the group more machines (a higher minimum when it autoscales) or more cores in step 1, save, and press Apply this release. "+
		"More cores replace the machines that run. A new machine takes API servers over only when they are replaced, as the platform update of a cluster does.",
		strings.Join(busy, "; "), kamajiBusyPercent)
}

// kamajiCPUCheck is the row kamaji-cpu: a warning or ok, never a failure; nil while no machine of the group has run for
// long enough.
func kamajiCPUCheck(ctx context.Context, capi *pve.Client, in *Installation) *Check {
	if capi == nil {
		return nil
	}
	all, busy, err := kamajiCPU(ctx, capi, in)
	switch {
	case err != nil:
		return &Check{ID: "kamaji-cpu", Status: CheckWarn, Message: "Could not read the CPU use of the kamaji machines with " + pve.CAPITokenID + ", so whether they have enough for an upgrade is not known: " + err.Error()}
	case len(busy) > 0:
		return &Check{ID: "kamaji-cpu", Status: CheckWarn, Message: kamajiShort(busy)}
	case len(all) > 0:
		return &Check{ID: "kamaji-cpu", Status: CheckOK, Message: "The machines of the group kamaji have CPU to spare: in the last hour " + strings.Join(all, "; ") + "."}
	}
	return nil
}

// NeedKamajiCPU says on the line of the Kubernetes clusters, for each move of p that has not started and restarts
// something on the platform cluster, that the kamaji machines are short of CPU: the line is about machines with time to spare. It blocks
// nothing. After every other Need: those write the effects again.
func (p *Plan) NeedKamajiCPU(ctx context.Context, in *Installation, capi *pve.Client) {
	if capi == nil {
		return
	}
	var moves []*Upgrade
	for _, u := range []*Upgrade{p.Upgrade, p.Replacement} {
		if u != nil && !u.InProgress && len(u.Effects) > 0 &&
			slices.ContainsFunc(u.Changes, func(c PlanChange) bool { return c.Cluster != ClusterSeed && c.Class == ClassChart }) {
			moves = append(moves, u)
		}
	}
	if len(moves) == 0 {
		return
	}
	if _, busy, err := kamajiCPU(ctx, capi, in); err == nil && len(busy) > 0 { // the Check says what could not be read
		for _, u := range moves {
			u.Effects[0].Interrupts = true
			u.Effects[0].What += " That holds while the platform has CPU to spare, and now it does not. " + kamajiShort(busy)
		}
	}
}

// hasTag reports that a VM's tags, as Proxmox lists them, name tag.
func hasTag(tags, tag string) bool {
	return slices.Contains(strings.FieldsFunc(tags, func(c rune) bool { return c == ';' || c == ',' || c == ' ' }), tag)
}
