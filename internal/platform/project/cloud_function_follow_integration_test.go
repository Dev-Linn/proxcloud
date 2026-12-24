//go:build integration

package project

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// The choice itself is the route's (cloud_function_follow_route_integration_test.go);
// no registry lookup or automatic rollout is involved here.
func TestFunctionRollbackPausesImageFollow(t *testing.T) {
	e := newFnEnv(t)
	id := e.ready(`{"name":"api","image":"ghcr.io/example/fixture:one"}`)
	path := "/project/p/functions/" + id
	first := e.fn(id).CurrentDeploymentID
	if code, _ := e.call("owner-p", "PATCH", path, `{"image":"ghcr.io/example/fixture:two"}`); code != 200 || !e.settle(id, false) {
		t.Fatal("second deployment failed")
	}
	second := e.fn(id).CurrentDeploymentID
	choice := func() pgdoc.M {
		t.Helper()
		var row pgdoc.M
		if found, err := e.h.fns.Get(e.ctx, id, &row); err != nil || !found {
			t.Fatal("function read failed", err)
		}
		follow, _ := row["imageFollow"].(map[string]any)
		return follow
	}
	if choice() != nil {
		t.Fatal("a legacy create must not opt in")
	}
	setChoice := func(tag string) {
		t.Helper()
		if ok, err := e.h.fns.SetByID(e.ctx, id, pgdoc.M{"imageFollow": pgdoc.M{"tag": tag, "revision": "rev-" + tag}}, nil); err != nil || !ok {
			t.Fatal("could not seed follow state", err)
		}
	}
	setChoice("release")
	rollback := func() {
		t.Helper()
		if code, _ := e.call("owner-p", "POST", path+"/rollback", `{"deploymentId":"`+first+`"}`); code != 200 {
			t.Fatalf("rollback returned %d", code)
		}
		if e.fn(id).DeployingID == "" || choice()["paused"] == true || e.fn(id).CurrentDeploymentID != second {
			t.Fatal("pending rollback changed the serving choice")
		}
	}
	// Simulate a rollout which cannot become ready. A failed rollback must
	// restore the old snapshot without pausing the follow.
	e.cluster.refused = map[string]bool{id: true}
	rollback()
	e.cluster.refused = nil
	if !e.settle(id, true) || e.deployments(id)[0].State != depFailed || choice()["paused"] == true || e.fn(id).CurrentDeploymentID != second {
		t.Fatal("failed rollback changed the serving deployment or follow state")
	}
	rollback()
	if !e.settle(id, false) {
		t.Fatal("rollback did not settle")
	}
	back := e.deployments(id)[0]
	if got := choice(); got["tag"] != "release" || got["paused"] != true || got["revision"] == "rev-release" || back.RollbackOf != 1 || e.fn(id).CurrentDeploymentID != back.ID {
		t.Fatal("successful rollback did not preserve and pause the selected tag")
	}
	adopted := e.fn(id)
	if adopted.ImageFollow == nil || adopted.ImageFollow.Revision == "" || !adopted.ImageFollow.Paused {
		t.Fatal("the pause and revision did not persist")
	}
	if _, ok := adopted.tagFollowTarget(&back); ok {
		t.Fatal("an adopted rollback still offers a tag lookup")
	}
	// A repeated finalization must not overwrite a later selection.
	setChoice("next")
	e.h.finishDeployment(e.ctx, e.fs(), &back)
	if got := choice(); got["tag"] != "next" || got["paused"] == true {
		t.Fatal("duplicate settlement changed a subsequent choice")
	}
	// The function shows the choice, never its revision; a deployment has neither.
	for _, endpoint := range []string{path, path + "/deployments"} {
		if code, body := e.raw("owner-p", "GET", endpoint, ""); code != 200 || strings.Contains(body, "rev-next") || strings.Contains(body, `"imageFollow"`) != (endpoint == path) {
			t.Fatal("the choice is not the function's alone, its revision is in an answer, or the route failed")
		}
	}
	if _, ok := e.row(id).Data["imageFollow"]; ok {
		t.Fatal("internal follow state in the billed row")
	}
}

