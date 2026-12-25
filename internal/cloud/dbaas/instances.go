package dbaas

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

// instances.go: an instance of a CloudNativePG database (postgresql, and the backend of ferretdb) that cannot follow its
// primary, and the way out. CloudNativePG keeps such an instance as it is: after a hard power loss its history can have
// gone another way than the new primary's, and nothing but a new copy of the primary brings it back.

const (
	// followGrace is how long an instance may be behind before it is named: after a failover the others need a moment.
	followGrace = 5 * time.Minute
	// silentGrace is the same for an instance whose log gives no reason: it may still be replaying a lot.
	silentGrace = 15 * time.Minute
	// followLogAge is how old the reason in the log may be. PostgreSQL repeats it every few seconds, and a container that
	// stops for it is started again within five minutes.
	followLogAge  = 6 * time.Minute
	followLogTail = 200
)

// followFaults are PostgreSQL's words (xlogrecovery.c, walreceiver.c, walsender.c, pg_rewind) for an instance that cannot
// follow, each with what the page says. A line with the first words says nothing: the primary could not be reached just then.
var followFaults = []struct{ log, reason string }{
	{"connection to server", ""},
	{"is not a child of this server's history", diverged},
	{"is not in this server's history", diverged},
	{"does not contain minimum recovery point", diverged},
	{"before current recovery point", diverged},
	{"is behind recovery timeline", diverged},
	{"is ahead of the WAL flush position of this server", diverged},
	{"pg_rewind: error:", diverged},
	{"has already been removed", tooFarBehind},
	{lostSlot, tooFarBehind},
}

const (
	tooFarBehind = "The primary no longer has the changes that this instance missed. It cannot catch up from it."
	// lostSlot is what PostgreSQL 18 answers an instance that fell behind by more than max_slot_wal_keep_size (slot.c). It
	// does not stream to it again, also when it has caught up from the backup store, and CloudNativePG 1.30.2 does not make
	// the slot anew. Earlier versions stream again then.
	lostSlot = "can no longer access replication slot"
	// noWayBack is for one that is up and has no backup store: it looks healthy, and what it has is old.
	noWayBack = "It fell too far behind, and the primary no longer keeps the changes that it missed. Without backups it cannot catch up: a failover to it could lose every write since. Rebuild it."
	// readsBackups is for one that is up and has the backup store to read from (CloudNativePG's restore_command).
	readsBackups = "It fell too far behind, and the primary no longer keeps the changes that it missed. It reads them from the backups, minutes behind the primary: a failover to it could lose the last writes. If this stays, rebuild it."
	// fillsDisk is added for one that the primary keeps its log for without a limit (slotLimitParam).
	fillsDisk = " Until it follows again, the primary keeps every change for it, and the disk can fill: "
)

const diverged = "Its data went another way than the primary's, as can happen when a machine loses its power. It cannot catch up by itself."

func cnpgClusterName(engine, dbID string) string {
	if engine == EngineFerretDB {
		return dbID + "-pg"
	}
	return dbID
}

// steadyPrimary is the instance that takes the writes, "" while CloudNativePG hands over to another one.
func steadyPrimary(c map[string]any) string {
	primary := digStr(c, "status", "currentPrimary")
	if primary != digStr(c, "status", "targetPrimary") {
		return ""
	}
	return primary
}

// behindPrimary reports an instance on an earlier timeline than its primary: it has not followed the last failover (yet).
func behindPrimary(c map[string]any, primary, name string) bool {
	timeline := func(name string) float64 {
		n, _ := dig(c, "status", "instancesReportedState", name, "timeLineID").(float64)
		return n
	}
	return timeline(name) > 0 && timeline(name) < timeline(primary)
}

// limitsSlots reports that the primary drops what an instance has not read after a while (SlotWALLimit).
func limitsSlots(c map[string]any) bool {
	limit := digStr(c, "spec", "postgresql", "parameters", slotLimitParam)
	return limit != "" && limit != "-1"
}

// mayNotFollow is what the Cluster alone says: whether its instances are worth a look at their pods and logs.
// ponytail: that is every database of several instances, one log read per replica and sync, because one that lost its
// place looks healthy, with a limit on the slots or without (a slot that is gone keeps nothing).
// CloudNativePG's metrics (replication lag) are the upgrade path if that is ever too many.
func mayNotFollow(c map[string]any) bool {
	want, _ := dig(c, "spec", "instances").(float64)
	return want > 1 && steadyPrimary(c) != ""
}

