package platformlife

// capacity.go — the capacity row of the preflight: whether each Proxmox node has the memory the settings place on it,
// counted as CAPMOX counts before a clone.
//
// CAPMOX v0.9.2 schedules every machine whose template names allowedNodes, which the cluster chart does for the
// control plane and every node group (internal/service/scheduler/vmscheduler.go). A node's reservable memory is its
// total less the configured memory of every VM that is not a template and every container on it, running or not, as
// the CAPI token lists them (pkg/proxmox/goproxmox/api_client.go, GetReservableMemoryBytes). A machine that asks for
// more gets VMProvisionFailed, and CAPMOX never tries that machine again. A rolling update makes one machine more
// before it takes one away: one for the control plane, one for each group on each of its nodes.
//
// The row fails on the machines and the control plane's one more: a control plane update that cannot place its new
// machine has nothing that replaces it. The groups' spare machines are counted too and only warn: an upgrade that
// replaces the machines takes one unit at a time and decides per unit, when its plan is read, whether the node has
// room for one more machine of that unit or the machine is deleted first (rollRoom, which reads the same numbers), so
// the sum of all spares is never needed at once, and failing on it would refuse the smallest preset on a node that
// runs it.
//
// It reads with the CAPI token, so it sees what CAPMOX sees, no more: a VM the token may not audit is not in either
// count, and the node's real free memory can be less. The maximum of the groups that autoscale is therefore compared
// with the count of both tokens, or the memory the node reports as used when that is more (as pve.CommittedMem): it is
// a promise for later, which the portal holds against customers (config.reservedPlatformMemory). It fails the row while it
// is larger than a run has built, and warns after that. Not verified on a lab.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

const (
	// statefulComponentMiB is the memory the capacity row counts for each selected optional stateful component. Its pods
	// may land on any machine of its group and share a node, so every node of that group counts the whole set (as
	// checkStoreCapacity fits the whole store pair on each system node).
	statefulComponentMiB = 512
	// databaseOperatorMiB is the same for the operator of a database engine (databases.go). mariadb-operator 26.10.2 and its
	// webhook used about 40 MiB with no database (measured on a kind cluster); the rest is for the databases they watch.
	databaseOperatorMiB = 256
)

// optionalMiB is the memory of the selected optional components the BOM places on group: the stateful ones and the
// database engines' operators (the components of an unselected feature are filtered out by bomOf).
func (in *Installation) optionalMiB(group string) int {
	bom, err := bomOf(in)
	if err != nil || bom == nil {
		return 0
	}
	n := 0
	for _, c := range bom.Components {
		switch {
		case c.Feature == "" || c.Cluster != ClusterWorkload || cmp.Or(c.Group, GroupSystem) != group:
		case c.Stateful:
			n += statefulComponentMiB
		case databaseOperatorOf(&c) != nil:
			n += databaseOperatorMiB
		}
	}
	return n
}

// PlannedMemoryMiB is the memory the settings place on each node. need: the seed, the control plane machines and one
// more for their rolling update, each group's machines (split over its nodes as the chart splits machineCount, the
// first nodes taking the remainder), and the selected optional components (optionalMiB: counted on every node of their
// group). spare: one more machine of each group on each of its nodes, on top of need.
func (in *Installation) PlannedMemoryMiB() (need, spare map[string]int) {
	return in.memoryMiB(NodeGroup.floor)
}

// memoryMiB is PlannedMemoryMiB with size machines in each group: the smallest number the settings give it, which is
// what a run builds, or the largest (NodeGroup.ceiling), which the autoscaler may reach.
func (in *Installation) memoryMiB(size func(NodeGroup) int) (need, spare map[string]int) {
	need, spare = map[string]int{}, map[string]int{}
	s := in.Spec
	if s.Seed.Mode == SeedVM {
		need[s.Seed.Node] += s.Seed.MemoryMiB
	}
	for ci, c := range s.Clusters {
		need[c.ControlPlane.Node] += (c.ControlPlane.Count() + 1) * c.ControlPlane.MemoryMiB
		groups := c.NodeGroups
		if ci == 0 {
			groups = s.machineGroups() // with the sandbox machines of either mode
		}
		for _, g := range groups {
			if len(g.Nodes) == 0 {
				continue
			}
			for i, node := range g.Nodes {
				need[node] += evenShare(size(g), len(g.Nodes), i) * g.MemoryMiB
				spare[node] += g.MemoryMiB
			}
		}
	}
	for _, c := range s.Clusters {
		for _, g := range c.NodeGroups {
			extra := in.optionalMiB(g.Name)
			if extra == 0 || size(g) == 0 {
				continue
			}
			for _, node := range g.Nodes {
				need[node] += extra
			}
		}
	}
	delete(need, "")
	delete(spare, "")
	return need, spare
}

