package project

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/platform/pricing"
)

// deletion.go runs the executeProjectDeletion cron: projects past their deletion grace window get
// their cloud resources cascade-deleted, then the project doc is removed. A failure leaves the
// project DELETE_IN_PROGRESS, so the next sweep retries: part of it may already be gone.

// ResourceDeleter cascades a project's cloud-resource deletion (per-provider delete). The
// production impl deletes each CloudResource via the cloud WriteService; tests use a fake.
// ⚠ This performs LIVE cloud DELETEs.
type ResourceDeleter interface {
	DeleteProjectResources(ctx context.Context, projectID string) error
}

// DeletionJob runs the scheduled project deletions.
type DeletionJob struct {
	repo        *Repo
	deleter     ResourceDeleter
	finalCharge FinalCharger
	log         *slog.Logger
	now         func() time.Time
}

// FinalCharger bills what a project ran up to the moment it left ENABLED (BillingStoppedAt), before its
// resources and its doc are gone: after the cascade no charge pass lists the project any more, so a
// project created and deleted between two hourly passes was never charged. The charge job implements it
// (billingjob.Service.ChargeStoppedProject). It must be safe to repeat: a failed cascade runs it again.
type FinalCharger func(ctx context.Context, p *Project) error

// SetFinalCharger wires the final charge (cmd/api, native billing only). Nil → the cascade alone.
func (j *DeletionJob) SetFinalCharger(f FinalCharger) { j.finalCharge = f }

func NewDeletionJob(repo *Repo, deleter ResourceDeleter, log *slog.Logger) *DeletionJob {
	if log == nil {
		log = slog.Default()
	}
	return &DeletionJob{repo: repo, deleter: deleter, log: log, now: func() time.Time { return time.Now().UTC() }}
}

// ExecuteAll deletes every project past its grace window. Best-effort
// per project (a single failure doesn't abort the batch). Returns the number deleted.
func (j *DeletionJob) ExecuteAll(ctx context.Context) (int, error) {
	projects, err := j.repo.ScheduledForDeletion(ctx, j.now())
	if err != nil {
		return 0, err
	}
	deleted := 0
	for i := range projects {
		if j.deleteProject(ctx, &projects[i]) {
			deleted++
		}
	}
	return deleted, nil
}

// deleteProject: ENABLED → skip (deletion was canceled);
// SCHEDULED_FOR_DELETION → DELETE_IN_PROGRESS; cascade-delete the cloud resources; on success
// remove the doc; on error stay in progress for the next sweep. DELETED → only remove the doc. Returns whether the
// project was deleted.
func (j *DeletionJob) deleteProject(ctx context.Context, p *Project) bool {
	if p.Status == StatusEnabled || p.Status == StatusDisabled {
		j.log.Debug("project no longer scheduled for deletion (canceled)", "id", p.ID)
		return false
	}
	if p.Status == StatusDeleted {
		// Torn down in an earlier sweep, the document's delete failed. A teardown that left resources ends DELETED too: that
		// document stays, as the only thing that still says whose they are.
		left, err := j.repo.ResourcesLeft(ctx, p.ID)
		if err != nil {
			j.log.Error("project deletion: count what the teardown left", "id", p.ID, "err", err)
			return false
		}
		if left > 0 {
			j.log.Error("project deletion: the teardown left resources, the project is kept; delete it again through the Admin API to retry",
				"alert", "project_deletion_incomplete", "id", p.ID, "resources", left)
			return false
		}
		return j.removeDoc(ctx, p)
	}
	if p.Status == StatusScheduledForDeletion {
		p.Status = StatusDeleteInProgress
		ok, err := j.repo.SaveIfStatus(ctx, p, StatusScheduledForDeletion)
		if err != nil {
			j.log.Error("project deletion: mark in-progress", "id", p.ID, "err", err)
			return false
		}
		if !ok {
			j.log.Info("project deletion: canceled during the sweep", "id", p.ID)
			return false
		}
	}
	// The last interval is charged while the rows that say what ran are still there. An error keeps the
	// project for the next sweep: deleting first would lose the charge for good. A cycle that needs an
	// operator (its bill is issued already) is the one failure that cannot clear by itself, so it is
	// logged for reconciliation and the deletion goes on.
	if j.finalCharge != nil {
		if err := j.finalCharge(ctx, p); err != nil {
			if !errors.Is(err, pricing.ErrChargeReconciliation) {
				j.log.Error("project deletion: final charge failed, retrying on the next sweep", "id", p.ID, "err", err)
				return false
			}
			j.log.Error("project deletion: the final interval could not be charged, its cycle needs reconciliation",
				"alert", "project_final_charge_unbilled", "id", p.ID, "billingStoppedAt", p.BillingStoppedAt, "err", err)
		}
	}
	if err := j.deleter.DeleteProjectResources(ctx, p.ID); errors.Is(err, errRegistryDraining) {
		j.log.Info("project deletion: waits for the next sweep", "id", p.ID, "reason", err)
		return false
	} else if err != nil {
		j.log.Error("project deletion: cascade cloud delete failed, retrying on the next sweep", "id", p.ID, "err", err)
		return false
	}
	return j.removeDoc(ctx, p)
}

func (j *DeletionJob) removeDoc(ctx context.Context, p *Project) bool {
	if err := j.repo.Delete(ctx, p.ID); err != nil {
		j.log.Error("project deletion: remove doc", "id", p.ID, "err", err)
		return false
	}
	j.log.Info("project deleted", "id", p.ID)
	return true
}
