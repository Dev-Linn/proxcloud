package pve

// building.go — a server that is still being built, and what is left of one whose create never finished.
//
// CreateServer is minutes of steps: clone, configure, grow the disk, firewall, seed, start. A process that dies in the
// middle (a rollout, an OOM kill) leaves the VM where it was: a clone with the template's NIC and no firewall, or one
// whose address has no row. The sync used to take any named VM of the project pool for a server, so the leftover
// became a billable server its project could start. (A tenant's create now runs as a durable job, whose next run
// removes or takes what a stopped run left: RemoveBuild, ResumedServer. The rules here stay for every create.)
//
// A clone is therefore made under a build name, "pc-build-<unix>-<nonce>", and gets the name the tenant chose in the
// create's last config write before the start. The clone call itself sets the name, so no moment exists in which the
// clone is in the pool without it, and /cluster/resources shows it: the sync and the sweep need no config read to
// know. (The clone call takes no tags, and a clone copies its source's, so a tag could not say it for the first
// minutes.) While a VM has a build name it is nobody's server: the sync lists no SERVER or VOLUME row for it,
// ResolveVM refuses it, and RemoveStaleBuilds destroys it once it is older than any create can be. The name also says
// whose it is and how old: the nonce tells this create's clone from a VM that took the same vmid, the time needs no
// clock of PVE's. /cluster/resources keeps the build name for seconds after the rename (PVE refreshes it with its
// status broadcast), so ResolveVM goes by the name the node reports, and by the list's only when the node cannot be
// asked or gives no name.
//
// CreateImage and a rebuild's donor use the same idea under imageBuildPrefix. A donor's name carries its time as well
// ("pc-img-build-rebuild-<unix>-<server>"), so RemoveStaleBuilds also takes a donor a rebuild could not destroy.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud"
)

// buildNamePrefix starts the name of a clone whose create has not finished.
const buildNamePrefix = cloud.BuildNamePrefix

var buildNameRe = regexp.MustCompile(`^pc-build-([0-9]{9,12})-[0-9a-f]{12}$`)

var rebuildDonorRe = regexp.MustCompile(`^pc-img-build-rebuild-([0-9]{9,12})-.`)

// newRebuildDonorName names the disk donor of a rebuild of serverID that begins now.
func newRebuildDonorName(now time.Time, serverID string) string {
	return imageBuildPrefix + "rebuild-" + strconv.FormatInt(now.Unix(), 10) + "-" + serverID
}

// ErrBuilding is ResolveVM refusing a VM whose create has not finished. It wraps ErrNotInProject: it is nobody's
// server yet. The API tells the two apart, and answers this one as "still being created, try again".
var ErrBuilding = fmt.Errorf("%w: its create has not finished", ErrNotInProject)

// buildingGrace is the age past which a VM with a build name is a leftover: no create runs longer than
// createTimeout, and its rollback takes opTimeout at most. The rest covers the difference between two pods' clocks.
var buildingGrace = createTimeout + opTimeout + 5*time.Minute

// BuildingGrace is how old an unfinished server gets before the sync removes it.
func BuildingGrace() time.Duration { return buildingGrace }

// NewBuildName is the name of a clone made now: the build name of a create's attempt.
func NewBuildName() string { return newBuildName(nowUTC()) }

func newBuildName(now time.Time) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return buildNamePrefix + strconv.FormatInt(now.Unix(), 10) + "-" + hex.EncodeToString(b[:])
}

// ErrBuildBusy: the clone a stopped create left is locked (PVE goes on with a clone task whatever became of the API
// process that started it) or its node is down. It can be removed once that is over.
var ErrBuildBusy = errors.New("pve: the unfinished server is locked or its node is down")

// ErrBuildUnproven: the vmid holds a server of the create's name, and nothing on record says whether it is the
// create's or another one's.
var ErrBuildUnproven = errors.New("pve: the vmid holds a server of this name that is not proven to be this create's")

