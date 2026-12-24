package platformlife

// autoscale.go — node autoscaling of the platform's machine groups (docs/managed-services.md, "Node autoscaling"): the
// settings of system, kamaji and dbaas, of the shared sandbox group and of the two groups of the separate sandbox
// cluster, what they render, and what a run does around the autoscaler.
//
// The cluster chart renders one cluster-autoscaler per cluster, beside that cluster's Cluster API objects: the
// platform cluster's on the seed, pc-sandbox's on the platform cluster. The run writes a minimum and a maximum; the
// autoscaler sizes the MachineDeployments between them, so everywhere a run counted the machines the settings name, it
// takes the live size of such a group (groupsOf).
//
// Once a cluster has had an autoscaled group its autoscaler stays (status.clusters[].autoscaler): only a start of it
// uncordons a node that an interrupted removal left.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const (
	groupKamaji  = "kamaji"
	autoscaleRow = "autoscale/" // the plan rows, one per group: autoscale/<group>
	// controlPlaneItem leads the items of stage 11 while it gives the hosted control planes their requests.
	controlPlaneItem = "control-plane/"
	// databaseChartKeepsMachine is the first database chart whose single-instance databases keep their machine.
	databaseChartKeepsMachine = "0.6.2"
	safeToEvict               = "cluster-autoscaler.kubernetes.io/safe-to-evict"
	removalTaint              = "ToBeDeletedByClusterAutoscaler" // on a node the autoscaler is emptying
	autoscalerDeploy          = ClusterName + "-autoscaler"
	nodeGroupLabel            = "proxcloud.io/node-group"

	pauseStall = 60 * time.Minute // how long a step of a roll, or new bounds, wait for the autoscaler to stop
	// requestsStall ends the wait for a hosted control plane that does not come up with its requests in so long: the run
	// goes on with the next one. The run succeeds all the same: the kamaji group grows and does not shrink, and the next
	// apply tries those that did not come up again.
	requestsStall = 30 * time.Minute
	// requestsAtOnce is how many hosted control planes are replaced at a time. One: to the scheduler the old ones take no
	// room, so it puts the second set of pods on a machine that is full, and what is evicted there first is another
	// customer's API.
	requestsAtOnce  = 1
	controlPlaneMiB = sandboxControlPlaneMiB // the memory requests of one hosted control plane pod, all containers
	controlPlaneCPU = 140                    // and its CPU requests, in thousandths, with the 5 of the chart's konnectivity
)

// Autoscale is a group's autoscale object. Absent (nil) in a PUT means "keep what is stored", because a console from
// before the field drops it: off is the explicit enabled false. While it is on the group's count is not read.
type Autoscale struct {
	Enabled bool `json:"enabled"`
	Min     int  `json:"min,omitempty"`
	Max     int  `json:"max,omitempty"`
}

// AutoscaleStatus is what a run built of a group that autoscales, or once did: then both are its count. Ready is the
// kamaji group's: every hosted control plane states the memory it needs, so the group may shrink. Nodes are the nodes
// the two were split over, comma-separated in the order of the settings, which decides who gets the remainder: other
// nodes give each node another share. MemoryMiB and Cores are the size of a machine then: the autoscaler makes machines of
// it until ArgoCD has synced another. All three are empty for a group of a fixed size.
type AutoscaleStatus struct {
	Min       int    `json:"min"`
	Max       int    `json:"max"`
	Ready     bool   `json:"ready,omitempty"`
	Nodes     string `json:"nodes,omitempty"`
	MemoryMiB int    `json:"memoryMiB,omitempty"`
	Cores     int    `json:"cores,omitempty"`
}

// nodeShare is the memory, in MiB, of a group's machines on one node at its minimum and at its maximum.
type nodeShare struct{ least, most int }

func sharesOf(nodes []string, least, most, memoryMiB int) map[string]nodeShare {
	out := map[string]nodeShare{}
	for i, node := range nodes {
		out[node] = nodeShare{evenShare(least, len(nodes), i) * memoryMiB, evenShare(most, len(nodes), i) * memoryMiB}
	}
	return out
}

// memoryOn is what a run built of the group on each node, none for a group of a fixed size. size stands in for a record
// without one.
func (a AutoscaleStatus) memoryOn(size int) map[string]nodeShare {
	if a.Nodes == "" {
		return nil
	}
	return sharesOf(strings.Split(a.Nodes, ","), a.Min, a.Max, cmp.Or(a.MemoryMiB, size))
}

func (a *Autoscale) on() bool { return a != nil && a.Enabled }

// floor and ceiling are the smallest and the largest number of machines the settings give a group; its count for a
// group of a fixed size.
func (a *Autoscale) floor(count int) int {
	if a.on() {
		return a.Min
	}
	return count
}

func (a *Autoscale) ceiling(count int) int {
	if a.on() {
		return a.Max
	}
	return count
}

func (g NodeGroup) floor() int           { return g.Autoscale.floor(g.Count) }
func (g NodeGroup) ceiling() int         { return g.Autoscale.ceiling(g.Count) }
func (m SandboxMachines) ceiling() int   { return m.Autoscale.ceiling(m.Count) }
func scaled(g NodeGroup) bool            { return g.Autoscale.on() }
func autoscales(groups []NodeGroup) bool { return slices.ContainsFunc(groups, scaled) }
func (in *Installation) autoscaler() bool {
	return len(in.Status.Clusters) > 0 && in.Status.Clusters[0].Autoscaler
}
func renderGroup(g NodeGroup) RenderNodeGroup {
	r := RenderNodeGroup{Name: g.Name, Nodes: g.Nodes, Count: g.floor(), Cores: g.Cores, MemoryMiB: g.MemoryMiB, DiskGiB: g.DiskGiB}
	if g.Autoscale.on() {
		r.Max = g.Autoscale.Max
	}
	return r
}

// evenShare is the part of n that node i of nodes gets, as the chart splits machineCount: the first take the remainder.
func evenShare(n, nodes, i int) int {
	share := n / nodes
	if i < n%nodes {
		share++
	}
	return share
}

// checkSize is the rule of a group's size: a machine on every chosen node, so that no node that holds volumes of the
// platform is left without one, and at most maxGroupCount.
func checkSize(bad func(string, ...any), f string, a *Autoscale, count, nodes int) {
	nodes = max(nodes, 1)
	switch {
	case !a.on():
		if count < nodes || count > maxGroupCount {
			bad("%s.count %d: at least one machine per chosen node, at most %d", f, count, maxGroupCount)
		}
	case a.Min < nodes:
		bad("%s.autoscale.min %d: at least one machine per chosen node (%d)", f, a.Min, nodes)
	case a.Max < a.Min || a.Max > maxGroupCount:
		bad("%s.autoscale.max %d: min (%d) or more, at most %d", f, a.Max, a.Min, maxGroupCount)
	}
}

// KeepAutoscale makes a spec sent for an installed platform keep the stored autoscale object of every group that names
// none. It runs after KeepMachines and KeepSandbox.
func KeepAutoscale(old, next *Spec) {
	keep := func(to **Autoscale, from *Autoscale) {
		if *to == nil {
			*to = from
		}
	}
	for i := range min(len(old.Clusters), len(next.Clusters)) {
		for j := range next.Clusters[i].NodeGroups {
			g := &next.Clusters[i].NodeGroups[j]
			for _, o := range old.Clusters[i].NodeGroups {
				if o.Name == g.Name {
					keep(&g.Autoscale, o.Autoscale)
				}
			}
		}
	}
	if o, n := old.Sandbox, next.Sandbox; o != nil && next.sandboxMode() != "" {
		keep(&n.Autoscale, o.Autoscale)
		if n.System != nil && o.System != nil {
			keep(&n.System.Autoscale, o.System.Autoscale)
		}
	}
}

