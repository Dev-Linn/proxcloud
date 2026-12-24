//go:build integration

package project

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
	"github.com/mutex-solutions/proxcloud/internal/platform/externalservice"
)

// errPortalDied unwinds a request, or a run of the deploy sync, at the cluster call the portal process ended in: what
// was written before it stays, and nothing after it happens, no clean-up either.
var errPortalDied = errors.New("the portal process ended")

// dies runs f in a portal that ends at its next call of the cluster's method.
func (e *fnEnv) dies(method string, f func()) {
	e.t.Helper()
	e.cluster.mu.Lock()
	e.cluster.die = method
	e.cluster.mu.Unlock()
	defer func() {
		if r := recover(); r != errPortalDied {
			e.t.Fatalf("the portal did not end in %s: %v", method, r)
		}
	}()
	f()
}

// backstop is the deploy sync's run once the claim of a rollout is old enough to have lost its poller.
func (e *fnEnv) backstop(id string) {
	e.t.Helper()
	if _, err := e.h.fns.SetByID(e.ctx, id, pgdoc.M{"updatedAt": time.Now().UTC().Add(-functionStuckAfter - time.Second)}, nil); err != nil {
		e.t.Fatal(err)
	}
	e.sync()
}

// A portal that ends between the claim of a rollout and its apply, or between the apply and the start of an
// instance, leaves a cluster whose Deployment is in order: it is the old one, or stands at zero. That is not the
// rollout's success. The deploy sync starts the rollout again, and only then settles it.
func TestFunctionRolloutSurvivesRestart(t *testing.T) {
	for _, at := range []struct{ name, method string }{{"after the claim", "ApplyCR"}, {"after the apply", "SetScale"}} {
		for _, kind := range []string{"serving", "idle", "new"} {
			t.Run(kind+" "+at.name, func(t *testing.T) {
				e := newFnEnv(t)
				var id string
				if kind == "new" {
					e.dies(at.method, func() {
						e.call("owner-p", "POST", "/project/p/functions", `{"name":"api","image":"nginx:2","secrets":{"TOKEN":"new"}}`)
					})
					id = e.records()[0].ID
				} else {
					id = e.ready(`{"name":"api","image":"nginx:1","secrets":{"TOKEN":"old"}}`)
					if kind == "idle" {
						e.asleep(id)
					}
					e.dies(at.method, func() {
						e.call("owner-p", "PATCH", "/project/p/functions/"+id, `{"image":"nginx:2","secrets":{"TOKEN":"new"}}`)
					})
				}
				if fn := e.fn(id); fn.DeployingID == "" {
					t.Fatalf("no rollout is claimed: %+v", fn)
				}

				for run := 1; run <= 2; run++ {
					e.backstop(id)
					fn, dep := e.fn(id), e.cluster.get("fn-p", id)
					if fn.DeployingID != "" && run == 1 {
						continue // started again: settled by the poller, or by the next run
					}
					if fn.DeployingID != "" || fn.Image != "nginx:2" || e.deployments(id)[0].State != depActive || fn.CurrentDeploymentID != e.deployments(id)[0].ID {
						t.Fatalf("run %d: the rollout did not succeed: %+v, deployment %+v", run, fn, e.deployments(id)[0])
					}
					if dep == nil || depImage(dep) != "nginx:2" || e.cluster.replicas("fn-p", id) < 1 || fn.Instances < 1 {
						t.Fatalf("run %d: reported as deployed, the cluster has %v at %d instances (recorded %d)", run, dep, e.cluster.replicas("fn-p", id), fn.Instances)
					}
					if _, values := e.cluster.secret("fn-p", id); values["TOKEN"] != "new" || fn.PendingSecrets != nil {
						t.Fatalf("run %d: the instance's secrets are %v, pending %v", run, values, fn.PendingSecrets)
					}
				}
			})
		}
	}
}

// A sleeping function whose new image cannot run, on a portal that ends before it started the instance: nothing has
// run at zero instances, so the deployment is not proven. Started again it fails, and the function keeps what served.
func TestFunctionRolloutAtZeroProvesNothing(t *testing.T) {
	e := newFnEnv(t)
	id := e.ready(`{"name":"api","image":"nginx:1"}`)
	e.asleep(id)
	e.dies("SetScale", func() { e.call("owner-p", "PATCH", "/project/p/functions/"+id, `{"image":"bad:2"}`) })
	e.backstop(id)
	e.backstop(id)
	if fn, deps := e.fn(id), e.deployments(id); fn.DeployingID != "" || fn.Image != "nginx:1" || fn.CurrentDeploymentID != deps[1].ID ||
		deps[0].State != depFailed || depImage(e.cluster.get("fn-p", id)) != "nginx:1" {
		t.Fatalf("an image that cannot run: function %+v, deployment %+v", fn, deps[0])
	}
}

