package project

// cloud_function_follow.go — imageFollow, the tag a function follows: the member's choice (functionUpdate) and the
// rollout the job starts from it (cloud_function_follow_scan.go).
//
// While a tag is followed, the tag alone decides the image. So an update that changes the image, or gives the function
// registry credentials, has to stop or pause following in the same request (followRefused), and a rollback pauses it
// once it serves (finishDeployment). A choice is made for the image that serves, never for one that is still to be
// deployed: that rollout can fail, and the tag would then be read in the repository of the old image. Nor does a tag
// begin to be followed in an update that deploys: the choice is stored with the claim, so it would outlive an update
// that is answered with an error, and deploy later what the member believes refused. A pause or a stop may.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"

	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

// Revision changes with each choice, pause and resume. In particular, resuming
// the same tag must not make a proposal from before the pause current again.
type functionImageFollow struct {
	function.ImageFollow
	Paused   bool   `json:"paused,omitempty"`
	Revision string `json:"revision"`
}

// active reports whether the tag is followed now.
func (f *functionImageFollow) active() bool {
	return f != nil && f.Tag != "" && f.Revision != "" && !f.Paused
}

func (f *functionImageFollow) revision() string {
	if f == nil {
		return ""
	}
	return f.Revision
}

// imageFollowView is a followed tag as the API shows it.
type imageFollowView struct {
	Tag    string `json:"tag"`
	Paused bool   `json:"paused"`
}

func (f *functionImageFollow) view() *imageFollowView {
	if f == nil || f.Tag == "" || f.Revision == "" {
		return nil
	}
	return &imageFollowView{Tag: f.Tag, Paused: f.Paused}
}

// followRequest reads imageFollow as an update gives it: an object is the whole choice, with a revision of its own,
// and null (nil) ends it.
func followRequest(raw json.RawMessage) (*functionImageFollow, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var req struct {
		Tag    string `json:"tag"`
		Paused bool   `json:"paused"`
	}
	var given map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	// Not paused lets the tag deploy, so a paused that is null, or there twice, is not read as false.
	if dec.Decode(&req) != nil || json.Unmarshal(raw, &given) != nil || checkKeys(raw, given, []string{"tag", "paused"}) != nil || string(given["paused"]) == "null" {
		return nil, httpx.BadRequest("imageFollow must be {tag, paused} or null")
	}
	if err := function.CheckFollowTag(req.Tag); err != nil {
		return nil, httpx.BadRequest(err.Error())
	}
	return &functionImageFollow{ImageFollow: function.ImageFollow{Tag: req.Tag}, Paused: req.Paused, Revision: pgdoc.NewID()}, nil
}

var (
	errFollowImage = httpx.BadRequest("image: this is not the image the function has now, and a followed tag decides the image. To deploy it, leave out the tag to follow, or send imageFollow null or paused with it, and follow a tag once it serves")
	errFollowAuth  = httpx.BadRequest("imageFollow: tags are read without credentials, so a function with registry credentials cannot follow one. Deploy it without them first, or stop following")
	errFollowFirst = httpx.NewError(http.StatusConflict, http.StatusConflict, "imageFollow: the function has no working deployment yet. A tag can be followed once one serves")
	errFollowAlone = httpx.BadRequest("imageFollow: following a tag starts in a request of its own, without a change that deploys")
	errFollowMoved = httpx.NewError(http.StatusConflict, http.StatusConflict, "the tag this function follows was changed meanwhile: read the function and try again")
)

// followRefused is why an update to spec cannot leave the function with the choice next (chosen: the update made it;
// else it is the stored one), nil when it can.
func followRefused(fn *functionDoc, spec *function.Spec, next *functionImageFollow, chosen bool) error {
	switch {
	case !next.active():
		return nil
	case spec.Image != fn.Image:
		return errFollowImage
	case spec.RegistryAuth != nil || fn.RegistryAuth != nil: // removed by this update: a failed rollout brings them back
		return errFollowAuth
	case !chosen:
		return nil
	case fn.CurrentDeploymentID == "":
		return errFollowFirst
	}
	if err := function.CheckFollowImage(fn.Image); err != nil {
		return httpx.BadRequest(err.Error())
	}
	if already := fn.ImageFollow.active() && fn.ImageFollow.Tag == next.Tag; !already && !sameSnapshot(spec.Snapshot, fn.Snapshot) {
		return errFollowAlone
	}
	return nil
}

// recheckFollow is followRefused's other half, in the transaction that writes the update: what it read of the function
// still holds. A tag is chosen for the deployment it looked at, and not while a rollout is in progress: what serves next
// is not known. Either looked at the choice that is still there, and so did an update that brings another image or
// credentials (chosen false). Stopping and pausing always go through.
func (h *Handler) recheckFollow(tc context.Context, fn *functionDoc, next *functionImageFollow, chosen bool) error {
	if chosen && !next.active() {
		return nil
	}
	var cur functionDoc
	if found, err := h.fns.GetForUpdate(tc, fn.ID, &cur); err != nil || !found {
		return cmp.Or(err, function.ErrNotFound)
	}
	if chosen && (cur.DeployingID != "" || cur.CurrentDeploymentID != fn.CurrentDeploymentID) {
		return errFunctionBusy
	}
	if cur.ImageFollow.revision() != fn.ImageFollow.revision() {
		return errFollowMoved
	}
	return nil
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
		ServingDeploymentID: dep.ID, DeploySeq: fn.DeploySeq,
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
