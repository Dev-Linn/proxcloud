package kamaji

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// crossAPI is the fake as a management cluster answers it: every read is a copy, one call at a time touches the
// objects, and a read of the Application and a delete take a moment, so that two calls started together cross as
// they would without a lock. It counts the deletes of a MachineDeployment that the values rendered at that moment.
type crossAPI struct {
	*fakeAPI
	mu       sync.Mutex
	rendered int
}

const crossDelay = 5 * time.Millisecond

func jsonCopy(t any) map[string]any {
	b, _ := json.Marshal(t)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func (a *crossAPI) GetApplication(ctx context.Context, ns, name string) (map[string]any, error) {
	a.mu.Lock()
	app, err := a.fakeAPI.GetApplication(ctx, ns, name)
	app = jsonCopy(app)
	a.mu.Unlock()
	time.Sleep(crossDelay)
	return app, err
}

func (a *crossAPI) ApplyApplication(ctx context.Context, app map[string]any) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.fakeAPI.ApplyApplication(ctx, jsonCopy(app))
}

func (a *crossAPI) ListMachineDeployments(ctx context.Context, ns, selector string) ([]map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	mds, err := a.fakeAPI.ListMachineDeployments(ctx, ns, selector)
	out := make([]map[string]any, 0, len(mds))
	for _, md := range mds {
		out = append(out, jsonCopy(md))
	}
	return out, err
}

func (a *crossAPI) DeleteCR(ctx context.Context, group, version, plural, ns, name string) error {
	time.Sleep(crossDelay)
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, app := range a.apps {
		values, _ := dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)
		for _, g := range GroupPlacements(values) {
			nodes, _ := chartImageNodes(g.Image)
			for _, node := range nodes {
				if strings.HasSuffix(name, "-"+g.Name+"-"+node) {
					a.rendered++
				}
			}
		}
	}
	return a.fakeAPI.DeleteCR(ctx, group, version, plural, ns, name)
}

// memLock is ShedLock.HoldWork in one process: one holder per name, wait 0 does not wait.
func memLock() func(ctx context.Context, name string, lease, wait time.Duration) (context.Context, func(), bool, error) {
	var mu sync.Mutex
	slots := map[string]chan struct{}{}
	return func(ctx context.Context, name string, _, wait time.Duration) (context.Context, func(), bool, error) {
		mu.Lock()
		slot := slots[name]
		if slot == nil {
			slot = make(chan struct{}, 1)
			slots[name] = slot
		}
		mu.Unlock()
		release := func() { <-slot }
		select {
		case slot <- struct{}{}:
			return ctx, release, true, nil
		default:
		}
		if wait <= 0 {
			return nil, nil, false, nil
		}
		select {
		case slot <- struct{}{}:
			return ctx, release, true, nil
		case <-time.After(wait):
			return nil, nil, false, nil
		case <-ctx.Done():
			return nil, nil, false, ctx.Err()
		}
	}
}

const crossRounds = 50

func crossApp(image string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": "pc-c-1", "namespace": "argocd", "labels": map[string]any{
			LabelManagedBy: ManagedByValue, LabelService: "svc-1", LabelProject: "p1"}},
		"spec": map[string]any{"source": map[string]any{"helm": map[string]any{"valuesObject": map[string]any{
			"kubernetesVersion": "v1.31.0",
			"nodeGroups":        []any{map[string]any{"name": "workers", "machineImageId": image, "machineCount": 1}}}}}},
	}
}

// together starts both and waits for both.
func together(a, b func()) {
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, f := range []func(){a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			f()
		}()
	}
	close(start)
	wg.Wait()
}