// RemoveBuild destroys the clone a create left under buildName in the project's pool, when the create stopped before
// it named the server, and answers its vmid (0: there is none). The name is what proves the clone is this create's:
// vmid, the clone's number if the create recorded it, only finds a VM that /cluster/resources lists without a name yet.
func (s *Service) RemoveBuild(ctx context.Context, projectID, buildName string, vmid int) (int, error) {
	rows, err := s.C.ClusterResources(ctx, "vm")
	if err != nil {
		return 0, err
	}
	pool := s.PoolFor(projectID)
	for _, r := range rows {
		if r.Type != "qemu" || r.Pool != pool || r.Template == 1 || !(r.Name == buildName || (r.Name == "" && r.VMID == vmid)) {
			continue
		}
		if r.NodeDown || r.Lock != "" {
			return r.VMID, ErrBuildBusy
		}
		cfg, err := s.C.GetVMConfig(ctx, r.Node, r.VMID)
		if err != nil {
			return r.VMID, err
		}
		if cfg.Str("name") != buildName {
			continue
		}
		if cfg.Str("lock") != "" {
			return r.VMID, ErrBuildBusy
		}
		if err := s.undoBuild(ctx, r.Node, r.VMID, buildName, vmConfigUUID(cfg), nil); err != nil {
			return r.VMID, err
		}
		slog.Warn("pve: removed the clone of a create that stopped", "vmid", r.VMID, "name", buildName, "node", r.Node, "pool", pool)
		return r.VMID, nil
	}
	return 0, nil
}

// IsBuildName reports the name of a server whose create has not finished. No tenant's server may carry one: the
// platform refuses it at create and rename.
func IsBuildName(name string) bool { return buildNameRe.MatchString(name) }

// ReservedName reports a name no tenant may give a server or an image. A build name; a name under imageBuildPrefix,
// which the sync and the sampler take for no server and RemoveStaleBuilds destroys when it looks like an old donor's;
// and an image name that would make its VM (imageBuildPrefix + name, while it is made) look like a donor's.
func ReservedName(name string) bool {
	return IsBuildName(name) || strings.HasPrefix(name, imageBuildPrefix) || rebuildDonorRe.MatchString(imageBuildPrefix+name)
}

// buildingSince is when the create that made the build name began.
func buildingSince(name string) (time.Time, bool) { return nameSince(buildNameRe, name) }

// donorSince is when the rebuild that made the donor name began.
func donorSince(name string) (time.Time, bool) { return nameSince(rebuildDonorRe, name) }

func nameSince(re *regexp.Regexp, name string) (time.Time, bool) {
	m := re.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(m[1], 10, 64)
	return time.Unix(sec, 0), err == nil && sec > 0
}

// SkippedVM is a VM of the project pool the sync lists no row for.
type SkippedVM struct {
	VMID   int
	Name   string
	Node   string
	Reason string // SkipBuilding or SkipUnmanaged
}

const (
	// SkipBuilding: the create has not finished (or never will: RemoveStaleBuilds).
	SkipBuilding = "building"
	// SkipUnmanaged: the VM has no TagManaged and the portal holds no row for it. The portal tags every VM it makes,
	// so this is a VM someone put into the pool. An operator who wants it billed adds the tag.
	SkipUnmanaged = "unmanaged"
)

// skipVM decides whether the sync lists r. known is the set of vmids the portal already holds a SERVER row for (nil =
// not known, and then only the build name decides): a VM with a row is never dropped for a missing tag, so no server
// made before this rule, restored from an old backup or retagged by hand loses its row.
func skipVM(r ClusterResource, known map[string]bool) string {
	if IsBuildName(r.Name) {
		return SkipBuilding
	}
	if known != nil && !hasTag(r.Tags, TagManaged) && !isHolder(r.Tags) && !known[strconv.Itoa(r.VMID)] {
		return SkipUnmanaged
	}
	return ""
}