// The value present when adoption commits is authoritative, not one read
// before the rollout. Never create a selection for a legacy or opted-out row.
func TestFunctionRollbackFollowAbsent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial any
		unset   bool
	}{
		{"legacy", nil, true},
		{"null", nil, false},
		{"empty", pgdoc.M{}, false},
		{"no revision", pgdoc.M{"tag": "stable"}, false},
		{"already paused", pgdoc.M{"tag": "stable", "paused": true, "revision": "fixed"}, false},
		{"opt out while pending", pgdoc.M{"tag": "stable", "revision": "a"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newFnEnv(t)
			id := e.ready(`{"name":"api","image":"ghcr.io/example/fixture:one"}`)
			path := "/project/p/functions/" + id
			first := e.fn(id).CurrentDeploymentID
			if !tc.unset || tc.initial != nil {
				if ok, err := e.h.fns.SetByID(e.ctx, id, pgdoc.M{"imageFollow": tc.initial}, nil); err != nil || !ok {
					t.Fatal("seed follow state", err)
				}
			}
			if code, _ := e.call("owner-p", "PATCH", path, `{"env":{"MODE":"changed"}}`); code != 200 || !e.settle(id, false) {
				t.Fatal("second deployment failed")
			}
			if code, _ := e.call("owner-p", "POST", path+"/rollback", `{"deploymentId":"`+first+`"}`); code != 200 {
				t.Fatal("could not request rollback")
			}
			if tc.initial != nil && tc.unset {
				if ok, err := e.h.fns.SetByID(e.ctx, id, nil, []string{"imageFollow"}); err != nil || !ok {
					t.Fatal("opt out", err)
				}
			}
			if !e.settle(id, false) || e.fn(id).DeployingID != "" || e.fn(id).CurrentSeq != 3 {
				t.Fatal("rollback was not adopted")
			}
			var row pgdoc.M
			if found, err := e.h.fns.Get(e.ctx, id, &row); err != nil || !found {
				t.Fatal("read function", err)
			}
			if got, ok := row["imageFollow"]; ok == tc.unset || (ok && !reflect.DeepEqual(got, tc.initial)) {
				t.Fatal("rollback invented a follow preference")
			}
		})
	}
}

func TestFunctionRollbackFollowRecovery(t *testing.T) {
	e := newFnEnv(t)
	id := e.ready(`{"name":"api","image":"ghcr.io/example/fixture:one"}`)
	path := "/project/p/functions/" + id
	first := e.fn(id).CurrentDeploymentID
	if code, _ := e.call("owner-p", "PATCH", path, `{"image":"ghcr.io/example/fixture:two"}`); code != 200 || !e.settle(id, false) {
		t.Fatal("second deployment failed")
	}
	if ok, err := e.h.fns.SetByID(e.ctx, id, pgdoc.M{"imageFollow": pgdoc.M{"tag": "stable", "revision": "initial"}}, nil); err != nil || !ok {
		t.Fatal("could not seed follow state", err)
	}
	if code, _ := e.call("owner-p", "POST", path+"/rollback", `{"deploymentId":"`+first+`"}`); code != 200 {
		t.Fatal("could not request rollback")
	}
	dep := e.deployments(id)[0]
	// The outcome is committed, but the poller dies before adoption.
	now := time.Now().UTC()
	if ok, err := e.h.fnDeps.SetByID(e.ctx, dep.ID, pgdoc.M{"state": depActive, "finishedAt": now}, nil); err != nil || !ok {
		t.Fatal("could not record deployment outcome", err)
	}
	dep.State, dep.FinishedAt = depActive, &now
	// Even a failure after adoption must roll the pause and claim back as
	// one with the snapshot and billing row.
	abort := errors.New("abort test transaction")
	fs := e.fs()
	err := e.h.fns.DB().WithTx(e.ctx, func(tc context.Context) error {
		e.h.finishDeployment(tc, fs, &dep)
		var row pgdoc.M
		found, err := e.h.fns.Get(tc, id, &row)
		follow, _ := row["imageFollow"].(map[string]any)
		if err != nil || !found || row["currentDeploymentId"] != dep.ID || follow["paused"] != true {
			return errors.New("adoption and pause not visible together")
		}
		return abort
	})
	if !errors.Is(err, abort) || e.fn(id).DeployingID != dep.ID {
		t.Fatal("adoption did not roll back", err)
	}
	if f := e.fn(id).ImageFollow; f == nil || f.Paused || f.Revision != "initial" {
		t.Fatal("pause survived an aborted transaction")
	}
	e.seenAgo(id, "updatedAt", functionStuckAfter+time.Minute)
	e.sync()
	if fn := e.fn(id); fn.CurrentDeploymentID != dep.ID || fn.ImageFollow == nil || !fn.ImageFollow.Paused || fn.ImageFollow.Revision == "initial" {
		t.Fatal("the backstop did not resume the committed rollback and pause")
	}
}

