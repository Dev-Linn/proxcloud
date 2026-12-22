package project

import (
	"context"
	"errors"
	"reflect"

	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// Revision changes with each choice, pause and resume. In particular, resuming
// the same tag must not make a proposal from before the pause current again.
type functionImageFollow struct {
	function.ImageFollow
	Paused   bool   `json:"paused,omitempty"`
	Revision string `json:"revision"`
}

// tagFollowTarget projects only the serving records. Unknown, suspended or
// inconsistent state is not a reason to look up a tag. Nor is a function with
// registry credentials ever followed: tags are read without credentials, and
// the customer's are not for the portal to use. This is a read model, not a
// rollout claim: a worker must recheck it under the claim transaction.
func (fn *functionDoc) tagFollowTarget(dep *functionDeployment) (function.TagFollowTarget, bool) {
	follow := fn.ImageFollow
	if follow == nil || follow.Paused || follow.Tag == "" || follow.Revision == "" || fn.RegistryAuth != nil || fn.Suspended || fn.DeployingID != "" ||
		fn.ID == "" || fn.ProjectID == "" || fn.ServiceID == "" || fn.CurrentDeploymentID == "" || fn.CurrentSeq < 1 || fn.DeploySeq < fn.CurrentSeq ||
		dep == nil || dep.State != depActive || dep.ID != fn.CurrentDeploymentID || dep.FunctionID != fn.ID ||
		dep.ProjectID != fn.ProjectID || dep.Seq != fn.CurrentSeq || !sameSnapshot(fn.Snapshot, dep.Snapshot) {
		return function.TagFollowTarget{}, false
	}
	spec := fn.Spec
	spec.ProjectID = fn.ProjectID // not encoded in the embedded Spec
	choice := follow.ImageFollow
	return function.TagFollowTarget{
		FunctionID: fn.ID, ServiceID: fn.ServiceID, Spec: spec,
		Follow: &choice, FollowRevision: follow.Revision,
		ServingDeploymentID: dep.ID, DeploySeq: fn.DeploySeq, ImageDigest: dep.ImageDigest,
	}, true
}

var errFollowStale = errors.New("function tag observation is no longer current")

// startFollowDeployment is the handoff from the scan (FunctionFollowScan) to
// the normal rollout path. Never run it inside an outer transaction:
// startDeployment must commit its claim before applying anything to the cluster.
func (h *Handler) startFollowDeployment(ctx context.Context, fn functionDoc, serving functionDeployment, proposal function.TagFollowProposal) error {
	if err := pgdoc.RejectInheritedTransaction(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	observed, ok := fn.tagFollowTarget(&serving)
	if !ok {
		return errFollowStale
	}
	next, ok := proposal.Apply(observed)
	if !ok {
		return errFollowStale
	}
	project, err := h.svc.repo.FindByID(ctx, fn.ProjectID)
	if err != nil {
		return err
	}
	if project == nil || !project.HasService(fn.ServiceID) {
		return function.ErrDisabled
	}
	es, fs, err := h.functionSvc(ctx, fn.ServiceID)
	if err != nil {
		return err
	}
	if !h.functionsOffered(es, fs) {
		return function.ErrDisabled
	}
	c := &fnCaller{proj: project, es: es, fs: fs}
	if err := h.functionUsageGate(ctx, c); err != nil {
		return err
	}
	// Validate fills defaults in place (exposure, auth and others added since a
	// record was stored). Check a separate copy so the candidate rolled out and
	// compared in the claim transaction stays exactly as observed: a defaulted
	// spec never equals the fresh observation and would look permanently stale.
	check, _ := proposal.Apply(observed) // observed is unchanged, so ok is true as above
	if err := check.Validate(fs.Config()); err != nil {
		return err
	}
	// An image-only rollout needs no larger namespace quota. The release
	// gates above can involve external calls, so keep them out of the claim
	// transaction. As on PATCH, take the quota lock before the function row.
	before := func(tc context.Context) error {
		hold := fnHold{CPUMillis: check.CPUMillis, MemoryMi: check.MemoryMi, Instances: check.MaxInstances}
		if err := h.reserveFunction(tc, c, &fn, hold); err != nil {
			return err
		}
		var current functionDoc
		found, err := h.fns.GetForUpdate(tc, fn.ID, &current)
		if err != nil {
			return err
		}
		if !found || current.DeployingID != "" || current.Suspended || current.CurrentDeploymentID != serving.ID {
			return errFollowStale
		}
		// Read the immutable serving snapshot under the function lock, not
		// a deployment lock: deletion removes the history before the function.
		var active functionDeployment
		found, err = h.fnDeps.Get(tc, serving.ID, &active)
		if err != nil {
			return err
		}
		target, eligible := current.tagFollowTarget(&active)
		if !found || !eligible {
			return errFollowStale
		}
		checked, ok := proposal.Apply(target)
		if !ok || !reflect.DeepEqual(checked, next) {
			return errFollowStale
		}
		return nil
	}
	return h.startDeployment(ctx, fs, &fn, next.Snapshot, 0, nil, nil, before)
}
