package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestStartupBudgetAndReadyTTL(t *testing.T) {
	cfg := testConfig()
	cfg.Startup = StartupConfig{TotalSeconds: 600}
	cfg.Envd = true
	f := newFake()
	s := NewWithAPI(f, cfg, "svc")
	now := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	sp := Spec{ProjectID: "p1", Template: "python", TimeoutSeconds: 1, AutoPause: true}
	d, err := s.CreateSandbox(context.Background(), &sp)
	if err != nil {
		t.Fatal(err)
	}
	if d["status"] != StatusPending || d["runningSince"] != nil {
		t.Fatal("pending must never be billed", d)
	}
	cr := f.crs["sb-p1/"+sp.ID]
	if got := digStr(cr, "metadata", "annotations", AnnotationEndAt); got != now.Add(601*time.Second).Format(time.RFC3339) {
		t.Fatal("TTL can expire during pull", got)
	}
	now = now.Add(5 * time.Minute)
	if due, _ := s.DueForAutoPause(context.Background()); len(due) != 0 {
		t.Fatal("pending cannot autopause")
	}
	cr["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "lastTransitionTime": now.Format(time.RFC3339)}}}
	d, err = s.GetSandbox(context.Background(), "p1", sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d["shutdownTime"] != now.Add(time.Second).Format(time.RFC3339) || d["runningSince"] != now.Format(time.RFC3339) {
		t.Fatal("ready must start TTL and billing", d)
	}
	old := d["runningSince"]
	cr["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "lastTransitionTime": now.Add(time.Minute).Format(time.RFC3339)}}}
	d, err = s.GetSandbox(context.Background(), "p1", sp.ID)
	if err != nil || d["runningSince"] != old {
		t.Fatal("restart moved billing", err, d)
	}
}
func TestStartupProgressReasons(t *testing.T) {
	for _, tc := range []struct {
		reason, phase string
		terminal      bool
	}{{"ImagePullBackOff", "image-pull", false}, {"InvalidImageName", "image-pull", true}, {"CreateContainerConfigError", "runtime", true},
		// A container that exited and waits for its restart is not "pulling image" (#721).
		{"CrashLoopBackOff", "runtime", true}} {
		pod := map[string]any{"spec": map[string]any{"nodeName": "secret-node"}, "status": map[string]any{"containerStatuses": []any{map[string]any{"state": map[string]any{"waiting": map[string]any{"reason": tc.reason, "message": "secret-password"}}}}}}
		p := startupProgress(pod)
		if p.Phase != tc.phase || p.Terminal != tc.terminal || strings.Contains(p.Reason, "secret") {
			t.Fatal(p)
		}
	}
}

// A failed start's sandbox is deleted before the answer (#721), so no reason sends the caller to its logs.
func TestStartupReasonsDoNotPointAtLogs(t *testing.T) {
	onNode := func(state map[string]any) map[string]any {
		return map[string]any{"spec": map[string]any{"nodeName": "n1"}, "status": map[string]any{"containerStatuses": []any{map[string]any{"state": state}}}}
	}
	for _, pod := range []map[string]any{
		{"status": map[string]any{"phase": "Failed"}},
		onNode(map[string]any{"terminated": map[string]any{"exitCode": 1}}),
		onNode(map[string]any{"running": map[string]any{}}),
	} {
		if p := startupProgress(pod); p.Phase != "runtime" || strings.Contains(p.Reason, "logs") {
			t.Errorf("%v: %+v", pod["status"], p)
		}
	}
}

func TestWaitReadyCancellationAndTerminal(t *testing.T) {
	f := newFake()
	s := newTestService(f)
	sp := Spec{ProjectID: "p1", Template: "python"}
	_, err := s.CreateSandbox(context.Background(), &sp)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = s.WaitReady(ctx, "p1", sp.ID); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.core["pods/sb-p1/"+sp.ID] = map[string]any{"spec": map[string]any{"nodeName": "n1"}, "status": map[string]any{"phase": "Failed"}}
	if _, err = s.WaitReady(context.Background(), "p1", sp.ID); err == nil || !strings.Contains(err.Error(), "runtime") {
		t.Fatal(err)
	}
	cfg := Config{Startup: StartupConfig{TotalSeconds: 999999, PullSeconds: -1}}.WithDefaults()
	if cfg.Startup.TotalSeconds != MaxStartupSeconds || cfg.Startup.PullSeconds != 1 {
		t.Fatal(cfg.Startup)
	}
}

type startupUncertainAPI struct{ *fakeAPI }

func (f *startupUncertainAPI) ApplyCR(ctx context.Context, g, v, p string, obj map[string]any) error {
	if p == CRPlural {
		_ = f.fakeAPI.ApplyCR(ctx, g, v, p, obj)
		return context.Canceled
	}
	return f.fakeAPI.ApplyCR(ctx, g, v, p, obj)
}
func TestCreateUncertainApplyCleansMintedID(t *testing.T) {
	f := &startupUncertainAPI{newFake()}
	s := NewWithAPI(f, testConfig(), "svc")
	sp := Spec{ProjectID: "p1", Template: "python"}
	if _, err := s.CreateSandbox(context.Background(), &sp); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if f.crs["sb-p1/"+sp.ID] != nil {
		t.Fatal("uncertain create stranded pending sandbox")
	}
}

func TestSavedStartupArmsNewTTL(t *testing.T) {
	cfg := testConfig().WithDefaults()
	cr := BuildCR(cfg, "svc", Spec{ID: "sbx-00000001", ProjectID: "p1", Template: "python", CPU: 1, MemoryGiB: 2}, time.Unix(1, 0))
	cr["metadata"].(map[string]any)["annotations"].(map[string]any)[AnnotationRunningSince] = "old"
	clone, _ := CloneSaved(cr)
	ArmSavedStartup(clone, cfg, 15, time.Unix(100, 0))
	if digStr(clone, "metadata", "annotations", AnnotationRunningSince) != "" || digStr(clone, "metadata", "annotations", AnnotationStartupPending) != "true" {
		t.Fatal(clone)
	}
	if got := digStr(clone, "spec", "shutdownTime"); got != time.Unix(1015, 0).UTC().Format(time.RFC3339) {
		t.Fatal(got)
	}
}

// A sandbox started from a saved CR may land on a node with another runtime: what the old one answered about
// `sandbox-init -exec` does not travel with it.
func TestSavedStartupForgetsTheRuntimesAnswer(t *testing.T) {
	cfg := Config{Templates: map[string]Template{"python": {Image: "python:3.12", CPU: 1, MemoryGiB: 1}}}
	saved := BuildCR(cfg, "svc", Spec{ID: "sbx-00000001", ProjectID: "p1", Template: "python", CPU: 1, MemoryGiB: 1}, time.Unix(0, 0))
	saved["metadata"].(map[string]any)["annotations"].(map[string]any)[AnnotationExecKill] = "true"
	ArmSavedStartup(saved, cfg, 60, time.Unix(100, 0))
	if got := digStr(saved, "metadata", "annotations", AnnotationExecKill); got != "" {
		t.Fatalf("the saved answer %q survived the start", got)
	}
}

// A create that waits for a machine the autoscaler adds says so while no node has it, and like any other after that.
// A resume or a fork, which no check of the room marks, says that a machine may be on its way.
func TestStartupWaitsForAMachine(t *testing.T) {
	cfg, f := testConfig(), newFake()
	s := NewWithAPI(f, cfg, "svc")
	sp := Spec{ProjectID: "p1", Template: "python", TimeoutSeconds: 60, AwaitsMachine: true}
	if _, err := s.CreateSandbox(context.Background(), &sp); err != nil {
		t.Fatal(err)
	}
	cr := f.crs["sb-p1/"+sp.ID]
	annotations := func() map[string]any {
		return dig(cr, "spec", "podTemplate", "metadata", "annotations").(map[string]any)
	}
	pod := map[string]any{"metadata": map[string]any{"annotations": annotations()}, "spec": map[string]any{}}
	err := &StartupError{Progress: startupProgress(pod)}
	if want := "sandbox startup scheduling: no sandbox machine has room yet; one more was asked for and can take up to 45 minutes to open. Try again later"; err.Error() != want {
		t.Errorf("%q, want %q", err, want)
	}
	pod["spec"].(map[string]any)["nodeName"] = "n1"
	if p := startupProgress(pod); p.Phase != "image-pull" || strings.Contains(p.Reason, "45 minutes") {
		t.Errorf("on a node: %+v", p)
	}
	ArmSavedStartup(cr, cfg, 60, time.Now())
	delete(pod["spec"].(map[string]any), "nodeName")
	if p := startupProgress(pod); annotations()[annotationAwaitsMachine] != nil || !strings.HasPrefix(p.Reason, "waiting for a schedulable node") || !strings.Contains(p.Reason, "try again in up to 45 minutes") {
		t.Errorf("a saved sandbox that starts again: %v, %+v", annotations(), p)
	}
}
