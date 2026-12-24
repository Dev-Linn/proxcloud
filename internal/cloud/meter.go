package cloud

import (
	"context"
	"slices"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/billingapi"
)

// MeterStaleAfter is how long a provider's state may go unobserved before its resources stop
// billing (plan decision 12): last-known state is trusted up to here, not beyond.
const MeterStaleAfter = 30 * time.Minute

// MeterState is one provider's metering heartbeat (collection meterState, id = serviceId).
type MeterState struct {
	ID          string           `json:"id,omitempty"`
	LastOKAt    *time.Time       `json:"lastOkAt,omitempty"`
	AlertedAt   *time.Time       `json:"alertedAt,omitempty"`
	TaskCursors map[string]int64 `json:"taskCursors,omitempty"`
	// Unproved are the projects a sample could not prove, by id. A sampled project that is not here was proved at
	// LastOKAt.
	Unproved map[string]UnprovedProject `json:"unproved,omitempty"`
	// Unobserved are the times that were stale and are over: what a charge asks of a moment before the last good sample,
	// for a pass that runs late or did not run at all, for a project that stopped in one, and for something found later
	// that is older than it (a snapshot says when it was taken).
	Unobserved []UnobservedTime `json:"unobserved,omitempty"`
}

// UnobservedTime is one stale time of a project, or of every project of the provider ("").
type UnobservedTime struct {
	ProjectID string    `json:"projectId,omitempty"`
	From      time.Time `json:"from"` // the state was stale after this
	To        time.Time `json:"to"`   // the sample that proved it again began here
}

// UnobservedOf are the stale times that are over of one project.
func (m *MeterState) UnobservedOf(projectID string) []billingapi.Interval {
	if m == nil {
		return nil
	}
	var out []billingapi.Interval
	for _, u := range m.Unobserved {
		if u.ProjectID == "" || u.ProjectID == projectID {
			out = append(out, billingapi.Interval{From: u.From, To: u.To})
		}
	}
	return out
}

// UnprovedProject is one project whose VMs the sampler could not prove while it answered for the provider.
type UnprovedProject struct {
	Name     string    `json:"name,omitempty"`
	LastOKAt time.Time `json:"lastOkAt"` // the last sample that proved it
	At       time.Time `json:"at"`       // the last sample that did not
	Reason   string    `json:"reason"`   // for the operator: it names VMs and nodes
	// AlertedAt is when its billing stopped was announced.
	AlertedAt *time.Time `json:"alertedAt,omitempty"`
}

// Stale: like MeterState.Stale, for this project alone.
func (u UnprovedProject) Stale(now time.Time) bool { return now.Sub(u.LastOKAt) > MeterStaleAfter }

// ProjectStale reports whether what the provider said of a project was too old to bill at `at`: the provider's state
// was, or the project's own. `at` may be before the last good sample, and the answer is then the one of that moment.
func (m *MeterState) ProjectStale(projectID string, at time.Time) bool {
	if m == nil {
		return false
	}
	u, waits := m.Unproved[projectID]
	return m.Stale(at) || waits && u.Stale(at) ||
		slices.ContainsFunc(m.UnobservedOf(projectID), func(i billingapi.Interval) bool { return i.Covers(at) })
}

// Stale reports whether the provider's last good sample is older than MeterStaleAfter. A provider
// never sampled is not stale: the sampler may simply be off (a deploy without the scheduler).
func (m *MeterState) Stale(now time.Time) bool {
	return m != nil && m.LastOKAt != nil && now.Sub(*m.LastOKAt) > MeterStaleAfter
}

// MeterState returns the provider's heartbeat, or (nil,nil).
func (r *Repo) MeterState(ctx context.Context, serviceID string) (*MeterState, error) {
	var out MeterState
	found, err := r.meter.Get(ctx, serviceID, &out)
	if err != nil || !found {
		return nil, err
	}
	return &out, nil
}

// SetMeterFields merges fields into the provider's heartbeat doc, creating it on first write.
func (r *Repo) SetMeterFields(ctx context.Context, serviceID string, set pgdoc.M, unset ...string) error {
	found, err := r.meter.SetByID(ctx, serviceID, set, unset)
	if err != nil || found {
		return err
	}
	doc := pgdoc.M{"_id": serviceID}
	for k, v := range set {
		doc[k] = v
	}
	_, err = r.meter.InsertOne(ctx, doc)
	if pgdoc.IsDup(err) {
		_, err = r.meter.SetByID(ctx, serviceID, set, unset)
	}
	return err
}

// TaskEvent is one finished Proxmox task on a VM (collection vmTaskEvent, id = UPID). The insert's
// primary key is the poller's dedupe; LIST_EVENTS reads these back.
type TaskEvent struct {
	ID        string     `json:"id,omitempty"`
	ServiceID string     `json:"serviceId,omitempty"`
	ProjectID string     `json:"projectId,omitempty"`
	VMID      string     `json:"vmid,omitempty"`
	Node      string     `json:"node,omitempty"`
	Type      string     `json:"type,omitempty"`
	User      string     `json:"user,omitempty"`
	Status    string     `json:"status,omitempty"`
	StartedAt *time.Time `json:"startedAt,omitempty"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
}

// InsertTaskEvent records a finished task; false when the UPID was already recorded.
func (r *Repo) InsertTaskEvent(ctx context.Context, ev *TaskEvent) (bool, error) {
	if _, err := r.tasks.InsertOne(ctx, ev); err != nil {
		if pgdoc.IsDup(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// TaskEventsForVM lists a VM's recorded tasks, newest first. since is the row's createdAt: PVE
// reuses vmids, so an older VM's tasks (possibly another tenant's) stay out.
func (r *Repo) TaskEventsForVM(ctx context.Context, serviceID, projectID, vmid string, since time.Time, limit int) ([]TaskEvent, error) {
	out := []TaskEvent{}
	err := r.tasks.Find(ctx, pgdoc.M{
		"serviceId": serviceID, "projectId": projectID, "vmid": vmid,
		"startedAt": pgdoc.M{"$gte": since},
	}, &out, pgdoc.Sort(pgdoc.DescK("startedAt", pgdoc.KTime)), pgdoc.Limit(int64(limit)))
	return out, err
}

// PruneTaskEvents drops tasks that started before cutoff.
func (r *Repo) PruneTaskEvents(ctx context.Context, cutoff time.Time) error {
	_, err := r.tasks.DeleteMany(ctx, pgdoc.M{"startedAt": pgdoc.M{"$lt": cutoff}})
	return err
}

// FindArchivedSince lists a project's history rows on a service deleted at or after since: the
// rows the charge job still owes a final interval.
func (r *Repo) FindArchivedSince(ctx context.Context, projectID, serviceID string, since time.Time) ([]History, error) {
	out := []History{}
	err := r.history.Find(ctx, pgdoc.M{
		"projectId": projectID, "serviceId": serviceID,
		"deletedAt": pgdoc.M{"$gte": since},
	}, &out)
	return out, err
}
