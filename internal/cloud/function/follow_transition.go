package function

import (
	"context"
	"maps"
	"reflect"
	"slices"
)

// TagFollowTarget is the function state a scheduler reads before planning and
// again before claiming a rollout. Follow and Paused belong to the function,
// not to an immutable deployment snapshot.
type TagFollowTarget struct {
	FunctionID          string
	ServiceID           string
	Spec                Spec
	Follow              *ImageFollow
	FollowRevision      string // a new revision even when reselecting the same tag
	Paused              bool
	ServingDeploymentID string
	DeploySeq           int    // newest attempt, including a failed rollout that left the same image serving
	ImageDigest         string // recorded for the serving deployment
	DeployingID         string // nonempty while a rollout holds the claim
}

func (t TagFollowTarget) followState() TagFollowState {
	return TagFollowState{Image: t.Spec.Image, ImageDigest: t.ImageDigest, Follow: t.Follow, Paused: t.Paused}
}

// PauseOnRollback is for the target after adopting a successful rollback. A
// pending or failed rollback must not change the function's follow choice.
func (t TagFollowTarget) PauseOnRollback() TagFollowTarget {
	t.Paused = t.followState().PauseOnRollback().Paused
	return t
}

func (t TagFollowTarget) eligible() bool {
	return t.FunctionID != "" && t.ServiceID != "" && t.Spec.ProjectID != "" && t.FollowRevision != "" &&
		t.Follow != nil && !t.Paused && t.ServingDeploymentID != "" && t.DeployingID == ""
}

// TagFollowProposal binds the planner's pin to the target observed before the
// lookup. The zero proposal cannot change a spec.
type TagFollowProposal struct {
	observed TagFollowTarget
	image    string
}

// PlanFollowRollout invokes the existing planner only for a serving, idle
// rollout target. An error or unchanged digest leaves the proposal empty.
func (sync TagSync) PlanFollowRollout(ctx context.Context, target TagFollowTarget) (TagFollowProposal, error) {
	if !target.eligible() {
		return TagFollowProposal{}, nil
	}
	target.Spec = copyFollowSpec(target.Spec)
	follow := *target.Follow
	target.Follow = &follow
	image, err := sync.Reconcile(ctx, target.followState())
	if err != nil || image == "" {
		return TagFollowProposal{}, err
	}
	return TagFollowProposal{observed: target, image: image}, nil
}

// Apply returns the spec to roll out, or the current spec unchanged. A caller
// must check and claim against the same current state atomically. The returned
// spec is a candidate, not a serving-state update; adopt it only after a
// successful rollout. Neither the serving digest nor follow settings change.
func (p TagFollowProposal) Apply(current TagFollowTarget) (Spec, bool) {
	if p.image == "" || !current.eligible() || !reflect.DeepEqual(current, p.observed) {
		return current.Spec, false
	}
	// Validation can fill defaults inside pointer fields. A candidate must
	// not write through to the serving spec, or to another planner's copy.
	next := copyFollowSpec(current.Spec)
	next.Image = p.image
	return next, true
}

// copyFollowSpec captures the observation independently of the caller's later
// edits to maps, slices, or pointer fields. Apply only replaces the image.
func copyFollowSpec(s Spec) Spec {
	s.Env = maps.Clone(s.Env)
	s.Command = slices.Clone(s.Command)
	s.Args = slices.Clone(s.Args)
	s.SecretNames = slices.Clone(s.SecretNames)
	s.GPU = slices.Clone(s.GPU)
	s.Source = slices.Clone(s.Source)
	if s.RegistryAuth != nil {
		auth := *s.RegistryAuth
		s.RegistryAuth = &auth
	}
	if s.PublicRateLimit != nil {
		limit := *s.PublicRateLimit
		s.PublicRateLimit = &limit
	}
	if s.Network != nil {
		network := *s.Network
		network.AllowOut = slices.Clone(network.AllowOut)
		network.DenyOut = slices.Clone(network.DenyOut)
		if network.DNSServers != nil {
			servers := slices.Clone(*network.DNSServers)
			network.DNSServers = &servers
		}
		if network.AllowInternet != nil {
			allow := *network.AllowInternet
			network.AllowInternet = &allow
		}
		s.Network = &network
	}
	return s
}
