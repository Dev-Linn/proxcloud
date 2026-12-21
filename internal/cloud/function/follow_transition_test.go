package function

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
)

const followRolloutRepo = "ghcr.io/acme/functions/api"

func followRolloutTarget() TagFollowTarget {
	return TagFollowTarget{
		FunctionID: "fixture-function", ServiceID: "fixture-service", FollowRevision: "rev-1",
		Spec: Spec{
			ProjectID: "fixture-project", Name: "api",
			Snapshot: Snapshot{
				Image: followRolloutRepo + ":release", Port: 9000, CPUMillis: 500, MemoryMi: 512,
				Env: map[string]string{"MODE": "fixture"}, Command: []string{"serve"}, Args: []string{"--test"},
				SecretNames: []string{"FIXTURE"}, SecretsVersion: "fixture-secret-version",
				RegistryAuth: &RegistryAuth{Server: "ghcr.io", Username: "fixture", Version: "fixture-auth-version"},
				Network:      &sandbox.Network{AllowOut: []string{"example.test"}},
			},
			MinInstances: 1, MaxInstances: 3, IdleSeconds: 100, Concurrency: 20,
			Exposure: ExposurePublic, Auth: AuthToken, PublicRateLimit: &sandbox.RateLimit{RPS: 12, Burst: 18},
		},
		Follow: &ImageFollow{Tag: "release"}, ServingDeploymentID: "serving-1", DeploySeq: 1,
		ImageDigest: "sha256:" + strings.Repeat("a", 64),
	}
}

func TestTagFollowRolloutChangesOnlyImage(t *testing.T) {
	observed := followRolloutTarget()
	next := "sha256:" + strings.Repeat("b", 64)
	resolver := &fakeDigestResolver{digest: next}
	sync := TagSync{Resolver: resolver}
	proposal, err := sync.PlanFollowRollout(t.Context(), observed)
	if err != nil || resolver.calls != 1 || resolver.repo != followRolloutRepo || resolver.tag != "release" {
		t.Fatalf("planning: %v, resolver %+v", err, resolver)
	}
	current := followRolloutTarget() // same values, independently loaded
	want := followRolloutTarget().Spec
	want.Image = followRolloutRepo + "@" + next
	got, ok := proposal.Apply(current)
	if !ok || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(observed, current) || current.Spec.Image == want.Image {
		t.Fatalf("apply: changed=%v, got %+v, current %+v", ok, got, current)
	}
	if resolver.calls != 1 {
		t.Fatal("apply must not resolve anything")
	}
	other, ok := proposal.Apply(current)
	if !ok {
		t.Fatal("candidate creation consumed the observation")
	}
	other.Env["MODE"] = "candidate"
	other.RegistryAuth.Server = "another.example"
	other.Network.AllowOut[0] = "another.example"
	if !reflect.DeepEqual(observed, current) || !reflect.DeepEqual(got, want) {
		t.Fatal("validating one candidate could mutate the serving state or another candidate")
	}
	// A claim blocks replay while pending; the new serving pin blocks it after
	// adoption, even if the runtime reports a different platform digest.
	current.DeployingID = "rollout-2"
	assertNoFollowRollout(t, proposal, current)
	current.DeployingID, current.ServingDeploymentID, current.Spec = "", "rollout-2", got
	assertNoFollowRollout(t, proposal, current)
	unchanged, err := sync.PlanFollowRollout(t.Context(), current)
	if err != nil || resolver.calls != 2 {
		t.Fatalf("planning against the adopted pin: %v, reads %d", err, resolver.calls)
	}
	assertNoFollowRollout(t, unchanged, current)
}

func TestTagFollowRolloutRejectsStaleObservation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*TagFollowTarget)
	}{
		{"function", func(t *TagFollowTarget) { t.FunctionID = "another-function" }},
		{"location", func(t *TagFollowTarget) { t.ServiceID = "another-service" }},
		{"same tag after resume", func(t *TagFollowTarget) { t.FollowRevision = "rev-2" }},
		{"failed rollout left same serving id", func(t *TagFollowTarget) { t.DeploySeq++ }},
		{"image", func(t *TagFollowTarget) { t.Spec.Image = followRolloutRepo + ":other" }},
		{"tag", func(t *TagFollowTarget) { t.Follow.Tag = "canary" }},
		{"opt out", func(t *TagFollowTarget) { t.Follow = nil }},
		{"serving digest", func(t *TagFollowTarget) { t.ImageDigest = "sha256:" + strings.Repeat("c", 64) }},
		{"serving deployment with identical spec", func(t *TagFollowTarget) { t.ServingDeploymentID = "serving-2" }},
		{"paused", func(t *TagFollowTarget) { t.Paused = true }},
		{"rollout claimed", func(t *TagFollowTarget) { t.DeployingID = "deploying-2" }},
		{"scaling settings", func(t *TagFollowTarget) { t.Spec.MaxInstances++ }},
		{"env", func(t *TagFollowTarget) { t.Spec.Env["MODE"] = "updated" }},
		{"command", func(t *TagFollowTarget) { t.Spec.Command[0] = "updated" }},
		{"credentials version", func(t *TagFollowTarget) { t.Spec.RegistryAuth.Version = "updated" }},
		{"network", func(t *TagFollowTarget) { t.Spec.Network.AllowOut[0] = "other.example.test" }},
		{"public rate limit", func(t *TagFollowTarget) { t.Spec.PublicRateLimit.RPS++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := followRolloutTarget()
			resolver := &fakeDigestResolver{digest: "sha256:" + strings.Repeat("b", 64)}
			sync := TagSync{Resolver: resolver}
			proposal, err := sync.PlanFollowRollout(t.Context(), current)
			if err != nil || resolver.calls != 1 {
				t.Fatalf("planning: %v, reads %d", err, resolver.calls)
			}
			// Mutate the actual input to catch observations that alias it.
			tc.mutate(&current)
			assertNoFollowRollout(t, proposal, current)
			if tc.name == "tag" {
				fresh, err := sync.PlanFollowRollout(t.Context(), current)
				if err != nil || resolver.tag != "canary" || resolver.calls != 2 {
					t.Fatalf("replan for new tag: %v, resolver %+v", err, resolver)
				}
				if _, ok := fresh.Apply(current); !ok {
					t.Fatal("fresh tag observation should be eligible")
				}
			}
		})
	}
}