// AutoscaleProblems is why the installation's BOM cannot autoscale a group the settings ask it for, or nil. The record
// alone cannot say it: the save and the Check's spec row both ask here, as for SandboxProblems.
func (in *Installation) AutoscaleProblems() []string {
	bom, err := bomOf(in)
	if err != nil || len(in.Spec.Clusters) == 0 {
		return nil
	}
	var out []string
	check := func(groups []NodeGroup, chart string) {
		for _, g := range groups {
			if scaled(g) && !kamaji.ChartHasAutoscale(chart) {
				out = append(out, fmt.Sprintf("node group %s: autoscale: the platform's BOM (release %s) names cluster chart %s, which has no node autoscaler: it needs chart %s or newer. "+
					"Upgrade the platform first, then turn it on", g.Name, bom.Release, chart, kamaji.AutoscaleChartVersion))
			}
		}
	}
	check(in.Spec.platformCluster().NodeGroups, ClusterChartVersion(bom))
	if in.Spec.sandboxMode() == SandboxSeparate {
		check(in.Spec.sandboxGroups(), bom.TenantCharts.Kubernetes.Version)
	}
	return out
}

// versionAtLeast compares chart versions x.y.z; a pre-release or a build counts as x.y.z, and what is no version is
// below every one.
func versionAtLeast(v, least string) bool {
	v, _, _ = strings.Cut(v, "+")
	v, _, _ = strings.Cut(v, "-")
	a, b, c, err := kamaji.ParseVersion(v)
	x, y, z, _ := kamaji.ParseVersion(least)
	return err == nil && slices.Compare([]int{a, b, c}, []int{x, y, z}) >= 0
}

// built is what runs built of the autoscaled groups, of the platform cluster and of the separate sandbox cluster: a
// group is named once in the two.
func (in *Installation) built() map[string]AutoscaleStatus {
	out := map[string]AutoscaleStatus{}
	if len(in.Status.Clusters) > 0 {
		maps.Copy(out, in.Status.Clusters[0].Autoscale)
	}
	if st := in.Status.Sandbox; st != nil {
		maps.Copy(out, st.Autoscale)
	}
	return out
}

// autoscaledOnce reports a group that autoscales or did. What it needed then stays: the annotation that keeps the pods
// of the object stores on their machine, and the memory requests of the hosted control planes. Taking either away
// again would restart them once more.
func (in *Installation) autoscaledOnce(group string) bool {
	_, once := in.built()[group]
	return once || slices.ContainsFunc(in.Spec.machineGroups(), func(g NodeGroup) bool { return g.Name == group && scaled(g) })
}

