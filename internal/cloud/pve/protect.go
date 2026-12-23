package pve

// protect.go — the "Protected" add-on. On local ZFS: replication to a second node plus an HA resource with a strict
// node-affinity rule over those two nodes. RPO = the replication schedule plus the sync time; a failover loses what
// was written after the last sync. On shared storage (RBD, NFS, shared LVM) every node already reaches the disks, so
// it is the HA resource alone, with no job, no replica and no rule.
//
// Lifecycle on ZFS: enable creates the job and syncs. HA is added only once a first sync has landed, because HA recovery
// before that would have nothing to start from. A VM carries tag pc-protected from enable on; ReconcileProtection
// (run on read and on every sync) moves it forward and reports its state. A live job outranks the tag, which a rollback
// to an older snapshot can take away: the tag is derived again from the job.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	tagProtected = "pc-protected"
	// tagProtectedSince carries when the first sync was seen to land: what the add-on is billed from.
	tagProtectedSince = "pc-p-"
	// DefaultReplicationSchedule is a pvesr calendar event: every 15 minutes.
	DefaultReplicationSchedule = "*/15"
	replicationScheduleMinutes = 15
)

// Protection states.
const (
	ProtectionSyncing  = "syncing"  // job exists, no first sync yet: billed nothing, no failover
	ProtectionActive   = "active"   // synced and HA managed
	ProtectionDegraded = "degraded" // HA managed, but the last sync failed or is older than twice the schedule

	ProtectionModeShared = "shared" // no replica: the disks are on shared storage
)

// ReplicationJob is one row of /cluster/replication.
type ReplicationJob struct {
	ID       string `json:"id"`
	Guest    int    `json:"guest"`
	Target   string `json:"target"`
	Source   string `json:"source"`
	Schedule string `json:"schedule"`
	// RemoveJob is set between a job's delete and pvesr's next pass, which removes the replica and then the job.
	RemoveJob string `json:"remove_job"`
}

// ReplicationStatus is GET /nodes/{node}/replication/{id}/status.
type ReplicationStatus struct {
	LastSync  int64  `json:"last_sync"`
	Duration  any    `json:"duration"`
	FailCount int    `json:"fail_count"`
	Error     string `json:"error"`
	NextSync  int64  `json:"next_sync"`
}

