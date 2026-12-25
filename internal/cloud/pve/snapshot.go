package pve

// snapshot.go — the server snapshot product (S13), on PVE's own VM snapshots. Disk only (vmstate
// off keeps it storage-cheap; the guest agent freezes the filesystems while it runs). Storage decides
// what is honest to offer: a storage without snapshots refuses up front (capacity NFS by design),
// and ZFS rolls back to the newest snapshot only, so an older one is refused rather than attempted.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// ServerSnapshot is one snapshot as the API shows it.
type ServerSnapshot struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	CreatedAt   int64  `json:"createdAt"`
	Latest      bool   `json:"latest"`
}

var snapshotNameRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{1,39}$`)

// ValidSnapshotName reports whether PVE accepts name, and it is not a replication snapshot's.
func ValidSnapshotName(name string) bool {
	return snapshotNameRe.MatchString(name) && !isPlatformSnapshot(name)
}

func isPlatformSnapshot(name string) bool {
	return name == "current" || strings.HasPrefix(name, "__") || strings.HasPrefix(name, "vzdump")
}

// ListServerSnapshots lists a pool VM's snapshots, newest first, without PVE's "current" row and the
// replication machinery's.
func (s *Service) ListServerSnapshots(ctx context.Context, projectID, externalID string) ([]ServerSnapshot, error) {
	vm, err := s.resolveOwned(ctx, projectID, externalID)
	if err != nil {
		return nil, err
	}
	rows, err := s.C.ListSnapshots(ctx, vm.Node, vm.VMID)
	if err != nil {
		return nil, err
	}
	latest := ""
	for _, r := range rows {
		if r.Name == "current" {
			latest = r.Parent
		}
	}
	out := []ServerSnapshot{}
	for _, r := range rows {
		if isPlatformSnapshot(r.Name) {
			continue
		}
		out = append(out, ServerSnapshot{Name: r.Name, Description: r.Description, CreatedAt: r.SnapTime, Latest: r.Name == latest})
	}
	slices.SortFunc(out, func(a, b ServerSnapshot) int { return int(b.CreatedAt - a.CreatedAt) })
	return out, nil
}

// CreateServerSnapshot snapshots a pool VM. snapshotable says whether a storage can (the provider's
// capability table). A VM with a disk on a storage that cannot is refused: PVE would fail half way
// or, on qcow2 over NFS, block the guest for the length of the copy.
func (s *Service) CreateServerSnapshot(ctx context.Context, projectID, externalID, name, description string, snapshotable func(storage string) bool) error {
	vm, err := s.resolveOwned(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	for _, d := range ParseDisks(cfg) {
		if d.Storage != "" && !strings.HasPrefix(d.Slot, "unused") && !snapshotable(d.Storage) {
			return conflictf("Disk %s of server %s is on storage %s, which has no snapshots. Move it to another volume type first", d.Slot, vm.Name, d.Storage)
		}
	}
	rows, err := s.C.ListSnapshots(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.Name == name {
			return conflictf("Server %s already has a snapshot named %s", vm.Name, name)
		}
	}
	up, err := s.C.CreateSnapshot(ctx, vm.Node, vm.VMID, name, description)
	if err != nil {
		return err
	}
	return s.C.WaitTask(ctx, up)
}

// RollbackServerSnapshot returns a pool VM to a snapshot; a running VM comes back running. onlyLatest
// reports whether a storage rolls back to its newest snapshot only (ZFS). The guest's disk state after
// the snapshot is gone, so the caller confirms with the tenant first. A rollback brings back the snapshot's cores, memory
// and devices too (lab, PVE 9.2), so guard gets the VM's config and the snapshot's and can refuse.
func (s *Service) RollbackServerSnapshot(ctx context.Context, projectID, externalID, name string, onlyLatest func(storage string) bool, guard func(ctx context.Context, cur, target VMConfig) error) error {
	vm, err := s.resolveOwned(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	snaps, err := s.ListServerSnapshots(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(snaps, func(x ServerSnapshot) bool { return x.Name == name })
	if idx < 0 {
		return notFoundf("Server %s has no snapshot named %s", vm.Name, name)
	}
	cfg, err := s.C.GetVMConfig(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	target, err := s.C.SnapshotConfig(ctx, vm.Node, vm.VMID, name)
	if err != nil {
		return err
	}
	if err := guard(ctx, cfg, target); err != nil {
		return err
	}
	if !snaps[idx].Latest {
		for _, d := range ParseDisks(cfg) {
			if !strings.HasPrefix(d.Slot, "unused") && onlyLatest(d.Storage) {
				return conflictf("Disk %s is on storage %s, which only rolls back to the newest snapshot. Delete the newer snapshots first", d.Slot, d.Storage)
			}
		}
	}
	up, err := s.C.RollbackSnapshot(ctx, vm.Node, vm.VMID, name)
	if err == nil {
		err = s.C.WaitTask(ctx, up)
	}
	if err != nil {
		return err
	}
	tagErr := s.keepProtectionTags(ctx, vm, cfg.Str("tags"))
	// Rollback leaves a snapshot without vmstate stopped.
	if vm.Status == "running" {
		up, err := s.C.StartVM(ctx, vm.Node, vm.VMID)
		if err == nil {
			err = s.C.WaitTask(ctx, up)
		}
		if err != nil {
			return fmt.Errorf("pve rollback: restart: %w", err)
		}
	}
	if tagErr != nil {
		return fmt.Errorf("pve rollback: protection tags: %w", tagErr)
	}
	return nil
}

// DeleteServerSnapshot removes a snapshot of a pool VM.
func (s *Service) DeleteServerSnapshot(ctx context.Context, projectID, externalID, name string) error {
	vm, err := s.resolveOwned(ctx, projectID, externalID)
	if err != nil {
		return err
	}
	if isPlatformSnapshot(name) {
		return conflictf("Snapshot %s belongs to the platform", name)
	}
	// PVE starts the delete of a snapshot that is not there and fails the task, which reads as a failing backend.
	rows, err := s.C.ListSnapshots(ctx, vm.Node, vm.VMID)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(rows, func(r Snapshot) bool { return r.Name == name }) {
		return notFoundf("Server %s has no snapshot named %s", vm.Name, name)
	}
	// PVE waits 10 s for the VM's config lock and then fails the task with "can't lock file ... got timeout", before
	// it changed anything. Right after a rollback the lock is still held for longer than that (production, PVE 9:
	// the delete asked 4 s after the rollback and its restart were done failed that way), so ask again: with PVE's own
	// wait that is up to 30 s for the lock.
	for attempt := 1; ; attempt++ {
		up, err := s.C.DeleteSnapshot(ctx, vm.Node, vm.VMID, name)
		if err == nil {
			err = s.C.WaitTask(ctx, up)
		}
		var tf *TaskFailedError
		if errors.As(err, &tf) && snapshotWaitsForReplication(tf.ExitStatus) {
			// A job that is being removed makes no next copy, and a migration or a rollback holds the same lock.
			jobs, jerr := s.C.ListReplicationJobs(ctx)
			if jerr == nil && slices.ContainsFunc(jobs, func(j ReplicationJob) bool { return j.Guest == vm.VMID && j.RemoveJob == "" }) {
				return conflictf("Snapshot %s cannot be deleted until the server's next copy to the second node is done. See Protection for its state", name)
			}
			return conflictf("The server is busy with another operation. Try again in a moment")
		}
		if err == nil || attempt == snapshotLockAttempts || !strings.Contains(err.Error(), "can't lock file") {
			return err
		}
	}
}

// snapshotLockAttempts is how often a snapshot delete asks for a VM's config lock before it reports the VM busy.
const snapshotLockAttempts = 3

// snapshotWaitsForReplication reports PVE's two refusals of a snapshot delete, both before it changed anything: the VM's
// replication job has not run yet (or not since a rollback that removed its replication snapshot), or it runs now.
func snapshotWaitsForReplication(exitStatus string) bool {
	return strings.Contains(exitStatus, "run replication first") ||
		strings.Contains(exitStatus, "Failed to obtain guest migration lock")
}

// StampSnapshots adds a VM's tenant snapshots to its row for billing, each with its own start time so a new one
// is not charged back to when the VM was created. PVE reports no per-snapshot usage on any storage (a volume's
// "used" excludes its snapshots), so the metered size is the VM's provisioned disks.
// ponytail: provisioned GiB per snapshot is a proxy for the blocks each one pins; real usage needs a node-side read
// (zfs list -t snapshot, rbd du), add it if the price is ever to follow the actual delta.
// Best effort: a failed read leaves data as it is. Without them they end on the bill, so data comes with what the row
// had (cloud.CopyServerAddons).
func (s *Service) StampSnapshots(ctx context.Context, r ClusterResource, data map[string]any) {
	srv, ok := data["server"].(map[string]any)
	if !ok {
		return
	}
	rows, err := s.C.ListSnapshots(ctx, r.Node, r.VMID)
	if err != nil {
		return
	}
	items, err := snapshotItems(rows)
	if err != nil {
		return
	}
	if len(items) == 0 {
		delete(srv, "snapshots")
		return
	}
	cfg, err := s.C.GetVMConfig(ctx, r.Node, r.VMID)
	if err != nil || cfg == nil {
		return
	}
	srv["snapshots"] = map[string]any{"items": items, "diskGb": diskGbOf(cfg)}
}

// snapshotItems is a VM's snapshot list as its row holds the tenant's, in a stable order. A list that is missing, or has
// an entry without a name or a time, says nothing: a snapshot's start is part of what it is on the bill.
func snapshotItems(rows []Snapshot) ([]any, error) {
	if rows == nil {
		return nil, errors.New("snapshot inventory unknown")
	}
	seen := map[string]bool{}
	for _, row := range rows {
		if row.Name == "" || seen[row.Name] || !isPlatformSnapshot(row.Name) && row.SnapTime <= 0 {
			return nil, errors.New("snapshot identity/time malformed")
		}
		seen[row.Name] = true
	}
	rows = slices.DeleteFunc(rows, func(r Snapshot) bool { return isPlatformSnapshot(r.Name) })
	slices.SortFunc(rows, func(a, b Snapshot) int { return strings.Compare(a.Name, b.Name) })
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, map[string]any{"name": row.Name, "createdAt": time.Unix(row.SnapTime, 0).UTC().Format(time.RFC3339)})
	}
	return items, nil
}

func (s *Service) resolveOwned(ctx context.Context, projectID, externalID string) (*ClusterResource, error) {
	vm, err := s.ResolveVM(ctx, projectID, externalID)
	if err != nil {
		return nil, err
	}
	if vm == nil {
		return nil, fmt.Errorf("pve: vm %s not found", externalID)
	}
	return vm, nil
}
