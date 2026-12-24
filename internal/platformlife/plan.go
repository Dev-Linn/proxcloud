package platformlife

// plan.go — GET …/plan (design §7): what an apply does to an installation, read-only, and for an installed platform
// on another BOM than this build's the plan of the move to it: every difference of the two BOMs with its class, where
// the run applies it, what it does to tenants, and the reason when this release refuses it. StartRun decides with the
// same function (move), so a plan and the 409 of a run never disagree. The live reason (an Application not Healthy)
// comes with the live read.

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

// Classes of a change in an upgrade plan.
const (
	ClassChart      = "chart"       // the run syncs a new chart revision
	ClassRecordOnly = "record only" // nothing of the platform is synced for it: the record and labels, or what new tenants get
	ClassRefused    = "refused"     // this release does not make the change: the whole upgrade is refused
	ClassSite       = "site"        // the run writes it on the Proxmox site, outside the platform's clusters
	ClassSeed       = "seed"        // the run replaces k3s on the running seed VM (stage seed-k3s)
	ClassMachines   = "machines"    // the run replaces machines of the platform cluster, one unit at a time (stage cluster, roll.go)
	ClassAdded      = "added"       // a component the target BOM adds, rendered only for settings that ask for its feature (Component.Feature)
	// ClassProviderImage: the run gives the Deployment of a Cluster API provider the BOM's image at the provider
	// version it already runs (capmox.go). The provider versions themselves (capi.*) never change in an upgrade.
	ClassProviderImage = "provider image"
)