func instanceNames(c map[string]any) []string {
	list, _ := dig(c, "status", "instanceNames").([]any)
	var out []string
	for _, n := range list {
		if name, _ := n.(string); name != "" {
			out = append(out, name)
		}
	}
	return out
}

func readyCondition(pod map[string]any) map[string]any {
	conds, _ := dig(pod, "status", "conditions").([]any)
	for _, c := range conds {
		if m, _ := c.(map[string]any); digStr(m, "type") == "Ready" {
			return m
		}
	}
	return nil
}

func podNamed(pods []map[string]any, name string) map[string]any {
	for _, p := range pods {
		if digStr(p, "metadata", "name") == name {
			return p
		}
	}
	return nil
}

// notFollowing lists the instances of Cluster c that do not follow its primary: name, since when, why, and whether
// building it again helps. pods are the namespace's. An instance whose pod is not there or waits for a machine is none
// of them: it has nothing yet that could follow.
func (s *Service) notFollowing(ctx context.Context, ns string, c map[string]any, pods []map[string]any, now time.Time) []any {
	primary := steadyPrimary(c)
	if primary == "" {
		return nil
	}
	var out []any
	for _, name := range instanceNames(c) {
		pod := podNamed(pods, name)
		if name == primary || pod == nil || dig(pod, "metadata", "deletionTimestamp") != nil || digStr(pod, "status", "phase") == "Pending" {
			continue
		}
		cond := readyCondition(pod)
		ready := digStr(cond, "status") == "True"
		since := digStr(cond, "lastTransitionTime")
		if ready {
			if !behindPrimary(c, primary, name) {
				if lost := s.lostPlace(ctx, ns, name, now); !lost.IsZero() {
					reason := noWayBack
					if ArchivesWAL(c) {
						reason = readsBackups
					}
					out = append(out, map[string]any{"name": name, "since": lost.UTC().Format(time.RFC3339), "reason": reason, "rebuild": true})
				}
				continue
			}
			since = digStr(c, "status", "currentPrimaryTimestamp") // it stayed on the timeline of the primary before
		}
		from, err := time.Parse(time.RFC3339, since)
		if err != nil || now.Sub(from) < followGrace {
			continue
		}
		reason := s.followReason(ctx, ns, name, now)
		rebuild := reason != ""
		if !rebuild {
			if ready || now.Sub(from) < silentGrace {
				continue
			}
			reason = "It is not ready, and its log does not say why. The database's log may help your operator."
		}
		if !limitsSlots(c) && reason != tooFarBehind {
			if reason += fillsDisk; rebuild {
				reason += "rebuild it, or grow the storage."
			} else {
				reason += "grow the storage before it does."
			}
		}
		out = append(out, map[string]any{"name": name, "since": from.UTC().Format(time.RFC3339), "reason": reason, "rebuild": rebuild})
	}
	return out
}

// followReason reads why an instance cannot follow from the end of its log, "" when nothing recent there says it.
func (s *Service) followReason(ctx context.Context, ns, pod string, now time.Time) string {
	text, err := s.api.PodLogs(ctx, ns, pod, LogContainerFor(EnginePostgreSQL), followLogTail)
	if err != nil {
		return ""
	}
	lines := strings.Split(text, "\n")
	for _, line := range slices.Backward(lines) {
		stamp, rest, _ := strings.Cut(line, " ")
		if at, err := time.Parse(time.RFC3339, stamp); err != nil || now.Sub(at) > followLogAge {
			continue
		}
		for _, f := range followFaults {
			if !strings.Contains(rest, f.log) {
				continue
			}
			if f.reason != "" {
				return f.reason
			}
			break
		}
	}
	return ""
}

// lostPlace is since when, as far as the end of its log goes back, an instance that is Ready asks its primary for changes
// that the primary has dropped. Zero when it does not, or streams again.
func (s *Service) lostPlace(ctx context.Context, ns, pod string, now time.Time) (since time.Time) {
	text, err := s.api.PodLogs(ctx, ns, pod, LogContainerFor(EnginePostgreSQL), followLogTail)
	if err != nil {
		return since
	}
	for _, line := range slices.Backward(strings.Split(text, "\n")) {
		stamp, rest, _ := strings.Cut(line, " ")
		at, err := time.Parse(time.RFC3339, stamp)
		switch {
		case err != nil:
		case strings.Contains(rest, "started streaming WAL"), since.IsZero() && now.Sub(at) > followLogAge:
			return since
		case strings.Contains(rest, lostSlot), strings.Contains(rest, "has already been removed"):
			since = at
		}
	}
	return since
}

