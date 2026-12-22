package project

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
)

func followFixture() (functionDoc, functionDeployment) {
	fn := functionDoc{
		ID: "fn-0102030405060708", ProjectID: "proj", ServiceID: "location",
		CurrentDeploymentID: "serving", CurrentSeq: 2, DeploySeq: 3,
		ImageFollow: &functionImageFollow{ImageFollow: function.ImageFollow{Tag: "main"}, Revision: "r1"},
		Spec:        function.Spec{Name: "api", Snapshot: function.Snapshot{Image: "ghcr.io/example/app:main", Port: 8000}},
	}
	dep := functionDeployment{
		ID: fn.CurrentDeploymentID, FunctionID: fn.ID, ProjectID: fn.ProjectID, Seq: fn.CurrentSeq, State: depActive,
		Snapshot: fn.Snapshot, ImageDigest: "sha256:" + strings.Repeat("a", 64),
	}
	return fn, dep
}

type followTestResolver struct{ reads int }

func (r *followTestResolver) Resolve(_ context.Context, _, _ string) (string, error) {
	r.reads++
	return "sha256:" + strings.Repeat("b", 64), nil
}

func TestFunctionFollowServingProjection(t *testing.T) {
	fn, dep := followFixture()
	raw, err := json.Marshal(fn)
	var stored functionDoc
	if err != nil || json.Unmarshal(raw, &stored) != nil {
		t.Fatal("could not round-trip a persisted function")
	}
	state, ok := stored.tagFollowTarget(&dep)
	if !ok || state.Spec.ProjectID != fn.ProjectID || state.ServiceID != fn.ServiceID || state.FunctionID != fn.ID ||
		state.Follow == nil || state.Follow.Tag != "main" || state.FollowRevision != "r1" || state.ServingDeploymentID != dep.ID || state.DeploySeq != fn.DeploySeq || state.ImageDigest != dep.ImageDigest {
		t.Fatal("wrong planner input from serving records")
	}
	resolver := &followTestResolver{}
	proposal, err := (function.TagSync{Resolver: resolver}).PlanFollowRollout(t.Context(), state)
	if err != nil || resolver.reads != 1 {
		t.Fatal("failed to plan an image update", err)
	}
	state.Follow.Tag = "other"
	fresh, ok := stored.tagFollowTarget(&dep)
	if !ok || fresh.Follow.Tag != "main" {
		t.Fatal("planner input aliased the stored tag")
	}
	want := fresh.Spec
	want.Image = "ghcr.io/example/app@sha256:" + strings.Repeat("b", 64)
	if next, apply := proposal.Apply(fresh); !apply || !reflect.DeepEqual(next, want) {
		t.Fatal("expected a pin-only change")
	}
	stored.ImageFollow.Revision = "r2"
	resumed, ok := stored.tagFollowTarget(&dep)
	if _, apply := proposal.Apply(resumed); !ok || apply || resolver.reads != 1 {
		t.Fatal("a newly selected identical tag must invalidate the old observation")
	}
}

func TestFunctionFollowSkipsInconsistentRecords(t *testing.T) {
	for name, change := range map[string]func(*functionDoc, *functionDeployment){
		"not following": func(f *functionDoc, _ *functionDeployment) { f.ImageFollow = nil },
		"paused":        func(f *functionDoc, _ *functionDeployment) { f.ImageFollow.Paused = true },
		"missing tag":   func(f *functionDoc, _ *functionDeployment) { f.ImageFollow.Tag = "" },
		"unversioned":   func(f *functionDoc, _ *functionDeployment) { f.ImageFollow.Revision = "" },
		"suspended":     func(f *functionDoc, _ *functionDeployment) { f.Suspended = true },
		"registry login": func(f *functionDoc, d *functionDeployment) {
			f.RegistryAuth = &function.RegistryAuth{Server: "ghcr.io"}
			d.Snapshot = f.Snapshot
		},
		"rollout claimed":     func(f *functionDoc, _ *functionDeployment) { f.DeployingID = "busy" },
		"missing id":          func(f *functionDoc, _ *functionDeployment) { f.ID = "" },
		"missing project":     func(f *functionDoc, _ *functionDeployment) { f.ProjectID = "" },
		"missing location":    func(f *functionDoc, _ *functionDeployment) { f.ServiceID = "" },
		"never served":        func(f *functionDoc, _ *functionDeployment) { f.CurrentDeploymentID = "" },
		"no serving sequence": func(f *functionDoc, _ *functionDeployment) { f.CurrentSeq = 0 },
		"sequence regressed":  func(f *functionDoc, _ *functionDeployment) { f.DeploySeq = f.CurrentSeq - 1 },
		"failed":              func(_ *functionDoc, d *functionDeployment) { d.State = depFailed },
		"not current":         func(_ *functionDoc, d *functionDeployment) { d.ID = "other" },
		"other function":      func(_ *functionDoc, d *functionDeployment) { d.FunctionID = "other" },
		"other project":       func(_ *functionDoc, d *functionDeployment) { d.ProjectID = "other" },
		"sequence":            func(_ *functionDoc, d *functionDeployment) { d.Seq++ },
		"snapshot":            func(_ *functionDoc, d *functionDeployment) { d.Port++ },
	} {
		t.Run(name, func(t *testing.T) {
			fn, dep := followFixture()
			change(&fn, &dep)
			if state, ok := fn.tagFollowTarget(&dep); ok || !reflect.DeepEqual(state, function.TagFollowTarget{}) {
				t.Fatal("not a valid serving observation")
			}
		})
	}
	fn, _ := followFixture()
	if _, ok := fn.tagFollowTarget(nil); ok {
		t.Fatal("a missing deployment cannot supply a digest")
	}
}

func TestFunctionFollowDue(t *testing.T) {
	now := time.Now()
	dep := func(state, image string, ago time.Duration) functionDeployment {
		at := now.Add(-ago)
		return functionDeployment{State: state, Snapshot: function.Snapshot{Image: image}, CreatedAt: &at}
	}
	failures := func(n int, ago time.Duration) []functionDeployment {
		deps := []functionDeployment{}
		for range n {
			deps = append(deps, dep(depFailed, "new", ago))
		}
		return append(deps, dep(depActive, "old", 48*time.Hour))
	}
	for _, tc := range []struct {
		name  string
		deps  []functionDeployment
		image string
		want  bool
	}{
		{"just deployed", []functionDeployment{dep(depActive, "old", followMinInterval-time.Second)}, "new", false},
		{"deployed a while ago", []functionDeployment{dep(depActive, "old", followMinInterval)}, "new", true},
		{"reading after a failure", failures(1, followMinInterval), "", true},
		{"one failure, too soon", failures(1, 2*followMinInterval-time.Second), "new", false},
		{"one failure", failures(1, 2*followMinInterval), "new", true},
		{"three failures, too soon", failures(3, 8*followMinInterval-time.Second), "new", false},
		{"three failures", failures(3, 8*followMinInterval), "new", true},
		{"given up", failures(followMaxFailures, 24*time.Hour), "new", false},
		{"another image after giving up", failures(followMaxFailures, followMinInterval), "newer", true},
		{"deployed otherwise after giving up", append([]functionDeployment{dep(depActive, "old", time.Hour)}, failures(followMaxFailures, 24*time.Hour)...), "new", true},
	} {
		if got := followDue(tc.deps, tc.image, now); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
