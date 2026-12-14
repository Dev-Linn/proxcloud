package project

import "github.com/mutex-solutions/proxcloud/internal/cloud/function"

// Revision changes with each choice, pause and resume. In particular, resuming
// the same tag must not make a proposal from before the pause current again.
type functionImageFollow struct {
	function.ImageFollow
	Paused   bool   `json:"paused,omitempty"`
	Revision string `json:"revision"`
}

// tagFollowTarget projects only the serving records. Unknown, suspended or
// inconsistent state is not a reason to look up a tag. This is a read model,
// not a rollout claim: a worker must recheck it under the claim transaction.
func (fn *functionDoc) tagFollowTarget(dep *functionDeployment) (function.TagFollowTarget, bool) {
	follow := fn.ImageFollow
	if follow == nil || follow.Paused || follow.Tag == "" || follow.Revision == "" || fn.Suspended || fn.DeployingID != "" ||
		fn.ID == "" || fn.ProjectID == "" || fn.ServiceID == "" || fn.CurrentDeploymentID == "" || fn.CurrentSeq < 1 ||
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
		ServingDeploymentID: dep.ID, ImageDigest: dep.ImageDigest,
	}, true
}
