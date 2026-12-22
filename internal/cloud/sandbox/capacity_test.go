package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func gpuPod(node, model string, gpus int, phase string) map[string]any {
	return map[string]any{
		"spec": map[string]any{"nodeName": node, "nodeSelector": map[string]any{LabelGPU: model},
			"containers": []any{map[string]any{"resources": map[string]any{"limits": map[string]any{ResourceGPU: gpus}}}}},
		"status": map[string]any{"phase": phase},
	}
}

func TestPoolGPUCapacity(t *testing.T) {
	cordoned := gpuNode("c1", "nvidia-a6000", 8, true)
	cordoned["spec"].(map[string]any)["unschedulable"] = true
	foreignTaint := gpuNode("t1", "nvidia-a6000", 8, true)
	foreignTaint["spec"].(map[string]any)["taints"] = []any{map[string]any{"key": "dedicated", "effect": "NoSchedule"}}
	nodes := []map[string]any{
		gpuNode("big", "nvidia-a100", 4, true),
		gpuNode("small", "nvidia-a100", 2, true),
		gpuNode("one", "nvidia-3090", 1, true),
		gpuNode("down", "nvidia-l4", 4, false),
		cordoned, foreignTaint,
		{"metadata": map[string]any{"name": "cpu", "labels": map[string]any{}}, "status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}},
	}
	initPod := gpuPod("big", "nvidia-a100", 0, "Running")
	initPod["spec"].(map[string]any)["initContainers"] = []any{map[string]any{"resources": map[string]any{"requests": map[string]any{ResourceGPU: "1"}}}}
	pods := []map[string]any{
		gpuPod("big", "nvidia-a100", 1, "Running"),
		initPod,
		gpuPod("one", "nvidia-3090", 1, "Succeeded"), // finished: frees its GPU
		gpuPod("", "nvidia-3090", 0, "Pending"),      // no GPU
	}
	got := map[string]GPUPool{}
	for _, p := range poolGPUCapacity([]string{"nvidia-a100", "nvidia-3090", "nvidia-l4", "nvidia-a6000", "nvidia-h100"}, nodes, pods) {
		got[p.Model] = p
	}
	if p := got["nvidia-a100"]; p.Total != 6 || p.Free != 4 || p.MaxPerSandbox != 2 {
		t.Errorf("a100 = %+v, want total 6, free 4, max per sandbox 2 (2 free on each node)", p)
	}
	if p := got["nvidia-3090"]; p.MaxPerSandbox != 1 || p.Free != 1 {
		t.Errorf("3090 = %+v", p)
	}
	for _, m := range []string{"nvidia-l4", "nvidia-a6000", "nvidia-h100"} {
		if p := got[m]; p.MaxPerSandbox != 0 || p.Total != 0 {
			t.Errorf("%s must offer nothing (not ready / cordoned / untolerated taint / no node): %+v", m, p)
		}
	}
	// Terminating and unschedulable pods hold nothing.
	terminating := gpuPod("one", "nvidia-3090", 1, "Running")
	terminating["metadata"] = map[string]any{"deletionTimestamp": "2026-11-06T10:00:00Z"}
	stuck := gpuPod("", "nvidia-3090", 1, "Pending")
	stuck["status"].(map[string]any)["conditions"] = []any{map[string]any{"type": "PodScheduled", "status": "False", "reason": "Unschedulable"}}
	for _, p := range poolGPUCapacity([]string{"nvidia-3090"}, nodes, append(append([]map[string]any{}, pods...), terminating, stuck)) {
		if p.MaxPerSandbox != 1 {
			t.Errorf("terminating/unschedulable pods must not hold the 3090: %+v", p)
		}
	}
	// A pending GPU pod waiting for the 3090 takes the only free one.
	pods = append(pods, gpuPod("", "nvidia-3090", 1, "Pending"))
	for _, p := range poolGPUCapacity([]string{"nvidia-3090"}, nodes, pods) {
		if p.MaxPerSandbox != 0 {
			t.Errorf("3090 with a pending claim = %+v", p)
		}
	}
}

func TestGPUCapacityClampsAndChecks(t *testing.T) {
	f := newFake()
	f.nodes = []map[string]any{gpuNode("big", "nvidia-3090", 4, true)}
	s := newTestService(f) // MaxGPUs and MaxConcurrentGPUs default to 1
	pools, limit, err := s.GPUCapacity(context.Background(), "p1")
	if err != nil || limit || len(pools) == 0 || pools[0].MaxPerSandbox != 1 || pools[0].Free != 4 {
		t.Fatalf("clamped to MaxGPUs=1: %+v limit=%v err=%v", pools, limit, err)
	}
	if err := s.checkGPUCapacity(context.Background(), &GPURequest{Model: "nvidia-3090", Count: 5}); !errors.Is(err, ErrNoGPUCapacity) {
		t.Errorf("5 GPUs on a 4-GPU node: %v", err)
	}
	if err := s.checkGPUCapacity(context.Background(), &GPURequest{Model: "nvidia-3090", Count: 4}); err != nil {
		t.Errorf("4 GPUs fit: %v", err)
	}
	f.nodes = append(f.nodes, gpuNode("old", "nvidia-k80", 1, true)) // not offered any more
	if err := s.checkGPUCapacity(context.Background(), &GPURequest{Model: "nvidia-k80", Count: 1}); err != nil {
		t.Errorf("a resumed sandbox on a model no longer offered: %v", err)
	}
	f.extraPods = []map[string]any{gpuPod("big", "nvidia-3090", 4, "Running")}
	gpuPoolCache.Delete(s.serviceID)
	if err := s.checkGPUCapacity(context.Background(), &GPURequest{Model: "nvidia-3090", Count: 1}); !errors.Is(err, ErrNoGPUCapacity) {
		t.Errorf("all GPUs busy: %v", err)
	}
}

func cpuPod(node string, cpu, mem string, phase string) map[string]any {
	p := map[string]any{
		"spec": map[string]any{"nodeName": node, "containers": []any{map[string]any{
			"resources": map[string]any{"requests": map[string]any{"cpu": cpu, "memory": mem}}}}},
		"status": map[string]any{"phase": phase},
	}
	return p
}

func testNode(name string, cpu, mem string, ready bool) map[string]any {
	n := cpuNode(name, 0, 0, ready)
	alloc := n["status"].(map[string]any)["allocatable"].(map[string]any)
	alloc["cpu"], alloc["memory"] = cpu, mem
	return n
}

func TestParseCPUAndMemoryQuantities(t *testing.T) {
	for in, want := range map[any]int64{
		"4": 4000, "500m": 500, "0.5": 500, "1500m": 1500, 2.0: 2000, 3: 3000, int64(1): 1000, "": -1,
	} {
		got, ok := parseCPUMilli(in)
		if want < 0 && ok || want >= 0 && (!ok || got != want) {
			t.Errorf("parseCPUMilli(%v) = %d, %v; want %d", in, got, ok, want)
		}
	}
	if _, ok := parseCPUMilli("4x"); ok {
		t.Error("an unknown CPU suffix must be refused")
	}
	for in, want := range map[any]int64{
		"16Gi": 16 << 30, "8192Mi": 8 << 30, "1Ki": 1 << 10, "1G": 1e9, "1024M": 1.024e9, "123": 123,
		float64(1 << 30): int64(1 << 30), "": -1,
	} {
		got, ok := parseMemBytes(in)
		if want < 0 && ok || want >= 0 && (!ok || got != want) {
			t.Errorf("parseMemBytes(%v) = %d, %v; want %d", in, got, ok, want)
		}
	}
	if _, ok := parseMemBytes("4Xi"); ok {
		t.Error("an unknown memory suffix must be refused")
	}
}

func TestCPUFit(t *testing.T) {
	spec := func(cpu, mem int) *Spec { return &Spec{CPU: cpu, MemoryGiB: mem} }
	shared := testNode("sbx", "4", "8Gi", true)
	shared["metadata"].(map[string]any)["labels"] = map[string]any{LabelNodeGroup: NodeGroupSandbox}
	shared["spec"] = map[string]any{"taints": []any{
		map[string]any{"key": TaintSandbox, "effect": "NoSchedule"},
		map[string]any{"key": "soft", "effect": "PreferNoSchedule"},
	}}
	otherGroup := testNode("plat", "64", "128Gi", true)
	otherGroup["metadata"].(map[string]any)["labels"] = map[string]any{LabelNodeGroup: "system"}
	otherGroup["spec"] = map[string]any{"taints": []any{map[string]any{"key": TaintSandbox, "effect": "NoSchedule"}}}
	cordoned := testNode("cord", "64", "128Gi", true)
	cordoned["spec"] = map[string]any{"unschedulable": true}
	notReady := testNode("down", "64", "128Gi", false)
	unsecured := testNode("unsec", "64", "128Gi", true)
	unsecured["metadata"].(map[string]any)["labels"] = map[string]any{LabelNodeGroup: NodeGroupSandbox}
	unsecured["spec"] = map[string]any{"taints": []any{map[string]any{"key": "proxcloud.io/unsecured", "effect": "NoSchedule"}}}

	// Shared: only the sandbox group counts; the ready sandbox node has 4 CPU, 8 GiB.
	nodes := []map[string]any{shared, otherGroup, cordoned, notReady, unsecured}
	if err := cpuFitErr(spec(4, 8), nodes, nil, true); err != nil {
		t.Errorf("exact fit on the sandbox node: %v", err)
	}
	err := cpuFitErr(spec(5, 8), nodes, nil, true)
	if !errors.Is(err, ErrNoCapacity) || !strings.Contains(err.Error(), "5 CPU and 8 GiB requested") || !strings.Contains(err.Error(), "4 CPU and 8 GiB") {
		t.Errorf("cpu shortfall: %v", err)
	}
	err = cpuFitErr(spec(4, 9), nodes, nil, true)
	if !errors.Is(err, ErrNoCapacity) || !strings.Contains(err.Error(), "9 GiB") || !strings.Contains(err.Error(), "4 CPU and 8 GiB") {
		t.Errorf("memory shortfall: %v", err)
	}
	if err := cpuFitErr(spec(2, 4), []map[string]any{otherGroup, cordoned, notReady, unsecured}, nil, true); !errors.Is(err, ErrNoCapacity) || !strings.Contains(err.Error(), "no sandbox nodes are available") {
		t.Errorf("no placeable node in shared mode: %v", err)
	}
	// Separate mode: no group selector; an untolerated taint still keeps a node out (a separate cluster's
	// sandbox nodes lose their unsecured taint once fenced), while an untainted node counts.
	sep := testNode("sep", "8", "16Gi", true)
	if err := cpuFitErr(spec(8, 16), []map[string]any{sep}, nil, false); err != nil {
		t.Errorf("separate mode takes the sandbox node: %v", err)
	}
	if err := cpuFitErr(spec(1, 1), []map[string]any{otherGroup}, nil, false); !errors.Is(err, ErrNoCapacity) {
		t.Errorf("an untolerated taint keeps the node out in separate mode: %v", err)
	}

	// Pods already on the node hold their requests; finished, terminating and unschedulable ones hold nothing.
	busy := []map[string]any{cpuPod("sbx", "2500m", "6Gi", "Running")}
	err = cpuFitErr(spec(2, 4), []map[string]any{shared}, busy, true)
	if !errors.Is(err, ErrNoCapacity) || !strings.Contains(err.Error(), "1.5 CPU and 2 GiB") {
		t.Errorf("busy node: want 1.5 CPU and 2 GiB free, got %v", err)
	}
	if err := cpuFitErr(spec(1, 2), []map[string]any{shared}, busy, true); err != nil {
		t.Errorf("remaining 1.5 CPU / 2 GiB fit a 1 CPU / 2 GiB sandbox: %v", err)
	}
	done := cpuPod("sbx", "4", "8Gi", "Succeeded")
	failed := cpuPod("sbx", "4", "8Gi", "Failed")
	term := cpuPod("sbx", "4", "8Gi", "Running")
	term["metadata"] = map[string]any{"deletionTimestamp": "2026-12-22T00:00:00Z"}
	stuck := cpuPod("sbx", "4", "8Gi", "Pending")
	stuck["status"].(map[string]any)["conditions"] = []any{map[string]any{"type": "PodScheduled", "status": "False", "reason": "Unschedulable"}}
	if err := cpuFitErr(spec(4, 8), []map[string]any{shared}, []map[string]any{done, failed, term, stuck}, true); err != nil {
		t.Errorf("finished/terminating/unschedulable pods must hold nothing: %v", err)
	}
	// A pod without requests, and a pod on another node, hold nothing here.
	bestEffort := map[string]any{"spec": map[string]any{"nodeName": "sbx", "containers": []any{map[string]any{}}}, "status": map[string]any{"phase": "Running"}}
	onOther := cpuPod("plat", "64", "128Gi", "Running")
	if err := cpuFitErr(spec(4, 8), []map[string]any{shared}, []map[string]any{bestEffort, onOther}, true); err != nil {
		t.Errorf("best-effort and other-node pods: %v", err)
	}
	// A container that sets only limits requests them; init containers take their largest.
	limitsOnly := map[string]any{"spec": map[string]any{"nodeName": "sbx", "containers": []any{map[string]any{
		"resources": map[string]any{"limits": map[string]any{"cpu": "3", "memory": "6Gi"}}}}}, "status": map[string]any{"phase": "Pending"}}
	initMax := cpuPod("sbx", "1", "1Gi", "Running")
	initMax["spec"].(map[string]any)["initContainers"] = []any{map[string]any{"resources": map[string]any{"requests": map[string]any{"cpu": "2", "memory": "5Gi"}}}}
	if err := cpuFitErr(spec(1, 2), []map[string]any{shared}, []map[string]any{limitsOnly}, true); err != nil {
		t.Errorf("limits-only container (3 CPU / 6 GiB) leaves 1 CPU / 2 GiB: %v", err)
	}
	if err := cpuFitErr(spec(1, 2), []map[string]any{shared}, []map[string]any{initMax}, true); err != nil {
		t.Errorf("init max 2 CPU / 5 GiB leaves 2 CPU / 3 GiB: %v", err)
	}
	if err := cpuFitErr(spec(2, 4), []map[string]any{shared}, []map[string]any{limitsOnly}, true); !errors.Is(err, ErrNoCapacity) {
		t.Errorf("limits-only container holds 3 CPU: %v", err)
	}
	// Init containers hold their largest requests when bigger than the containers' sum.
	initHeavy := cpuPod("sbx", "500m", "1Gi", "Running")
	initHeavy["spec"].(map[string]any)["initContainers"] = []any{map[string]any{"resources": map[string]any{"requests": map[string]any{"cpu": "4", "memory": "8Gi"}}}}
	if err := cpuFitErr(spec(1, 1), []map[string]any{shared}, []map[string]any{initHeavy}, true); !errors.Is(err, ErrNoCapacity) {
		t.Errorf("an init container asking the whole node: %v", err)
	}

	// Allocatable not reported: the check cannot judge and lets the create go on.
	unknown := map[string]any{"metadata": map[string]any{"name": "bare"}, "status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}}
	if err := cpuFitErr(spec(64, 128), []map[string]any{unknown}, nil, false); err != nil {
		t.Errorf("node without allocatable must not refuse: %v", err)
	}

	// Two nodes with divergent free resources: the reported pair is one node's actual free
	// CPU and memory, never a pooled per-dimension maximum no node offers (8 CPU and 32 GiB).
	nodeA, nodeB := testNode("a", "8", "1Gi", true), testNode("b", "1", "32Gi", true)
	err = cpuFitErr(spec(8, 32), []map[string]any{nodeA, nodeB}, nil, false)
	if !errors.Is(err, ErrNoCapacity) || strings.Contains(err.Error(), "is 8 CPU and 32 GiB") ||
		!strings.Contains(err.Error(), "is 8 CPU and 1 GiB") {
		t.Errorf("two nodes: want one node's free pair, got %v", err)
	}
	// A GPU sandbox must fit a node of its model.
	gpuSpec := &Spec{CPU: 4, MemoryGiB: 8, GPU: &GPURequest{Model: "nvidia-3090", Count: 1}}
	otherModel := testNode("other", "64", "128Gi", true)
	otherModel["metadata"].(map[string]any)["labels"] = map[string]any{LabelGPU: "nvidia-a100"}
	otherModel["spec"] = map[string]any{"taints": []any{map[string]any{"key": ResourceGPU, "effect": "NoSchedule"}}}
	if err := cpuFitErr(gpuSpec, []map[string]any{otherModel}, nil, false); !errors.Is(err, ErrNoCapacity) {
		t.Errorf("a model without a node refuses: %v", err)
	}
	fitsGPU := gpuNode("g", "nvidia-3090", 1, true) // 8 CPU / 32 GiB allocatable
	if err := cpuFitErr(gpuSpec, []map[string]any{fitsGPU}, nil, false); err != nil {
		t.Errorf("GPU node of the model with room: %v", err)
	}
	// The toleration is for the NoSchedule effect alone (spec.go: Exists, NoSchedule): a
	// NoExecute taint of the same key keeps the node out, and a CPU sandbox tolerates neither
	// taint: no toleration in separate mode, only TaintSandbox in shared mode.
	noExecute := gpuNode("g-ne", "nvidia-3090", 1, true)
	noExecute["spec"] = map[string]any{"taints": []any{map[string]any{"key": ResourceGPU, "effect": "NoExecute"}}}
	if err := cpuFitErr(gpuSpec, []map[string]any{noExecute}, nil, false); !errors.Is(err, ErrNoCapacity) {
		t.Errorf("a NoExecute taint of the GPU key is not tolerated by a NoSchedule toleration: %v", err)
	}
	// Separate mode: a CPU spec has no tolerations, so the GPU-tainted node is not eligible.
	if err := cpuFitErr(spec(4, 8), []map[string]any{fitsGPU}, nil, false); !errors.Is(err, ErrNoCapacity) || !strings.Contains(err.Error(), "no sandbox nodes are available") {
		t.Errorf("a CPU spec must not use a node tainted %s in separate mode: %v", ResourceGPU, err)
	}
	// Shared mode: a CPU spec tolerates TaintSandbox alone; on a GPU-tainted node of the
	// sandbox group it still cannot land.
	gpuShared := gpuNode("g-shared", "nvidia-3090", 1, true)
	gpuShared["metadata"].(map[string]any)["labels"].(map[string]any)[LabelNodeGroup] = NodeGroupSandbox
	if err := cpuFitErr(spec(4, 8), []map[string]any{gpuShared}, nil, true); !errors.Is(err, ErrNoCapacity) || !strings.Contains(err.Error(), "no sandbox nodes are available") {
		t.Errorf("a CPU spec must not use a GPU-tainted node in shared mode: %v", err)
	}
	// The same node fits the GPU spec and a CPU spec once the TaintSandbox it actually tolerates
	// is added in shared mode: the node is judged as the pod is built.
	gpuSharedTaint := gpuNode("g-shared-t", "nvidia-3090", 1, true)
	gpuSharedTaint["metadata"].(map[string]any)["labels"].(map[string]any)[LabelNodeGroup] = NodeGroupSandbox
	gpuSharedTaint["spec"] = map[string]any{"taints": []any{
		map[string]any{"key": ResourceGPU, "effect": "NoSchedule"},
		map[string]any{"key": TaintSandbox, "effect": "NoSchedule"},
	}}
	if err := cpuFitErr(gpuSpec, []map[string]any{gpuSharedTaint}, nil, true); err != nil {
		t.Errorf("a GPU spec on a shared GPU+TaintSandbox node with room: %v", err)
	}
	// A GPU spec asking for more than the node's allocatable CPU is refused with a shortfall.
	if err := cpuFitErr(&Spec{CPU: 16, MemoryGiB: 8, GPU: &GPURequest{Model: "nvidia-3090", Count: 1}}, []map[string]any{fitsGPU}, nil, false); !errors.Is(err, ErrNoCapacity) {
		t.Errorf("a GPU spec too big for the node refuses: %v", err)
	}
}

func TestCheckCapacityRefusesWhatDoesNotFit(t *testing.T) {
	f := newFake()
	f.nodes = []map[string]any{cpuNode("n1", 2, 4, true)}
	s := newTestService(f)
	ctx := context.Background()
	// python: 1 CPU / 2 GiB; pytorch: 4 CPU / 16 GiB. A zero-size spec takes its template's size.
	big := Spec{ProjectID: "p1", Template: "pytorch"}
	if err := s.CheckCapacity(ctx, &big); !errors.Is(err, ErrNoCapacity) || !strings.Contains(err.Error(), "4 CPU and 16 GiB requested") {
		t.Fatalf("too big: %v", err)
	}
	if big.CPU != 0 || big.MemoryGiB != 0 {
		t.Fatalf("the check must judge a copy, not default the caller's spec: %+v", big)
	}
	// A fit passes and the create writes the CR; then what is held fills the node and the next is refused.
	one := Spec{ProjectID: "p1", Template: "python"}
	if err := s.CheckCapacity(ctx, &one); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSandbox(ctx, &one); err != nil {
		t.Fatal(err)
	}
	if len(f.crs) != 2 { // the sandbox and its egress policy
		t.Fatalf("a fit must create: %v", f.crs)
	}
	f.extraPods = []map[string]any{cpuPod("n1", "2", "4Gi", "Running")}
	two := Spec{ProjectID: "p1", Template: "python"}
	if err := s.CheckCapacity(ctx, &two); !errors.Is(err, ErrNoCapacity) {
		t.Errorf("a full node refuses: %v", err)
	}
}

// A cluster read error falls through to the old Pending path: the create is not refused for it.
func TestCreateCapacityReadErrorFallsThrough(t *testing.T) {
	f := newFake()
	s := NewWithAPI(listFails{fakeAPI: f}, testConfig(), "svc-sbx")
	s.now = newTestService(newFake()).now
	sp := Spec{ProjectID: "p1", Template: "python"}
	if err := s.CheckCapacity(context.Background(), &sp); err != nil {
		t.Fatalf("read error must let the create go on: %v", err)
	}
}

type listFails struct{ *fakeAPI }

func (listFails) ListNodes(context.Context) ([]map[string]any, error) {
	return nil, errors.New("cluster unreachable")
}