// Both finalizers read the old function while the transaction changing the
// preference holds its row lock. Only the winning claim may adopt and pause.
func TestFunctionRollbackFollowsLockedChoice(t *testing.T) {
	e := newFnEnv(t)
	id := e.ready(`{"name":"api","image":"ghcr.io/example/fixture:one"}`)
	path := "/project/p/functions/" + id
	first := e.fn(id).CurrentDeploymentID
	if code, _ := e.call("owner-p", "PATCH", path, `{"image":"ghcr.io/example/fixture:two"}`); code != 200 || !e.settle(id, false) {
		t.Fatal("second deployment failed")
	}
	if code, _ := e.call("owner-p", "POST", path+"/rollback", `{"deploymentId":"`+first+`"}`); code != 200 {
		t.Fatal("could not request rollback")
	}
	dep := e.deployments(id)[0]
	now := time.Now().UTC()
	if ok, err := e.h.fnDeps.SetByID(e.ctx, dep.ID, pgdoc.M{"state": depActive, "finishedAt": now}, nil); err != nil || !ok {
		t.Fatal("record outcome", err)
	}
	dep.State, dep.FinishedAt = depActive, &now
	fs := e.fs()
	ctx, cancel := context.WithTimeout(e.ctx, 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	err := e.db.WithTx(ctx, func(tc context.Context) error {
		if ok, err := e.h.fns.SetByID(tc, id, pgdoc.M{"imageFollow": pgdoc.M{"tag": "late", "revision": "before"}}, nil); err != nil || !ok {
			return errors.New("could not stage the new choice")
		}
		for range 2 {
			wg.Go(func() { e.h.finishDeployment(ctx, fs, &dep) })
		}
		// Waiting for two actual lock waiters ensures neither finalizer can
		// observe the new selection through its initial non-locking read.
		tick := time.NewTicker(25 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				var n int
				if err := e.db.Pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
					return err
				}
				if n >= 2 {
					return nil
				}
			}
		}
	})
	wg.Wait()
	if err != nil {
		t.Fatal("concurrent finalizers did not wait for the choice", err)
	}
	fn := e.fn(id)
	if fn.CurrentDeploymentID != dep.ID || fn.DeployingID != "" || fn.ImageFollow == nil || fn.ImageFollow.Tag != "late" ||
		!fn.ImageFollow.Paused || fn.ImageFollow.Revision == "before" || fn.ImageFollow.Revision == "" {
		t.Fatal("rollback ignored or replaced the latest committed choice")
	}
	if len(e.deployments(id)) != 3 || e.row(id).Data["image"] != fn.Image {
		t.Fatal("duplicate deployment or stale function row")
	}
}