// A rollout is started again once. When it is not on the cluster after that either, it has failed: the function goes
// back to what served, with its secrets, and can be deployed again.
func TestFunctionRolloutIsStartedAgainOnce(t *testing.T) {
	e := newFnEnv(t)
	id := e.ready(`{"name":"api","image":"nginx:1","secrets":{"TOKEN":"old"}}`)
	update := func() {
		e.call("owner-p", "PATCH", "/project/p/functions/"+id, `{"image":"nginx:2","secrets":{"TOKEN":"new"}}`)
	}
	for round := 1; round <= 2; round++ { // the second rollout gets its own second try
		e.dies("ApplyCR", update)
		// The poller's look, and its last one, take the old Deployment for no success either.
		if e.settle(id, false) || e.fn(id).DeployingID == "" {
			t.Fatalf("round %d: a rollout that was never applied is settled: %+v", round, e.fn(id))
		}
		e.dies("ApplyCR", func() { e.backstop(id) })
		if fn := e.fn(id); fn.DeployingID == "" || fn.PendingSecrets == nil {
			t.Fatalf("round %d: the claim or its secrets are gone before the rollout settled: %+v", round, fn)
		}
		e.backstop(id)
		fn, deps := e.fn(id), e.deployments(id)
		if fn.DeployingID != "" || fn.ResumedID != "" || fn.PendingSecrets != nil || fn.Image != "nginx:1" || fn.LastError == "" || deps[0].State != depFailed || fn.CurrentDeploymentID != deps[round].ID {
			t.Fatalf("round %d: after the second try: %+v, deployment %+v", round, fn, deps[0])
		}
		if _, values := e.cluster.secret("fn-p", id); values["TOKEN"] != "old" || depImage(e.cluster.get("fn-p", id)) != "nginx:1" {
			t.Fatalf("round %d: the cluster did not go back: secrets %v, image %s", round, values, depImage(e.cluster.get("fn-p", id)))
		}
	}
	if update(); !e.settle(id, false) || e.fn(id).Image != "nginx:2" {
		t.Fatalf("the next deployment: %+v", e.fn(id))
	}
}

// A rollout that a release without the deployment's name on the cluster had open during the upgrade is applied once
// more, unchanged: no instance is replaced. A function without a rollout is not touched.
func TestFunctionRolloutOfAnOlderRelease(t *testing.T) {
	e := newFnEnv(t)
	id, still := e.ready(`{"name":"api","image":"nginx:1"}`), e.ready(`{"name":"still","image":"nginx:1"}`)
	if code, _ := e.call("owner-p", "PATCH", "/project/p/functions/"+id, `{"image":"nginx:2","env":{"A":"1"}}`); code != 200 {
		t.Fatal(code)
	}
	e.cluster.mu.Lock()
	for _, dep := range e.cluster.deps {
		delete(mapAt(dep, "metadata", "annotations"), function.AnnotationDeployment)
	}
	applies := e.cluster.calls["ApplyCR"]
	e.cluster.mu.Unlock()
	before, untouched := e.cluster.get("fn-p", id), e.cluster.get("fn-p", still)
	e.backstop(id)
	after := e.cluster.get("fn-p", id)
	if e.cluster.calls["ApplyCR"] != applies+1 || !reflect.DeepEqual(before["spec"], after["spec"]) ||
		mapAt(after, "metadata", "annotations")[function.AnnotationDeployment] != e.fn(id).DeployingID {
		t.Fatalf("the rollout applied again: before %v, after %v", before, after)
	}
	if e.backstop(id); e.fn(id).DeployingID != "" || e.fn(id).Image != "nginx:2" || e.cluster.calls["ApplyCR"] != applies+1 {
		t.Fatalf("after the second run: %+v", e.fn(id))
	}
	if !reflect.DeepEqual(untouched, e.cluster.get("fn-p", still)) {
		t.Fatalf("a function without a rollout was changed: %v", e.cluster.get("fn-p", still))
	}
}

// The first try wrote the new image and the new outbound rules, and the second is refused at the rules: the cluster
// takes no policy any more. The function is not released before both are back at what served.
func TestFunctionRolloutStartedAgainAndRefused(t *testing.T) {
	e := newFnEnv(t)
	e.cluster.policyVerb = true
	id := e.ready(`{"name":"api","image":"nginx:1"}`)
	e.asleep(id)
	e.dies("SetScale", func() {
		e.call("owner-p", "PATCH", "/project/p/functions/"+id, `{"image":"nginx:2","network":{"denyOut":["198.51.100.0/24"]}}`)
	})
	e.cluster.policyVerb = false
	e.backstop(id)
	if fn := e.fn(id); fn.DeployingID == "" || e.deployments(id)[0].State != depFailed || !e.cluster.denies(id) {
		t.Fatalf("released with the refused rollout on the cluster: %+v, policy %v", fn, e.cluster.policy(id))
	}
	e.cluster.policyVerb = true
	e.backstop(id)
	if fn := e.fn(id); fn.DeployingID != "" || fn.Image != "nginx:1" || depImage(e.cluster.get("fn-p", id)) != "nginx:1" || e.cluster.denies(id) {
		t.Fatalf("after the way back: %+v, policy %v", fn, e.cluster.policy(id))
	}
}

// No instance is started where functions were switched off, or for a project that can no longer be billed, after the
// portal ended: the rollout has failed, and the function keeps what served.
func TestFunctionRolloutIsNotStartedAgainWhereRefused(t *testing.T) {
	for name, refuse := range map[string]func(e *fnEnv){
		"functions off":        func(e *fnEnv) { e.provider(externalservice.StatusPublic, map[string]any{"enabled": false}) },
		"project not billable": func(e *fnEnv) { e.project(pgdoc.M{"status": "DISABLED"}) },
	} {
		t.Run(name, func(t *testing.T) {
			e := newFnEnv(t)
			id := e.ready(`{"name":"api","image":"nginx:1"}`)
			e.asleep(id)
			e.dies("ApplyCR", func() { e.call("owner-p", "PATCH", "/project/p/functions/"+id, `{"image":"nginx:2"}`) })
			refuse(e)
			e.backstop(id)
			if fn := e.fn(id); fn.DeployingID != "" || fn.Image != "nginx:1" || fn.Instances != 0 || e.cluster.replicas("fn-p", id) != 0 ||
				e.deployments(id)[0].State != depFailed || depImage(e.cluster.get("fn-p", id)) != "nginx:1" {
				t.Fatalf("function %+v at %d instances, deployment %+v", fn, e.cluster.replicas("fn-p", id), e.deployments(id)[0])
			}
		})
	}
}