// Two changes of one cluster that cross: an OIDC change (SET_OIDC takes no placement lock) and an upgrade. Each reads
// the Application and writes all of it back; without the cluster's lock the later write puts back what it read, and
// the other change is lost. The control runs the same rounds without the lock and must lose one, or the rounds do
// not cross and prove nothing.
func TestTwoChangesOfOneClusterKeepBoth(t *testing.T) {
	ctx := context.Background()
	run := func(lock func(context.Context, string, time.Duration, time.Duration) (context.Context, func(), bool, error)) (lost int) {
		for round := range crossRounds {
			api := &crossAPI{fakeAPI: newFakeAPI()}
			api.apps["argocd/pc-c-1"] = crossApp("pve1=9201")
			svc := NewWithAPI(api, testCfg(), "svc-1")
			svc.AppLock = lock
			var errs [2]error
			together(func() {
				errs[0] = svc.PatchClusterValues(ctx, "pc-c-1", func(values map[string]any) error {
					values["oidc"] = map[string]any{"issuerUrl": "https://idp.example"}
					return nil
				})
			}, func() {
				errs[1] = svc.PatchClusterValues(ctx, "pc-c-1", func(values map[string]any) error {
					values["kubernetesVersion"] = "v1.32.0"
					return nil
				})
			})
			for _, err := range errs {
				if err != nil {
					t.Fatalf("round %d: %v", round, err)
				}
			}
			values, _ := dig(api.apps["argocd/pc-c-1"], "spec", "source", "helm", "valuesObject").(map[string]any)
			if digStr(values, "oidc", "issuerUrl") == "" || values["kubernetesVersion"] != "v1.32.0" {
				lost++
			}
		}
		return lost
	}
	if lost := run(nil); lost == 0 {
		t.Fatalf("control: no change lost in %d rounds without the lock, the rounds do not cross", crossRounds)
	} else {
		t.Logf("control: %d of %d rounds lost a change without the lock", lost, crossRounds)
	}
	if lost := run(memLock()); lost != 0 {
		t.Errorf("%d of %d rounds lost a change with the cluster's lock", lost, crossRounds)
	}
}

// The later pass of the prune against an edit that puts the moved group back on its old node between the pass's read
// of the values and its delete: without the lock the pass deletes the object the values render again, and its workers
// are drained. With it the pass deletes before the edit (the values then do not render the object) or finds the
// edit running and leaves the cluster to the next pass. The control runs without the lock.
func TestTheLaterPassAndAnEditDoNotCross(t *testing.T) {
	ctx := context.Background()
	md := func(node string) map[string]any {
		return map[string]any{
			"metadata": map[string]any{"name": "pc-c-1-workers-" + node, "labels": map[string]any{labelClusterName: "pc-c-1", labelNodeGroup: "workers"}},
			"spec":     map[string]any{"replicas": 1.0}, "status": map[string]any{"readyReplicas": 1.0},
		}
	}
	run := func(lock func(context.Context, string, time.Duration, time.Duration) (context.Context, func(), bool, error)) (rendered int) {
		for round := range crossRounds {
			api := &crossAPI{fakeAPI: newFakeAPI()}
			// The group moved from pve1 to pve2, and its worker on pve2 is ready: the object on pve1 is due.
			api.apps["argocd/pc-c-1"] = crossApp("pve2=9202")
			api.mds = []map[string]any{md("pve1"), md("pve2")}
			svc := NewWithAPI(api, testCfg(), "svc-1")
			svc.AppLock = lock
			var err error
			together(func() {
				svc.pruneReplaced(ctx, "p1", "pc-c-1", crossApp("pve2=9202"), api.mds)
			}, func() {
				err = svc.PatchClusterValues(ctx, "pc-c-1", func(values map[string]any) error {
					values["nodeGroups"].([]any)[0].(map[string]any)["machineImageId"] = "pve1=9201,pve2=9202"
					return nil
				})
			})
			if err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
			rendered += api.rendered
		}
		return rendered
	}
	if n := run(nil); n == 0 {
		t.Fatalf("control: no rendered object deleted in %d rounds without the lock, the rounds do not cross", crossRounds)
	} else {
		t.Logf("control: %d of %d rounds deleted an object the values render, without the lock", n, crossRounds)
	}
	if n := run(memLock()); n != 0 {
		t.Errorf("%d deletes of an object the values rendered at that moment, with the cluster's lock", n)
	}
}