// undoClone is undoBuild for a clone whose task failed or was lost track of. The clone may still run: a destroy
// under it would be refused (the VM is locked) or would race the copy, so the task is stopped and waited for first,
// and while it is not known to have stopped the VM is left (VMLeftError; its name makes it RemoveStaleBuilds's). The
// vmid proves nothing by itself: a clone refused because another create took the number names that create's VM. Only
// a VM that carries this create's own build name is destroyed. A task that ended because the vmid was taken made nothing,
// also when the create's clock ended before the create read that.
func (s *Service) undoClone(ctx context.Context, vmid int, up UPID, buildName string, cause error) error {
	create := ctx
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), opTimeout)
	defer cancel()
	if !s.C.TaskStopped(ctx, up, 3*time.Second) {
		if err := s.C.StopTask(ctx, up); err != nil {
			slog.Warn("pve create: stop a clone that was lost track of", "vmid", vmid, "task", string(up), "err", err)
		}
		if !s.C.TaskStopped(ctx, up, lostTaskWait) {
			return &VMLeftError{VMID: vmid, Err: cause}
		}
	}
	if st, err := s.C.TaskStatus(ctx, up); err == nil {
		if ended := (&TaskFailedError{UPID: up, ExitStatus: st.ExitStatus}); vmidTaken(ended, vmid) {
			return fmt.Errorf("%w; %w", cause, ended)
		}
	}
	rows, err := s.C.ClusterResources(ctx, "vm")
	if err != nil {
		return &VMLeftError{VMID: vmid, Err: cause}
	}
	for _, r := range rows {
		if r.Type != "qemu" || r.VMID != vmid {
			continue
		}
		if r.Name != "" && r.Name != buildName {
			return cause // another create's VM holds the number: nothing of this create is left
		}
		return s.undoBuild(create, r.Node, vmid, buildName, "", cause) // the list lags a create by seconds: the config knows
	}
	return cause // a failed clone removes what it made
}

// RemoveStaleBuilds destroys the VMs of the project's pool whose create never finished: under a build name,
// unlocked, and older than buildingGrace. It calls removed right after each destroy it confirmed, with the vmid and
// the time the destroy began, so the caller frees what that VM held (its address) before the sweep goes on: the vmid
// is free from then on and a new create may take it, so only what was there before that time was the VM's. Every
// doubt leaves the VM for the next sync: a lock, a node that is down, a config that cannot be read or no longer has
// the name (a create that finished meanwhile). A rebuild's donor left as old goes the same way; it held no address,
// so removed is not called for it. A lock that outlives the grace is logged (a task that died can leave one, and only
// an operator can clear it).
func (s *Service) RemoveStaleBuilds(ctx context.Context, projectID string, removed func(vmid int, destroyBegan time.Time)) error {
	rows, err := s.C.ClusterResources(ctx, "vm")
	if err != nil {
		return err
	}
	pool := s.PoolFor(projectID)
	var problems []error
	for _, r := range rows {
		if r.Type != "qemu" || r.Pool != pool || r.Template == 1 || r.NodeDown {
			continue
		}
		since, ok := buildingSince(r.Name)
		donor := !ok
		if donor {
			since, ok = donorSince(r.Name)
		}
		if !ok || time.Since(since) < buildingGrace {
			continue
		}
		if r.Lock != "" {
			slog.Warn("pve: an unfinished build is still locked past its grace and is left; clear the lock (qm unlock) if no task is at work on it",
				"vmid", r.VMID, "name", r.Name, "node", r.Node, "pool", pool, "lock", r.Lock, "since", since.UTC())
			continue
		}
		cfg, err := s.C.GetVMConfig(ctx, r.Node, r.VMID)
		if err != nil || cfg.Str("name") != r.Name || cfg.Str("lock") != "" || cfg.Int("template") == 1 {
			continue
		}
		var left *VMLeftError
		began := time.Now()
		if err := s.undoBuild(ctx, r.Node, r.VMID, r.Name, vmConfigUUID(cfg), nil); errors.As(err, &left) {
			problems = append(problems, fmt.Errorf("pve: remove unfinished build %d: not confirmed destroyed", r.VMID))
			continue
		}
		if donor {
			slog.Warn("pve: removed the disk donor of a rebuild that was left behind", "vmid", r.VMID, "name", r.Name, "node", r.Node, "pool", pool, "since", since.UTC())
			continue
		}
		slog.Warn("pve: removed a server whose create never finished", "vmid", r.VMID, "name", r.Name, "node", r.Node, "pool", pool, "since", since.UTC())
		if removed != nil {
			removed(r.VMID, began)
		}
	}
	return errors.Join(problems...)
}