// builtAutoscale is the record after a run built groups: what each autoscaled group runs between, and the count of a
// group that did autoscale. nil for a cluster that never had one, as every record before.
func builtAutoscale(groups []NodeGroup, had map[string]AutoscaleStatus) map[string]AutoscaleStatus {
	out := map[string]AutoscaleStatus{}
	for _, g := range groups {
		if h, once := had[g.Name]; once || scaled(g) {
			s := AutoscaleStatus{Min: g.floor(), Max: g.ceiling(), Ready: h.Ready && scaled(g), Nodes: splitOver(g)}
			if scaled(g) {
				s.MemoryMiB, s.Cores = g.MemoryMiB, g.Cores
			}
			out[g.Name] = s
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// splitOver is AutoscaleStatus.Nodes of a group's settings.
func splitOver(g NodeGroup) string {
	if !scaled(g) {
		return ""
	}
	return strings.Join(g.Nodes, ",")
}

// holdsMemory reports an installation that has, or once had, a group that autoscales: only then does a run write
// config.reservedPlatformMemory.
func (in *Installation) holdsMemory() bool {
	return in.autoscaler() || (in.Status.Sandbox != nil && in.Status.Sandbox.Autoscaler) || autoscales(in.Spec.machineGroups())
}

// reservedMemory is SandboxSite.ReservedMemory: the memory the autoscaled groups may take on each node above what runs at
// their minimum. By the settings or by what a run built, in memory and not in machines: the larger maximum over the
// smaller minimum, since the autoscaler goes by the built limits and machine size until the new ones are recorded. A group
// the settings dropped (sandboxes switched off) keeps what was built until its machines are gone and the record with
// them: that may still be refused. Empty, not nil, when none does.
//
// The minimum is left out because its machines run, and a node counts what runs on it. mem is what runs there now, and only
// a machine that does is left out: one of the minimum that is still to be made holds its room like the others. That goes
// for the end of a run too, which waits for the group's minimum and not for each node's share of it, and after a roll not
// for a minimum the autoscaler has yet to reach.
// ponytail: such a machine counts twice once it runs, until the next run writes the hold again.
func (in *Installation) reservedMemory(mem map[string]nodeMemory) map[string]int {
	out, built, groups := map[string]int{}, in.built(), in.Spec.machineGroups()
	for _, name := range slices.Sorted(maps.Keys(built)) {
		if !slices.ContainsFunc(groups, func(g NodeGroup) bool { return g.Name == name }) {
			groups = append(slices.Clone(groups), NodeGroup{Name: name, MemoryMiB: built[name].MemoryMiB})
		}
	}
	for _, g := range groups {
		had := built[g.Name].memoryOn(g.MemoryMiB)
		if !scaled(g) && had == nil {
			continue
		}
		hold := sharesOf(g.Nodes, g.floor(), g.ceiling(), g.MemoryMiB)
		for node, h := range had {
			if s, both := hold[node]; both {
				h = nodeShare{min(h.least, s.least), max(h.most, s.most)}
			}
			hold[node] = h
		}
		size := min(g.MemoryMiB, cmp.Or(built[g.Name].MemoryMiB, g.MemoryMiB))
		for node, h := range hold {
			h.least = min(h.least, size*startsWith(mem[node].running, in.machinePrefix(g.Name, node)))
			if h.most > h.least {
				out[node] += h.most - h.least
			}
		}
	}
	return out
}

// reserveMemory writes m as config.reservedPlatformMemory of the installation's Proxmox provider: the portal's placement
// then keeps that memory free on each node. A run writes it before the maximum (holdMemory), so that nothing takes the room
// in between, and again at its end, when what a lower maximum gives back is free. A platform without such a group has
// nothing to write, unless the provider still holds something: a run that stopped right after holdMemory has left no
// record of it. m nil is reservedMemory of what runs now.
func (x *acq) reserveMemory(ctx context.Context, m map[string]int) error {
	if x.r.SandboxSite == nil || (!x.in.holdsMemory() && len(x.es.PVEConfig().ReservedPlatformMemory) == 0) {
		return nil
	}
	if m == nil {
		// With the portal's token as well: it lists the machines of the separate sandbox cluster.
		rows, err := x.portal.ClusterResources(ctx, "vm")
		if err != nil {
			return classify(CodeCapacityShort, err)
		}
		mem, _, err := readMemory(ctx, x.capi, x.in.ID, rows...)
		if err != nil {
			return classify(CodeCapacityShort, err)
		}
		m = x.in.reservedMemory(mem)
	}
	return sandboxSiteErr(x.r.SandboxSite(ctx, x.in, &SandboxSite{ReservedMemory: m}))
}

// placing runs fn under the place lock of the installation's Proxmox provider.
func (x *acq) placing(ctx context.Context, fn func() error) error {
	if x.r.PlaceLock == nil {
		return fn()
	}
	release, ok, err := x.r.PlaceLock(ctx, x.in.ServiceID)
	if err != nil {
		return transient(CodeCapacityShort, fmt.Errorf("the lock of the provider's placements: %w", err))
	}
	if !ok {
		return waiting(CodeCapacityShort, "Another cluster or server is being placed on the provider. The run goes on when that is done.")
	}
	defer release()
	return fn()
}

// holdMemory is the start of stage 7, once for a run: the capacity check of stage 1 again and what it allows written on
// the provider (reserveMemory), under the lock every placement of a customer's cluster or server takes. A customer may
// have been given the room since stage 1, and is not given it any more after this.
func (x *acq) holdMemory(ctx context.Context) error {
	if !x.in.holdsMemory() || x.receipt().MemoryHeld {
		return nil
	}
	if err := x.placing(ctx, func() error {
		if x.r.Capacity != nil {
			short, err := x.r.Capacity(ctx, x.in)
			if err != nil {
				return classify(CodeCapacityShort, err)
			}
			if len(short) > 0 {
				return permanent(CodeCapacityShort, "The nodes have no room for the settings now. Nothing of the platform cluster was changed. %s", clip(strings.Join(short, " ")))
			}
		}
		if err := x.check(ctx); err != nil {
			return err
		}
		return x.reserveMemory(ctx, nil)
	}); err != nil {
		return err
	}
	return x.recordReceipt(ctx, func(r *StageReceipt, _ *Installation, _ *Secrets) { r.MemoryHeld = true })
}

// recordAutoscale writes builtAutoscale for the platform cluster, at the end of stage 7.
func (x *acq) recordAutoscale(ctx context.Context) error {
	cur := x.in.Status.Clusters[0].Autoscale
	next := builtAutoscale(x.in.Spec.platformCluster().NodeGroups, cur)
	if maps.Equal(cur, next) {
		return nil
	}
	return x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) { in.Status.Clusters[0].Autoscale = next })
}

// autoscaleValues adds to a node group's chart values what makes it an autoscaled one. The chart splits both numbers
// over the group's nodes as it splits machineCount.
//
// The groups whose machines join behind the unsecured taint get times of their own: a new machine takes no pod for at
// least sandboxUnsecuredMinutes. By its defaults the autoscaler counts it as unneeded from its registration on, and
// would remove it at the moment it becomes usable.
func autoscaleValues(g RenderNodeGroup, ng map[string]any) {
	if g.Max == 0 {
		return
	}
	ng["autoscale"], ng["machineCountMin"], ng["machineCountMax"] = true, g.Count, g.Max
	if g.Name == SandboxGroup || g.Name == SandboxSystemGroup {
		ng["autoscalingOptions"] = map[string]any{"maxnodeprovisiontime": "45m", "maxnodestartuptime": "45m", "scaledownunneededtime": "60m"}
	}
}

// keepCustomPods is the autoscaler's argument that keeps the machine of every pod whose controller is no built-in one:
// a running sandbox, whenever it was started, and an instance of PostgreSQL, FerretDB or Kafka. The platform's two
// autoscalers have it; the chart's default for customer clusters does not.
const keepCustomPods = "skip-nodes-with-custom-controller-pods"

// platformAutoscaler is the chart's autoscaler block for the platform cluster.
func platformAutoscaler(in RenderInput) map[string]any {
	args := map[string]any{keepCustomPods: "true", "max-graceful-termination-sec": "1800"} // CloudNativePG may take that long to stop an instance
	if in.Sandbox != nil && in.Sandbox.Mode == SandboxShared {
		args["startup-taint"] = UnsecuredTaintKey
	}
	if in.Cluster.HoldKamaji {
		args["scale-down-enabled"] = "false"
	}
	return map[string]any{"enabled": true, "paused": in.Cluster.Paused, "extraArgs": args}
}

// groupLive is what runs of one node group, summed over its MachineDeployments.
type groupLive struct {
	Nodes           map[string]int // Proxmox node -> the replicas its MachineDeployment asks for
	Replicas, Ready int
	Settled         bool
	Current         bool     // Settled but for ready and available, which no node is before stage 9 installs Cilium
	moving          []string // the MachineDeployments that have not settled
}

// ownerState reads a MachineDeployment or a KubeadmControlPlane: the replicas it asks for (-1: none named), whether it
// has seen its last change and counts as many replicas, all up to date (current), and besides ready and available
// (settled), and the counts for a message.
func ownerState(owner map[string]any) (want int, current, settled bool, counts string) {
	num := func(path ...string) int {
		if f, ok := dig(owner, path...).(float64); ok {
			return int(f)
		}
		return -1
	}
	want = num("spec", "replicas")
	settled = owner != nil && want >= 0 && num("metadata", "generation") >= 0 && num("metadata", "generation") == num("status", "observedGeneration")
	current = settled
	for _, f := range []string{"replicas", "upToDateReplicas", "readyReplicas", "availableReplicas"} {
		n := max(num("status", f), 0) // Cluster API leaves a zero count out
		if settled = settled && n == want; f == "replicas" || f == "upToDateReplicas" {
			current = current && n == want
		}
		counts += fmt.Sprintf(", %d %s", n, strings.TrimSuffix(f, "Replicas"))
	}
	return want, current, settled, counts
}

// groupsOf sums the MachineDeployments of a cluster by node group.
func groupsOf(cluster string, mds []map[string]any) map[string]groupLive {
	out := map[string]groupLive{}
	for _, md := range mds {
		group, name := str(md, "metadata", "labels", nodeGroupLabel), str(md, "metadata", "name")
		g, seen := out[group]
		if !seen {
			g = groupLive{Nodes: map[string]int{}, Settled: true, Current: true}
		}
		want, current, settled, _ := ownerState(md)
		ready, _ := dig(md, "status", "readyReplicas").(float64)
		g.Nodes[strings.TrimPrefix(name, cluster+"-"+group+"-")] = max(want, 0)
		g.Replicas, g.Ready = g.Replicas+max(want, 0), g.Ready+int(ready)
		g.Current = g.Current && current
		if !settled {
			g.Settled, g.moving = false, append(g.moving, name)
		}
		out[group] = g
	}
	return out
}

// platformGroups and sandboxClusterGroups read the live groups of the platform cluster (on the seed) and of the
// separate sandbox cluster (on the platform cluster).
func platformGroups(ctx context.Context, seed *kamajik8s.Client) (map[string]groupLive, error) {
	mds, err := seed.ListMachineDeployments(ctx, ClusterName, clusterSelector+","+nodeGroupLabel)
	if err != nil && !kamajik8s.NotFound(err) {
		return nil, classify(CodeSeedAPIUnreachable, err)
	}
	return groupsOf(ClusterName, mds), nil
}

func sandboxClusterGroups(ctx context.Context, wl *kamajik8s.Client) (map[string]groupLive, error) {
	mds, err := sandboxDeployments(ctx, wl)
	return groupsOf(SandboxClusterName, mds), err
}

func sandboxDeployments(ctx context.Context, wl *kamajik8s.Client) ([]map[string]any, error) {
	mds, err := wl.ListMachineDeployments(ctx, SandboxClusterName, nodeGroupLabel)
	if err != nil && !kamajik8s.NotFound(err) {
		return nil, classify(CodeWorkloadUnreachable, err)
	}
	return mds, nil
}

// machinesOf is how many machines groups have when nothing is on its way: the count of a fixed group, and what the
// autoscaler asks for of the others, at least their minimum. unsettled names the groups on their way:
// autoscaled ones, and fixed ones whose machines are being built or replaced by ones of another size. ready asks the
// machines of an autoscaled group to be Ready as well. The platform cluster's are not asked: on a first install no node
// is Ready before stage 9 installs Cilium, and an apply that repairs Cilium has to get there.
func machinesOf(groups []NodeGroup, live map[string]groupLive, ready bool) (total int, unsettled []string) {
	for _, g := range groups {
		if !scaled(g) {
			total += g.Count
			if l, seen := live[g.Name]; seen && !l.Current {
				unsettled = append(unsettled, g.Name+" (machines being built or replaced)")
			}
			continue
		}
		l := live[g.Name]
		total += max(l.Replicas, g.floor())
		if !l.Current || ready && !l.Settled || l.Replicas < g.floor() {
			unsettled = append(unsettled, fmt.Sprintf("%s (%d of %d machines ready)", g.Name, l.Ready, max(l.Replicas, g.floor())))
		}
	}
	return total, unsettled
}

// maxBelowLive is why the maximum of g may not be built, or nil: a node runs more machines of the group than its share
// of it. The autoscaler could never remove one there (Cluster API's size would stay above the maximum), and it would
// empty the machine again and again; the platform has no later pass that lowers a share as machines leave.
func maxBelowLive(g NodeGroup, live groupLive) []string {
	if !scaled(g) {
		return nil
	}
	var out []string
	for i, node := range g.Nodes {
		if share := evenShare(g.Autoscale.Max, len(g.Nodes), i); live.Nodes[node] > share {
			out = append(out, fmt.Sprintf("Node %s runs %d machines of group %s and its share of the new maximum is %d. Lower the minimum first, wait until the autoscaler has removed "+
				"what is not needed, then lower the maximum.", node, live.Nodes[node], g.Name, share))
		}
	}
	return out
}

// rebounds reports a group that is to autoscale otherwise than a run built it: only then does what runs on the site
// decide whether the settings may be applied. A kamaji group that waits for its control planes alone, and a group that
// is switched off, ask nothing of the site: an apply that repairs the platform must not need it to answer.
func (in *Installation) rebounds(g NodeGroup) bool { return scaled(g) && !in.asBuilt(g) }

// asBuilt reports a group whose settings are what the last run built.
func (in *Installation) asBuilt(g NodeGroup) bool {
	had, once := in.built()[g.Name]
	return once && had.Min == g.floor() && had.Max == g.ceiling() && had.Nodes == splitOver(g) && !resized(had, g)
}

// resized reports an autoscaled group whose machines get another size than the ones a run built.
func resized(had AutoscaleStatus, g NodeGroup) bool {
	return scaled(g) && (had.MemoryMiB != 0 && had.MemoryMiB != g.MemoryMiB || had.Cores != 0 && had.Cores != g.Cores)
}

// AutoscaleRead is what the site says about a change of the autoscale settings: read for the plan (Plan.NeedAutoscale)
// and again in stage 1 of the run.
type AutoscaleRead struct {
	err    string // what could not be read
	groups map[string]groupLive
	// oldClusters and oldDatabases are the hosted clusters and the databases on a chart from before autoscaling.
	oldClusters, oldDatabases []string
	controlPlanes             []int // the replicas of each hosted control plane
}

// ReadAutoscale reads the live groups on the seed and, on the platform cluster, the tenants' Applications.
func ReadAutoscale(ctx context.Context, in *Installation, seed, wl *kamajik8s.Client) AutoscaleRead {
	r := AutoscaleRead{}
	fail := func(what string, err error) AutoscaleRead {
		r.err = what + " could not be read"
		if err != nil {
			r.err += " (" + clip(err.Error()) + ")"
		}
		r.err += "; read the plan again"
		return r
	}
	if seed == nil || wl == nil {
		return fail("the API of the seed or of the platform cluster", nil)
	}
	groups, err := platformGroups(ctx, seed)
	if err != nil {
		return fail("the machines of the platform cluster", err)
	}
	if in.Spec.sandboxMode() == SandboxSeparate {
		own, err := sandboxClusterGroups(ctx, wl)
		if err != nil {
			return fail("the machines of the sandbox cluster", err)
		}
		maps.Copy(groups, own)
	}
	r.groups = groups
	apps, err := wl.ListApplications(ctx, argoNamespace, tenantSelector)
	if err != nil && !kamajik8s.NotFound(err) {
		return fail("the tenant clusters and databases", err)
	}
	bom, err := bomOf(in)
	if err != nil {
		return fail("the platform's BOM", err)
	}
	for _, a := range apps {
		name, version := str(a, "metadata", "name"), str(a, "spec", "source", "targetRevision")
		switch str(a, "spec", "source", "chart") {
		case bom.TenantCharts.Kubernetes.Name:
			if !kamaji.ChartHasAutoscale(version) {
				r.oldClusters = append(r.oldClusters, name)
			}
			n, _ := dig(a, "spec", "source", "helm", "valuesObject", "kamajiControlPlane", "replicas").(float64)
			r.controlPlanes = append(r.controlPlanes, max(int(n), 1))
		case bom.TenantCharts.Database.Name:
			// The pods of these three have a controller of their own kind: keepCustomPods covers them, whatever the chart.
			own := slices.Contains([]string{"postgresql", "ferretdb", "kafka"}, str(a, "spec", "source", "helm", "valuesObject", "engine"))
			if !own && !versionAtLeast(version, databaseChartKeepsMachine) {
				r.oldDatabases = append(r.oldDatabases, name)
			}
		}
	}
	if in.Spec.sandboxMode() == SandboxSeparate {
		r.controlPlanes = append(r.controlPlanes, 1)
	}
	return r
}

// kamajiRoom is why the hosted control planes, once they state what they need, do not fit the kamaji group at its
// maximum ("": they do). Counted are their pods and, because Kamaji starts a second set before it stops the first,
// the pods of the largest once more (requestsAtOnce), machine by machine, in nine tenths of a machine's memory. etcd is the
// number of members of the tenants' etcd beside them; one alone requests no memory and is not counted.
func kamajiRoom(g NodeGroup, replicas []int, etcd int) string {
	replicas = slices.Clone(replicas)
	slices.SortFunc(replicas, func(a, b int) int { return b - a })
	pods := 0
	for i := range max(len(replicas), requestsAtOnce) {
		n := 1
		if i < len(replicas) {
			n = replicas[i]
			pods += n
		}
		if i < requestsAtOnce {
			pods += n
		}
	}
	planes, beside := pods, ""
	if etcd > 1 { // in control planes, rounded up
		pods += (etcd*etcdMemberMiB + controlPlaneMiB - 1) / controlPlaneMiB
		beside = fmt.Sprintf(" and %d etcd members", etcd)
	}
	memory := g.MemoryMiB * 9 / 10 / controlPlaneMiB
	cpu := g.Cores * 1000 / controlPlaneCPU
	holds := g.ceiling() * min(memory, cpu)
	if pods <= holds {
		return ""
	}
	need, have := gib(pods*controlPlaneMiB), gib(holds*controlPlaneMiB)
	if cpu < memory {
		need, have = fmt.Sprintf("%.1f CPU cores", float64(pods*controlPlaneCPU)/1000), fmt.Sprintf("%.1f", float64(holds*controlPlaneCPU)/1000)
	}
	most, more, gap := "", "Add machines to the group", ""
	if scaled(g) {
		most, more = " at its maximum", "Raise the maximum"
	}
	if g.floor() == 1 {
		gap = ", and while the only one is replaced every tenant API server is away, for minutes"
	}
	return fmt.Sprintf("%d control planes%s need %s and the group holds %s%s. %s. Larger machines also help, but an apply replaces the ones that run%s.", planes, beside, need, have, most, more, gap)
}

// autoscaleChanges are the plan rows autoscale/<group> of an installed platform: the groups whose settings differ from
// what a run built, and the kamaji group while a hosted control plane still states no memory. r is nil when the site
// was not read: then no row blocks, and none says what runs now.
func (in *Installation) autoscaleChanges(r *AutoscaleRead) []PlanChange {
	if !in.Installed() || len(in.Spec.Clusters) == 0 || len(in.Status.Clusters) == 0 {
		return nil
	}
	built, own := in.built(), in.Spec.sandboxMode() == SandboxSeparate
	// The sandbox cluster takes the BOM's cluster chart for the first group that needs it (sandboxAccess's record).
	moves := own && in.Status.Sandbox != nil && in.Status.Sandbox.ChartVersion != "" && !kamaji.ChartHasAutoscale(in.Status.Sandbox.ChartVersion)
	var out []PlanChange
	for _, g := range in.Spec.machineGroups() {
		had, once := built[g.Name]
		pending := g.Name == groupKamaji && scaled(g) && !had.Ready
		if (!once && !scaled(g)) || (in.asBuilt(g) && !pending) {
			continue
		}
		size := func(lo, hi int) string {
			if lo == hi {
				return fmt.Sprintf("%d machines", lo)
			}
			return fmt.Sprintf("%d to %d machines", lo, hi)
		}
		c := PlanChange{Cluster: ClusterName, Name: autoscaleRow + g.Name, To: size(g.floor(), g.ceiling()), Class: ClassChart, Stage: stageCluster}
		sandbox := g.Name == SandboxGroup || g.Name == SandboxSystemGroup
		if own && sandbox {
			c.Cluster, c.Stage = SandboxClusterName, stageWorkloadPlatform
		}
		if once {
			c.From = size(had.Min, had.Max)
		}
		// Turned on, or given another maximum.
		changed := !once || had.Nodes == "" || had.Max != g.ceiling()
		var blocking []string
		if !scaled(g) {
			now := ""
			if r != nil && r.err == "" {
				now = fmt.Sprintf(" %d run now.", r.groups[g.Name].Replicas)
			}
			c.Impact = fmt.Sprintf("The group becomes %d machines, spread evenly over its nodes.%s Machines above that are drained and removed; Cluster API chooses them, whatever runs there.", g.Count, now)
			if g.Name == SandboxGroup {
				c.Impact += " A running sandbox on a removed machine is lost."
			}
			out = append(out, c)
			continue
		}
		replaced := "No machine is replaced by this apply."
		if resized(had, g) {
			machine := func(memoryMiB, cores int) string {
				if had.Cores == 0 || had.Cores == g.Cores {
					return " of " + gib(memoryMiB)
				}
				return fmt.Sprintf(" of %d cores and %s", cores, gib(memoryMiB))
			}
			c.From, c.To = c.From+machine(had.MemoryMiB, had.Cores), c.To+machine(g.MemoryMiB, g.Cores)
			replaced = "Its machines are replaced by ones of the new size."
		}
		c.Impact = fmt.Sprintf("The group runs between %d and %d machines. Machines are added when pods do not fit and removed when they are not needed. %s The memory "+
			"up to the maximum is held on its nodes, also against customers' servers and clusters.", g.Autoscale.Min, g.Autoscale.Max, replaced)
		if had.Nodes != "" && had.Nodes != splitOver(g) {
			c.Impact += " Both are split again over its nodes: " + strings.Join(g.Nodes, ", ") + ". A larger maximum gives each node a larger share."
			if gone := slices.DeleteFunc(strings.Split(had.Nodes, ","), func(n string) bool { return slices.Contains(g.Nodes, n) }); len(gone) > 0 {
				c.Impact += " Its machines on " + strings.Join(gone, ", ") + " are drained and removed."
				if g.Name == SandboxGroup {
					c.Impact += " A running sandbox on them is lost."
				}
			}
		}
		switch {
		case g.Name == groupKamaji:
			if pending {
				c.Impact += " Each tenant API server is replaced once by one with a memory request, one after the other; the old one leaves the load balancer before it stops. The group can grow meanwhile and shrinks only when all are done."
			}
			c.Impact += " A machine is removed only when no tenant API server runs on it."
			if r != nil && pending && changed && len(r.oldClusters) > 0 {
				blocking = append(blocking, fmt.Sprintf("%d clusters run a cluster chart older than %s, whose control planes cannot state the memory they need: %s. Update them first.",
					len(r.oldClusters), kamaji.AutoscaleChartVersion, clip(strings.Join(r.oldClusters, ", "))))
			}
		case g.Name == GroupSystem:
			c.Impact += " Its machines answer for the load balancer addresses: one that is added can disturb every address for some seconds, so choose a minimum that rarely needs more."
			if !once && in.Spec.ObjectStore.enabled() {
				c.Impact += " Both object stores restart once."
			}
		case g.Name == GroupDBaaS:
			c.Impact += " A machine with an instance of PostgreSQL, FerretDB or Kafka, or with a MariaDB of one instance, is not removed."
			if r != nil && len(r.oldDatabases) > 0 {
				c.Impact += fmt.Sprintf(" Not protected, because their database chart is older than %s: %s. Update them first, or they can be restarted on another machine.",
					databaseChartKeepsMachine, clip(strings.Join(r.oldDatabases, ", ")))
			}
		case g.Name == SandboxGroup:
			c.Impact += " A new machine takes sandboxes after about 25 to 45 minutes. The autoscaler removes no machine with a running sandbox."
		case sandbox:
			c.Impact += " No sandbox runs on this group. A new machine takes pods after about 25 to 45 minutes."
		}
		if moves && (sandbox || g.Name == groupKamaji) {
			moves = false // said once
			c.Impact += " The cluster " + SandboxClusterName + " moves to the cluster chart of this release with it. That replaces the pods of its control plane once: requests to its API can fail for some seconds. " +
				"None of its machines is replaced."
		}
		switch {
		case r == nil || !in.rebounds(g):
		case r.err != "":
			// A Retry in the middle of a roll may be what brings the platform's API back, and every step of the roll reads what
			// runs before it writes the maximum (pauseAutoscaler).
			if rollOf(in) == nil {
				blocking = append(blocking, r.err)
			}
		default:
			// Smaller machines hold fewer control planes, as a lower maximum does.
			if g.Name == groupKamaji && (changed || g.MemoryMiB < had.MemoryMiB || g.Cores < had.Cores) {
				if why := kamajiRoom(g, r.controlPlanes, in.Spec.etcdMembers()); why != "" {
					blocking = append(blocking, why)
				}
			}
			blocking = append(blocking, maxBelowLive(g, r.groups[g.Name])...)
		}
		c.Blocking = strings.Join(blocking, " ")
		out = append(out, c)
	}
	return out
}

// NeedAutoscale completes the rows autoscale/<group> with the site's read: what runs now, and every reason that blocks.
// read is called once, and only when the plan has such a row.
func (p *Plan) NeedAutoscale(in *Installation, read func() AutoscaleRead) {
	row := func(c PlanChange) bool { return strings.HasPrefix(c.Name, autoscaleRow) }
	if !slices.ContainsFunc(p.Changes, row) {
		return
	}
	r := read()
	p.Changes = slices.DeleteFunc(p.Changes, row)
	for _, c := range in.autoscaleChanges(&r) {
		if p.Changes = append(p.Changes, c); c.Blocking != "" {
			p.Blocking = append(p.Blocking, c.Name+": "+c.Blocking)
		}
	}
}

// autoscaleChecks is the end of stage 1: the reasons the plan blocks a change of the autoscale settings for, read
// again. The run that meets one has written nothing (x.unchanged).
func (x *acq) autoscaleChecks(ctx context.Context) error {
	if x.run.Part != "" || len(x.in.autoscaleChanges(nil)) == 0 || !slices.ContainsFunc(x.in.Spec.machineGroups(), x.in.rebounds) {
		return nil
	}
	seed, err := x.seed()
	if err != nil {
		return err
	}
	wl, err := x.workload(ctx, seed)
	if err != nil {
		return err
	}
	r := ReadAutoscale(ctx, x.in, seed, wl)
	if r.err != "" && rollOf(x.in) == nil {
		return transient(CodeWorkloadUnreachable, errors.New(r.err))
	}
	for _, c := range x.in.autoscaleChanges(&r) {
		if c.Blocking != "" {
			x.unchanged = true
			return permanent(CodePreflightFailed, "%s: %s Nothing was changed.", c.Name, clip(c.Blocking))
		}
	}
	return nil
}

// narrows reports a group that may grow above its next share of the maximum on a node: a MachineDeployment carries a larger
// limit, or is of a node the settings no longer name. Such an apply stops the autoscaler first (cluster,
// pauseAutoscaler). Asked of the live objects and not of the record, which a run that failed after ArgoCD had synced its
// limits did not write.
// ponytail: limits an earlier run wrote on the Application and ArgoCD has yet to sync are not seen. Read the Application's
// maxima as well if that shows.
func narrows(g NodeGroup, mds []map[string]any) bool {
	return scaled(g) && slices.ContainsFunc(mds, func(md map[string]any) bool {
		if str(md, "metadata", "labels", nodeGroupLabel) != g.Name || str(md, "metadata", "deletionTimestamp") != "" {
			return false
		}
		share := 0 // of a node the settings no longer name
		if i := slices.Index(g.Nodes, strings.TrimPrefix(str(md, "metadata", "name"), ClusterName+"-"+g.Name+"-")); i >= 0 {
			share = evenShare(g.Autoscale.Max, len(g.Nodes), i)
		}
		most, err := strconv.Atoi(str(md, "metadata", "annotations", kamaji.AnnotationMaxSize))
		return err == nil && most > share // without the annotation no autoscaler sizes it
	})
}

// leftBehind names the live MachineDeployments the settings do not name: of a node that left its group, or of a group
// that is gone.
func leftBehind(groups []NodeGroup, live map[string]groupLive) []string {
	var out []string
	for name, l := range live {
		for node := range l.Nodes {
			if !namesNode(groups, name, node) {
				out = append(out, name+" on node "+node)
			}
		}
	}
	slices.Sort(out)
	return out
}

// namesNode reports whether the settings place group on node.
func namesNode(groups []NodeGroup, group, node string) bool {
	return slices.ContainsFunc(groups, func(g NodeGroup) bool { return g.Name == group && slices.Contains(g.Nodes, node) })
}

// leftBehindText refuses a replacement of the machines while one of leftBehind is there: the roll has no step for it, so
// its machines would stay on the old version while the platform is recorded as moved.
func leftBehindText(left []string) string {
	return "The settings no longer name node group " + strings.Join(left, ", ") + ", and its machines are still there: a replacement of the machines would leave them on the old version. " +
		"Before the first machine is replaced, apply the installed release, which drains and removes them. Later, put the node back"
}

// maxFits is maxBelowLive again right before a stage writes the maximum of groups: the autoscaler may have added a machine since
// stage 1, and Cluster API's webhook cuts a size above a new maximum at once, whatever runs there. On the platform
// cluster the autoscaler is stopped by then where that can happen (narrows).
// ponytail: the separate sandbox cluster's is not: a machine it adds between this read and ArgoCD's sync is cut. Pause it
// as pauseAutoscaler does if that shows.
func maxFits(groups []NodeGroup, live map[string]groupLive) error {
	for _, g := range groups {
		if why := maxBelowLive(g, live[g.Name]); len(why) > 0 {
			return permanent(CodePreflightFailed, "%s The maximum was not written.", clip(strings.Join(why, " ")))
		}
	}
	return nil
}

// autoscalerValue is a key of the autoscaler block in the values an Application carries.
func autoscalerValue(app map[string]any, path ...string) any {
	return dig(app, append([]string{"spec", "source", "helm", "valuesObject", "autoscaler"}, path...)...)
}

// patchAutoscaler merges patch into the autoscaler block of the platform cluster's Application. A patch and not a
// render: nothing else of the cluster may change with it.
func patchAutoscaler(ctx context.Context, seed *kamajik8s.Client, patch map[string]any) error {
	_, err := seed.MergePatchCR(ctx, argoGroup, argoVersion, "applications", argoNamespace, ClusterName,
		map[string]any{"spec": map[string]any{"source": map[string]any{"helm": map[string]any{"valuesObject": map[string]any{"autoscaler": patch}}}}})
	return classify(CodeSeedAPIUnreachable, err)
}

// withoutPaused is the source of an Application without autoscaler.paused, which the pause step of a roll and the end
// of a run write on their own.
func withoutPaused(app map[string]any) any {
	raw, err := json.Marshal(dig(app, "spec", "source"))
	if err != nil {
		return nil
	}
	var source map[string]any
	_ = json.Unmarshal(raw, &source)
	if a, ok := dig(source, "helm", "valuesObject", "autoscaler").(map[string]any); ok {
		delete(a, "paused")
	}
	return source
}

// pauseAutoscaler stands before every step of a roll: the platform cluster's autoscaler is stopped until the last unit
// is done (roll). It also stands before an apply without a roll that gives a group other shares of a maximum (narrows),
// as step 1: there until ArgoCD has synced them (cluster), and without the waits for a group on its way.
// It removes no machine of a group that rolls, but it adds them, and on a full node that takes the room of the one
// more machine a step makes first, which CAPMOX then gives up on. Its state is read live at every look:
//
//	not paused, a group on its way or a node being emptied   wait: the autoscaler itself clears a clone that failed
//	not paused, all settled                                   pause it
//	paused, its pod still there                               wait
//	paused, no pod, all settled or this step's unit half way  go on
//	paused, no pod, a group on its way and no unit half way   start it again: a clone failed as it stopped
//	paused, no pod, more machines than the new maximum        start it again and fail
//
// a is the step's render: a unit is half way only when the Application carries it already.
func (x *acq) pauseAutoscaler(ctx context.Context, seed, wl *kamajik8s.Client, a appOf, step int) error {
	if !x.in.autoscaler() {
		return nil
	}
	live, err := seed.GetApplication(ctx, argoNamespace, ClusterName)
	if err != nil {
		return classify(CodeSeedAPIUnreachable, err)
	}
	if autoscalerValue(live) == nil {
		return nil // none is rendered yet: this roll brings it, paused
	}
	groups, err := platformGroups(ctx, seed)
	if err != nil {
		return err
	}
	var moving []string
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		moving = append(moving, groups[name].moving...)
	}
	head, reason := fmt.Sprintf("Step %d: ", step), "the replacement of the machines"
	if !x.rolls {
		// What runs is counted by what the groups ask for, settled or not, and the pause ends with ArgoCD's sync. Waiting for
		// a group to settle would wait for a refused replacement, which only that sync takes away.
		head, reason, moving = "New limits of a group: ", "them", nil
	}
	wait := func(format string, args ...any) error {
		if x.receipt().PauseStep < step {
			if err := x.save(ctx, func(run *Run, _ *Installation, _ *Secrets) {
				s, now := &run.Stages[x.si], time.Now().UTC()
				if s.Receipt == nil {
					s.Receipt = &StageReceipt{}
				}
				d := now.Add(pauseStall)
				s.Receipt.PauseStep, s.LastProgressAt, s.Deadline = step, &now, &d
			}); err != nil {
				return err
			}
		}
		return waiting(CodeRolloutStalled, "%s", head+fmt.Sprintf(format, args...))
	}
	if autoscalerValue(live, "paused") != true {
		if len(moving) > 0 {
			return wait("the autoscaler is pausing for %s, and waits for %s to settle first. It removes a machine that never joined after 25 minutes.", reason, strings.Join(moving, ", "))
		}
		nodes, err := wl.ListNodes(ctx)
		if err != nil {
			if err = classify(CodeWorkloadUnreachable, err); x.rolls {
				err = apiAway(err)
			}
			return err
		}
		for _, n := range nodes {
			taints, _ := dig(n, "spec", "taints").([]any)
			if slices.ContainsFunc(taints, func(t any) bool { return dig(t, "key") == removalTaint }) {
				return wait("the autoscaler is removing node %s; it is paused when that is done.", str(n, "metadata", "name"))
			}
		}
		if err := x.check(ctx); err != nil {
			return err
		}
		if err := patchAutoscaler(ctx, seed, map[string]any{"paused": true}); err != nil {
			return err
		}
		return wait("the autoscaler is being paused for %s.", reason)
	}
	dep, err := seed.GetCR(ctx, "apps", "v1", "deployments", ClusterName, autoscalerDeploy)
	if err != nil {
		return classify(CodeSeedAPIUnreachable, err)
	}
	pods, err := seed.ListPods(ctx, ClusterName, "")
	if err != nil {
		return classify(CodeSeedAPIUnreachable, err)
	}
	if n, _ := dig(dep, "spec", "replicas").(float64); (dep != nil && n > 0) || slices.ContainsFunc(pods, func(p map[string]any) bool {
		return strings.HasPrefix(str(p, "metadata", "name"), autoscalerDeploy+"-")
	}) {
		return wait("waiting for the autoscaler of the platform cluster to stop.")
	}
	if len(moving) > 0 && !sameJSON(withoutPaused(live), withoutPaused(a.obj)) {
		if err := x.check(ctx); err != nil {
			return err
		}
		if err := patchAutoscaler(ctx, seed, map[string]any{"paused": false}); err != nil {
			return err
		}
		return wait("%s did not settle before the autoscaler stopped, so it runs again until they have.", strings.Join(moving, ", "))
	}
	// The step also writes the maximum of the settings, which stage 1 compared while the autoscaler still ran (maxFits).
	// Nothing of the step is applied then: a unit half way carries the maximum already, and Cluster API holds it there.
	if err := maxFits(x.in.Spec.platformCluster().NodeGroups, groups); err != nil {
		if perr := patchAutoscaler(ctx, seed, map[string]any{"paused": false}); perr != nil {
			return perr
		}
		return err
	}
	if rc := x.receipt(); rc.PauseStep == step && rc.PausedStep < step { // the wait is over: the stall timer of the roll again
		if err := x.recordReceipt(ctx, func(r *StageReceipt, _ *Installation, _ *Secrets) { r.PausedStep = step }); err != nil {
			return err
		}
		if !x.rolls { // the time stage cluster has, from here
			return x.saveStage(ctx, func(s *Stage) {
				now := time.Now().UTC()
				d := now.Add(pauseStall)
				s.LastProgressAt, s.Deadline = &now, &d
			})
		}
		return x.progress(ctx, nil)
	}
	return nil
}