// capacity is the capacity row. Before the first install a node without room for the machines and the control
// plane's one more fails: the install would stop at a machine CAPMOX refuses, or build a control plane whose first
// update does. A node that holds those and not the groups' spare machines warns. After the install the row warns for
// what a run already placed: the machines run, and the row must not stop the apply that repairs them. It fails for a
// larger share of a maximum than a run has built (newShares), on a node that cannot hold it or whose memory is not known,
// and for a control plane the settings make larger than the one a run built (controlPlaneGrowth) on a node without the
// room: those machines are not placed yet, and the apply would stop at one CAPMOX refuses. Any other read that fails is a
// warning.
func (p Preflight) capacity(ctx context.Context) Check {
	in := p.Installation
	warn := func(msg string) Check { return Check{ID: "capacity", Status: CheckWarn, Message: msg} }
	newBounds, scales := in.newShares()
	mem, what, err := readMemory(ctx, p.CAPI, in.ID)
	if err != nil {
		msg := "Could not read " + what + " with " + pve.CAPITokenID + ", so whether the machines fit is not known: " + err.Error()
		if len(newBounds) > 0 {
			return Check{ID: "capacity", Status: CheckFail, Message: msg + ". A new maximum of a group that autoscales is not accepted without it."}
		}
		return warn(msg)
	}
	// For the maximum alone: with the VMs the portal's token sees as well (the tenants' and the separate sandbox cluster's),
	// and what a node keeps free for the protected VMs that fail over to it and for the nodes of customers' clusters that
	// do not run yet (pve.Service.HeldMem). A new maximum is refused while that cannot be read. Without a group that may
	// grow nothing of it is read: it can wait for the platform cluster, and an operator checks when that is away.
	all, held := mem, map[string]int64{}
	var heldErr error
	switch {
	case len(newBounds)+len(scales) == 0:
	case p.Portal == nil || p.Portal.C == nil:
		heldErr = errors.New("the portal's connection to Proxmox could not be opened")
	default:
		var rows []pve.ClusterResource
		if rows, held, heldErr = p.Portal.HeldMem(ctx); heldErr == nil {
			all, _, heldErr = readMemory(ctx, p.CAPI, in.ID, rows...)
		}
		if heldErr != nil {
			all, held = mem, map[string]int64{}
		}
		for node := range held { // less what the platform's own groups hold there already
			held[node] -= p.Portal.ReservedPlatformMemory[node] << 20
		}
	}
	planned, spare := in.PlannedMemoryMiB()
	largest, _ := in.memoryMiB(NodeGroup.ceiling)
	for _, g := range in.Spec.machineGroups() {
		for i, node := range g.Nodes {
			// What the autoscaler already runs above the minimum is taken, like the minimum.
			if runs := startsWith(all[node].names, in.machinePrefix(g.Name, node)); scaled(g) {
				planned[node] += max(runs-evenShare(g.floor(), len(g.Nodes), i), 0) * g.MemoryMiB
			}
		}
	}
	grows := map[string]string{} // node -> the control plane that grows there
	for i, c := range in.Spec.Clusters {
		if from, to := in.controlPlaneGrowth(i); to > 0 {
			grows[c.ControlPlane.Node] = fmt.Sprintf(" The settings take the control plane of %s from %d to %d machines there: an apply stops at this row until they fit.", in.Status.Clusters[i].Name, from, to)
		}
	}
	// Sandbox machines no run has built are not placed either: the row fails for them as for a control plane that grows.
	for _, node := range in.sandboxGrowth() {
		grows[node] += " The settings place sandbox machines there that no run has built yet: an apply stops at this row until they fit."
	}
	var short, tight, unknown, fits []string
	grown := false // a node is short where a control plane, the sandbox machines or a maximum grows
	for _, node := range slices.Sorted(maps.Keys(planned)) {
		m := mem[node]
		if m.total == 0 {
			msg := fmt.Sprintf("Node %s did not report its memory to %s, so whether the %s the settings place there fit is not known.", node, pve.CAPITokenID, gib(planned[node]))
			if newBounds[node] {
				short, grown = append(short, msg+" A new maximum of a group that autoscales is not accepted without it."), true
			} else {
				unknown = append(unknown, msg)
			}
			continue
		}
		room := max(m.total-m.others, 0) >> 20
		if int64(planned[node]) > room {
			short = append(short, fmt.Sprintf("Node %s: the settings place %s of memory there, and %s can be reserved (%s in the node, less %s configured for the other VMs and containers on it).",
				node, gib(planned[node]), gib(int(room)), gib(int(m.total>>20)), gib(int(m.others>>20)))+grows[node])
			grown = grown || grows[node] != "" || newBounds[node]
			continue
		}
		if heldErr != nil && newBounds[node] {
			short = append(short, fmt.Sprintf("Node %s: whether it has room for the maximum of the groups that autoscale is not known, because what is held there for customers could not be read: %v.", node, heldErr))
			grown = true
			continue
		}
		most := max(m.total-max(all[node].others, m.used-all[node].own)-held[node], 0) >> 20
		if lack := int64(largest[node]) - most; lack > 0 && newBounds[node] {
			short = append(short, fmt.Sprintf("Node %s has room for the minimum and not for the maximum of the groups that autoscale: %s short. The maximum is held on the node, also against customers' servers: lower it or make room.",
				node, gib(int(lack))))
			grown = true
			continue
		} else if lack > 0 && scales[node] {
			tight = append(tight, fmt.Sprintf("Node %s no longer has room for the maximum of the groups that autoscale: %s short. They may stop growing before it.", node, gib(int(lack))))
		}
		if int64(planned[node]+spare[node]) > room {
			tight = append(tight, fmt.Sprintf("Node %s holds the machines (%s of %s), and not the spare machine of every group on it as well (%s more): a change that replaces a group's machines there needs that room, or the new machine is refused and not tried again.",
				node, gib(planned[node]), gib(int(room)), gib(spare[node])))
			continue
		}
		fits = append(fits, fmt.Sprintf("%s: %s of %s", node, gib(planned[node]+spare[node]), gib(int(room))))
	}
	const how = " The count is the one made before each clone: the configured memory of every VM and container on the node, running or not, as " + pve.CAPITokenID +
		" lists them; a VM that token cannot see is not counted. The row fails on each machine of the settings and the one more a rolling update of the control plane makes; " +
		"the one more of each group on each of its nodes is counted too and only warns."
	// Memory inside a machine is not what this row counts, with one exception worth a line: the control plane of a
	// separate sandbox cluster is pods on the kamaji group, beside every tenant's control plane.
	if note := in.sandboxControlPlaneNote(); note != "" {
		tight = append(tight, note)
	}
	if len(short) == 0 && len(tight)+len(unknown) > 0 {
		return warn(strings.Join(append(tight, unknown...), "\n") + how)
	}
	if len(short) == 0 {
		return Check{ID: "capacity", Status: CheckOK, Message: "Every node has the memory for its machines and their spares during an update (" + strings.Join(fits, "; ") + ")." + how}
	}
	msg := strings.Join(append(append(short, tight...), unknown...), "\n") + "\nA machine that does not fit is refused and not tried again, at the install or at the first update of the control plane. " +
		"Use smaller or fewer machines, fewer control plane machines, another node, or free memory on the node (a stopped VM counts with its configured memory)." + how
	if in.Installed() && !grown {
		return warn(msg)
	}
	return Check{ID: "capacity", Status: CheckFail, Message: msg}
}