// PlanChange is one difference: a component (Cluster and Name), a top-level pin (Name only), or a control plane the
// settings make larger than the one a run built (Cluster is the platform cluster's name, Name controlPlane.replicas,
// From and To the counts, with Stage and Impact), or the cluster firewall rule a run writes because Proxmox does not
// hold it (Name pve-api-rule, class site: Plan.ListAPIAccess), or the address of the platform cluster's ArgoCD (Name
// access.argocd, class chart: From and To the URLs), or the control plane's memory that an upgrade is refused for (Name
// controlPlane.memory, class refused: Plan.NeedControlPlaneMemory), or the CPU request the tenants' etcd gets (Name etcd.cpu, class chart), or machines the settings give another size (Name
// controlPlane.size or size/<group>, class machines: Plan.NeedRecord). From "" is an install, To "" a removal. Class and Wave
// are set in an upgrade plan only (Class also on the address), Stage and Impact there, on a count, on the rule and on
// the address.
type PlanChange struct {
	Cluster  string `json:"cluster,omitempty"`
	Name     string `json:"name"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Class    string `json:"class,omitempty"`
	Stage    string `json:"stage,omitempty"`  // the stage of the run that applies it
	Wave     *int   `json:"wave,omitempty"`   // the component's wave in that stage
	Impact   string `json:"impact,omitempty"` // what it restarts or rolls
	Blocking string `json:"blocking,omitempty"`
}

// Upgrade is the move of an installed platform from one BOM to another.
type Upgrade struct {
	From BOMRef `json:"from"`
	To   BOMRef `json:"to"`
	// Allowed: an apply that names To as its target is accepted. False with the reasons in Blocking.
	Allowed bool `json:"allowed"`
	// InProgress: a run toward To has started and has not succeeded yet (status.targetBom). Every apply continues to
	// To, without a new confirmation.
	InProgress bool `json:"inProgress,omitempty"`
	// Carried is set with InProgress when To took the place of the unfinished target of an earlier build (move,
	// carries): the BOM the upgrade was started for. The next apply records To as the target.
	Carried *BOMRef `json:"carried,omitempty"`
	// Confirm is what the operator types to start it ("" when it is not allowed or already in progress).
	Confirm  string       `json:"confirm,omitempty"`
	Changes  []PlanChange `json:"changes"`
	Blocking []string     `json:"blocking"`
	// SeedBackup is the seed-backup row, read from Proxmox by the route when the move replaces the seed's k3s and has
	// not started. When it is not ok, Blocking carries seed_backup_missing: the one reason the operator can answer
	// (seedBackupTaken on the apply), so Allowed and Confirm stay as the BOMs decide them.
	SeedBackup *Check `json:"seedBackup,omitempty"`
	// Effects is what customers notice of the move, by service (effects.go). None on a move that replaces machines: its
	// rows roll/<unit> say it per machine.
	Effects []Effect `json:"effects,omitempty"`
	// Parts are set on a move that replaces the platform cluster's machines: its two operator actions, "seed" then
	// "platform". Allowed, Confirm and Blocking above are then those of the platform part (the apply without a part).
	Parts []UpgradePart `json:"parts,omitempty"`
}

// MovesSeed reports a move that replaces the seed's k3s.
func (u *Upgrade) MovesSeed() bool {
	return u != nil && slices.ContainsFunc(u.Changes, func(c PlanChange) bool { return c.Class == ClassSeed })
}

// SeedBackupMissing is the 409 seed_backup_missing of an apply that starts an upgrade which replaces the seed's k3s:
// the portal saw no backup of the seed VM younger than SeedBackupAge, and the apply does not say one was taken. On
// most sites the portal cannot see one (SeedBackupCheck), so the operator's word is the usual answer: the sentence
// says what to check first.
type SeedBackupMissing struct{ VMID int }

func (e *SeedBackupMissing) Error() string {
	return fmt.Sprintf(CodeSeedBackupMissing+": the portal saw no backup of seed VM %d younger than 24 hours, and on most stores it cannot see one (the seed-backup row says where). "+
		"Check in Proxmox that there is an archive of this seed VM, made after the seed VM was created and younger than 24 hours (vzdump %d makes one), then confirm it (seedBackupTaken).", e.VMID, e.VMID)
}

// NeedSeedBackup adds the seed-backup row to the moves of p that replace the seed's k3s and have not started, and
// seed_backup_missing to their Blocking when the row is not ok. read is called once, and only when a move needs it.
func (p *Plan) NeedSeedBackup(in *Installation, read func() Check) {
	var row *Check
	for _, u := range []*Upgrade{p.Upgrade, p.Replacement} {
		if !u.MovesSeed() || u.InProgress || in.Status.Seed == nil {
			continue
		}
		if row == nil {
			c := read()
			row = &c
		}
		if u.SeedBackup = row; row.Status != CheckOK {
			missing := (&SeedBackupMissing{VMID: in.Status.Seed.VMID}).Error()
			u.Blocking = append(u.Blocking, missing)
			for i := range u.Parts { // either part starts the upgrade
				u.Parts[i].Blocking = append(u.Parts[i].Blocking, missing)
			}
		}
	}
}

// Plan is the answer of GET …/plan.
type Plan struct {
	Installed *BOMRef      `json:"installed"`       // nil: nothing installed yet
	Target    BOMRef       `json:"target"`          // the BOM an apply without a target runs with
	Newer     *BOMRef      `json:"newer,omitempty"` // this build's own BOM, when the installed platform is on another one
	Changes   []PlanChange `json:"changes"`         // what an apply without a target changes: every component of a new installation; of an installed one, a control plane count above the one a run built
	Blocking  []string     `json:"blocking"`
	// Upgrade is the move to this build's BOM (or to ?target=), or the one in progress. nil: there is none to make.
	Upgrade *Upgrade `json:"upgrade,omitempty"`
	// Replacement is set next to an Upgrade in progress whose target is not this build's BOM: the move to this build's
	// BOM in its place (the way out when the unfinished target cannot be reached). An apply that names its To starts it.
	Replacement *Upgrade `json:"replacement,omitempty"`
}

// NeedRecord adds the rows of machines that get another size (sizeChanges), and to p.Blocking why an apply without a
// target is refused on a platform that runs newer charts than its record says (olderThanLive), as the run finds it
// before it writes a chart. The upgrade stays on offer: it is the way
// out, unless the settings would take machines away (takesAway) or change machines that no apply has made yet (unapplied),
// which blocks every upgrade. A seed that does not answer within five seconds adds nothing: the run asks again. Of site only
// Portal and Imports are read, for the node templates; without them those are not compared.
func (p *Plan) NeedRecord(ctx context.Context, in *Installation, sec *Secrets, site RollSite) {
	b, ok := Lookup(p.Target.SHA256)
	ctx, done := context.WithTimeout(ctx, 5*time.Second)
	defer done()
	seed, wl := RollClients(ctx, in, sec)
	if !ok || seed == nil {
		return
	}
	if why, err := olderThanLive(ctx, seed, in, b.BOM); err == nil && why != "" {
		p.Blocking = append(p.Blocking, CodeRecordOutdated+": "+why)
	}
	if in.Status.TargetBOM == nil { // else the apply continues the upgrade, which refuses other sizes (below)
		p.Changes = append(p.Changes, in.sizeChanges(ctx, seed)...)
	}
	if p.Upgrade == nil && p.Replacement == nil {
		return
	}
	fewer, _ := takesAway(ctx, seed, wl, in)
	for _, u := range []*Upgrade{p.Upgrade, p.Replacement} {
		if u == nil {
			continue
		}
		var images map[string]int
		if to, ok := Lookup(u.To.SHA256); ok && !hasMachines(u.Changes) { // as keepsMachines
			// A slow Proxmox must not use up the time the comparison of the sizes needs.
			short, done := context.WithTimeout(ctx, 1500*time.Millisecond)
			images, _ = nodeTemplates(short, site, in, to.BOM)
			done()
		}
		changed, _ := unapplied(ctx, seed, in, images)
		for _, why := range []string{takesAwayText(fewer), unappliedText(changed)} {
			switch {
			case why == "":
			case u.InProgress: // the next apply continues it
				p.Blocking = append(p.Blocking, CodeUnexpectedRollout+": "+why)
			default:
				u.refuse(CodeUnexpectedRollout + ": " + why)
			}
		}
	}
}

// sizeChanges are the plan rows controlPlane.size and size/<group> of an installed platform: the cores, memory or disk of
// the settings against the Applications of the platform cluster and of a separate sandbox cluster on the seed, which hold
// what the last run applied. An apply replaces those machines. None for a cluster that cannot be read.
func (in *Installation) sizeChanges(ctx context.Context, seed *kamajik8s.Client) (out []PlanChange) {
	if len(in.Spec.Clusters) == 0 {
		return nil
	}
	values := func(app string) any {
		live, _ := seed.GetApplication(ctx, argoNamespace, app)
		return dig(live, "spec", "source", "helm", "valuesObject")
	}
	const room = " The Proxmox node needs memory for one machine more of the new size meanwhile: without it the apply ends with " + CodeMachineFailed +
		" and the old machine goes on running."
	add := func(c PlanChange, had any, cores, memoryMiB, diskGiB int) {
		size := func(cores, memoryMiB, diskGiB int) string {
			return fmt.Sprintf("%d cores, %s, %d GiB disk", cores, memoryText(memoryMiB), diskGiB)
		}
		c.From = size(intAt(had, "machineCores"), intAt(had, "machineMemoryMiB"), intAt(had, "machineRootVolume", "diskSize"))
		if c.To = size(cores, memoryMiB, diskGiB); had != nil && c.From != c.To {
			c.Class, c.Impact = ClassMachines, c.Impact+room
			out = append(out, c)
		}
	}
	groups := func(cluster, stage string, values any, want []NodeGroup) {
		live, _ := dig(values, "nodeGroups").([]any)
		for _, g := range want {
			i := slices.IndexFunc(live, func(v any) bool { return dig(v, "name") == g.Name })
			if i < 0 {
				continue
			}
			impact := "The apply replaces the machines of the group one by one: a new one joins, then an old one is removed."
			switch {
			case g.Name == groupKamaji && min(g.floor(), intAt(live[i], "machineCount")) <= 1: // also when the same apply adds machines
				impact += " The group has one machine: every customer API is away for that, for minutes. Tell the customers before."
			case g.Name == groupKamaji:
				impact += " The API of a customer cluster with one control plane replica is away while it moves to another machine."
			case g.Name == GroupDBaaS:
				impact += " A database with one instance is away while it moves to another machine; one with several fails over."
			case g.Name == SandboxGroup:
				impact += " Every sandbox that runs on a replaced machine ends."
			}
			add(PlanChange{Cluster: cluster, Name: "size/" + g.Name, Stage: stage, Impact: impact}, live[i], g.Cores, g.MemoryMiB, g.DiskGiB)
		}
	}
	c, live := in.Spec.platformCluster(), values(ClusterName)
	impact := "The apply replaces the control plane machine: a second one joins, then the old one is removed. The platform's own API is away for about a minute: " +
		"nothing is created, changed or failed over then. Customers' clusters and databases keep running. On test sites, in applies that also added kamaji machines, " +
		"open connections to them were cut and new ones refused for about 3 to 12 seconds, once for 21. Object storage was away for up to 10 seconds, webhooks and the metrics API of " +
		"customer clusters for 20 to 63 seconds."
	if len(in.Status.Clusters) > 0 && in.Status.Clusters[0].ControlPlaneReplicas > 1 {
		impact = "The apply replaces the control plane machines one after the other. The others are expected to keep the platform's own API. Measured once, for three machines: about 9 minutes. " +
			"Object storage was away for 38 seconds, the API of a customer cluster with one replica refused for 2 seconds, and webhooks and the metrics API of customer clusters were away for " +
			"about 20 seconds. Databases noticed nothing."
	}
	add(PlanChange{Cluster: ClusterName, Name: "controlPlane.size", Stage: stageCluster, Impact: impact}, dig(live, "controlPlane", "kubeadm"),
		c.ControlPlane.Cores, c.ControlPlane.MemoryMiB, c.ControlPlane.DiskGiB)
	groups(ClusterName, stageCluster, live, c.NodeGroups)
	if in.Spec.sandboxMode() == SandboxSeparate {
		groups(SandboxClusterName, stageWorkloadPlatform, values(SandboxClusterName), in.Spec.sandboxGroups())
	}
	return out
}

// refuse holds the move for reason, both of its parts too: either one starts the upgrade.
func (u *Upgrade) refuse(reason string) {
	u.Blocking, u.Allowed, u.Confirm = append(u.Blocking, reason), false, ""
	for i := range u.Parts {
		p := &u.Parts[i]
		p.Blocking, p.Allowed, p.Confirm = append(p.Blocking, reason), false, ""
	}
}

// UpgradeRefused is the 409 of an apply that names a target this release does not move the platform to.
type UpgradeRefused struct{ Reasons []string }

func (e *UpgradeRefused) Error() string {
	return CodeUpgradeRefused + ": " + strings.Join(e.Reasons, "; ")
}

func refOf(b Embedded) BOMRef { return BOMRef{Release: b.Release, SHA256: b.SHA256} }

// PlanFor is what an apply does to in. A new installation gets this build's BOM. An installed platform stays on its
// BOM unless the apply names a target: Target is the installed BOM, Newer this build's when it is another one, and
// Upgrade the plan of the move to it (or to target, the sha256 of a BOM this build embeds). While an upgrade is in
// progress Target is its target and Upgrade that move: no apply goes back. When that target is the BOM of an earlier
// build, Replacement is the move to this build's. An installed BOM this build does not embed blocks with
// bom_unsupported. Changes of an installed platform are the control plane counts above what a run built (whether the
// new machines fit needs a read of Proxmox, which the route adds to Blocking: Preflight.GrowthBlocking), the
// machines that get another size (which needs a read of the seed: NeedRecord), the
// address of the platform cluster's ArgoCD and the bounds of the groups that autoscale where the settings differ from
// what a run built (argoAccessChange, autoscaleChanges; the route completes the latter with NeedAutoscale).
func PlanFor(in *Installation, target string) (Plan, error) {
	cur, err := Current()
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Installed: in.Status.BOM, Target: refOf(cur), Changes: []PlanChange{}, Blocking: []string{}}
	if in.ObjectStoreBlocked() {
		if in.Status.BOM != nil {
			p.Target = *in.Status.BOM
		}
		p.Blocking = append(p.Blocking, CodeObjectStorePreserved+": "+ErrObjectStorePreserved.Error())
		return p, nil
	}
	if in.Status.BOM == nil {
		if target != "" && target != cur.SHA256 {
			return p, ErrBadTarget
		}
		for _, c := range cur.BOM.For(in.Spec).Components {
			p.Changes = append(p.Changes, PlanChange{Cluster: c.Cluster, Name: c.Name, To: c.Chart.Version})
		}
		return p, nil
	}
	// The settings of an installed platform against what a run built: the BOMs say nothing about the machines.
	for i, c := range in.Spec.Clusters {
		if from, to := in.controlPlaneGrowth(i); to > 0 {
			p.Changes = append(p.Changes, PlanChange{Cluster: in.Status.Clusters[i].Name, Name: "controlPlane.replicas", From: strconv.Itoa(from), To: strconv.Itoa(to),
				Stage: stageCluster, Impact: fmt.Sprintf("The apply adds %d control plane machines on node %s.", to-from, c.ControlPlane.Node)})
		}
	}
	if c := in.argoAccessChange(); c != nil {
		p.Changes = append(p.Changes, *c)
	}
	for _, c := range in.sandboxChanges() {
		if p.Changes = append(p.Changes, c); c.Blocking != "" {
			p.Blocking = append(p.Blocking, c.Name+": "+c.Blocking)
		}
	}
	p.Changes = append(p.Changes, in.storeTLSChanges()...)
	p.Changes = append(p.Changes, in.databaseChanges()...)
	p.Changes = append(p.Changes, in.autoscaleChanges(nil)...) // NeedAutoscale adds what the site says
	if _, ok := Lookup(in.Status.BOM.SHA256); !ok {
		p.Blocking = append(p.Blocking, ErrBOMNotHere.Error())
		return p, nil
	}
	if in.Status.BOM.SHA256 != cur.SHA256 {
		newer := refOf(cur)
		p.Newer = &newer
	}
	// The move an apply would make by default, then the one asked for or on offer.
	run, _, err := move(in, "")
	if err != nil {
		p.Target = *in.Status.BOM
		p.Blocking = append(p.Blocking, err.Error())
		return p, nil
	}
	p.Target = refOf(run)
	p.Changes = append(append(p.Changes, in.storeEnableChange(run.BOM)...), in.registryChanges(run.BOM)...)
	if target == "" && in.Status.TargetBOM == nil {
		target = cur.SHA256
	}
	if _, p.Upgrade, err = move(in, target); err != nil {
		return p, err
	}
	// Not when this build's BOM already took the unfinished target's place (Upgrade.Carried): that is the same move.
	if pending := in.Status.TargetBOM; target == "" && pending != nil && pending.SHA256 != cur.SHA256 && in.Status.BOM.SHA256 != cur.SHA256 &&
		(p.Upgrade == nil || p.Upgrade.Carried == nil) {
		if _, p.Replacement, err = move(in, cur.SHA256); err != nil {
			return p, err
		}
	}
	return p, nil
}

// storeEnableChange is the plan row object-store of an installed platform whose settings ask for the store pair, on a BOM
// that has it, while no apply has finished with it yet.
func (in *Installation) storeEnableChange(b *BOM) []PlanChange {
	s := in.Spec.ObjectStore
	if !s.enabled() || b.Feature(FeatureObjectStore) == nil ||
		slices.ContainsFunc(in.Status.Components, func(c ComponentStatus) bool { return isStoreComponent(c.Name) }) {
		return nil
	}
	return []PlanChange{{Cluster: ClusterName, Name: "object-store", To: fmt.Sprintf("tenant store %d GiB, internal store %d GiB, gateway %s", s.TenantSizeGiB, s.InternalCapacityGiB, s.GatewayIP),
		Class: ClassAdded, Stage: stageWorkloadPlatform, Impact: "The run creates a volume for each of the two stores, installs both RustFS stores and the services gateway, and registers " +
			"the object storage provider; spec.tenants.attach applies to it. No machine is replaced. The sizes and the address cannot be changed afterwards."}}
}

// argoAccessChange is the plan row access.argocd of an installed platform: spec.access.argocd against what a run built
// (status.argocdUrl and status.argocdSources). nil when they agree.
func (in *Installation) argoAccessChange() *PlanChange {
	a, st := in.Spec.Access.ArgoCD, in.Status
	c := &PlanChange{Name: "access.argocd", From: st.ArgoCDURL, Class: ClassChart, Stage: stageWorkloadPlatform}
	if len(in.Status.Clusters) > 0 {
		c.Cluster = in.Status.Clusters[0].Name
	}
	const restart = "The platform cluster's ArgoCD restarts: tenant clusters and databases keep running, their status in the consoles is stale for the restart. "
	built := st.ArgoCDURL != "" || len(st.ArgoCDSources) > 0 // a run rendered the block, with or without getting the address
	switch {
	case a == nil && !built:
		return nil
	case a == nil:
		c.Impact = restart + "MetalLB no longer announces the address and ArgoCD answers inside the cluster only, over plain HTTP, as before the address was set."
	case st.ArgoCDURL == a.URL() && slices.Equal(st.ArgoCDSources, a.Sources):
		return nil
	default:
		c.To = a.URL()
		c.Impact = fmt.Sprintf("MetalLB announces %s on the platform network. Only %s are let in. The certificate is self-signed (ArgoCD's own): the browser warns once. "+
			"No password is set or shown: sign in as admin with the password read through the platform kubeconfig.", a.Address, strings.Join(a.Sources, ", "))
		if !built {
			c.Impact = restart + c.Impact + " If the address is taken the run fails with " + CodeArgoCDAddressUnavailable + " and the platform keeps serving."
		} else {
			c.Impact = "ArgoCD does not restart. " + c.Impact
		}
	}
	return c
}

// platformAnnouncers is announcers of the settings under b.
func (in *Installation) platformAnnouncers(b *BOM) []string {
	var groups []RenderNodeGroup
	for _, g := range in.Spec.platformCluster().NodeGroups {
		groups = append(groups, renderGroup(g))
	}
	return announcers(b, groups)
}

// everyAnnounces reports an installed platform of which no run has named the machines that answer for the load balancer
// addresses. It stays so, also through an upgrade: naming them moves addresses, which only a run that changes machines
// does (nameAnnouncers).
func (in *Installation) everyAnnounces() bool {
	return in.Installed() && (len(in.Status.Clusters) == 0 || in.Status.Clusters[0].Announcers == nil)
}

// changedGroups are the node groups whose machines the settings change against live, the platform cluster's Application on
// the seed: more or fewer, of another size, on other nodes, on another store, or autoscaled from now on. templates, when
// given, are the node templates of the run: another one replaces the machines too.
func (in *Installation) changedGroups(live map[string]any, templates map[string]int) []string {
	values := dig(live, "spec", "source", "helm", "valuesObject")
	groups, _ := dig(values, "nodeGroups").([]any)
	var out []string
	for _, g := range in.Spec.platformCluster().NodeGroups {
		i := slices.IndexFunc(groups, func(v any) bool { return dig(v, "name") == g.Name })
		if i < 0 {
			continue
		}
		// A node's template and its share of the machines, whatever the order of the nodes.
		shares := func(pins []string, n int) map[string]int { // "<node>=<vmid>"
			out := map[string]int{}
			for j, pin := range pins {
				if len(templates) == 0 {
					pin, _, _ = strings.Cut(pin, "=")
				}
				out[pin] = evenShare(n, len(pins), j)
			}
			return out
		}
		var pins []string
		for _, node := range g.Nodes {
			pins = append(pins, fmt.Sprintf("%s=%d", node, templates[node]))
		}
		count, _ := dig(groups[i], "machineCount").(float64)
		had := shares(strings.Split(fmt.Sprint(dig(groups[i], "machineImageId")), ","), int(count))
		same := dig(values, "proxmox", "storage") == in.Spec.Storage.Boot && maps.Equal(had, shares(pins, g.floor())) && scaled(g) == (dig(groups[i], "autoscale") == true) &&
			sameJSON([]any{dig(groups[i], "machineCores"), dig(groups[i], "machineMemoryMiB"), dig(groups[i], "machineRootVolume", "diskSize")},
				[]any{g.Cores, g.MemoryMiB, g.DiskGiB})
		if !same {
			out = append(out, g.Name)
		}
	}
	return out
}

// notToAnswer are the groups of answer that are not in to and whose machines come or go: in this run (changed), or by the
// autoscaler. While there is one, the groups that are not in to stop answering before the machines change.
func (in *Installation) notToAnswer(answer, to, changed []string) []string {
	var out []string
	for _, g := range in.Spec.platformCluster().NodeGroups {
		if slices.Contains(answer, g.Name) && !slices.Contains(to, g.Name) && (scaled(g) || slices.Contains(changed, g.Name)) {
			out = append(out, g.Name)
		}
	}
	return out
}

// AnnouncersRead is what the row announcers needs of the live site: the groups whose machines the settings change
// (changedGroups), and the platform chart's Application, nil when it could not be read.
type AnnouncersRead struct {
	Changed []string
	App     map[string]any
}

// ReadAnnouncers reads the live site for the plan.
func ReadAnnouncers(ctx context.Context, in *Installation, sec *Secrets) (r AnnouncersRead, err error) {
	seed, err := storedSeed(in, sec)
	if err != nil {
		return r, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second) // a seed that is down must not hold the page
	defer cancel()
	live, err := seed.GetApplication(ctx, argoNamespace, ClusterName)
	if err != nil {
		return r, err
	}
	r.Changed = in.changedGroups(live, in.Spec.NodeImage.Templates) // none in mode bom: the run finds those
	r.App, err = seed.GetApplication(ctx, argoNamespace, ClusterName+"-"+platformComponent)
	return r, err
}

// NeedAnnouncers adds the row announcers to the apply and to the moves of p. read (ReadAnnouncers) is called once, and
// only when a BOM of p can name the machines that answer. A site that cannot be read shows no changed machine and what
// is recorded: the run cannot start there either, and reads it again.
func (p *Plan) NeedAnnouncers(in *Installation, read func() (AnnouncersRead, error)) {
	if !in.Installed() || len(in.Spec.Clusters) == 0 || len(in.Status.Clusters) == 0 {
		return
	}
	read = sync.OnceValues(read)
	row := func(rows []PlanChange, from, to BOMRef, replaces bool) []PlanChange {
		a, okA := Lookup(from.SHA256)
		b, okB := Lookup(to.SHA256)
		if !okA || !okB || in.platformAnnouncers(b.BOM) == nil {
			return rows
		}
		site, _ := read()
		if replaces {
			site.Changed = speakerGroups
		}
		return append(rows, in.announcersChange(a.BOM, b.BOM, site)...)
	}
	if in.Status.TargetBOM == nil { // else the row is the upgrade's
		p.Changes = row(p.Changes, p.Target, p.Target, false)
	}
	for _, u := range []*Upgrade{p.Upgrade, p.Replacement} {
		if u != nil {
			u.Changes = row(u.Changes, u.From, u.To, hasMachines(u.Changes))
			u.Effects = in.effects(u.Changes)
		}
	}
}

// announcersChange is the plan row announcers of an installed platform for a run from BOM from to BOM b (the same on an
// apply): whether another set of machines is to answer for the load balancer addresses afterwards, and whether a machine
// that answers comes or goes. nil when neither. What answers now is read from the platform and not from the record,
// which a run that ended early, or a restored portal database, leaves behind it (#1219).
func (in *Installation) announcersChange(from, b *BOM, site AnnouncersRead) []PlanChange {
	to, had, changed := in.platformAnnouncers(b), in.Status.Clusters[0].Announcers, site.Changed
	now := announcing(site.App, had)
	leave := in.notToAnswer(ofAny(now), to, changed)
	end := to
	if had == nil && len(leave) == 0 {
		end = namedAnnouncers(site.App) // stage 9 keeps what the platform names (keepAnnouncers)
	}
	every := func(groups []string) []string {
		if len(groups) == 0 {
			return speakerGroups
		}
		return groups
	}
	joins := slices.DeleteFunc(slices.Clone(to), func(g string) bool { return !slices.Contains(changed, g) || !slices.Contains(every(end), g) })
	// Stage 7 comes before the chart that can name them.
	early := had == nil && in.platformAnnouncers(from) == nil && !versionAtLeast(str(site.App, "spec", "source", "targetRevision"), announcersChart)
	i := slices.IndexFunc(now, func(groups []string) bool { return !slices.Equal(every(groups), every(end)) })
	moves := !early && (len(leave) > 0 || i >= 0)
	if !moves && len(joins) == 0 && len(leave) == 0 {
		return nil
	}
	c := PlanChange{Cluster: ClusterName, Name: "announcers", From: "the machines of every group", Class: ClassChart, Stage: stageCluster}
	if groups := now[max(i, 0)]; len(groups) > 0 {
		c.From = "the machines of " + strings.Join(groups, ", ")
	}
	c.To = c.From
	var says []string
	if moves {
		c.To = "the machines of " + strings.Join(every(end), ", ")
		if len(leave)+len(joins) == 0 {
			c.Stage = stageWorkloadPlatform
		}
		says = append(says, "Only these machines answer for the load balancer addresses (tenant cluster APIs, databases, ArgoCD, the S3 gateway, sandbox-proxy). An address that another "+
			"machine answers for now moves, and a connection open to it can be cut. A group whose machines this run changes stops answering in stage "+stageCluster+
			", before that, and a group that is to answer starts in stage "+stageWorkloadPlatform+": when both happen an address can move twice. Afterwards a machine that joins or leaves another group moves no address.")
	} else if len(leave) > 0 {
		says = append(says, "The machines of "+strings.Join(leave, ", ")+" change before stage "+stageWorkloadPlatform+" brings the chart that names the machines which answer for the load "+
			"balancer addresses: one that joins can disturb every address for some seconds. If the settings change these machines, make the upgrade first with the settings as they were, "+
			"then change them. Machines of kamaji that the row etcd.members asks for are the exception: add them before the upgrade, with an apply of their own at a quiet hour.")
	}
	if len(joins) > 0 {
		says = append(says, "The machines of "+strings.Join(joins, ", ")+" answer for the load balancer addresses and change: one that joins can disturb every address for some seconds, "+
			"and an address of one that leaves moves.")
	}
	if !early && in.soleAnnouncer(end) {
		says = append(says, "The settings let the group system have one machine and no other group has a fixed size: while that machine is away NO address answers. Give system two machines.")
	}
	c.Impact = strings.Join(says, " ")
	return []PlanChange{c}
}

// soleAnnouncer reports that groups are system alone and the settings give system one machine.
func (in *Installation) soleAnnouncer(groups []string) bool {
	return len(groups) == 1 && slices.ContainsFunc(in.Spec.platformCluster().NodeGroups, func(g NodeGroup) bool { return g.Name == GroupSystem && g.floor() < 2 })
}

// move decides the BOM an apply of in runs with. target is the sha256 the apply names ("" = none): without one an
// apply stays on the installed BOM, or continues to status.targetBom when an upgrade has started. up is nil when the
// run stays on the installed BOM; otherwise it is the plan of the move, which the caller starts only when up.Allowed.
//
// A platform moves only to this build's own BOM. After a run toward a target has started, an apply goes to that target
// (Retry), or to this build's BOM when a later release replaces a target that cannot be reached: then both the
// installed BOM and the unfinished target must be allowed to move to it, because each component stands at one of the two.
//
// While the platform cluster's machines are being replaced (status.clusters[0].roll at a step that still names a
// unit), a later build whose BOM replaces no machine and no k3s against the unfinished target (carries) takes the
// target's place by itself: an apply without a target, and one that names this build's BOM, continue under this
// build's BOM as the upgrade in progress (Upgrade.Carried names the target it replaced), with nothing to confirm, and
// the installation's target becomes this build's. The roll's step is kept: the units already replaced render as they
// are (same version, same node image), the units not reached render with this build's cluster chart. That is how a
// site whose roll stands at a defect of the target's own chart or of the build that started it gets out with a Retry
// from the corrected build. A later build that would replace machines or the seed's k3s again is not a target while
// the roll runs: an apply without a target goes on to the unfinished target, and one that names the build's BOM is
// refused. Before the roll has begun, and once its last unit is recorded (only the record is left to write, and the
// Application must carry exactly the render the roll was made with), nothing is carried: an apply without a target
// goes on to the unfinished target, and this build's BOM takes its place only when named and confirmed.
func move(in *Installation, target string) (run Embedded, up *Upgrade, err error) {
	cur, err := Current()
	if err != nil {
		return Embedded{}, nil, err
	}
	if in.Status.BOM == nil {
		if target != "" && target != cur.SHA256 {
			return Embedded{}, nil, ErrBadTarget
		}
		return cur, nil, nil
	}
	from, ok := Lookup(in.Status.BOM.SHA256)
	if !ok {
		return Embedded{}, nil, ErrBOMNotHere
	}
	pending := in.Status.TargetBOM
	want := target
	// In a roll that still has a unit to replace, a build whose BOM differs from the unfinished target only in the
	// product's own charts and the release line takes the target's place (carries).
	carried := false
	if roll := rollOf(in); roll != nil && len(in.Spec.Clusters) > 0 && roll.Step <= len(rollUnits(in.Spec.platformCluster())) && pending != nil && pending.SHA256 != cur.SHA256 && (target == "" || target == cur.SHA256) {
		if mid, ok := Lookup(pending.SHA256); ok && carries(from, mid, cur) {
			want, carried = cur.SHA256, true
		}
	}
	switch {
	case want == "" && pending != nil:
		want = pending.SHA256
	case want == "":
		return from, nil, nil
	case want == from.SHA256 && pending == nil:
		return from, nil, nil
	case want == from.SHA256:
		return Embedded{}, nil, &UpgradeRefused{Reasons: []string{fmt.Sprintf("an upgrade to release %s has started and an apply continues to it: "+
			"a platform does not go back to the BOM it left", pending.Release)}}
	}
	to, ok := Lookup(want)
	switch {
	case !ok && target == "":
		return Embedded{}, nil, ErrBOMNotHere
	case !ok || (want != cur.SHA256 && (pending == nil || want != pending.SHA256)):
		return Embedded{}, nil, ErrBadTarget
	}
	u := &Upgrade{From: refOf(from), To: refOf(to), Changes: in.featureRows(Classify(from.BOM, to.BOM), to.BOM), Blocking: []string{}}
	if strings.HasSuffix(to.Release, "-dev") {
		u.Blocking = append(u.Blocking, fmt.Sprintf("release %s is a development BOM: no later build embeds it, so a platform moved to it could be applied by "+
			"this build alone. Only the BOM of a release is a target (docs/ci-release.md, \"Upgrade drill builds\")", to.Release))
	}
	for _, c := range u.Changes {
		if c.Blocking != "" {
			u.Blocking = append(u.Blocking, strings.TrimPrefix(c.Cluster+"/", "/")+c.Name+": "+c.Blocking)
		}
	}
	machines := hasMachines(u.Changes)
	if machines && in.Spec.NodeImage.Mode != ImageBOM {
		u.Blocking = append(u.Blocking, "kubernetes.nodeImage: "+later+"this installation names its own node templates; the roll needs the BOM's image")
	}
	// The separate sandbox cluster is a tenant-style cluster, and no run upgrades one in place. A move that replaces the
	// platform's machines is refused while it exists or is asked for: it would leave pc-sandbox on the version it left.
	if built := in.Status.Sandbox; machines && (in.Spec.sandboxMode() == SandboxSeparate || (built != nil && built.Placement == SandboxSeparate)) {
		u.Blocking = append(u.Blocking, "spec.sandbox: "+later+"the sandbox cluster "+SandboxClusterName+" is not upgraded in place, and this upgrade changes the Kubernetes version or the node image. "+
			"Set spec.sandbox.placement off and apply (every sandbox ends, the cluster and its machines are deleted), make this upgrade, then set placement separate again: the cluster is built new on the new version")
	}
	// A roll renders every unit it has not reached at the version and the templates the platform left: a group that
	// does not exist yet has neither. The group is added by an apply before the upgrade or after it.
	if machines && in.Spec.sandboxMode() == SandboxShared && (in.Status.Sandbox == nil || in.Status.Sandbox.BuiltAt == nil) {
		u.Blocking = append(u.Blocking, "spec.sandbox: "+later+"the node group sandbox is not built yet, and this upgrade replaces the platform cluster's machines. "+
			"Apply the settings on the installed release first (that builds the group), or leave spec.sandbox out until the upgrade is done")
	}
	switch {
	case pending != nil && (pending.SHA256 == to.SHA256 || carried):
		// The build that started it allowed it, and going on is the only way: nothing refuses a Retry.
		u.InProgress, u.Blocking = true, []string{}
		if carried {
			u.Carried = pending
		}
	case pending != nil:
		mid, ok := Lookup(pending.SHA256)
		if !ok {
			u.Blocking = append(u.Blocking, fmt.Sprintf("the unfinished upgrade's target %s is not a BOM this build embeds", pending.Release))
			break
		}
		// A roll that has begun was ordered for one Kubernetes version and node image: the record names one step and
		// one target, so a BOM that replaces machines again cannot take the unfinished target's place.
		if roll := rollOf(in); roll != nil {
			var again []string
			for _, c := range Classify(mid.BOM, to.BOM) {
				if c.Class == ClassMachines || c.Class == ClassSeed {
					again = append(again, c.Name)
				}
			}
			if len(again) > 0 {
				u.Blocking = append(u.Blocking, fmt.Sprintf("the replacement of the platform cluster's machines for release %s has begun (step %d) and release %s "+
					"changes %s again: the machines already replaced would be replaced a second time. Finish the upgrade to %s first: an apply without a target "+
					"(Retry) goes on with it, and this build embeds its BOM. Then start the upgrade to %s",
					pending.Release, roll.Step, to.Release, strings.Join(again, ", "), pending.Release, to.Release))
			}
		}
		for _, c := range Classify(mid.BOM, to.BOM) {
			if c.Blocking != "" {
				u.Blocking = append(u.Blocking, fmt.Sprintf("from the unfinished target %s: %s%s: %s", pending.Release, strings.TrimPrefix(c.Cluster+"/", "/"), c.Name, c.Blocking))
			}
		}
	}
	if u.Allowed = len(u.Blocking) == 0; u.Allowed && !u.InProgress {
		u.Confirm = "upgrade " + in.Name + " to " + to.Release
	}
	if machines && len(in.Spec.Clusters) > 0 {
		u.setParts(in, from.BOM, to.BOM)
	}
	u.Effects = in.effects(u.Changes)
	return to, u, nil
}

// carries reports that this build's BOM cur takes the place of the unfinished target mid of an upgrade from from: the
// two name the same Kubernetes version, node image, kube-vip, k3s, seed image, providers and third-party charts but
// those thirdPartyMoves allows, and differ only in what a run moves without replacing a machine (the release line,
// the tenant charts, the product's own charts and an allow-listed third-party chart at a version that lists the other
// in upgradeFrom), and the installed BOM may move to cur as well, because each component stands at one of the two. A
// cur that moves a third-party chart carries no unfinished roll or k3s move: the move from the installed BOM then has
// machines or seed rows, and Classify's pair gate refuses the third-party rows. Then nothing a run of the unfinished
// upgrade has reached is rendered otherwise under cur: the seed's k3s, the node image's templates and the roll's step
// keep their meaning, and the units the roll has not reached render with cur's cluster chart. A development BOM is
// never a target, so it carries nothing.
func carries(from, mid, cur Embedded) bool {
	if strings.HasSuffix(cur.Release, "-dev") {
		return false
	}
	for _, c := range Classify(from.BOM, cur.BOM) {
		if c.Blocking != "" {
			return false
		}
	}
	for _, c := range Classify(mid.BOM, cur.BOM) {
		if c.Blocking != "" || (c.Class != ClassRecordOnly && c.Class != ClassChart && c.Class != ClassAdded && c.Class != ClassProviderImage) {
			return false
		}
	}
	return true
}

// capmoxSwapImpact is the impact of the images.capmox row.
func capmoxSwapImpact(from, to *BOM) string {
	_, v, _ := strings.Cut(to.CAPI.Seed.Infrastructure, ":")
	identity, back := "", "ghcr.io/ionos-cloud/cluster-api-provider-proxmox:"+v
	if capmoxBuild(to) >= capmoxChecksIdentity {
		identity = " It also deletes no VM that is not the machine's: one that took the number of a machine deleted a moment before stays."
	}
	if from.Images.CAPMOX != "" {
		back = from.Images.CAPMOX
	}
	return "The Deployment " + capmoxNamespace + "/" + capmoxDeploy + " (the Cluster API provider for Proxmox) gets this image on the seed at the start of stage " +
		stageCluster + " and on the platform cluster at the start of stage " + stageWorkloadPlatform + ". The provider version stays " + v + ": the image is that version " +
		"built with go-proxmox v0.12.0, which deletes machines on pve-manager 9.2.30 and later (the upstream " + v + " image deletes none there)." + identity + " Each cluster starts " +
		"one new provider pod and removes the old one when the new one is Ready; while they change, Cluster API creates, repairs and deletes no machine. " +
		"No pod of a tenant restarts and no VM is touched. The run goes on only when the new pod is available: before it replaces or deletes any machine. " +
		"The way back, by hand on each of the two clusters: kubectl -n " + capmoxNamespace + " set image deploy/" + capmoxDeploy + " " + capmoxContainer +
		"=" + back + ". Not tried on a lab."
}

// later ends the reason of every change this release does not make.
const later = "not supported by this release: "

// thirdPartyChart is one third-party component an upgrade may move: its cluster, its component name and its chart's
// name. All three together match: renaming the component would move its ArgoCD Application too (a new name, the old
// one pruned), which is not a chart move.
type thirdPartyChart struct {
	cluster, name, chart string
}

// thirdPartyMoves are the third-party charts an upgrade may move (docs/managed-services.md, "Third-party chart
// moves"): cert-manager on the seed and on the platform cluster, and the platform cluster's cilium, CloudNativePG
// (component cnpg, chart cloudnative-pg), barman-cloud (chart plugin-barman-cloud), kamaji-crds, kamaji, kamaji-etcd,
// proxmox-csi (chart proxmox-csi-plugin) and the database engines' operators (mariadb-operator), which a release also
// adds through this list (Classify). kamaji and kamaji-crds move together (BOM.Validate). Each moves
// under the rules of the product's own charts: to a version whose entry lists the installed one in upgradeFrom (the
// release read that pair's upgrade notes and compared the render, thirdPartyReads and TestThirdPartyMoveRenders in
// upgrade_chart_test.go), with every other field of the component unchanged and values changed only by the pair's
// sanctioned delta (thirdPartyDeltas); and only in a pair that changes no k3s, Kubernetes version or node image (the
// pair gate in Classify). The tenant charts (tenantCharts) are not components and already move as record only. The
// other third-party charts (argocd, metallb, rustfs) are refused.
var thirdPartyMoves = []thirdPartyChart{
	{ClusterSeed, "cert-manager", "cert-manager"},
	{ClusterWorkload, "cert-manager", "cert-manager"},
	{ClusterWorkload, "cilium", "cilium"},
	{ClusterWorkload, "cnpg", "cloudnative-pg"},
	{ClusterWorkload, barmanCloud, "plugin-barman-cloud"},
	{ClusterWorkload, "kamaji-crds", "kamaji-crds"},
	{ClusterWorkload, "kamaji", "kamaji"},
	{ClusterWorkload, "kamaji-etcd", "kamaji-etcd"},
	{ClusterWorkload, "mariadb-operator", "mariadb-operator"},
	{ClusterWorkload, "proxmox-csi", "proxmox-csi-plugin"},
}

// thirdPartyMove reports whether thirdPartyMoves allows an upgrade to move c on its cluster.
func thirdPartyMove(c *Component) bool {
	return slices.Contains(thirdPartyMoves, thirdPartyChart{c.Cluster, c.Name, c.Chart.Name})
}

// thirdPartyNames is the list of charts thirdPartyMoves allows, in the table's order, for the reason every other
// third-party chart is refused with.
func thirdPartyNames() string {
	seen := map[string]bool{}
	var out []string
	for _, m := range thirdPartyMoves {
		if !seen[m.chart] {
			seen[m.chart] = true
			out = append(out, m.chart)
		}
	}
	return strings.Join(out, ", ")
}

// thirdPartyDelta is the values change an allow-listed third-party move may make besides its chart version: the
// chart (cluster, component and chart name, as thirdPartyMoves), the installed and the target chart versions, and the
// values the target BOM entry lays over the installed entry's (applyValuesDelta: a leaf replaces the installed one,
// nil removes an installed key, a map merges key by key).
type thirdPartyDelta struct {
	thirdPartyChart
	from, to string
	values   map[string]any
}

// thirdPartyDeltas are the sanctioned values deltas, one row per move that needs one: a third-party chart sometimes
// reads a value for the move alone (a compatibility version the chart checks while it upgrades, as Cilium's
// upgradeCompatibility names the minor the cluster was installed with), and the release that moves it then writes that
// value into the target BOM entry. The value stays in the installed entry after the move, and the next hop's row may
// replace it. A move the table has no row for changes no values: any other values change, and a delta row for another
// pair of versions, is refused as before. Cilium 1.18.16 to 1.19.12 needs none: it renders the same bytes with
// upgradeCompatibility "1.18" and without it (the chart's newest default that reads it is of 1.18).
//   - kamaji: resources, because the chart's default limits (200m CPU, 100Mi) restart the controller in a loop once a
//     tenant cluster exists (#1094; the run gives them to the installed controller first, kamajiRoom), and telemetry off (the chart reports to its vendor unless told not to).
//   - kamaji-etcd: the etcd server's image, newer than the chart's (etcd's RBAC separates the tenants), and the
//     defragmentation the new chart and the new Kamaji can schedule. etcd 3.6.18 is also the first 3.6 that makes the
//     rename at the end of a defragmentation durable, so the schedule comes with the image and not before it.
var thirdPartyDeltas = []thirdPartyDelta{
	{thirdPartyChart{ClusterWorkload, "kamaji", "kamaji"}, "26.11.2-edge", "26.12.4-edge", map[string]any{
		"resources": map[string]any{"limits": map[string]any{"cpu": "1", "memory": "1Gi"}, "requests": map[string]any{"cpu": "100m", "memory": "128Mi"}},
		"telemetry": map[string]any{"disabled": true},
	}},
	{thirdPartyChart{ClusterWorkload, "kamaji-etcd", "kamaji-etcd"}, "0.18.1", "0.19.0", map[string]any{
		"image": map[string]any{"repository": "quay.io/coreos/etcd", "tag": "v3.6.18@sha256:e7cdad1d740f7bc56a7a7e74fcb25a69da77cf73794d9c196023c9d848fc084f"},
		"datastore": map[string]any{"defragmentation": map[string]any{"schedule": "0 3 * * 0", "timeZone": "Etc/UTC",
			"rule":  "dbSizeFree > 200*1024*1024 && dbSize + dbSizeInUse < dbQuota*0.9",
			"image": "ghcr.io/ahrtr/etcd-defrag:v0.48.0@sha256:7b579eff06a7e2feeb16360f67a7540dfa1b8365456df417b80df94b3f9b44b5"}},
	}},
}

// thirdPartyDeltaFor is the values delta sanctioned for the move of chart from version from to version to: nil when
// the pair has none. A row never matches the same version twice: a values-only change is no move.
func thirdPartyDeltaFor(c *Component, from, to string) map[string]any {
	if from == to {
		return nil
	}
	for _, d := range thirdPartyDeltas {
		if d.thirdPartyChart == (thirdPartyChart{c.Cluster, c.Name, c.Chart.Name}) && d.from == from && d.to == to {
			return d.values
		}
	}
	return nil
}

// applyValuesDelta lays over on base as a sanctioned change: a leaf in over replaces the installed one, a nil
// removes an installed key and a map merges key by key. base is not modified. (mergeValues refuses a disagreeing
// leaf, which is right for a run's values against the BOM: a delta is the sanction, so it wins.)
func applyValuesDelta(base, over map[string]any) map[string]any {
	out := maps.Clone(base)
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range over {
		if v == nil {
			delete(out, k)
			continue
		}
		if vm, ok := v.(map[string]any); ok {
			bm, _ := out[k].(map[string]any)
			out[k] = applyValuesDelta(bm, vm)
			continue
		}
		out[k] = v
	}
	return out
}

// thirdPartyValuesOK reports whether t's values are the ones an upgrade from f may move t to: equal to the installed
// entry's, or, for an allow-listed third-party chart, the installed ones with the pair's sanctioned delta laid over
// them (applyValuesDelta: a delta leaf replaces the installed value, nil removes a key) and nothing else: a value the
// delta does not name, in the installed entry or in the target, is not a delta and is refused.
func thirdPartyValuesOK(f, t *Component) bool {
	if reflect.DeepEqual(f.Values, t.Values) {
		return true
	}
	d := thirdPartyDeltaFor(t, f.Chart.Version, t.Chart.Version)
	if d == nil || !thirdPartyMove(t) {
		return false
	}
	out := applyValuesDelta(f.Values, d)
	// A target entry with no values decodes as nil, while a delta that removes the last installed key leaves {}.
	if len(out) == 0 && len(t.Values) == 0 {
		return true
	}
	return reflect.DeepEqual(out, t.Values)
}

// certManagerImpact is the impact of a cert-manager row.
const certManagerImpact = "cert-manager moves to the new chart version. ArgoCD applies its CRDs in place (v1 stays the only version) and removes what " +
	"the new chart no longer renders. Each of the controller, cainjector and webhook Deployments starts its new pod and removes the old one only " +
	"when the new one is Ready; the three roll together. The wave waits until ArgoCD reports the three Deployments rolled (Healthy against the " +
	"new chart) and the sync, the chart's startupapicheck Job included, Succeeded. Certificates and their Secrets stay. On a lab (one sample, " +
	"v1.20.2 to v1.21.3) the run took 3 minutes 8 seconds, about a minute and a half per cluster, no Certificate was issued again and no webhook refused a request; " +
	"a one-node seed's API was slow for about half a minute while it pulled the new images. The webhooks of Cluster API and Kamaji keep their " +
	"certificates. No pod of a tenant restarts, no machine is replaced and nothing " +
	"is written on Proxmox, so no seed backup is needed. There is no way back: a platform does not go back to a BOM, and cert-manager documents no " +
	"downgrade; its upgrade guide advises a backup of the cert-manager resources first (kubectl get certificates,issuers,clusterissuers -A -o yaml " +
	"on the seed and on the platform cluster)."

// thirdPartyRestarts is, by chart, what a move restarts and what stops meanwhile, as the release that pins it read it
// (cert-manager's is in certManagerImpact). A chart without an entry names the release notes. Read in upstream's
// documents and source, not on a lab:
//   - cloudnative-pg: docs/src/installation_upgrade.md ("Upgrades") of v1.30: an operator update rolls every cluster at
//     once, unless ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES is on, which the render sets (cnpgInPlaceChart). The operator
//     then ignores the image of a pod's bootstrap container alone (checkPodSpecIsOutdated): one that renders any other field
//     of a pod differently still rolls every database, so a release tries its pair. 1.30.1 to 1.30.2 was run on a test
//     cluster, with one and three instances, with backups on: no write of over 2,300 failed in either, and no pod changed.
//   - plugin-barman-cloud: no release moves it (its BOM entry has no upgradeFrom). Its Deployment is Recreate
//     (web/docs/installation.mdx). The operator compares each pod with what the plugin would inject now, and the sidecar's
//     image is the plugin's version. In-place updates do not cover it.
//   - kamaji: a changed control plane Deployment is rolled out blue/green (docs/content/guides/upgrade.md). 26.12.4-edge
//     builds the one of 26.11.2-edge for a shared etcd (internal/builders/controlplane/deployment.go) and adds
//     --keepalive-time to the konnectivity agent (internal/resources/konnectivity/agent.go), a DaemonSet in the tenant's
//     cluster.
//   - kamaji-etcd: three members (etcd.go), so a restart is no gap; with one member it is one, and the tenant API server's probes are Kamaji's
//     defaultProbe (/livez every 10 seconds, three failures). etcd 3.6.12 to 3.6.18 on one data directory, with the
//     chart's flags and etcd's users on, was run with the two released binaries on a workstation: data, revision, users
//     and roles stay.
//   - cilium and proxmox-csi-plugin: thirdPartyReads (upgrade_chart_test.go) names what was read.
var thirdPartyRestarts = map[string]string{
	"cilium": "The Cilium agent and its Envoy proxy are each replaced on up to two nodes at a time, and the one operator pod once. While a node's agent is down, " +
		"its loaded programs keep forwarding and keep the policies: upstream expects little or no effect on connections that meet no policy or an " +
		"L3/L4 policy. Until that agent is Ready the node starts no new pod and applies no new or changed policy, and DNS lookups through Cilium's " +
		"DNS proxy fail there: those of every sandbox on the platform cluster, and of every function with network rules of its own. kube-proxy and MetalLB are not restarted. " +
		"Not tried on a lab. Upstream asks for a pre-flight check before the move; the run makes none (docs/managed-services.md, \"A Cilium move\").",
	"proxmox-csi-plugin": "The node plugin is replaced one node at a time and the one controller pod once. A mounted volume stays mounted: the driver is not in " +
		"the path of its reads and writes. While the controller is replaced no volume is created, attached, detached, resized or deleted, and while a " +
		"node's plugin is replaced none is mounted or unmounted there: a pod that needs it waits, and Kubernetes tries again. The StorageClass std does " +
		"not change. Not tried on a lab.",
	"cloudnative-pg": "The CloudNativePG operator restarts; meanwhile no database is created, changed or failed over. The new operator then replaces its " +
		"instance manager inside the running pods of the tenants' PostgreSQL and FerretDB databases: no pod is created again, PostgreSQL keeps " +
		"running and open connections stay. On a test cluster, with one and with three instances and with backups turned on, no write failed. The " +
		"pods go on showing the old operator's image. A backup or a restore that runs during the move can fail and must be started again. The run first sets " +
		"on each database that a later restart closes open connections after 5 seconds and, with several instances, switches to a replica in " +
		"place of restarting the primary: setting it restarts nothing. The databases of other engines are not touched.",
	"plugin-barman-cloud": "The backup plugin's pod is stopped before the new one starts, so no backup starts for a moment. A new plugin version " +
		"then RESTARTS EVERY PostgreSQL and FerretDB database with backups turned on: the plugin runs as a sidecar in each of their pods, and a pod with another " +
		"sidecar image is created again. A database with one instance does not answer until its pod is back; one with more takes no writes for seconds while " +
		"a replica takes over. Open connections are cut and applications must reconnect. The data volumes and the stored backups stay. A database without " +
		"backups does not restart for this row. Tell the tenants before you start.",
	"kamaji-crds": "The Kamaji CRDs (DataStore, KubeconfigGenerator, TenantControlPlane) are updated in place, before the kamaji controller of the same " +
		"version starts in a later wave; until then the installed controller runs with the new CRDs. The chart has no pod, so nothing restarts for this " +
		"row. ArgoCD never prunes this component: a CRD the new chart no longer renders stays, with every object of its kind.",
	"kamaji-etcd": "etcd holds the state of every tenant cluster. A store of one member first grows to three (the row etcd.members); then its members are " +
		"replaced one at a time, each only when all are healthy, and no tenant API server loses etcd. Pods that run in the tenant clusters are not touched. While " +
		"the store grows, each tenant API server is replaced once, one cluster at a time: open connections are closed and must be made again, and a cluster " +
		"that waits for its turn cannot be changed or deleted. On a site that keeps one member (etcdMembers: 1) the API server of EVERY tenant cluster fails while etcd restarts, " +
		"for about 10 to 16 seconds, and some answer again only minutes later: tell the tenants before you start. " +
		"The data stays: the StatefulSet is updated in place and keeps its volume and etcd's users; the certificates are issued again from the same CA. etcd 3.6.18 opens what 3.6.12 wrote. " +
		"The move also schedules a defragmentation, Sundays at 03:00 UTC: it does nothing unless at least 200 MiB can be won back. Not tried on a lab.",
	"kamaji": "The Kamaji controller restarts at the new version, after its CRDs (kamaji-crds) are in, with more CPU and memory than the chart gives " +
		"it and with its reports to the vendor turned off. Unless it has them already, the installed controller gets that CPU and memory first, at the start of the " +
		"stage, and restarts once for it: the rest of the upgrade needs it. The new pod starts before the old one stops. While the new one takes over, tenant clusters are not created, changed, scaled or deleted for a short time. The API servers of existing ones are Deployments of their own and " +
		"keep serving. The new controller then reads every tenant control plane. It renders the API servers as before, so none restarts. It gives the konnectivity " +
		"agent a new flag, so in every tenant cluster the agent's pods are replaced, one node at a time: kubectl logs and exec, and calls of the API server to a " +
		"webhook in the cluster, can fail for a moment. Not tried on a lab.",
}

// thirdPartyImpact is the impact of an allow-listed third-party chart row. cert-manager's is what its release measured
// and read (certManagerImpact); the others say what the chart's Application move does and what it restarts
// (thirdPartyRestarts, from upstream's documents and source, not from a lab), or name the release notes of the move for that.
func thirdPartyImpact(c *Component) string {
	if c.Chart.Name == "cert-manager" {
		return certManagerImpact
	}
	restarts := thirdPartyRestarts[c.Chart.Name]
	if restarts == "" {
		restarts = "What the move restarts, and what stops meanwhile, is in the notes of this release (docs/managed-services.md, " +
			"\"Third-party chart moves\")."
	}
	return c.Name + " moves to the new chart version. ArgoCD syncs only the objects the new chart renders differently, and the chart's own rollout " +
		"replaces the pods it changed. " + restarts + " The release read the pair's upgrade notes and compared the render before it listed the installed " +
		"version in upgradeFrom. No machine of the platform cluster is replaced and nothing is written on Proxmox, so no seed backup is needed. " +
		"There is no way back: a platform does not go back to a BOM."
}

// k3sVersion splits "v1.35.10+k3s1" into major, minor, patch and the k3s build.
func k3sVersion(v string) (n [4]int, err error) {
	core, build, ok := strings.Cut(v, "+k3s")
	if !ok {
		return n, fmt.Errorf("k3s version %q: want vMAJOR.MINOR.PATCH+k3sN", v)
	}
	if n[0], n[1], n[2], err = kamaji.ParseVersion(core); err == nil {
		n[3], err = strconv.Atoi(build)
	}
	return n, err
}

// k3sStep is why k3s does not move from version from to version to ("" when it does): never back, and at most one
// minor up. The same version is no step; Classify and the stage decide that case before they ask.
func k3sStep(from, to string) string {
	f, err := k3sVersion(from)
	if err != nil {
		return err.Error()
	}
	t, err := k3sVersion(to)
	switch {
	case err != nil:
		return err.Error()
	case slices.Compare(t[:], f[:]) < 0:
		return "k3s never goes back"
	case t[0] != f[0] || t[1] > f[1]+1:
		return fmt.Sprintf("one minor at a time: go through %d.%d first", f[0], f[1]+1)
	}
	return ""
}

// slug writes a version for a name: "v1.35.10+k3s1" as "v1.35.10-k3s1".
func slug(v string) string { return strings.ReplaceAll(v, "+", "-") }

// Classify lists every difference between two BOMs for a move from from to to, each with its class. This release moves
// a platform only when the BOMs differ in the product's own charts: the release line, the tenant charts, and the charts
// of our own repository (proxcloud-platform as capi, capi-tenant and platform; proxmox-kamaji-cluster as pc-platform)
// at a version whose entry lists the old one in upgradeFrom; in a third-party chart of thirdPartyMoves by the same rule
// (cluster, component name and chart name together; values changed only by the pair's sanctioned delta,
// thirdPartyDeltas), but only in a pair that changes no k3s, Kubernetes version or node image; and in the seed's k3s,
// by a patch, a k3s build or one minor up (class seed, with what the run writes on the seed as class site). Everything
// else is refused with its reason: the seed image, clusterctl and the providers, a third-party chart not on the
// allow-list (with upgradeFrom or not), and a component that is added, removed or changed in anything but its chart
// version (a feature component marked Feature and one of ours or on the allow-list is added, class added). The
// Kubernetes version (never back, at most one minor up), the node image and, together with a new node image, kube-vip
// are class machines when the target's cluster chart can order a rollout: the run then replaces every machine of the
// platform cluster (roll.go).
func Classify(from, to *BOM) []PlanChange {
	out := []PlanChange{}
	pin := func(name, f, t, class, text string) {
		if f == t {
			return
		}
		c := PlanChange{Name: name, From: f, To: t, Class: class, Impact: text}
		if class == ClassRefused {
			c.Impact, c.Blocking = "", later+text
		}
		out = append(out, c)
	}
	image := func(im VMImage) string { return im.Package + ":" + im.Tag + "@" + im.Digest }
	chart := func(c Chart) string { return c.Repo + "/" + c.Name + ":" + c.Version + "@" + c.Digest }
	k3s := func(k K3s) string {
		return k.Version + " (binary " + k.Binary.SHA256 + " " + k.Binary.URL + ", install script " + k.InstallScript.SHA256 + " " + k.InstallScript.URL + ")"
	}
	pin("release", from.Release, to.Release, ClassRecordOnly, "Nothing is synced for it: the platform's record and the labels of its objects name the new release. "+
		"The run also restarts the Cluster API providers for Proxmox and for Kamaji once, if their memory limit is still under "+providerMemory+": it raises it (providers that have it are not touched). "+
		"For some seconds no machine is made or deleted, and a machine that is being cloned then can stay stopped: start when none is being made. No pod of a tenant restarts.")
	// The three pins in every machine's spec. A new node image replaces every machine of the platform cluster, and so
	// does a new Kubernetes version (which always comes with its image: BOM.Validate ties the image's tag to the
	// version). The run orders it (roll.go), which needs the cluster chart that can hold a MachineDeployment back.
	const rolls = "Every machine of the platform cluster is replaced by Cluster API, the control plane first, then one node group and node at a time. " +
		"The rows roll/… say per unit what stops serving meanwhile."
	newImage := image(from.Kubernetes.NodeImage) != image(to.Kubernetes.NodeImage)
	machines := func(name, f, t, refusal string) {
		chartV := ClusterChartVersion(to)
		switch {
		case refusal != "":
			pin(name, f, t, ClassRefused, refusal)
		case !kamaji.ChartHasRollOrder(chartV):
			pin(name, f, t, ClassRefused, fmt.Sprintf("the BOM names cluster chart %s, which cannot order a rollout (it needs %s or newer)", chartV, kamaji.RollOrderChartVersion))
		case f != t:
			out = append(out, PlanChange{Name: name, From: f, To: t, Class: ClassMachines, Stage: stageCluster, Impact: rolls})
		}
	}
	step := ""
	if from.Kubernetes.Version != to.Kubernetes.Version {
		step = k8sStep(from.Kubernetes.Version, to.Kubernetes.Version)
	}
	machines("kubernetes.version", from.Kubernetes.Version, to.Kubernetes.Version, step)
	machines("kubernetes.nodeImage", image(from.Kubernetes.NodeImage), image(to.Kubernetes.NodeImage), "")
	pin("seed.image", image(from.Seed.Image), image(to.Seed.Image), ClassRefused,
		"only a rebuilt seed would boot it, and a ready seed is never rebuilt")
	switch fk, tk := from.Seed.K3s, to.Seed.K3s; {
	case fk.Version == tk.Version:
		pin("seed.k3s", k3s(fk), k3s(tk), ClassRefused, "the same k3s version with another sha256 or URL: a published k3s version does not change")
	case k3sStep(fk.Version, tk.Version) != "":
		pin("seed.k3s", k3s(fk), k3s(tk), ClassRefused, k3sStep(fk.Version, tk.Version))
	default:
		out = append(out, PlanChange{Name: "seed.k3s", From: fk.Version, To: tk.Version, Class: ClassSeed, Stage: stageSeedK3s,
			Impact: "The k3s binary on the seed VM is replaced and k3s is restarted. The seed's API is away for about a minute. Meanwhile only " +
				"reconciliation stops: Cluster API replaces or repairs no machine, the seed's ArgoCD syncs none of the platform's own components, and no " +
				"platform run goes on. The platform cluster, every tenant cluster, the tenant API servers and the databases keep serving. ArgoCD and " +
				"Cluster API on the seed keep their state: etcd on the seed's disk is not touched."})
		for _, w := range [][3]string{
			{"seed-k3s-job", "Job " + SeedPortalNamespace + "/" + k3sJobName(tk.Version) + " on the seed",
				"A privileged Job on the seed downloads the binary, checks its sha256 and restarts k3s. The run deletes the Job after it has read its result."},
			{"seed-etcd-snapshot", k3sSnapshots + "/" + k3sSnapshotName(fk.Version) + "-<node>-<time>",
				"The Job first saves a snapshot of the seed's etcd (k3s etcd-snapshot save). It is kept: k3s prunes no snapshot saved on demand."},
			{"seed-k3s-config", k3sLeaderElectFile,
				"Before it replaces the binary the Job writes this k3s config drop-in: leader-elect=false for kube-controller-manager, kube-scheduler and " +
					"k3s's cloud-controller-manager, which a seed of one server does not need and which ended k3s when a slow disk made one miss its lease. " +
					"It takes effect with the restart. /etc/rancher/k3s/config.yaml stays as installed. To undo it by hand: delete the file and restart k3s."},
			{"seed-k3s-binary", "/usr/local/bin/k3s, the previous binary kept as /usr/local/bin/k3s.prev",
				"The binary is replaced only after the download passed its sha256. The install script is not run again: the unit stays. " +
					"The way back if the seed's API does not return, by hand over SSH: " + seedK3sWayBack(from, to) + ". Not tried on a lab."},
		} {
			out = append(out, PlanChange{Name: w[0], To: w[1], Class: ClassSite, Stage: stageSeedK3s, Impact: w[2]})
		}
	}
	kubeVipAlone := ""
	if !newImage {
		kubeVipAlone = "kube-vip is in the control plane's machine spec, so the control plane machine would be replaced; kube-vip moves only together with a new node image, when the control plane is replaced anyway"
	}
	machines("images.kubeVip", from.Images.KubeVip, to.Images.KubeVip, kubeVipAlone)
	// The provider versions the image carries are capi.* (deploy/tests/test_clusterctl_image.py keeps them equal), and
	// a change of one of those is refused below: another image at the same versions installs nothing.
	pin("images.clusterctl", from.Images.Clusterctl, to.Images.Clusterctl, ClassProviderImage,
		"The clusterctl hook Job of the chart proxcloud-platform runs with this image the next time ArgoCD runs it, on the seed and on the platform cluster. "+
			"It finds every provider at its version and installs nothing: the provider versions do not change. No provider pod and no pod of a tenant restarts for it.")
	// From "" is a BOM of the releases before the pin: the platform then runs the upstream image of the same version.
	if f, t := from.Images.CAPMOX, to.Images.CAPMOX; f != t && t != "" {
		out = append(out, PlanChange{Name: "images.capmox", From: f, To: t, Class: ClassProviderImage, Stage: stageCluster, Impact: capmoxSwapImpact(from, to)})
	} else {
		pin("images.capmox", f, t, ClassRefused, "a platform that runs this release's build of the proxmox provider does not go back to a BOM without one")
	}
	for _, side := range []struct {
		name string
		f, t Providers
	}{{"capi.seed", from.CAPI.Seed, to.CAPI.Seed}, {"capi.workload", from.CAPI.Workload, to.CAPI.Workload}} {
		for _, p := range [][3]string{{"core", side.f.Core, side.t.Core}, {"bootstrap", side.f.Bootstrap, side.t.Bootstrap},
			{"controlPlane", side.f.ControlPlane, side.t.ControlPlane}, {"infrastructure", side.f.Infrastructure, side.t.Infrastructure},
			{"ipam", side.f.IPAM, side.t.IPAM}, {"addon", side.f.Addon, side.t.Addon}} {
			pin(side.name+"."+p[0], p[1], p[2], ClassRefused, "the Cluster API providers are upgraded (clusterctl upgrade) only by a later release")
		}
	}
	const tenantChart = "The run writes the chart on the provider: new tenants get it. An existing tenant keeps its chart until its own chart upgrade."
	pin("tenantCharts.kubernetes", chart(from.TenantCharts.Kubernetes), chart(to.TenantCharts.Kubernetes), ClassRecordOnly, tenantChart)
	pin("tenantCharts.database", chart(from.TenantCharts.Database), chart(to.TenantCharts.Database), ClassRecordOnly,
		tenantChart+" Adding instances to a PostgreSQL or FerretDB database, or turning its backups on, can move it to this chart too.")

	find := func(b *BOM, cluster, name string) *Component {
		for i := range b.Components {
			if c := &b.Components[i]; c.Cluster == cluster && c.Name == name {
				return c
			}
		}
		return nil
	}
	refuse := func(c *Component, fromV, toV, why string) {
		out = append(out, PlanChange{Cluster: c.Cluster, Name: c.Name, From: fromV, To: toV, Class: ClassRefused, Blocking: later + why})
	}
	var thirdParty []int // the rows of thirdPartyMove components, which the pair gate below may refuse
	for i := range to.Components {
		t := &to.Components[i]
		f := find(from, t.Cluster, t.Name)
		switch {
		case f == nil && t.Name == barmanCloud && t.Cluster == ClusterWorkload && t.Namespace != "" && func() bool {
			cnpg := find(to, ClusterWorkload, "cnpg")
			return cnpg != nil && t.Namespace == cnpg.Namespace
		}():
			// The database backup plugin joins cnpg's namespace on an upgrade: a controller and the barmancloud.cnpg.io
			// CRDs there (cnpg already owns the namespace's metadata). It starts no engine pod and no database,
			// and the database chart needs its ObjectStore CRD before any platform-managed backup is rendered.
			namespace := t.Namespace
			if c := find(to, ClusterWorkload, "cnpg"); c != nil {
				namespace = c.Namespace
			}
			wave := t.Wave
			out = append(out, PlanChange{Cluster: t.Cluster, Name: t.Name, To: t.Chart.Version, Class: ClassAdded, Stage: stageWorkloadPlatform, Wave: &wave,
				Impact: "New in this release: the CloudNativePG barman-cloud backup plugin (" + t.Chart.Name + " " + t.Chart.Version + ") is applied in " + namespace + " in its wave, " +
					"with its barmancloud.cnpg.io CRDs and its controller. No engine pod of a database restarts and no machine is replaced."})
		case f == nil && (t.Feature != "" && (ownPackage(t.Chart.Repo) || t.Feature == FeatureObjectStore || thirdPartyMove(t)) || t.Name == servicesGateway && to.Feature(FeatureObjectStore) != nil):
			// An addition an upgrade makes: a chart rendered only for an installation whose settings ask for its
			// feature (BOM.For). For every other installation the move changes nothing of it. The object store pair is
			// a third-party chart (rustfs) and its gateway front follows the same feature: the pair is added together
			// and the gateway only with both stores declared. A third-party operator chart (the DB engines' operators)
			// is added the same way: it is marked with its feature, and it is on thirdPartyMoves, the allow-list of
			// third-party charts a release reads and moves.
			wave := t.Wave
			feature, setting := t.Feature, t.Feature
			if setting == FeatureObjectStore || feature == "" {
				setting = "objectStore"
			}
			if feature == "" {
				feature = FeatureObjectStore
			}
			if databaseOperatorOf(t) != nil {
				setting = "databases"
			}
			out = append(out, PlanChange{Cluster: t.Cluster, Name: t.Name, To: t.Chart.Version, Class: ClassAdded, Stage: stageWorkloadPlatform, Wave: &wave,
				Impact: "New in this release, and rendered only when the settings ask for it (feature " + feature + ", spec." + setting + "): nothing is synced for it on a " +
					"platform whose settings do not. No pod of a tenant restarts and no machine is replaced."})
		case f == nil:
			refuse(t, "", t.Chart.Version, "a component is added to an installed platform only by a later release")
		case f.Wave != t.Wave || f.Install != t.Install || f.Namespace != t.Namespace || f.Group != t.Group || f.Stateful != t.Stateful ||
			f.Chart.Repo != t.Chart.Repo || f.Chart.Name != t.Chart.Name || !thirdPartyValuesOK(f, t):
			refuse(t, f.Chart.Version, t.Chart.Version, "the component's wave, install mode, namespace, node group, chart source or values changed, and a run moves only a chart version")
		case f.Chart.Version == t.Chart.Version && f.Chart.Digest == t.Chart.Digest:
		case !ownPackage(t.Chart.Repo) && !thirdPartyMove(t):
			refuse(t, f.Chart.Version+"@"+f.Chart.Digest, t.Chart.Version+"@"+t.Chart.Digest,
				"a third-party chart is upgraded only by a later release (this one moves the product's own charts and "+thirdPartyNames()+")")
		case f.Chart.Version == t.Chart.Version:
			refuse(t, f.Chart.Digest, t.Chart.Digest, "the same chart version with another digest: a published chart version does not change")
		case !slices.Contains(t.UpgradeFrom, f.Chart.Version):
			why := fmt.Sprintf("version %s is not in upgradeFrom of %s: the release did not check this move", f.Chart.Version, t.Chart.Version)
			if len(t.UpgradeFrom) > 0 {
				why += ". It checked the move from " + strings.Join(t.UpgradeFrom, ", ") + ": first finish an upgrade to a release that pins " +
					"such a version, with that release's build, then start this one"
			}
			refuse(t, f.Chart.Version, t.Chart.Version, why)
		default:
			wave := t.Wave
			c := PlanChange{Cluster: t.Cluster, Name: t.Name, From: f.Chart.Version, To: t.Chart.Version, Class: ClassChart, Stage: stageSeedPlatform, Wave: &wave,
				Impact: "The Application moves to the new chart version. ArgoCD syncs only the objects the new chart renders differently, and starts no sync when " +
					"there is none. No pod of a tenant restarts."}
			switch {
			case t.Cluster == ClusterSeed && t.Name == ClusterName:
				c.Stage = stageCluster
				c.Impact = "The Application moves to the new chart version. ArgoCD syncs only the Cluster API objects of the platform cluster that the new chart " +
					"renders differently. Before any sync the run checks that no machine or bootstrap template is new " +
					"and that the control plane is unchanged, and fails with " + CodeUnexpectedRollout + " otherwise: no machine is replaced."
			case t.Cluster == ClusterWorkload:
				c.Stage = stageWorkloadPlatform
			}
			if _, hook := clusterctlProviders(to, *t); hook {
				c.Impact = "The Application moves to the new chart version. ArgoCD syncs, and runs the chart's clusterctl hook again, only when the new chart renders " +
					"an object differently; the hook then finds every provider at its version and changes nothing. No pod of a tenant restarts."
			}
			if !ownPackage(t.Chart.Repo) {
				c.Impact = thirdPartyImpact(t)
				thirdParty = append(thirdParty, len(out))
			}
			out = append(out, c)
		}
	}
	// Where the control planes of tenant clusters start to request CPU, etcd does too (etcdValues). It replaces the members,
	// which no other row says when their chart stays.
	if f, t := etcdComponent(from), etcdComponent(to); f != nil && t != nil && f.Chart.Version == t.Chart.Version &&
		!kamaji.ChartHasControlPlaneCPU(from.TenantCharts.Kubernetes.Version) && kamaji.ChartHasControlPlaneCPU(to.TenantCharts.Kubernetes.Version) {
		out = append(out, PlanChange{Cluster: ClusterName, Name: etcdCPU, To: etcdMemberCPU, Class: ClassChart, Stage: stageWorkloadPlatform,
			Impact: "The etcd that holds the state of every tenant cluster requests CPU, as the control planes of cluster chart " + kamaji.ControlPlaneCPUChartVersion +
				" do: without it a busy machine would serve etcd last. Its members are replaced for it: three one at a time, so that the tenant API servers keep serving. A single member restarts, " +
				"and every tenant API server is away for some seconds; the upgrade is refused while a tenant cluster there has several control planes."})
	}
	// A third-party chart moves in a release of its own: the seed's charts sync after its k3s (stage 5a), the platform
	// cluster's after the roll, so in one run the old chart would meet the new Kubernetes first.
	var also []string
	for _, c := range out {
		if c.Class == ClassSeed || c.Class == ClassMachines {
			also = append(also, c.Name)
		}
	}
	for _, i := range thirdParty {
		if len(also) == 0 {
			break
		}
		out[i] = PlanChange{Cluster: out[i].Cluster, Name: out[i].Name, From: out[i].From, To: out[i].To, Class: ClassRefused, Blocking: later +
			"a third-party chart moves only in an upgrade that changes no k3s, Kubernetes version or node image, and this one also changes " +
			strings.Join(also, ", ") + ". First finish an upgrade to a release with this one's Kubernetes version (" + to.Kubernetes.Version +
			"), k3s (" + to.Seed.K3s.Version + ") and node image (" + to.Kubernetes.NodeImage.Tag + "), with that release's build, then start this one"}
	}
	for i := range from.Components {
		if f := &from.Components[i]; find(to, f.Cluster, f.Name) == nil {
			refuse(f, f.Chart.Version, "", "a component is removed from an installed platform only by a later release")
		}
	}
	return out
}