// resumeAutoscaler starts a paused autoscaler of the platform cluster again.
func (x *acq) resumeAutoscaler(ctx context.Context, seed *kamajik8s.Client) error {
	live, err := seed.GetApplication(ctx, argoNamespace, ClusterName)
	if err != nil {
		return classify(CodeSeedAPIUnreachable, err)
	}
	if autoscalerValue(live, "paused") != true {
		return nil
	}
	return patchAutoscaler(ctx, seed, map[string]any{"paused": false})
}

// autoscalerAfter is what the end of a run that did not succeed does about a paused autoscaler, best effort, and what its
// message says of it. After a roll that failed between two units the autoscaler runs again: a tenant that waits for a
// machine only it adds can then recover before the Retry, which pauses it again. So it does after any end of a run that
// paused it for the new limits of a group. After any other end of a roll a unit may be half way, and it stays paused.
func (x *acq) autoscalerAfter(ctx context.Context, code string) string {
	paused := x.si < len(x.run.Stages) && x.receipt().PauseStep > 0 // by this run; a roll reads it below
	rolls := x.rolls || rollOf(x.in) != nil                         // a cancel may end the run before it looked (Run)
	if x.lost() || x.run.Kind != RunApply || !x.in.autoscaler() || (!rolls && !paused) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	seed, err := x.seed()
	switch {
	case err != nil:
	case !rolls || code == CodeTenantsUnhealthy || code == CodeCapacityShort:
		if err = x.resumeAutoscaler(ctx, seed); err == nil {
			return ""
		}
	default:
		var live map[string]any
		if live, err = seed.GetApplication(ctx, argoNamespace, ClusterName); err == nil {
			paused = autoscalerValue(live, "paused") == true
		}
	}
	if err != nil {
		x.r.Log.Warn("platform run: whether the autoscaler of the platform cluster is paused could not be read or changed", "run", x.runID, "err", x.redact(err.Error()))
	}
	if !paused {
		return ""
	}
	return "The autoscaler of the platform cluster stays paused until Retry or Resume."
}