// newShares are the nodes where a group's share of its maximum takes more memory than a run has built, by its number of
// machines or by their size, and the nodes where a group may grow above its minimum at all. A lower share is not new: it
// must go through on a full node, and so must a Retry in the middle of a roll, every step of which reads the node again
// (rollApply).
func (in *Installation) newShares() (grow, scales map[string]bool) {
	grow, scales = map[string]bool{}, map[string]bool{}
	built := in.built()
	for _, g := range in.Spec.machineGroups() {
		if !scaled(g) {
			continue
		}
		had := built[g.Name].memoryOn(g.MemoryMiB)
		for i, node := range g.Nodes {
			most := evenShare(g.ceiling(), len(g.Nodes), i)
			if most*g.MemoryMiB > had[node].most && rollOf(in) == nil {
				grow[node] = true
			}
			if most > evenShare(g.floor(), len(g.Nodes), i) {
				scales[node] = true
			}
		}
	}
	return grow, scales
}

// sandboxControlPlaneNote warns, until the separate sandbox cluster is built, when the machines of the kamaji group
// are small against what its control plane takes there (sandboxControlPlaneMiB, not a request: a Kamaji control plane
// asks for nothing, so the scheduler places it anywhere and the machine runs out of memory later). "" otherwise.
// ponytail: a fixed share of the machine, not a read of what the group's pods use; read the nodes' metrics if this
// warns where there is room.
func (in *Installation) sandboxControlPlaneNote() string {
	if in.Spec.sandboxMode() != SandboxSeparate || len(in.Spec.Clusters) == 0 || (in.Status.Sandbox != nil && in.Status.Sandbox.BuiltAt != nil) {
		return ""
	}
	for _, g := range in.Spec.Clusters[0].NodeGroups {
		if g.Name == "kamaji" && g.MemoryMiB < 8*sandboxControlPlaneMiB {
			return fmt.Sprintf("The control plane of %s runs as pods on the kamaji group and takes about %s of a machine there, beside every tenant cluster's control plane (each about as much). "+
				"The group's machines have %s each. This row counts the memory of machines on a node, not of pods in a machine: give the kamaji group more memory if it already holds several control planes.",
				SandboxClusterName, gib(sandboxControlPlaneMiB), gib(g.MemoryMiB))
		}
	}
	return ""
}

