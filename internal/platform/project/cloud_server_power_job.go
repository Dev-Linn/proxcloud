package project

// cloud_server_power_job.go — a Proxmox server power action that answered once Proxmox accepted the task (its UPID),
// followed to its end in a durable job (durablejobs.ServerPower).
//
// The request (pveAction, cloud_writes_pve.go) still asks pve.Service.PowerAction, which resolves the VM and sends the
// verb: every refusal Proxmox returns at once keeps its answer (409 for a down node, a VM not running, a lock
// timeout). Once the verb went through (a task accepted, or a no-op read of an already-reached state), the request
// clears the server's last fault, refreshes the row and answers; a job waits for the task (and, for an HA-managed VM,
// for the VM to reach the state, as the request did before) and writes a failed task's reason on the row as
// data.server.fault.message. A sync or a refresh carries the fault over (pve.CarryServerFault, pve.KeepRowIdentity)
// until the next power action Proxmox takes clears it.
//
// Without a job store (tools, tests) the request waits for the task itself, as before.

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
	"github.com/mutex-solutions/proxcloud/internal/durablejobs"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

const (
	// serverPowerLease bounds one look, which waits for the task to end (a soft stop up to 60 s, then HA up to a minute).
	serverPowerLease = 5 * time.Minute
	// serverPowerLifetime is how long a job follows a task it cannot read the end of. Past it the row says the outcome
	// is not known; the task's own effect still reaches the row at the next sync.
	serverPowerLifetime = 20 * time.Minute
	// serverPowerWait is the gap before a look that could not ask Proxmox is tried again.
	serverPowerWait = 5 * time.Second
	// serverPowerMaxAttempts bounds runs that crash or stop mid-look; waiting spends none (Defer).
	serverPowerMaxAttempts = 10
)

type serverPowerPayload struct {
	ServiceID  string `json:"serviceId"`
	ProjectID  string `json:"projectId"`
	RowID      string `json:"rowId"`
	ExternalID string `json:"externalId"`
	UPID       string `json:"upid"`
	Verb       string `json:"verb"`
}

type powerJobs interface {
	Enqueue(ctx context.Context, kind, key string, payload []byte, maxAttempts int) (string, error)
	ClaimKinds(ctx context.Context, ttl time.Duration, kinds []string) (*durablejobs.Job, error)
	Complete(ctx context.Context, j *durablejobs.Job, fn func(context.Context) error) error
	Defer(ctx context.Context, j *durablejobs.Job, delay time.Duration, code string) error
	Fail(ctx context.Context, j *durablejobs.Job, delay time.Duration, permanent bool, code string) error
}

// SetServerPowerJobs wires the durable job store Proxmox power actions follow their task on (nil: the request waits).
func (h *Handler) SetServerPowerJobs(q powerJobs) { h.powerJobs = q }

// serverPowerQueue queues the job that follows one accepted power task. Key = the task's UPID: PVE makes it unique, so
// a second submission of the same task is the same job. A failure is logged and answered false: the caller then waits
// for the task in the request, as without the job store.
func (h *Handler) serverPowerQueue(ctx context.Context, es *externalservice.ExternalService, proj *Project, crID, externalID, upid, verb string) bool {
	if h.powerJobs == nil {
		return false
	}
	raw, _ := json.Marshal(serverPowerPayload{ServiceID: es.ID, ProjectID: proj.ID, RowID: crID, ExternalID: externalID, UPID: upid, Verb: verb})
	if _, err := h.powerJobs.Enqueue(ctx, durablejobs.ServerPower, upid, raw, serverPowerMaxAttempts); err != nil {
		slog.Warn("pve power: task not queued, following it in the request", "project", proj.ID, "server", externalID, "err", err)
		return false
	}
	return true
}

