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

	"github.com/mutex-solutions/proxcloud/internal/cloud/function"
	"github.com/mutex-solutions/proxcloud/internal/cloud/sandbox"
	"github.com/mutex-solutions/proxcloud/internal/pgdoc"
)

// The fixture alone opts in. Use a real function record, deployment history,
// quota and transaction, with no registry connection or scheduled job.
func followReady(t *testing.T) (*fnEnv, string) {
	t.Helper()
	e := newFnEnv(t)
	id := e.ready(`{"name":"api","image":"ghcr.io/example/fixture:main","env":{"MODE":"old"}}`)
	if ok, err := e.h.fns.SetByID(e.ctx, id, pgdoc.M{"imageFollow": pgdoc.M{"tag": "main", "revision": "r1"}}, nil); err != nil || !ok {
		t.Fatal("could not seed follow state", err)
	}
	return e, id
}

func planFollow(t *testing.T, e *fnEnv, id string) (functionDoc, functionDeployment, function.TagFollowProposal) {
	t.Helper()
	fn := e.fn(id)
	var dep functionDeployment
	if found, err := e.h.fnDeps.Get(e.ctx, fn.CurrentDeploymentID, &dep); err != nil || !found {
		t.Fatal("missing serving record", err)
	}
	target, ok := fn.tagFollowTarget(&dep)
	if !ok {
		t.Fatal("expected an eligible function")
	}
	resolver := &followTestResolver{}
	proposal, err := (function.TagSync{Resolver: resolver}).PlanFollowRollout(e.ctx, target)
	if err != nil || resolver.reads != 1 {
		t.Fatal("failed to plan a pin", err)
	}
	return fn, dep, proposal
}

func TestFunctionFollowClaimSingleWinner(t *testing.T) {
	e, id := followReady(t)
	fn, serving, proposal := planFollow(t, e, id)
	start := make(chan struct{})
	ctx, cancel := context.WithTimeout(e.ctx, 15*time.Second)
	defer cancel()
	var results [2]error
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			<-start
			results[i] = e.h.startFollowDeployment(ctx, fn, serving, proposal)
		})
	}
	close(start)
	wg.Wait()
	if results[0] != nil {
		results[0], results[1] = results[1], results[0]
	}
	if results[0] != nil || !errors.Is(results[1], errFollowStale) {
		t.Fatalf("expected a winner and a stale observation, got %v", results)
	}
	pending, deps := e.fn(id), e.deployments(id)
	if len(deps) != 2 || deps[0].State != depDeploying || deps[0].ID != pending.DeployingID || deps[0].Seq != fn.DeploySeq+1 ||
		pending.CurrentDeploymentID != serving.ID || pending.Image != fn.Image || e.row(id).Data["image"] != fn.Image {
		t.Fatal("claim did not keep the old deployment serving until adoption")
	}
	want := fn.Snapshot
	want.Image = "ghcr.io/example/fixture@sha256:" + strings.Repeat("b", 64)
	if !reflect.DeepEqual(deps[0].Snapshot, want) || deps[0].RollbackOf != 0 || !e.settle(id, false) {
		t.Fatal("expected exactly the proposed pin to roll out")
	}
	current := e.fn(id)
	if current.CurrentDeploymentID != deps[0].ID || current.DeployingID != "" || current.CurrentSeq != fn.CurrentSeq+1 ||
		!reflect.DeepEqual(current.Snapshot, want) || !reflect.DeepEqual(current.ImageFollow, fn.ImageFollow) || e.row(id).Data["image"] != want.Image {
		t.Fatal("adoption must switch only the image and preserve the selection")
	}
	if err := e.h.startFollowDeployment(ctx, fn, serving, proposal); !errors.Is(err, errFollowStale) || len(e.deployments(id)) != 2 {
		t.Fatal("an already adopted proposal was replayed", err)
	}
}

// A function stored before exposure and auth were recorded has neither. Gate
// validation must not change the candidate compared in the claim transaction.
func TestFunctionFollowClaimLegacyDefaults(t *testing.T) {
	e, id := followReady(t)
	if ok, err := e.h.fns.SetByID(e.ctx, id, nil, []string{"exposure", "auth"}); err != nil || !ok {
		t.Fatal("could not seed a legacy record", err)
	}
	if legacy := e.fn(id); legacy.Exposure != "" || legacy.Auth != "" {
		t.Fatalf("fixture still has defaults: %q %q", legacy.Exposure, legacy.Auth)
	}
	fn, serving, proposal := planFollow(t, e, id)
	if err := e.h.startFollowDeployment(e.ctx, fn, serving, proposal); err != nil || !e.settle(id, false) {
		t.Fatal("legacy function follow rollout failed", err)
	}
	want := "ghcr.io/example/fixture@sha256:" + strings.Repeat("b", 64)
	if current := e.fn(id); current.Image != want || current.DeployingID != "" {
		t.Fatalf("expected adopted pin, got %q (deploying %q)", current.Image, current.DeployingID)
	}
}