// nodeMemory is one node's memory in bytes as CAPMOX counts it before a clone: the node's total, what the VMs and
// containers of others are configured with (running or not, templates left out), and what this installation's own are.
// used is what the node reports as in use, whoever uses it, names are the installation's own VMs there, and running those
// of them that run.
type nodeMemory struct {
	total, others, own, used int64
	names, running           []string
}

// machinePrefix starts the name of every machine of a group on one node.
func (in *Installation) machinePrefix(group, node string) string {
	cluster := ClusterName
	separate := in.Spec.sandboxMode() == SandboxSeparate
	if st := in.Status.Sandbox; st != nil && in.Spec.sandboxMode() == "" { // switched off, and still there
		separate = st.Placement == SandboxSeparate
	}
	if separate && (group == SandboxGroup || group == SandboxSystemGroup) {
		cluster = SandboxClusterName
	}
	return cluster + "-" + group + "-" + node + "-"
}

func startsWith(names []string, prefix string) (n int) {
	for _, name := range names {
		if strings.HasPrefix(name, prefix) {
			n++
		}
	}
	return n
}

// free is what a clone may still ask for, in MiB.
func (m nodeMemory) free() int { return int(max(m.total-m.others-m.own, 0) >> 20) }

// readMemory is the one read the capacity row and the roll share, with the CAPI token. what names the read that failed.
// more are the VMs another token lists, which count too, each VM once.
func readMemory(ctx context.Context, capi *pve.Client, id string, more ...pve.ClusterResource) (mem map[string]nodeMemory, what string, err error) {
	nodes, err := capi.Nodes(ctx)
	if err != nil {
		return nil, "the nodes' memory", err
	}
	vms, err := capi.ClusterResources(ctx, "vm")
	if err != nil {
		return nil, "the VMs", err
	}
	seen := map[int]bool{}
	for _, r := range vms {
		seen[r.VMID] = true
	}
	for _, r := range more {
		if !seen[r.VMID] {
			vms = append(vms, r)
		}
	}
	mem = map[string]nodeMemory{}
	for _, n := range nodes {
		mem[n.Node] = nodeMemory{total: n.MaxMem, used: n.Mem}
	}
	for _, r := range vms {
		if (r.Type != "qemu" && r.Type != "lxc") || r.Template == 1 {
			continue
		}
		m := mem[r.Node]
		if slices.Contains(strings.FieldsFunc(r.Tags, func(c rune) bool { return c == ';' || c == ',' || c == ' ' }), "pc-platform-"+id) {
			m.own += r.MaxMem
			m.names = append(m.names, r.Name)
			if r.Status == "running" {
				m.running = append(m.running, r.Name)
			}
		} else {
			m.others += r.MaxMem
		}
		mem[r.Node] = m
	}
	return mem, "", nil
}