// RunOnce claims at most one power task job, follows the task to its end (bounded to three quarters of the lease) and
// writes the outcome on the server's row. did reports whether a job was claimed.
func (r *ServerPowerRunner) RunOnce(ctx context.Context) (did bool, err error) {
	j, err := r.Jobs.ClaimKinds(ctx, serverPowerLease, []string{durablejobs.ServerPower})
	if err != nil || j == nil {
		return false, err
	}
	var p serverPowerPayload
	if json.Unmarshal(j.Payload, &p) != nil || p.ServiceID == "" || p.ProjectID == "" || p.RowID == "" || p.ExternalID == "" || p.UPID == "" {
		return true, r.Jobs.Fail(ctx, j, 0, true, "invalid_payload")
	}
	h := r.Handler
	ack := context.WithoutCancel(ctx)
	es, err := h.esSvc.Get(ack, p.ServiceID)
	if errors.Is(err, externalservice.ErrNotFound) || (err == nil && (es == nil || !es.IsProxmox())) {
		return true, r.Jobs.Fail(ack, j, 0, true, "provider_gone")
	}
	if err != nil {
		return true, r.retry(ack, j, &p, "provider_unreadable", err)
	}
	if h.pveFor == nil {
		return true, r.retry(ack, j, &p, "provider_unavailable", errors.New("proxmox service not configured"))
	}
	ps, err := h.pveFor(es)
	if err != nil {
		return true, r.retry(ack, j, &p, "provider_unavailable", err)
	}
	work, cancel := context.WithTimeout(ctx, serverPowerLease*3/4)
	fault, ferr := ps.FollowPowerTask(work, p.ProjectID, p.ExternalID, pve.UPID(p.UPID), p.Verb)
	cancel()
	if ctx.Err() != nil {
		return true, nil // stopping: the lease runs out and the next process takes the job
	}
	if ferr != nil {
		return true, r.retry(ack, j, &p, "task_unreadable", ferr)
	}
	task := pve.UPID(p.UPID).Digest() // the row's PowerTask is the digest, never the raw UPID
	if fault != "" {
		// The fault lands only while the row still carries this task's digest: a task an older action left behind,
		// or one a newer accepted action took over, must not put its failure on the row (cloud.Repo.SetServerFault).
		ok, serr := h.cloud.SetServerFault(ack, p.RowID, task, fault)
		if serr != nil {
			return true, r.retry(ack, j, &p, "row_unreadable", serr)
		}
		if !ok {
			slog.Info("pve power: task failed after a newer power action; outcome not written on the row",
				"server", p.ExternalID, "verb", p.Verb, "upid", p.UPID)
		} else {
			slog.Info("pve power: task failed", "server", p.ExternalID, "verb", p.Verb, "upid", p.UPID, "fault", fault)
		}
	} else if row, rerr := h.cloud.FindByID(ack, p.RowID); rerr == nil && row != nil && row.PowerTask == task {
		// The task (and for an HA-managed VM the VM reaching its state) ended: the row takes the live state now instead
		// of at the next sample (the request's refresh raced the task). KeepRowIdentity carries the row's identity over.
		// A row whose last accepted task is a newer one is left to that action's job and refresh: a late refresh of
		// this task would carry no fault and would undo nothing the newer task wrote.
		h.pveRefreshServerRow(ack, ps, &Project{ID: p.ProjectID}, row)
	}
	return true, r.Jobs.Complete(ack, j, func(context.Context) error { return nil })
}

// retry ends this look: the job is asked again after serverPowerWait, or is dead once its lifetime ran out. At the
// end of the lifetime the row says the outcome is not known, when it still carries this task (else a newer accepted
// action owns the row); the next sync puts the VM's real state there.
func (r *ServerPowerRunner) retry(ctx context.Context, j *durablejobs.Job, p *serverPowerPayload, code string, err error) error {
	r.Log.Warn("pve power: task not followed yet", "job", j.ID, "code", code, "err", err)
	if time.Since(j.CreatedAt) >= serverPowerLifetime {
		if p != nil && p.RowID != "" {
			if _, serr := r.Handler.cloud.SetServerFault(ctx, p.RowID, pve.UPID(p.UPID).Digest(), powerOutcomeUnknown); serr != nil {
				r.Log.Warn("pve power: outcome unknown not written on the row", "job", j.ID, "err", serr)
			}
		}
		return r.Jobs.Fail(ctx, j, 0, true, code)
	}
	return r.Jobs.Defer(ctx, j, serverPowerWait, code)
}

// powerOutcomeUnknown is the row's fault when a task's end could not be read for serverPowerLifetime.
const powerOutcomeUnknown = "The outcome of the power action is not known. Check the server's state; it updates at the next sync"

// ServerPowerRunner follows accepted Proxmox power tasks, Workers at a time. Always on, like the server create runner.
type ServerPowerRunner struct {
	Jobs    powerJobs
	Handler *Handler
	Workers int
	Poll    time.Duration
	Log     *slog.Logger
}

// Run claims jobs until ctx ends.
func (r *ServerPowerRunner) Run(ctx context.Context) {
	if r.Poll <= 0 {
		r.Poll = 5 * time.Second
	}
	workers := max(r.Workers, 1)
	var group sync.WaitGroup
	for range workers {
		group.Go(func() {
			for ctx.Err() == nil {
				did, err := r.RunOnce(ctx)
				if err != nil && ctx.Err() == nil {
					r.Log.Warn("server power runner", "err", err)
				}
				if did {
					continue
				}
				t := time.NewTimer(r.Poll)
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			}
		})
	}
	group.Wait()
}