// A change that finds another change of the cluster running for the whole wait is refused with 409 and writes
// nothing; the later pass does not wait and deletes nothing.
func TestABusyClusterLock(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI()
	api.apps["argocd/pc-c-1"] = crossApp("pve2=9202")
	api.mds = []map[string]any{
		{"metadata": map[string]any{"name": "pc-c-1-workers-pve1", "labels": map[string]any{labelClusterName: "pc-c-1", labelNodeGroup: "workers"}}},
		{"metadata": map[string]any{"name": "pc-c-1-workers-pve2", "labels": map[string]any{labelClusterName: "pc-c-1", labelNodeGroup: "workers"}},
			"spec": map[string]any{"replicas": 1.0}, "status": map[string]any{"readyReplicas": 1.0}},
	}
	svc := NewWithAPI(api, testCfg(), "svc-1")
	var names []string
	var waits []time.Duration
	svc.AppLock = func(_ context.Context, name string, _, wait time.Duration) (context.Context, func(), bool, error) {
		names, waits = append(names, name), append(waits, wait)
		return nil, nil, false, nil
	}
	err := svc.PatchClusterValues(ctx, "pc-c-1", func(values map[string]any) error {
		values["kubernetesVersion"] = "v1.32.0"
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "Another change of this cluster is running") {
		t.Errorf("busy change: %v, want the 409", err)
	}
	if v := digStr(api.apps["argocd/pc-c-1"], "spec", "source", "helm", "valuesObject", "kubernetesVersion"); v != "v1.31.0" {
		t.Errorf("busy change wrote %s", v)
	}
	svc.pruneReplaced(ctx, "p1", "pc-c-1", api.apps["argocd/pc-c-1"], api.mds)
	if len(api.deleted) != 0 {
		t.Errorf("the later pass deleted %v under a busy lock", api.deleted)
	}
	if _, err := svc.PruneMachineDeployments(ctx, "p1", "pc-c-1"); err == nil {
		t.Error("the prune of an edit under a busy lock answered no error")
	}
	want := []time.Duration{appLockWait, 0, appLockWait}
	for i, n := range names {
		if n != "k8s-app-svc-1-pc-c-1" || waits[i] != want[i] {
			t.Errorf("lock %d: %s waited %v, want k8s-app-svc-1-pc-c-1 and %v", i, n, waits[i], want[i])
		}
	}
	if len(names) != len(want) {
		t.Errorf("took the lock %d times, want %d", len(names), len(want))
	}
}

// An action that writes before its change of the Application holds the cluster's lock from before its first write
// (HoldApp): its change under the returned context does not take the lock again, another change meanwhile is refused
// with 409, and a busy cluster refuses HoldApp itself.
func TestHoldApp(t *testing.T) {
	ctx := context.Background()
	api := newFakeAPI()
	api.apps["argocd/pc-c-1"] = crossApp("pve2=9202")
	svc := NewWithAPI(api, testCfg(), "svc-1")
	lock, taken := memLock(), 0
	svc.AppLock = func(ctx context.Context, name string, lease, _ time.Duration) (context.Context, func(), bool, error) {
		taken++
		return lock(ctx, name, lease, 0) // no wait: a second take of a held lock fails at once
	}
	version := func(v string) func(map[string]any) error {
		return func(values map[string]any) error {
			values["kubernetesVersion"] = v
			return nil
		}
	}
	held, release, err := svc.HoldApp(ctx, "pc-c-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.PatchClusterValues(held, "pc-c-1", version("v1.32.0")); err != nil {
		t.Fatalf("the change under the held lock: %v", err)
	}
	if err := svc.PatchClusterValues(ctx, "pc-c-1", version("v1.33.0")); err == nil || !strings.Contains(err.Error(), "Another change of this cluster is running") {
		t.Errorf("another change while the lock is held: %v, want the 409", err)
	}
	if _, _, err := svc.HoldApp(ctx, "pc-c-1"); err == nil || !strings.Contains(err.Error(), "Another change of this cluster is running") {
		t.Errorf("HoldApp on a busy cluster: %v, want the 409", err)
	}
	if v := digStr(api.apps["argocd/pc-c-1"], "spec", "source", "helm", "valuesObject", "kubernetesVersion"); v != "v1.32.0" {
		t.Errorf("kubernetesVersion = %s, want the held change's v1.32.0", v)
	}
	release()
	if err := svc.PatchClusterValues(held, "pc-c-2", version("v1.32.0")); err == nil || strings.Contains(err.Error(), "Another change") {
		t.Errorf("another cluster under the held context took no lock of its own: %v", err)
	}
	if taken != 4 {
		t.Errorf("took the lock %d times, want 4 (HoldApp, the busy change, the busy HoldApp, the other cluster)", taken)
	}
}