// rollRoom decides, for a roll of the cluster's machines, where the one more machine a replacement makes first has
// room. Units are replaced one at a time, so each needs one spare of its own size and no more: the sum the capacity
// row warns about is never needed at once. short is the refusal for the control plane, which always makes one more
// machine first (a control plane of one cannot delete its only etcd member first); deleteFirst are the units
// ("group/node") whose node has no room, which then replace a machine by deleting it first. The memory is CAPMOX's
// count (readMemory, own machines included: they run); the boot store must also hold one more full disk. A store
// the token cannot read is not counted.
func rollRoom(ctx context.Context, capi *pve.Client, in *Installation) (short string, deleteFirst []string, err error) {
	if capi == nil {
		return "", nil, fmt.Errorf("the token of Cluster API is not stored")
	}
	mem, what, err := readMemory(ctx, capi, in.ID)
	if err != nil {
		return "", nil, fmt.Errorf("could not read %s with %s: %w", what, pve.CAPITokenID, err)
	}
	disk := map[string]int64{} // node -> free bytes on the boot store, when it could be read
	for _, u := range rollUnits(in.Spec.platformCluster()) {
		if u.Machines == 0 {
			continue
		}
		if _, ok := disk[u.Node]; !ok {
			disk[u.Node] = -1
			if stores, err := capi.NodeStorages(ctx, u.Node); err == nil {
				for _, s := range stores {
					if s.Storage == in.Spec.Storage.Boot {
						disk[u.Node] = s.Avail
					}
				}
			}
		}
		var why string
		switch m := mem[u.Node]; {
		case m.total == 0:
			why = fmt.Sprintf("node %s did not report its memory to %s", u.Node, pve.CAPITokenID)
		case m.free() < u.MemoryMiB:
			why = fmt.Sprintf("node %s can reserve %s more (%s in the node, less %s configured for this platform's machines and %s for the other VMs and containers), and one more machine of %s needs %s",
				u.Node, gib(m.free()), gib(int(m.total>>20)), gib(int(m.own>>20)), gib(int(m.others>>20)), u.Name, gib(u.MemoryMiB))
		case disk[u.Node] >= 0 && disk[u.Node] < int64(u.DiskGiB)<<30:
			why = fmt.Sprintf("store %s on node %s has %d GiB free, and one more machine of %s needs a disk of %d GiB", in.Spec.Storage.Boot, u.Node, disk[u.Node]>>30, u.Name, u.DiskGiB)
		default:
			continue
		}
		if u.Key == "" {
			short = "The control plane is replaced by making one more machine first, and " + why + ". Free memory or space on the node (a stopped VM counts " +
				"with its configured memory), then read the plan again. The control plane is never replaced by deleting its machine first."
		} else {
			deleteFirst = append(deleteFirst, u.Key)
		}
	}
	return short, deleteFirst, nil
}

// GrowthBlocking is why an apply of an installed platform cannot add the machines its plan lists: the capacity row's
// message when it fails, which after an install it does only for growth. nil when they fit, when the nodes cannot be
// read or without the CAPI token: stage 1 of the apply runs the same row and decides.
func (p Preflight) GrowthBlocking(ctx context.Context) []string {
	if p.CAPI == nil {
		return nil
	}
	if c := p.capacity(ctx); c.Status == CheckFail {
		return []string{c.Message}
	}
	return nil
}

// gib writes MiB as GiB, with one decimal when it is not whole.
func gib(mib int) string {
	if mib%1024 == 0 {
		return fmt.Sprintf("%d GiB", mib/1024)
	}
	return fmt.Sprintf("%.1f GiB", float64(mib)/1024)
}