// RebuildInstance deletes the volume and the pod of one instance that cannot follow its primary, as `kubectl cnpg
// destroy` does. CloudNativePG then makes a new instance, under a new name, as a copy of the primary.
//
// It deletes data, so everything is read from the cluster now and only an instance that notFollowing says to rebuild is
// taken: never the primary, none while the primary changes or is not ready (the instance could then be the last good
// copy), none that follows. Both deletes name the object that was read by its uid.
func (s *Service) RebuildInstance(ctx context.Context, projectID, dbID, engine, instance string) error {
	app, err := s.api.GetApplication(ctx, s.cfg.ArgoNamespace, dbID)
	if err != nil {
		return err
	}
	if app == nil || !managedBy(app) || digStr(app, "metadata", "labels", LabelProject) != projectID || dig(app, "metadata", "deletionTimestamp") != nil {
		return conflict("This database is gone or being deleted")
	}
	ns, cluster := NamespaceFor(projectID), cnpgClusterName(engine, dbID)
	c, err := s.cnpgCluster(ctx, ns, engine, dbID)
	if err != nil {
		return err
	}
	if !slices.Contains(instanceNames(c), instance) {
		return conflict("This database has no instance " + instance + " any more. Load the page again")
	}
	primary := steadyPrimary(c)
	switch {
	case instance == digStr(c, "status", "currentPrimary") || instance == digStr(c, "status", "targetPrimary"):
		return conflict(instance + " is the primary, or about to be. Only another instance can be rebuilt from it")
	case primary == "":
		return conflict("The database is handing over to another primary. Try again when it is done")
	}
	pods, err := s.api.ListPods(ctx, ns, "")
	if err != nil {
		return err
	}
	if digStr(readyCondition(podNamed(pods, primary)), "status") != "True" {
		return conflict("The primary " + primary + " is not ready, so " + instance + " may hold the last good copy. Nothing was deleted. Try again when the primary is ready, or ask your operator")
	}
	if !slices.ContainsFunc(s.notFollowing(ctx, ns, c, pods, time.Now()), func(v any) bool {
		return dig(v.(map[string]any), "name") == instance && dig(v.(map[string]any), "rebuild") == true
	}) {
		return conflict("Nothing says now that " + instance + " cannot follow the primary by itself, so it is not rebuilt. Load the page again")
	}
	// The volumes first: while the pod runs they only wait for it, and with the pod gone first the operator would start the
	// same instance on them again. "-wal" is CloudNativePG's name for a separate volume of the log, if there is one.
	var volumes []map[string]any
	for _, name := range []string{instance, instance + "-wal"} {
		pvc, err := s.api.GetCore(ctx, "persistentvolumeclaims", ns, name)
		if err != nil {
			return rebuildRefusal(err)
		}
		if pvc == nil {
			continue
		}
		if digStr(pvc, "metadata", "labels", "cnpg.io/cluster") != cluster {
			return fmt.Errorf("dbaas: volume claim %s/%s is not of database %s, nothing was deleted", ns, name, dbID)
		}
		volumes = append(volumes, pvc)
	}
	for _, pvc := range volumes {
		if err := s.api.DeleteCoreUID(ctx, "persistentvolumeclaims", ns, digStr(pvc, "metadata", "name"), digStr(pvc, "metadata", "uid")); err != nil {
			return rebuildRefusal(err)
		}
	}
	return rebuildRefusal(s.api.DeleteCoreUID(ctx, "pods", ns, instance, digStr(podNamed(pods, instance), "metadata", "uid")))
}

// rebuildRefusal says what to do when the provider's credential has no right to the volumes and the pods yet.
func rebuildRefusal(err error) error {
	var apiErr *kamajik8s.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden {
		return conflict("The portal has no permission to rebuild an instance at this location yet. Ask your platform operator to update the access rules of the database cluster")
	}
	return err
}