func (c *Client) ListReplicationJobs(ctx context.Context) ([]ReplicationJob, error) {
	var out []ReplicationJob
	if err := c.get(ctx, "/cluster/replication", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CreateReplicationJob adds job <guest>-0.
func (c *Client) CreateReplicationJob(ctx context.Context, guest int, target, schedule string) (string, error) {
	id := strconv.Itoa(guest) + "-0"
	err := c.post(ctx, "/cluster/replication", url.Values{
		"id": {id}, "type": {"local"}, "target": {target}, "schedule": {schedule},
	}, nil)
	return id, err
}

// DeleteReplicationJob removes the job and, through pvesr, the replica. force drops the job at once without
// touching the target, for when that node is down; the replica volume then stays on it.
func (c *Client) DeleteReplicationJob(ctx context.Context, id string, force bool) error {
	form := url.Values{}
	if force {
		form.Set("force", "1")
	}
	return c.delete(ctx, "/cluster/replication/"+id, form, nil)
}

func (c *Client) GetReplicationStatus(ctx context.Context, node, id string) (*ReplicationStatus, error) {
	var status map[string]json.RawMessage
	if err := c.get(ctx, "/nodes/"+node+"/replication/"+id+"/status", nil, &status); err != nil {
		return nil, err
	}
	return knownReplicationStatus(status)
}

// knownReplicationStatus refuses a status without its last sync or fail count: "not said" is not "never synced".
func knownReplicationStatus(status map[string]json.RawMessage) (*ReplicationStatus, error) {
	for _, key := range []string{"last_sync", "fail_count"} {
		var n int64
		if raw, ok := status[key]; !ok || string(raw) == "null" || json.Unmarshal(raw, &n) != nil || n < 0 {
			return nil, errors.New("replication status incomplete")
		}
	}
	raw, _ := json.Marshal(status)
	var st ReplicationStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func (c *Client) ScheduleReplicationNow(ctx context.Context, node, id string) error {
	return c.post(ctx, "/nodes/"+node+"/replication/"+id+"/schedule_now", url.Values{}, nil)
}

// AddHAResource puts vm:<id> under HA, started. One restart on its node, then relocation.
func (c *Client) AddHAResource(ctx context.Context, vmid int) error {
	return c.post(ctx, "/cluster/ha/resources", url.Values{
		"sid": {"vm:" + strconv.Itoa(vmid)}, "state": {"started"}, "max_restart": {"1"}, "max_relocate": {"1"},
	}, nil)
}

func (c *Client) RemoveHAResource(ctx context.Context, vmid int) error {
	return c.delete(ctx, "/cluster/ha/resources/vm:"+strconv.Itoa(vmid), nil, nil)
}

func haRuleID(vmid int) string { return "pc-vm-" + strconv.Itoa(vmid) }

// AddNodeAffinityRule binds the VM to its two nodes, strictly. Equal priority on purpose: a recovered node must not
// pull the VM back by itself, which would be a second interruption nobody asked for.
func (c *Client) AddNodeAffinityRule(ctx context.Context, vmid int, nodes []string) error {
	return c.post(ctx, "/cluster/ha/rules", url.Values{
		"rule": {haRuleID(vmid)}, "type": {"node-affinity"}, "resources": {"vm:" + strconv.Itoa(vmid)},
		"nodes": {strings.Join(nodes, ",")}, "strict": {"1"},
	}, nil)
}

func (c *Client) DeleteHARule(ctx context.Context, vmid int) error {
	return c.delete(ctx, "/cluster/ha/rules/"+haRuleID(vmid), nil, nil)
}

// HARule is one row of GET /cluster/ha/rules.
type HARule struct {
	Rule string `json:"rule"`
}

func (c *Client) ListHARules(ctx context.Context) ([]HARule, error) {
	var out []HARule
	if err := c.get(ctx, "/cluster/ha/rules", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// HAResource is one row of GET /cluster/ha/resources.
type HAResource struct {
	SID   string `json:"sid"`
	State string `json:"state"`
}

func (c *Client) ListHAResources(ctx context.Context) ([]HAResource, error) {
	var out []HAResource
	if err := c.get(ctx, "/cluster/ha/resources", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// clusterQuorum reads what HA needs from /cluster/status: quorum and the node count.
func (c *Client) clusterQuorum(ctx context.Context) (quorate bool, nodes int, err error) {
	var rows []struct {
		Type    string `json:"type"`
		Quorate int    `json:"quorate"`
		Nodes   int    `json:"nodes"`
	}
	if err = c.get(ctx, "/cluster/status", nil, &rows); err != nil {
		return false, 0, err
	}
	for _, r := range rows {
		if r.Type == "cluster" {
			return r.Quorate == 1, r.Nodes, nil
		}
	}
	return false, 1, nil // a standalone node has no cluster row
}

// hasQDevice: a 2-node cluster has HA quorum only with one.
func (c *Client) hasQDevice(ctx context.Context) bool {
	var out map[string]any
	if err := c.get(ctx, "/cluster/config/qdevice", nil, &out); err != nil {
		return false
	}
	return len(out) > 0
}

// ProtectionReady says whether this cluster can run the add-on at all. reason is safe to show when it cannot.
func (s *Service) ProtectionReady(ctx context.Context) (ready bool, reason string, err error) {
	quorate, nodes, err := s.C.clusterQuorum(ctx)
	if err != nil {
		return false, "", err
	}
	switch {
	case nodes < 2:
		return false, "Protection needs at least two nodes", nil
	case !quorate:
		return false, "The cluster has no quorum", nil
	case nodes == 2 && !s.C.hasQDevice(ctx):
		return false, "A two-node cluster needs a QDevice for HA", nil
	}
	return true, "", nil
}

// ProtectableDisks checks every disk of a VM can follow it to another node: all on zfspool, which replicates, or all on
// shared storage (shared = true). It returns the storages involved. PVE fails the whole job on one disk it cannot
// replicate, and a disk left out of replication would be missing after a failover, so a mix is refused.
func (s *Service) ProtectableDisks(ctx context.Context, vm *ClusterResource, cfg VMConfig) (storages map[string]bool, shared bool, err error) {
	caps, err := s.C.DetectStorage(ctx)
	if err != nil {
		return nil, false, err
	}
	if hasPassthrough(cfg) {
		return nil, false, conflictf("A server with a passed-through device cannot be protected")
	}
	// HA moves the VM with its config: a seed CD on storage only this node has would stop it starting anywhere else.
	if vol := seedVolOf(cfg); vol != "" && !caps[slotStorage(vol)].Shared {
		return nil, false, conflictf("This server's seed CD is on storage %s, which the other node does not have", slotStorage(vol))
	}
	storages = map[string]bool{}
	var local int
	for _, d := range ParseDisks(cfg) {
		if strings.Contains(d.VolID, "cloudinit") {
			continue // regenerated from the VM config on the node it starts on
		}
		c, ok := caps[d.Storage]
		switch {
		case ok && c.Type == "zfspool":
			local++
		case ok && c.Shared:
			shared = true
		default:
			return nil, false, conflictf("Volume %s is on storage %s, which is neither local ZFS nor shared", d.VolID, d.Storage)
		}
		storages[d.Storage] = true
	}
	if len(storages) == 0 {
		return nil, false, conflictf("This server has no disk to protect")
	}
	if shared && local > 0 {
		return nil, false, conflictf("This server has disks on both local ZFS and shared storage. Move them to one kind first")
	}
	return storages, shared, nil
}

// refuseUnreplicable stops a disk from joining a protected VM on a storage that would not follow it: a replication job
// would fail on it, and a disk left behind would be lost on a failover.
func (s *Service) refuseUnreplicable(ctx context.Context, vm *ClusterResource, storage string) error {
	if !HasTag(vm.Tags, tagProtected) {
		return nil
	}
	caps, err := s.C.DetectStorage(ctx)
	if err != nil {
		return err
	}
	jobs, err := s.C.ListReplicationJobs(ctx)
	if err != nil {
		return err
	}
	replicated := slices.ContainsFunc(jobs, func(j ReplicationJob) bool { return j.Guest == vm.VMID })
	if c, ok := caps[storage]; !ok || (replicated && c.Type != "zfspool") || (!replicated && !c.Shared) {
		return conflictf("Server %s is protected, and storage %s would not follow it to another host. Remove the protection first", vm.Name, storage)
	}
	return nil
}

// slotStorage is the storage part of a volid.
func slotStorage(volID string) string {
	st, _, _ := strings.Cut(volID, ":")
	return st
}

func hasPassthrough(cfg VMConfig) bool {
	for k := range cfg {
		if strings.HasPrefix(k, "hostpci") {
			return true
		}
	}
	return false
}

// ReserveMem is the memory each node must keep free: to take its protected VMs if their primary dies (without it a
// failover can find no room to start in), and for the machines the platform's autoscaler may still add there
// (ReservedPlatformMemory). Feed it to PickNode.
// ponytail: the platform's part is fixed by its run, so while its groups run more than their minimum those machines
// count twice, once here and once as used. It keeps too much free, never too little.
func (s *Service) ReserveMem(ctx context.Context, vms []ClusterResource) (map[string]int64, error) {
	jobs, err := s.C.ListReplicationJobs(ctx)
	if err != nil {
		return nil, err
	}
	mem := make(map[int]int64, len(vms))
	for _, r := range vms {
		mem[r.VMID] = r.MaxMem
	}
	out := map[string]int64{}
	for _, j := range jobs {
		if j.RemoveJob == "" {
			out[j.Target] += mem[j.Guest]
		}
	}
	for node, mib := range s.ReservedPlatformMemory {
		out[node] += mib << 20
	}
	return out, nil
}

// PickProtectionTarget picks the replica node: PickNode over the nodes holding the VM's storages, minus its own. Memory
// held for clusters (HeldMem) is no room: once their nodes run there, the failover would find none.
func (s *Service) PickProtectionTarget(ctx context.Context, vm *ClusterResource, storages map[string]bool, diskBytes int64, headroomPct, overcommit float64) (string, error) {
	nodes, err := s.C.Nodes(ctx)
	if err != nil {
		return "", err
	}
	vms, held, err := s.HeldMem(ctx)
	if err != nil {
		return "", err
	}
	rows, err := s.C.ClusterResources(ctx, "storage")
	if err != nil {
		return "", err
	}
	// A node qualifies when every storage of the VM is active on it and fits the disks.
	hits := map[string]int{}
	state := map[string]StorageNodeState{}
	for _, r := range rows {
		if r.Type == "storage" && storages[r.Storage] && r.Node != vm.Node {
			st := rowState(r)
			if st.Active && StorageHasRoom(st, diskBytes, headroomPct) {
				hits[r.Node]++
				state[r.Node] = st
			}
		}
	}
	allowed := map[string]bool{}
	for n, c := range hits {
		if c == len(storages) {
			allowed[n] = true
		}
	}
	if len(allowed) == 0 {
		return "", conflictf("No other node has room for this server's disks")
	}
	target, err := PickNode(nodes, vms, SchedReq{
		VCPUs: int(vm.MaxCPU), RAMMb: vm.MaxMem >> 20, OvercommitCPU: overcommit, AllowedNodes: allowed, ReserveMem: held,
	})
	if err != nil {
		return "", conflictf("No other node has capacity to take this server over")
	}
	return target, nil
}

// EnableProtection starts protection on a VM: replication job, first sync, tag. HA follows in ReconcileProtection.
func (s *Service) EnableProtection(ctx context.Context, projectID, externalID string, headroomPct, overcommit float64) error {
	ready, reason, err := s.ProtectionReady(ctx)
	if err != nil {
		return err
	}
	if !ready {
		return conflictf("%s", reason)
	}
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	if vm == nil {
		return fmt.Errorf("pve: server %s not found", externalID)
	}
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	jobs, err := s.C.ListReplicationJobs(ctx)
	if err != nil {
		return err
	}
	removing := false
	for _, j := range jobs {
		if j.Guest == vm.VMID && j.RemoveJob == "" {
			return conflictf("This server is already protected")
		}
		removing = removing || j.Guest == vm.VMID
	}
	if HasTag(cfg.Str("tags"), tagProtected) {
		return conflictf("This server is already protected")
	}
	if removing {
		return conflictf("The last protection of this server is still being removed. Try again in a minute")
	}
	storages, shared, err := s.ProtectableDisks(ctx, vm, cfg)
	if err != nil {
		return err
	}
	var diskBytes int64
	if !shared { // a replica's space; shared disks take none on another node
		for _, d := range ParseDisks(cfg) {
			diskBytes += int64(d.SizeGiB) << 30
		}
	}
	target, err := s.PickProtectionTarget(ctx, vm, storages, diskBytes, headroomPct, overcommit)
	if err != nil {
		return err
	}
	tag := func() error {
		up, err := s.C.SetVMConfig(ctx, vm.Node, vm.VMID, map[string]string{"tags": addTag(cfg.Str("tags"), tagProtected)})
		if err != nil {
			return err
		}
		return s.C.WaitTask(ctx, up)
	}
	if shared {
		return tag() // HA follows in ReconcileProtection: nothing to wait for, the caller reads it next
	}
	id, err := s.C.CreateReplicationJob(ctx, vm.VMID, target, DefaultReplicationSchedule)
	if err != nil {
		return err
	}
	if err := tag(); err != nil {
		_ = s.C.DeleteReplicationJob(ctx, id, false)
		return err
	}
	return s.C.ScheduleReplicationNow(ctx, vm.Node, id)
}

// DisableProtection undoes it: job, tag, rule, HA. The job goes first and HA last, because ReconcileProtection adds HA to a
// VM with a live job or a shared VM with the tag, and may run at any point in between. A target that is down is no reason to
// stay protected: the job goes with force and its replica stays on that node until cleaned by hand.
func (s *Service) DisableProtection(ctx context.Context, projectID, externalID string) error {
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	if vm == nil {
		return nil
	}
	return s.disableProtectionOn(ctx, vm)
}

// DisableProtectionAndWait is DisableProtection for what takes the VM's disks away next: it returns once pvesr has removed
// the replica, which it does from the VM's config as it is at that moment.
func (s *Service) DisableProtectionAndWait(ctx context.Context, projectID, externalID string) error {
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil || vm == nil {
		return err
	}
	if err := s.disableProtectionOn(ctx, vm); err != nil {
		return err
	}
	s.waitReplicaRemoved(ctx, vm.VMID)
	return nil
}

func (s *Service) disableProtectionOn(ctx context.Context, vm *ClusterResource) error {
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	jobs, err := s.C.ListReplicationJobs(ctx)
	if err != nil {
		return err
	}
	tags := cfg.Str("tags")
	live := slices.ContainsFunc(jobs, func(j ReplicationJob) bool { return j.Guest == vm.VMID && j.RemoveJob == "" })
	if !live && !HasTag(tags, tagProtected) {
		// HA alone is a shared VM that lost its tag, or an earlier disable stopped short. A failed read counts as unprotected,
		// so an unprotected VM's delete keeps working on a token without HA rights.
		ha, err := s.C.ListHAResources(ctx)
		sid := "vm:" + strconv.Itoa(vm.VMID)
		if err != nil || !slices.ContainsFunc(ha, func(h HAResource) bool { return h.SID == sid }) {
			return nil
		}
	}
	nodes, err := s.C.Nodes(ctx)
	if err != nil {
		return err
	}
	online := map[string]bool{}
	for _, n := range nodes {
		online[n.Node] = n.Status == "online"
	}
	for _, j := range jobs {
		if j.Guest == vm.VMID {
			var err error
			if holderFrom(ctx) != nil {
				err = s.holderProtectionDelete(ctx, vm, "replication-delete", j.ID, func(q context.Context) error { return s.C.DeleteReplicationJob(q, j.ID, !online[j.Target]) })
			} else {
				err = s.C.DeleteReplicationJob(ctx, j.ID, !online[j.Target])
			}
			if err != nil && !IsNotFound(err) {
				return err
			}
		}
	}
	if kept := withoutProtectionTags(tags); kept != tags {
		var err error
		if holderFrom(ctx) != nil {
			project, e := s.holderProject(ctx)
			if e != nil {
				return e
			}
			err = s.holderConfig(ctx, project, vm, map[string]string{"tags": kept})
		} else {
			var up UPID
			up, err = s.C.SetVMConfig(ctx, vm.Node, vm.VMID, map[string]string{"tags": kept})
			if err == nil {
				err = s.C.WaitTask(ctx, up)
			}
		}
		if err != nil {
			return err
		}
	}
	if holderFrom(ctx) != nil {
		if err := s.holderProtectionDelete(ctx, vm, "ha-rule-delete", haRuleID(vm.VMID), func(q context.Context) error { return s.C.DeleteHARule(q, vm.VMID) }); err != nil {
			return err
		}
		return s.holderProtectionDelete(ctx, vm, "ha-delete", "vm:"+strconv.Itoa(vm.VMID), func(q context.Context) error { return s.C.RemoveHAResource(q, vm.VMID) })
	}
	if err := s.C.DeleteHARule(ctx, vm.VMID); err != nil && !IsNotFound(err) {
		return err
	}
	if err := s.C.RemoveHAResource(ctx, vm.VMID); err != nil && !IsNotFound(err) {
		return err
	}
	return nil
}

func withoutProtectionTags(tags string) string {
	kept := removeTag(tags, tagProtected)
	if since := TagValue(kept, tagProtectedSince); since != "" {
		kept = removeTag(kept, tagProtectedSince+since)
	}
	return kept
}

// keepProtectionTags puts a VM's protection tags back as they were before a rollback or a restore, which bring back the tags
// of their own moment. Older than the enable, they lose protection while the job and HA run on. From an earlier protection,
// they bring back its pc-p- tag, and so its bill line, or on shared storage turn HA back on.
func (s *Service) keepProtectionTags(ctx context.Context, vm *ClusterResource, before string) error {
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	now := cfg.Str("tags")
	if HasTag(now, tagProtected) == HasTag(before, tagProtected) && TagValue(now, tagProtectedSince) == TagValue(before, tagProtectedSince) {
		return nil
	}
	tags := withoutProtectionTags(now)
	if HasTag(before, tagProtected) {
		tags = addTag(tags, tagProtected)
	}
	if since := TagValue(before, tagProtectedSince); since != "" {
		tags = addTag(tags, tagProtectedSince+since)
	}
	up, err := s.C.SetVMConfig(ctx, vm.Node, vm.VMID, map[string]string{"tags": tags})
	if err != nil {
		return err
	}
	return s.C.WaitTask(ctx, up)
}

// replicaRemovePoll is how often a delete looks at the job pvesr has to remove. pvesr passes once a minute.
var replicaRemovePoll = 5 * time.Second

// waitReplicaRemoved holds a VM delete until pvesr has removed the replica. PVE drops the VM's jobs with the VM, and
// pvesr then has nothing left that says the target holds a copy: the tenant's disks would stay there, and the next VM
// with this id would find its volume names taken. Best effort: past the deadline the delete goes on, and says so.
func (s *Service) waitReplicaRemoved(ctx context.Context, vmid int) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	for {
		jobs, err := s.C.ListReplicationJobs(ctx)
		if err == nil && !slices.ContainsFunc(jobs, func(j ReplicationJob) bool { return j.Guest == vmid }) {
			return
		}
		select {
		case <-ctx.Done():
			slog.Error("server deleted while its replica was still being removed", "vmid", vmid, "err", err)
			return
		case <-time.After(replicaRemovePoll):
		}
	}
}

// knownReplicationJobs refuses a job list that is missing, or has an entry that does not say whose job it is: it says
// nothing about a VM, not that the VM has no job.
func knownReplicationJobs(jobs []ReplicationJob) error {
	if jobs == nil {
		return errors.New("protection inventory unknown")
	}
	for _, j := range jobs {
		if j.ID == "" || j.Guest <= 0 || j.Target == "" {
			return errors.New("replication identity unknown")
		}
	}
	return nil
}

// ReconcileProtection reads a protected VM's state and adds HA once the first sync has landed. nil = not protected.
func (s *Service) ReconcileProtection(ctx context.Context, r ClusterResource) (map[string]any, error) {
	pr, _, err := s.reconcileProtection(ctx, r)
	return pr, err
}

// reconcileProtection also says whether the job's status could be read: the state reports it as never synced if not.
func (s *Service) reconcileProtection(ctx context.Context, r ClusterResource) (pr map[string]any, statusRead bool, err error) {
	jobs, err := s.C.ListReplicationJobs(ctx)
	if err != nil {
		return nil, false, err
	}
	if err := knownReplicationJobs(jobs); err != nil {
		return nil, false, err
	}
	var job *ReplicationJob
	for i := range jobs {
		if jobs[i].Guest == r.VMID && jobs[i].RemoveJob == "" {
			job = &jobs[i]
		}
	}
	if job == nil {
		pr, err := s.reconcileSharedProtection(ctx, r)
		return pr, true, err
	}
	// After a failover the row's node is the one the VM moved to, and the job has already turned around.
	st, err := s.C.GetReplicationStatus(ctx, r.Node, job.ID)
	statusRead = err == nil
	if err != nil {
		// The node holding the state is down, which is the moment this page is looked at: report, do not fail.
		st = &ReplicationStatus{Error: "Replication state is unavailable: node " + r.Node + " does not answer"}
	}
	ha, err := s.C.ListHAResources(ctx)
	if err != nil {
		return nil, false, err
	}
	sid := "vm:" + strconv.Itoa(r.VMID)
	managed := false
	for _, h := range ha {
		managed = managed || h.SID == sid
	}
	synced := st.LastSync > 0
	stamp := !HasTag(r.Tags, tagProtected) || (synced && TagValue(r.Tags, tagProtectedSince) == "")
	if stamp || (synced && !managed) {
		// About to write, on a read that may be stale by now: a disable in between would get its HA or its tag back.
		jobs, err := s.C.ListReplicationJobs(ctx)
		if err != nil {
			return nil, false, err
		}
		if !slices.ContainsFunc(jobs, func(j ReplicationJob) bool { return j.ID == job.ID && j.RemoveJob == "" }) {
			pr, err := s.reconcileSharedProtection(ctx, r)
			return pr, true, err
		}
	}
	if stamp { // before HA: a server's new row takes its start from the tag
		if err := s.stampProtectionTags(ctx, r, synced); err != nil {
			return nil, false, err
		}
	}
	if synced && !managed {
		if err := s.C.AddHAResource(ctx, r.VMID); err != nil {
			return nil, false, err
		}
		managed = true
	}
	if managed {
		// After the resource: PVE refuses a rule over an unmanaged resource. Retried on the next read if it fails.
		rules, err := s.C.ListHARules(ctx)
		if err != nil {
			return nil, false, err
		}
		if !slices.ContainsFunc(rules, func(rl HARule) bool { return rl.Rule == haRuleID(r.VMID) }) {
			if err := s.C.AddNodeAffinityRule(ctx, r.VMID, []string{r.Node, job.Target}); err != nil {
				return nil, false, err
			}
		}
	}
	state := ProtectionSyncing
	if managed {
		state = ProtectionActive
		late := time.Now().Unix()-st.LastSync > 2*replicationScheduleMinutes*60
		if st.FailCount > 0 || late {
			state = ProtectionDegraded
		}
	}
	return map[string]any{
		"state": state, "target": job.Target, "schedule": job.Schedule, "rpoTargetMinutes": replicationScheduleMinutes,
		"lastSync": st.LastSync, "failCount": st.FailCount, "error": st.Error, "ha": managed,
	}, statusRead, nil
}

// stampProtectionTags sets what a live job implies: the protected tag and, once synced, when that was first seen. Not the
// job's last_sync, which is when that sync started: after a long first sync, that would bill for the sync itself.
func (s *Service) stampProtectionTags(ctx context.Context, r ClusterResource, synced bool) error {
	cfg, err := s.C.GetVMConfig(ctx, r.Node, r.VMID)
	if err != nil {
		return err
	}
	now := cfg.Str("tags")
	tags := addTag(now, tagProtected)
	if synced && TagValue(tags, tagProtectedSince) == "" {
		tags = addTag(tags, tagProtectedSince+strconv.FormatInt(time.Now().Unix(), 10))
	}
	if tags == now {
		return nil
	}
	up, err := s.C.SetVMConfig(ctx, r.Node, r.VMID, map[string]string{"tags": tags})
	if err != nil {
		return err
	}
	return s.C.WaitTask(ctx, up)
}

// reconcileSharedProtection is ReconcileProtection for a VM on shared storage: tagged, with no job. HA comes at once.
// nil = not protected, or a tag that does not fit (a ZFS VM whose job was removed by hand).
// ponytail: no node-affinity rule, so HA may try a node a storage is restricted away from, and the one relocate then
// moves on. ReserveMem counts jobs, so no memory is held back for these VMs and a full cluster can fail to restart one.
// Add both if a site restricts shared storage or runs close to full.
func (s *Service) reconcileSharedProtection(ctx context.Context, r ClusterResource) (map[string]any, error) {
	if !HasTag(r.Tags, tagProtected) {
		return nil, nil
	}
	ha, err := s.C.ListHAResources(ctx)
	if err != nil {
		return nil, err
	}
	sid := "vm:" + strconv.Itoa(r.VMID)
	if !slices.ContainsFunc(ha, func(h HAResource) bool { return h.SID == sid }) {
		cfg, err := s.C.GetVMConfig(ctx, r.Node, r.VMID)
		if err != nil {
			return nil, err
		}
		// Fresh tags: this row may predate a disable, and an HA resource left behind would restart a VM nobody protects.
		if !HasTag(cfg.Str("tags"), tagProtected) {
			return nil, nil
		}
		if _, shared, err := s.ProtectableDisks(ctx, &r, cfg); err != nil || !shared {
			return nil, nil
		}
		if err := s.C.AddHAResource(ctx, r.VMID); err != nil {
			return nil, err
		}
	}
	return map[string]any{
		"state": ProtectionActive, "mode": ProtectionModeShared, "target": "", "schedule": "", "rpoTargetMinutes": 0,
		"lastSync": 0, "failCount": 0, "error": "", "ha": true,
	}, nil
}

// StampProtection adds a protected VM's state to its row, including the replicated size billing rates. It moves the
// VM's protection forward too. Best effort: a failed read leaves data as it is. Without it the protection ends on the
// bill, so data comes with what the row had (cloud.CopyServerAddons).
func (s *Service) StampProtection(ctx context.Context, r ClusterResource, data map[string]any) {
	srv, ok := data["server"].(map[string]any)
	if !ok {
		return
	}
	pr, statusRead, err := s.reconcileProtection(ctx, r)
	if err != nil || !statusRead {
		return
	}
	if pr == nil {
		delete(srv, "protection")
		return
	}
	// Not r.Tags: they lag the stamp the call above may have just written.
	cfg, err := s.C.GetVMConfig(ctx, r.Node, r.VMID)
	if err != nil || cfg == nil {
		return
	}
	pr["diskGb"] = diskGbOf(cfg)
	if since, err := strconv.ParseInt(TagValue(cfg.Str("tags"), tagProtectedSince), 10, 64); err == nil {
		pr["since"] = time.Unix(since, 0).UTC().Format(time.RFC3339)
	}
	srv["protection"] = pr
}

// powerHAPowerPoll is the interval of waitHAPower's reads. Variables for tests.
var powerHAPowerPoll = 2 * time.Second

// waitHAPower: for an HA-managed VM the power task only asks the HA stack and returns at once (lab: 2 s, the VM
// changed state up to 20 s later), so a row refreshed right after would say the opposite of what the tenant just did.
// Best effort: after a minute the row just follows at the next sample. Says whether the VM got there.
func (s *Service) waitHAPower(ctx context.Context, vm *ClusterResource, verb string) bool {
	want := "stopped"
	switch verb {
	case "START":
		want = "running"
	case "STOP", "SHUTOFF", "SHUTDOWN":
	default:
		return true // a reboot stays running
	}
	for range 30 {
		if st, err := s.C.GetVMStatus(ctx, vm.Node, vm.VMID); err == nil && st.Status == want {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(powerHAPowerPoll):
		}
	}
	return false
}

// waitUnderHA is for what reads a VM once it is back. See waitHAPower.
func (s *Service) waitUnderHA(ctx context.Context, vm *ClusterResource, verb string) bool {
	return !HasTag(vm.Tags, tagProtected) || s.waitHAPower(ctx, vm, verb)
}

// vmStopWait outlasts the longest stop the portal asks for (a resize's 120 s shutdown) plus HA's own delay. Variables for tests.
var vmStopWait, vmStopPoll = 3 * time.Minute, 2 * time.Second

// waitStopped holds what changes a VM once it is down. The stop task of an HA-managed VM is done before the VM is, and a
// config written or a start sent in that window goes to a running VM: the start is lost and a resize left the VM off. A VM
// that never stops is an error. HA may still be stopping it, so it is asked to keep the VM up: the caller changed nothing yet.
// Without HA the stop task ends with the VM.
func (s *Service) waitStopped(ctx context.Context, vm *ClusterResource) error {
	if !HasTag(vm.Tags, tagProtected) {
		return nil
	}
	wait, cancel := context.WithTimeout(ctx, vmStopWait)
	defer cancel()
	for {
		if st, err := s.C.GetVMStatus(wait, vm.Node, vm.VMID); err == nil && st.Status == "stopped" {
			return nil
		}
		select {
		case <-wait.Done():
			rctx := context.WithoutCancel(ctx)
			if up, err := s.C.StartVM(rctx, vm.Node, vm.VMID); err == nil {
				_ = s.C.WaitTask(rctx, up)
			}
			return conflictf("Server %s did not stop in time, so nothing was changed. Try again", vm.Name)
		case <-time.After(vmStopPoll):
		}
	}
}

// checkStaleCloudInit refuses a migrate that PVE would abort. PVE regenerates a VM's cloud-init volume wherever the VM
// starts and does not replicate it, so a node left in a failover keeps its copy, and a later migrate back fails on
// "volume already exists" after copying the disks (seen on the lab, PVE 9.2). Removing it takes Datastore.Allocate on the
// storage, more than the platform token should hold, so the operator is told what to run. Shared storage has one copy
// that every node lists, the one the VM is using, so there it never counts as stale.
func (s *Service) checkStaleCloudInit(ctx context.Context, vmid int, cfg VMConfig, target string) error {
	for k := range cfg {
		raw := cfg.Str(k)
		if !strings.Contains(raw, "cloudinit") || !strings.Contains(raw, "media=cdrom") {
			continue
		}
		vol, _, _ := strings.Cut(raw, ",")
		caps, err := s.C.DetectStorage(ctx)
		if err != nil || caps[slotStorage(vol)].Shared {
			continue
		}
		rows, err := s.C.StorageContents(ctx, target, slotStorage(vol), "images", vmid)
		if err != nil {
			return nil // cannot tell: let PVE decide
		}
		for _, r := range rows {
			if r.VolID == vol {
				return conflictf("Node %s still holds %s from before a failover. Run `pvesm free %s` on it, then migrate", target, vol, vol)
			}
		}
	}
	return nil
}

// MigrateServer moves a VM to another node (admin only). PVE sends only the delta when a replica exists there, and
// turns the migration into an HA request for an HA-managed VM.
func (s *Service) MigrateServer(ctx context.Context, vmid int, target string) error {
	rows, err := s.C.ClusterResources(ctx, "vm")
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Type == "qemu" && r.VMID == vmid {
			if r.Node == target {
				return conflictf("The server is already on node %s", target)
			}
			cfg, err := s.C.GetVMConfig(ctx, r.Node, vmid)
			if err != nil {
				return err
			}
			if err := s.checkStaleCloudInit(ctx, vmid, cfg, target); err != nil {
				return err
			}
			up, err := s.C.MigrateVM(ctx, r.Node, vmid, target, r.Status == "running")
			if err != nil {
				return err
			}
			if err := s.C.WaitTask(ctx, up); err != nil {
				return err
			}
			if !HasTag(cfg.Str("tags"), tagProtected) {
				return nil
			}
			// HA runs the real migration behind a task that returns at once: report what actually happened.
			for range 60 {
				rows, err := s.C.ClusterResources(ctx, "vm")
				if err != nil {
					return err
				}
				for _, x := range rows {
					if x.Type == "qemu" && x.VMID == vmid && x.Node == target {
						return nil
					}
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(5 * time.Second):
				}
			}
			return conflictf("The server did not reach node %s in five minutes. Check the migration task on the cluster", target)
		}
	}
	return conflictf("Server %d not found", vmid)
}

// HasTag reports a tag in PVE's semicolon-separated list.
func HasTag(tags, tag string) bool {
	for _, t := range strings.Split(tags, ";") {
		if t == tag {
			return true
		}
	}
	return false
}

func addTag(tags, tag string) string {
	if HasTag(tags, tag) {
		return tags
	}
	if tags == "" {
		return tag
	}
	return tags + ";" + tag
}

func removeTag(tags, tag string) string {
	kept := []string{}
	for _, t := range strings.Split(tags, ";") {
		if t != "" && t != tag {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, ";")
}