// autoscalerDone is the start of stage 11: the autoscaler runs, should anything have left it paused, and the kamaji group
// may shrink once every hosted control plane states what it needs. Here and not before stage 10, which writes on the provider that a
// new cluster gets the requests: a cluster made in between would be missed.
func (x *acq) autoscalerDone(ctx context.Context) error {
	if err := x.reserveMemory(ctx, nil); err != nil {
		return err
	}
	if !x.in.autoscaler() {
		return nil
	}
	seed, wl, err := x.clusters(ctx)
	if err != nil {
		return err
	}
	if err := x.check(ctx); err != nil {
		return err
	}
	if err := x.resumeAutoscaler(ctx, seed); err != nil {
		return err
	}
	if !x.in.holdKamaji() {
		return nil
	}
	// Stage 10 has written the requests on the provider of the customers' clusters. A create that read the provider before
	// that holds the place lock until its Application is there: once the lock was free, every cluster without them is in
	// the list read next, and a later create has them.
	if err := x.placing(ctx, func() error { return nil }); err != nil {
		return err
	}
	left, err := x.controlPlaneRequests(ctx, wl)
	if err != nil {
		return err
	}
	if left != "" {
		x.doneNote = "The kamaji group grows and does not shrink yet: " + left + " The next apply tries them again."
		return nil
	}
	// The patch before the record: a run that stops between the two reads the control planes again.
	if err := patchAutoscaler(ctx, seed, map[string]any{"extraArgs": map[string]any{"scale-down-enabled": nil}}); err != nil {
		return err
	}
	return x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) {
		a := in.Status.Clusters[0].Autoscale[groupKamaji]
		a.Ready = true
		in.Status.Clusters[0].Autoscale = maps.Clone(in.Status.Clusters[0].Autoscale)
		in.Status.Clusters[0].Autoscale[groupKamaji] = a
	})
}