func TestTagFollowRolloutPausesAfterRollback(t *testing.T) {
	current := followRolloutTarget()
	resolver := &fakeDigestResolver{digest: "sha256:" + strings.Repeat("b", 64)}
	sync := TagSync{Resolver: resolver}
	pending, err := sync.PlanFollowRollout(t.Context(), current)
	if err != nil || resolver.calls != 1 {
		t.Fatalf("planning: %v, reads %d", err, resolver.calls)
	}
	current.DeployingID = "rollback-2"
	assertNoFollowRollout(t, pending, current)
	// After a failed rollback the same serving target is still eligible,
	// but the next attempt needs a new sequence number and a fresh read.
	current.DeployingID = ""
	current.DeploySeq++
	assertNoFollowRollout(t, pending, current)
	pending, err = sync.PlanFollowRollout(t.Context(), current)
	if _, ok := pending.Apply(current); err != nil || !ok || current.Paused || resolver.calls != 2 {
		t.Fatal("failed rollback prevented a fresh observation or paused following")
	}
	// A successful rollback adopts the historical pin, then pauses following.
	current.ServingDeploymentID = "rollback-3"
	current.Spec.Image = followRolloutRepo + "@" + current.ImageDigest
	paused := current.PauseOnRollback()
	want := current
	want.Paused = true
	if current.Paused || !reflect.DeepEqual(paused, want) || !reflect.DeepEqual(paused.PauseOnRollback(), want) {
		t.Fatalf("unexpected rollback pause: %+v", paused)
	}
	assertNoFollowRollout(t, pending, paused)
	proposal, err := sync.PlanFollowRollout(t.Context(), paused)
	if err != nil || resolver.calls != 2 {
		t.Fatalf("paused target read a digest: %v, reads %d", err, resolver.calls)
	}
	assertNoFollowRollout(t, proposal, paused)
	current.Follow = nil
	if !reflect.DeepEqual(current.PauseOnRollback(), current) {
		t.Fatal("rollback changed a target that does not follow")
	}
}

func TestTagFollowRolloutNoProposal(t *testing.T) {
	lookupErr := errors.New("fixture digest unavailable")
	next := "sha256:" + strings.Repeat("b", 64)
	for _, tc := range []struct {
		name      string
		mutate    func(*TagFollowTarget)
		hosts     []string
		digest    string
		lookupErr error
		wantErr   bool
		wantReads int
	}{
		{name: "not opted in", mutate: func(t *TagFollowTarget) { t.Follow = nil }},
		{name: "no function", mutate: func(t *TagFollowTarget) { t.FunctionID = "" }},
		{name: "no location", mutate: func(t *TagFollowTarget) { t.ServiceID = "" }},
		{name: "no project", mutate: func(t *TagFollowTarget) { t.Spec.ProjectID = "" }},
		{name: "unversioned selection", mutate: func(t *TagFollowTarget) { t.FollowRevision = "" }},
		{name: "no serving deployment", mutate: func(t *TagFollowTarget) { t.ServingDeploymentID = "" }},
		{name: "already rolling out", mutate: func(t *TagFollowTarget) { t.DeployingID = "pending" }},
		{name: "operator-denied host", hosts: []string{"quay.io"}, wantErr: true},
		{name: "nonpublic host", mutate: func(t *TagFollowTarget) { t.Spec.Image = "registry.example.test/acme/api:release" }, hosts: []string{"registry.example.test"}, wantErr: true},
		{name: "failed lookup with a digest", digest: next, lookupErr: lookupErr, wantErr: true, wantReads: 1},
		{name: "invalid resolved digest", digest: "sha256:bad", wantErr: true, wantReads: 1},
		{name: "unchanged runtime digest", digest: followRolloutTarget().ImageDigest, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := followRolloutTarget()
			if tc.mutate != nil {
				tc.mutate(&current)
			}
			resolver := &fakeDigestResolver{digest: tc.digest, err: tc.lookupErr}
			proposal, err := (TagSync{Resolver: resolver, AllowedHosts: tc.hosts}).PlanFollowRollout(t.Context(), current)
			if (err != nil) != tc.wantErr || (tc.lookupErr != nil && !errors.Is(err, tc.lookupErr)) || resolver.calls != tc.wantReads {
				t.Fatalf("planning: %v, reads %d; want error=%v, reads=%d", err, resolver.calls, tc.wantErr, tc.wantReads)
			}
			assertNoFollowRollout(t, proposal, current)
			assertNoFollowRollout(t, proposal, followRolloutTarget())
		})
	}
}

func assertNoFollowRollout(t *testing.T, proposal TagFollowProposal, current TagFollowTarget) {
	t.Helper()
	if got, ok := proposal.Apply(current); ok || !reflect.DeepEqual(got, current.Spec) {
		t.Fatalf("expected unchanged spec; changed=%v, got %+v, want %+v", ok, got, current.Spec)
	}
}