func TestFunctionFollowClaimRechecksState(t *testing.T) {
	e, id := followReady(t)
	fn, dep, proposal := planFollow(t, e, id)
	refuse := func(t *testing.T, ctx context.Context, want error) {
		t.Helper()
		before, history, billed := e.fn(id), e.deployments(id), e.row(id)
		writes := e.cluster.calls["ApplyCR"]
		if err := e.h.startFollowDeployment(ctx, fn, dep, proposal); !errors.Is(err, want) {
			t.Fatalf("got %v, want %v", err, want)
		}
		if !reflect.DeepEqual(before, e.fn(id)) || !reflect.DeepEqual(history, e.deployments(id)) ||
			!reflect.DeepEqual(billed, e.row(id)) || e.cluster.calls["ApplyCR"] != writes {
			t.Fatal("a refused proposal caused a write")
		}
	}
	t.Run("outer transaction", func(t *testing.T) {
		if err := e.db.WithTx(e.ctx, func(tc context.Context) error {
			refuse(t, tc, pgdoc.ErrInheritedTransaction)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(e.ctx)
		cancel()
		refuse(t, ctx, context.Canceled)
	})
	t.Run("scheduler off", func(t *testing.T) {
		e.h.SetFunctionScheduler(false)
		defer e.h.SetFunctionScheduler(true)
		refuse(t, e.ctx, errFunctionsUnavailable)
	})
	t.Run("location off", func(t *testing.T) {
		e.set(pgdoc.M{"enabled": false})
		defer e.set(pgdoc.M{"enabled": true})
		refuse(t, e.ctx, function.ErrDisabled)
	})
	t.Run("release gate failed", func(t *testing.T) {
		defer func(old []sandbox.Gate) {
			e.gates = old
			e.set(nil) // clear the cached verdict
		}(e.gates)
		e.gates = []sandbox.Gate{{Name: "test", OK: false}}
		e.set(nil)
		refuse(t, e.ctx, errFunctionsUnavailable)
	})
	t.Run("location detached", func(t *testing.T) {
		proj, err := e.h.svc.repo.FindByID(e.ctx, fn.ProjectID)
		if err != nil || proj == nil {
			t.Fatal("read project", err)
		}
		e.project(pgdoc.M{"services": []any{}})
		defer e.project(pgdoc.M{"services": proj.Services})
		refuse(t, e.ctx, function.ErrDisabled)
	})
	t.Run("project being removed", func(t *testing.T) {
		e.project(pgdoc.M{"status": StatusScheduledForDeletion})
		defer e.project(pgdoc.M{"status": StatusEnabled})
		refuse(t, e.ctx, ErrProjectDeleting)
	})
	for _, tc := range []struct {
		name  string
		set   pgdoc.M
		unset []string
	}{
		{"same tag selected again", pgdoc.M{"imageFollow.revision": "r2"}, nil},
		{"paused", pgdoc.M{"imageFollow.paused": true}, nil},
		{"opted out", nil, []string{"imageFollow"}},
		{"suspended", pgdoc.M{"suspended": true}, nil},
		{"different scale", pgdoc.M{"maxInstances": fn.MaxInstances + 1}, nil},
		{"different settings", pgdoc.M{"env.MODE": "manual"}, nil},
		{"different secret version", pgdoc.M{"secretsVersion": "changed"}, nil},
		{"another rollout", pgdoc.M{"deployingId": "manual"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ok, err := e.h.fns.SetByID(e.ctx, id, tc.set, tc.unset); err != nil || !ok {
				t.Fatal("update fixture", err)
			}
			defer func() {
				if err := e.h.fns.Upsert(e.ctx, id, &fn); err != nil {
					t.Fatal("restore fixture", err)
				}
			}()
			refuse(t, e.ctx, errFollowStale)
		})
	}
	t.Run("deployment changed", func(t *testing.T) {
		if ok, err := e.h.fnDeps.SetByID(e.ctx, dep.ID, pgdoc.M{"port": dep.Port + 1}, nil); err != nil || !ok {
			t.Fatal(err)
		}
		defer func() {
			if err := e.h.fnDeps.Upsert(e.ctx, dep.ID, &dep); err != nil {
				t.Fatal(err)
			}
		}()
		refuse(t, e.ctx, errFollowStale)
	})
	t.Run("failed interim deployment", func(t *testing.T) {
		e.cluster.refused = map[string]bool{id: true}
		if code, _ := e.call("owner-p", "PATCH", "/project/p/functions/"+id, `{"env":{"MODE":"bad"}}`); code != 200 {
			t.Fatal("fixture rollout did not start")
		}
		e.cluster.refused = nil
		if !e.settle(id, true) {
			t.Fatal("fixture rollout did not settle")
		}
		if current := e.fn(id); current.CurrentDeploymentID != dep.ID || current.DeploySeq != fn.DeploySeq+1 || current.LastError == "" {
			t.Fatal("expected a consumed sequence with the old image serving")
		}
		refuse(t, e.ctx, errFollowStale)
		fresh, current, retry := planFollow(t, e, id)
		if err := e.h.startFollowDeployment(e.ctx, fresh, current, retry); err != nil || !e.settle(id, false) {
			t.Fatal("fresh proposal should still work", err)
		}
		if adopted := e.fn(id); adopted.CurrentSeq != fn.DeploySeq+2 || adopted.DeploySeq != adopted.CurrentSeq || adopted.LastError != "" {
			t.Fatal("deployment sequence was reused after a failed rollout")
		}
	})
}