// holdKamaji: the kamaji group autoscales and a hosted control plane may still state no memory. Every render then
// carries scale-down-enabled false: to the scheduler such a control plane takes no room, and the group would shrink
// under it.
func (in *Installation) holdKamaji() bool {
	return slices.ContainsFunc(in.Spec.machineGroups(), func(g NodeGroup) bool { return g.Name == groupKamaji && scaled(g) }) && !in.built()[groupKamaji].Ready
}

// controlPlaneRequests gives every hosted control plane the requests a new cluster gets, by a merge patch of its
// Application, at most requestsAtOnce of them rolling at a time, each through switchControlPlane. Each look reads all of
// them again: a write of the portal that replaced the values meanwhile dropped the patch, and it is written again. It waits
// until every one runs with them, and requestsStall at most for one that does not come up: that one is stuck and holds none
// of the others back, or a customer whose API server crashes would keep the requests from everybody. The run looks at it
// for as long as it lasts, so a setting corrected meanwhile still counts. left names the stuck ones and the clusters on an
// older chart: no reason to fail a run that has built everything, and the group stays held.
func (x *acq) controlPlaneRequests(ctx context.Context, wl *kamajik8s.Client) (left string, err error) {
	apps, err := wl.ListApplications(ctx, argoNamespace, tenantSelector)
	if err != nil && !kamajik8s.NotFound(err) {
		return "", classify(CodeWorkloadUnreachable, err)
	}
	list, err := wl.ListCRsAllNamespaces(ctx, "apps", "v1", "deployments", "")
	if err != nil {
		return "", classify(CodeWorkloadUnreachable, err)
	}
	deployments := map[string]map[string]any{}
	for _, d := range list {
		deployments[nsName(d)] = d
	}
	tcps, err := wl.ListCRsAllNamespaces(ctx, kamajiGroup, kamajiVersion, "tenantcontrolplanes", "")
	if err != nil && !kamajik8s.NotFound(err) {
		return "", classify(CodeWorkloadUnreachable, err)
	}
	half := map[string]bool{}
	for _, t := range tcps {
		if deleting(t) && switching(t) { // deleted in the middle of it: Kamaji finishes no deletion of a paused one
			if err := annotateTCP(ctx, wl, t, map[string]any{kamajiPaused: nil, etcdPausedMark: nil}); err != nil {
				return "", err
			}
		}
		half[nsName(t)] = switching(t)
	}
	if err := x.keepSwitching(ctx, func(key string) bool { return deployments[key] != nil }); err != nil {
		return "", err
	}
	s := x.run.Stages[x.si]
	wasStuck := func(name string) bool {
		return slices.ContainsFunc(s.Items, func(i StageItem) bool { return i.ID == controlPlaneItem+name && i.State == "stuck" })
	}
	var old, rolling, stuck []string
	var started, bare []map[string]any // to switch: half way or patched already, and not begun
	for _, a := range apps {
		name, source := str(a, "metadata", "name"), dig(a, "spec", "source")
		if dig(source, "chart") != x.full.TenantCharts.Kubernetes.Name || dig(a, "metadata", "deletionTimestamp") != nil {
			continue
		}
		version, _ := dig(source, "targetRevision").(string)
		key := planeKey(a)
		d := deployments[key]
		switch {
		case !kamaji.ChartHasAutoscale(version):
			old = append(old, name)
		case half[key]:
			started = append(started, a)
		case !requestsPatched(a):
			bare = append(bare, a)
		case d != nil && !templateRequests(d):
			started = append(started, a)
		case !statesRequests(d):
			rolling = append(rolling, name)
		}
	}
	// The sandbox cluster's control plane: stage 9 rendered its requests.
	if x.in.Spec.sandboxMode() == SandboxSeparate && !statesRequests(deployments[SandboxClusterName+"/"+kamaji.ControlPlaneName(SandboxClusterName)]) {
		rolling = append(rolling, SandboxClusterName)
	}
	replace := func(a map[string]any) error {
		name := str(a, "metadata", "name")
		patched := requestsPatched(a)
		err := x.switchControlPlane(ctx, wl, str(a, "spec", "destination", "namespace"), kamaji.ControlPlaneName(name), func(ctx context.Context) error {
			if !patched {
				if _, err := wl.MergePatchCR(ctx, argoGroup, argoVersion, "applications", argoNamespace, name, map[string]any{"spec": map[string]any{"source": map[string]any{"helm": map[string]any{
					"valuesObject": map[string]any{"kamajiControlPlane": map[string]any{"resources": kamaji.ControlPlaneRequests()}}}}}}); err != nil && !kamajik8s.NotFound(err) {
					return classify(CodeWorkloadUnreachable, err)
				}
				patched = true
			}
			return nil
		}, func(d map[string]any) bool { return patched && templateRequests(d) })
		if err != nil && !isWait(err) {
			return err
		}
		rolling = append(rolling, name)
		return nil
	}
	for _, a := range started { // the stuck ones too
		if err := replace(a); err != nil {
			return "", err
		}
	}
	if s.LastProgressAt != nil && time.Since(*s.LastProgressAt) > requestsStall && len(s.Items) > 0 {
		rolling, stuck = nil, rolling
	} else {
		stuck = slices.DeleteFunc(slices.Clone(rolling), func(n string) bool { return !wasStuck(n) })
		rolling = slices.DeleteFunc(rolling, wasStuck)
	}
	var next []string
	for _, a := range bare {
		// A Cancel that waits for the ones half way starts no other.
		if len(rolling) >= requestsAtOnce || (x.run.CancelRequested && len(x.receipt().Switching) > 0) {
			next = append(next, str(a, "metadata", "name"))
			continue
		}
		if err := replace(a); err != nil {
			return "", err
		}
	}
	if len(stuck) > 0 {
		left = fmt.Sprintf("%d tenant API servers did not come up with a memory request in %d minutes: %s.", len(stuck), int(requestsStall.Minutes()), clip(strings.Join(stuck, ", "))) +
			" The old ones serve, and no other change of them takes effect until an apply has replaced them: look at why the new pods do not start."
	}
	if len(old) > 0 {
		left = strings.TrimSpace(left + " " + fmt.Sprintf("%d clusters run a cluster chart older than %s: %s.", len(old), kamaji.AutoscaleChartVersion, clip(strings.Join(old, ", "))))
	}
	if len(rolling) == 0 {
		if len(next) > 0 {
			left = strings.TrimSpace(left + " " + fmt.Sprintf("%d were not begun, because the run was cancelled: %s.", len(next), clip(strings.Join(next, ", "))))
		}
		return left, nil
	}
	var items []StageItem
	for state, names := range map[string][]string{"rolling": rolling, "stuck": stuck, "waiting": next} {
		for _, n := range names {
			items = append(items, StageItem{ID: controlPlaneItem + n, State: state})
		}
	}
	slices.SortFunc(items, func(a, b StageItem) int { return strings.Compare(a.ID, b.ID) })
	if !slices.Equal(items, s.Items) {
		if err := x.saveStage(ctx, func(s *Stage) {
			now := time.Now().UTC()
			d := now.Add(requestsStall + 15*time.Minute) // the wait ends itself, above
			s.Items, s.LastProgressAt, s.Deadline = items, &now, &d
		}); err != nil {
			return "", err
		}
	}
	return "", waiting(CodeTenantsUnhealthy, "Tenant API servers are replaced by ones with a memory request, one after the other. On its way: %s. Waiting: %d.", clip(strings.Join(rolling, ", ")), len(next))
}

// planeKey is "<namespace>/<name>" of the control plane that the Application of a tenant cluster makes.
func planeKey(app map[string]any) string {
	return str(app, "spec", "destination", "namespace") + "/" + kamaji.ControlPlaneName(str(app, "metadata", "name"))
}

// requestsPatched reports that the Application of a tenant cluster asks for the requests of its control plane.
func requestsPatched(app map[string]any) bool {
	return sameJSON(dig(app, "spec", "source", "helm", "valuesObject", "kamajiControlPlane", "resources"), kamaji.ControlPlaneRequests())
}

// templateRequests reports that the Deployment of a hosted control plane asks for them.
func templateRequests(d map[string]any) bool {
	containers, _ := dig(d, "spec", "template", "spec", "containers").([]any)
	return slices.ContainsFunc(containers, func(c any) bool {
		return dig(c, "name") == "kube-apiserver" && dig(c, "resources", "requests", "memory") != nil
	})
}

// statesRequests reports that a hosted control plane runs with memory requests: its Deployment asks for them and every
// pod is of that revision and available. True without a Deployment: nothing runs that states none.
func statesRequests(d map[string]any) bool {
	if d == nil {
		return true
	}
	if !templateRequests(d) {
		return false
	}
	n := func(path ...string) float64 { v, _ := dig(d, path...).(float64); return v }
	return unavailable(d) == "" && n("status", "updatedReplicas") == n("status", "replicas")
}

// scalingNote is what a waiting message adds while machines are added, removed or replaced.
func scalingNote(groups []NodeGroup, moving []string) string {
	if len(moving) == 0 {
		return ""
	}
	note := " Not settled: " + strings.Join(moving, ", ") + "."
	if autoscales(groups) {
		note += " Above its minimum the autoscaler removes a machine that never joined after 25 minutes (45 for sandbox machines)."
	}
	return note
}
