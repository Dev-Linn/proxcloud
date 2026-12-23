package sandbox

// capacity.go — what the sandbox cluster can give a sandbox right now. A pod cannot span nodes:
//   - GPUs: the most one sandbox can get is the largest number of free GPUs on a single node that
//     is Ready, schedulable and labelled for the model (poolGPUCapacity). Only nodes that exist
//     count: a model with no such node offers 0 (the console greys it out; creates are refused
//     with 409).
//   - CPU and memory: a create is refused with 409 when no eligible sandbox node has the
//     requested requests free. The check is advisory (concurrent creates may all pass; the
//     scheduler stays the authority) and falls back to the old Pending path when the cluster
//     cannot be read. Where the sandbox machines autoscale, a create that a machine more would
//     take is let through (growable): only a pod that waits makes the autoscaler add one.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ErrNoGPUCapacity: the pool cannot fit the requested GPUs on one node right now.
var ErrNoGPUCapacity = errors.New("not enough free GPUs")

// ErrNoCapacity: no eligible sandbox node has the requested CPU and memory free right now.
var ErrNoCapacity = errors.New("not enough free capacity")

// GPUPool is one model's capacity. MaxPerSandbox is what a single sandbox can get now.
type GPUPool struct {
	Model         string `json:"model"`
	MaxPerSandbox int    `json:"maxPerSandbox"`
	Free          int    `json:"free"`
	Total         int    `json:"total"`
}

// gpuTolerated is the taint a sandbox GPU pod tolerates (spec.go: nvidia.com/gpu:NoSchedule).
var gpuTolerated = map[string]string{ResourceGPU: "NoSchedule"}

// taintsTolerated reports whether a pod with tolerated (taint key → tolerated effect, the shape
// every sandbox toleration has: Exists, NoSchedule) may land on n: every taint that blocks
// scheduling (NoSchedule or NoExecute; PreferNoSchedule never does) must match its key and effect.
func taintsTolerated(n map[string]any, tolerated map[string]string) bool {
	taints, _ := dig(n, "spec", "taints").([]any)
	for _, t := range taints {
		m, _ := t.(map[string]any)
		effect := str(m["effect"])
		if effect == "PreferNoSchedule" {
			continue
		}
		if effect == "" || tolerated[str(m["key"])] != effect {
			return false
		}
	}
	return true
}

func nodeEligible(n map[string]any) bool {
	if dig(n, "spec", "unschedulable") == true || !conditionTrue(n, "Ready") {
		return false
	}
	return taintsTolerated(n, gpuTolerated)
}

// podGPUs is the GPUs a pod holds: its containers' requests, or its largest init container's
// if that is more (init containers run one at a time).
func podGPUs(p map[string]any) int {
	req := func(c map[string]any) int {
		if n := intOf(dig(c, "resources", "requests", ResourceGPU)); n > 0 {
			return n
		}
		return intOf(dig(c, "resources", "limits", ResourceGPU))
	}
	sum, initMax := 0, 0
	cs, _ := dig(p, "spec", "containers").([]any)
	for _, c := range cs {
		m, _ := c.(map[string]any)
		sum += req(m)
	}
	ics, _ := dig(p, "spec", "initContainers").([]any)
	for _, c := range ics {
		m, _ := c.(map[string]any)
		initMax = max(initMax, req(m))
	}
	return max(sum, initMax)
}

// unschedulable: the scheduler has given up on placing the pod (e.g. it asks for more CPU than a
// GPU node has). Such a pod holds no GPU and must not block the model for everyone else.
func unschedulable(p map[string]any) bool {
	conds, _ := dig(p, "status", "conditions").([]any)
	for _, c := range conds {
		m, _ := c.(map[string]any)
		if str(m["type"]) == "PodScheduled" && str(m["status"]) == "False" && str(m["reason"]) == "Unschedulable" {
			return true
		}
	}
	return false
}

// poolGPUCapacity computes per-model capacity from the cluster's nodes and pods.
func poolGPUCapacity(models []string, nodes, pods []map[string]any) []GPUPool {
	type nodeCap struct {
		model     string
		free, all int
	}
	byNode := map[string]*nodeCap{}
	for _, n := range nodes {
		model := digStr(n, "metadata", "labels", LabelGPU)
		all := intOf(dig(n, "status", "allocatable", ResourceGPU))
		if model == "" || all <= 0 || !nodeEligible(n) {
			continue
		}
		byNode[digStr(n, "metadata", "name")] = &nodeCap{model: model, free: all, all: all}
	}
	unplaced := map[string]int{}
	for _, p := range pods {
		switch digStr(p, "status", "phase") {
		case "Succeeded", "Failed":
			continue
		}
		if dig(p, "metadata", "deletionTimestamp") != nil {
			continue // going away (a pause or delete): its GPU is about to be free
		}
		g := podGPUs(p)
		if g == 0 {
			continue
		}
		if nc := byNode[digStr(p, "spec", "nodeName")]; nc != nil {
			nc.free -= g
		} else if digStr(p, "spec", "nodeName") == "" && !unschedulable(p) {
			// ponytail: a pending GPU pod is charged to its model's total, not a node; exact while
			// nodes hold 1 GPU, needs bin-packing once nodes have more.
			unplaced[digStr(p, "spec", "nodeSelector", LabelGPU)] += g
		}
	}
	out := make([]GPUPool, 0, len(models))
	for _, m := range models {
		pool := GPUPool{Model: m}
		for _, nc := range byNode {
			if nc.model != m {
				continue
			}
			free := max(nc.free, 0)
			pool.Total += nc.all
			pool.Free += free
			pool.MaxPerSandbox = max(pool.MaxPerSandbox, free)
		}
		pool.Free = max(pool.Free-unplaced[m], 0)
		pool.MaxPerSandbox = min(pool.MaxPerSandbox, pool.Free)
		out = append(out, pool)
	}
	return out
}

// PoolGPUCapacity reads the cluster (uncached) for the configured models.
func (s *Service) PoolGPUCapacity(ctx context.Context) ([]GPUPool, error) {
	return s.poolFor(ctx, s.cfg.GPUModels)
}

func (s *Service) poolFor(ctx context.Context, models []string) ([]GPUPool, error) {
	nodes, pods, err := s.nodesAndPods(ctx)
	if err != nil {
		return nil, err
	}
	return poolGPUCapacity(models, nodes, pods), nil
}

func (s *Service) nodesAndPods(ctx context.Context) (nodes, pods []map[string]any, err error) {
	if nodes, err = s.api.ListNodes(ctx); err != nil {
		return nil, nil, err
	}
	if pods, err = s.listPodsAll(ctx, ""); err != nil {
		return nil, nil, err
	}
	return nodes, pods, nil
}

const gpuCapacityTTL = 5 * time.Second

type cachedPools struct {
	at    time.Time
	pools []GPUPool
}

var gpuPoolCache sync.Map // serviceID → cachedPools

// GPUCapacity is what a sandbox of this project can get per model now: the pool's per-sandbox
// maximum, clamped by the provider's per-sandbox limit and the project's remaining GPU quota.
// The pool read is cached for a few seconds (the console polls while its dialog is open).
func (s *Service) GPUCapacity(ctx context.Context, projectID string) (pools []GPUPool, projectLimitReached bool, err error) {
	var all []GPUPool
	if c, ok := gpuPoolCache.Load(s.serviceID); ok && time.Since(c.(cachedPools).at) < gpuCapacityTTL {
		all = c.(cachedPools).pools
	} else {
		if all, err = s.PoolGPUCapacity(ctx); err != nil {
			return nil, false, err
		}
		gpuPoolCache.Store(s.serviceID, cachedPools{at: time.Now(), pools: all})
	}
	live, err := s.live(ctx, projectID)
	if err != nil {
		return nil, false, err
	}
	held := 0
	for _, it := range live {
		held += gpuCount(it)
	}
	l := s.cfg.WithDefaults().Limits
	left := max(l.MaxConcurrentGPUs-held, 0)
	out := make([]GPUPool, len(all))
	for i, p := range all {
		p.MaxPerSandbox = min(p.MaxPerSandbox, l.MaxGPUs, left)
		out[i] = p
	}
	return out, left == 0, nil
}

// checkGPUCapacity refuses a request the pool cannot place now (uncached). Concurrent requests
// (several forks at once, two users at the same moment) may all pass; the extra pods then wait
// Pending as before. A cluster read error
// lets the create go on: the pod then waits as Pending, as before this check existed.
func (s *Service) checkGPUCapacity(ctx context.Context, g *GPURequest) error {
	if g == nil || g.Count == 0 {
		return nil
	}
	// The requested model, configured or not: a paused sandbox may use a model since dropped
	// from the offer.
	pools, err := s.poolFor(ctx, []string{g.Model})
	if err != nil {
		return nil
	}
	return gpuFitErr(g, pools)
}

// CheckCapacity is the advisory pre-create capacity read: the GPU pool fit (when the sandbox
// asks for GPUs) and the CPU/memory fit (always), from the same nodes and pods listing. The
// create path calls it before a runtime pin is committed, so a 409 leaves nothing behind. Both
// checks are advisory: concurrent creates (several forks at once, two users at the same moment)
// may all pass and their pods then wait Pending; the scheduler stays the authority. A cluster
// read error lets the create go on: the pod then waits as Pending. The spec is validated on a
// copy, so its template defaults (size, GPU count) are what is judged.
//
// maxMachines is how many sandbox machines the autoscaler may keep (externalservice.PVESandbox.MaxMachines), 0 when
// they do not autoscale. A create it lets through only for that (growable) has spec.AwaitsMachine set.
func (s *Service) CheckCapacity(ctx context.Context, caller *Spec, maxMachines int) error {
	caller.AwaitsMachine = false
	frozen := CloneCreateSpec(*caller)
	if err := frozen.Validate(s.cfg); err != nil {
		return err
	}
	spec := &frozen
	// The requested model, configured or not: a paused sandbox may use a model since dropped
	// from the offer.
	nodes, pods, err := s.nodesAndPods(ctx)
	if err != nil {
		return nil
	}
	if spec.GPUs() > 0 {
		if err := gpuFitErr(spec.GPU, poolGPUCapacity([]string{spec.GPU.Model}, nodes, pods)); err != nil {
			return err
		}
	}
	err = cpuFitErr(spec, nodes, pods, s.cfg.Shared)
	if errors.Is(err, ErrNoCapacity) && growable(spec, nodes, pods, s.cfg.Shared, maxMachines) {
		caller.AwaitsMachine = true
		return nil
	}
	return err
}

// daemonsReserveMilli is the CPU the pods of a node's own DaemonSets take off a sandbox machine where they cannot be
// read: about one core (docs/managed-services.md, "How many sandboxes a machine holds").
const daemonsReserveMilli = 1000

// growable reports whether a create that fits no machine now would fit one the autoscaler adds: the sandbox machines
// are fewer than maxMachines, counted in any state (one that is starting, fenced off or leaving is one of them), and
// an empty one of the largest size among them holds the request. Never for a GPU: those machines do not autoscale.
//
// Empty is not the node's allocatable: the pods of its DaemonSets run on every machine, and the autoscaler adds none for
// a pod that has no room beside them. They are read off the machine that has the most of them, since one that starts has
// not got all yet. A shared cluster's identity does not see them: then daemonsReserveMilli stands in, taken off the
// whole cores of the machine. ponytail: their memory is not known there and counts as none, so a request within some
// 100 MiB of an empty machine waits for nothing; let the platform run write what they take if that shows.
func growable(spec *Spec, nodes, pods []map[string]any, shared bool, maxMachines int) bool {
	if maxMachines <= 0 || spec.GPUs() > 0 {
		return false
	}
	type size struct{ cpu, mem int64 }
	daemons := map[string]size{} // node → what its DaemonSets' pods request
	for _, p := range pods {
		owners, _ := dig(p, "metadata", "ownerReferences").([]any)
		if !slices.ContainsFunc(owners, func(o any) bool {
			m, _ := o.(map[string]any)
			return str(m["kind"]) == "DaemonSet"
		}) {
			continue
		}
		cpu, mem := podRequests(p)
		d := daemons[digStr(p, "spec", "nodeName")]
		daemons[digStr(p, "spec", "nodeName")] = size{d.cpu + cpu, d.mem + mem}
	}
	have, read := 0, false
	var taken size
	var machines []size
	for _, n := range nodes {
		if shared && digStr(n, "metadata", "labels", LabelNodeGroup) != NodeGroupSandbox {
			continue
		}
		// The sandbox cluster's own system group (its kubelet label) runs no sandbox.
		if !shared && digStr(n, "metadata", "labels", TaintSandbox) == "system" {
			continue
		}
		have++
		cpu, cpuOK := ParseCPUMilli(dig(n, "status", "allocatable", "cpu"))
		mem, memOK := ParseMemBytes(dig(n, "status", "allocatable", "memory"))
		if cpuOK && memOK {
			machines = append(machines, size{cpu, mem})
		}
		d, seen := daemons[digStr(n, "metadata", "name")]
		read = read || seen
		taken = size{max(taken.cpu, d.cpu), max(taken.mem, d.mem)}
	}
	return have < maxMachines && slices.ContainsFunc(machines, func(m size) bool {
		free := m.cpu - taken.cpu
		if !read {
			free = (m.cpu+999)/1000*1000 - daemonsReserveMilli
		}
		return free >= int64(spec.CPU)*1000 && m.mem-taken.mem >= int64(spec.MemoryGiB)<<30
	})
}

// cpuFitErr refuses a create whose CPU or memory requests fit no eligible sandbox node right now.
// The tolerated taints are the ones the pod actually gets (spec.go, chart RuntimeClass): the
// sandbox RuntimeClass tolerates TaintSandbox:NoSchedule in shared mode, and a GPU sandbox adds
// the device-plugin toleration ResourceGPU:NoSchedule; a CPU sandbox tolerates neither. A GPU
// sandbox is also placed by its model label; a pod's requests equal its limits (spec.go). Pods
// that already hold a node's resources count against it (finished, terminating and unschedulable
// pods count nothing). Nodes whose allocatable CPU or memory cannot be parsed are skipped; when
// no eligible node can be judged, the check lets the create go on. A shared cluster's identity
// reads the pods of the tenant namespaces alone, so DaemonSet pods outside them are not counted:
// the answer errs on the free side, never on a false refusal.
func cpuFitErr(spec *Spec, nodes, pods []map[string]any, shared bool) error {
	tolerated := map[string]string{}
	if shared {
		tolerated[TaintSandbox] = "NoSchedule"
	}
	if spec.GPUs() > 0 {
		tolerated[ResourceGPU] = "NoSchedule"
	}
	gpuModel := ""
	if spec.GPUs() > 0 {
		gpuModel = spec.GPU.Model
	}
	type nodeCap struct {
		name               string
		cpuAlloc, memAlloc int64
		cpuUsed, memUsed   int64
	}
	byNode := map[string]*nodeCap{}
	placeable := 0
	for _, n := range nodes {
		if dig(n, "spec", "unschedulable") == true || !conditionTrue(n, "Ready") {
			continue
		}
		if shared && digStr(n, "metadata", "labels", LabelNodeGroup) != NodeGroupSandbox {
			continue
		}
		if gpuModel != "" && digStr(n, "metadata", "labels", LabelGPU) != gpuModel {
			continue
		}
		if !taintsTolerated(n, tolerated) {
			continue
		}
		placeable++
		cpuAlloc, cpuOK := ParseCPUMilli(dig(n, "status", "allocatable", "cpu"))
		memAlloc, memOK := ParseMemBytes(dig(n, "status", "allocatable", "memory"))
		if !cpuOK || !memOK {
			continue
		}
		byNode[digStr(n, "metadata", "name")] = &nodeCap{name: digStr(n, "metadata", "name"), cpuAlloc: cpuAlloc, memAlloc: memAlloc}
	}
	if len(byNode) == 0 {
		if placeable > 0 {
			return nil // eligible nodes exist, but none reported allocatable CPU and memory: cannot judge
		}
		return fmt.Errorf("%w: no sandbox nodes are available", ErrNoCapacity)
	}
	for _, p := range pods {
		switch digStr(p, "status", "phase") {
		case "Succeeded", "Failed":
			continue
		}
		if dig(p, "metadata", "deletionTimestamp") != nil {
			continue // going away: its resources are about to be free
		}
		nc := byNode[digStr(p, "spec", "nodeName")]
		if nc == nil || unschedulable(p) {
			continue
		}
		cpu, mem := podRequests(p)
		nc.cpuUsed += cpu
		nc.memUsed += mem
	}
	needCPU, needMem := int64(spec.CPU)*1000, int64(spec.MemoryGiB)<<30
	var bestCPU, bestMem int64 // one node's actual free pair: a pooled per-dimension max could name a size no node offers
	fits := false
	for _, nc := range byNode {
		freeCPU, freeMem := max(nc.cpuAlloc-nc.cpuUsed, 0), max(nc.memAlloc-nc.memUsed, 0)
		if freeCPU >= needCPU && freeMem >= needMem {
			fits = true
			break
		}
		if freeCPU > bestCPU || (freeCPU == bestCPU && freeMem > bestMem) {
			bestCPU, bestMem = freeCPU, freeMem
		}
	}
	if fits {
		return nil
	}
	return fmt.Errorf("%w: %d CPU and %d GiB requested; the most free on one sandbox node is %s CPU and %s",
		ErrNoCapacity, spec.CPU, spec.MemoryGiB, formatCPU(bestCPU), formatMem(bestMem))
}

// podRequests is the CPU (milli) and memory (bytes) a pod holds: its containers' requests, or
// its largest init container's if that is more (init containers run one at a time). A container
// that sets only a limit requests the limit, as Kubernetes defaults it.
func podRequests(p map[string]any) (cpuMilli, memBytes int64) {
	req := func(c map[string]any) (int64, int64) {
		cpu, mem := dig(c, "resources", "requests", "cpu"), dig(c, "resources", "requests", "memory")
		if cpu == nil {
			cpu = dig(c, "resources", "limits", "cpu")
		}
		if mem == nil {
			mem = dig(c, "resources", "limits", "memory")
		}
		reqCPU, _ := ParseCPUMilli(cpu)
		reqMem, _ := ParseMemBytes(mem)
		return reqCPU, reqMem
	}
	var sumCPU, sumMem, initCPU, initMem int64
	cs, _ := dig(p, "spec", "containers").([]any)
	for _, c := range cs {
		m, _ := c.(map[string]any)
		cpu, mem := req(m)
		sumCPU, sumMem = sumCPU+cpu, sumMem+mem
	}
	ics, _ := dig(p, "spec", "initContainers").([]any)
	for _, c := range ics {
		m, _ := c.(map[string]any)
		cpu, mem := req(m)
		initCPU, initMem = max(initCPU, cpu), max(initMem, mem)
	}
	return max(sumCPU, initCPU), max(sumMem, initMem)
}

// ParseCPUMilli parses a Kubernetes CPU quantity into milli-CPU ("4" → 4000, "500m" → 500,
// "0.5" → 500). Any suffix it does not know is refused, not guessed.
func ParseCPUMilli(v any) (int64, bool) {
	var s string
	switch x := v.(type) {
	case string:
		s = x
	case float64:
		return int64(math.Round(x * 1000)), x >= 0
	case int:
		return int64(x) * 1000, x >= 0
	case int64:
		return x * 1000, x >= 0
	default:
		return 0, false
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if milli, ok := strings.CutSuffix(s, "m"); ok {
		f, err := strconv.ParseFloat(milli, 64)
		return int64(math.Round(f)), err == nil && f >= 0
	}
	f, err := strconv.ParseFloat(s, 64)
	return int64(math.Round(f * 1000)), err == nil && f >= 0
}

// ParseMemBytes parses a Kubernetes memory quantity into bytes ("16Gi", "8192Mi", "16384M",
// "17179869184"). The binary suffixes Ki/Mi/Gi/Ti and the decimal k/M/G/T are read; an unknown
// suffix is refused, not guessed.
func ParseMemBytes(v any) (int64, bool) {
	var s string
	switch x := v.(type) {
	case string:
		s = x
	case float64:
		return int64(x), x >= 0
	case int:
		return int64(x), x >= 0
	case int64:
		return x, x >= 0
	default:
		return 0, false
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	mult := 1.0
	for _, suf := range []struct {
		suffix string
		m      float64
	}{{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}} {
		if rest, ok := strings.CutSuffix(s, suf.suffix); ok {
			s, mult = rest, suf.m
			break
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 {
		return 0, false
	}
	return int64(math.Round(f * mult)), true
}

// formatCPU renders milli-CPU as cores: "2", "1.5".
func formatCPU(milli int64) string {
	if milli%1000 == 0 {
		return strconv.FormatInt(milli/1000, 10)
	}
	return strconv.FormatFloat(float64(milli)/1000, 'f', -1, 64)
}

// formatMem renders bytes as GiB when whole, else MiB: "16 GiB", "1536 MiB".
func formatMem(bytes int64) string {
	const gi = int64(1) << 30
	if bytes >= gi && bytes%gi == 0 {
		return strconv.FormatInt(bytes/gi, 10) + " GiB"
	}
	return strconv.FormatInt(bytes>>20, 10) + " MiB"
}

// gpuFitErr is the GPU pool refusal for the pools read (checkGPUCapacity and CheckCapacity).
func gpuFitErr(g *GPURequest, pools []GPUPool) error {
	for _, p := range pools {
		if p.Model != g.Model {
			continue
		}
		if p.MaxPerSandbox >= g.Count {
			return nil
		}
		return fmt.Errorf("%w: %d× %s requested, %d available on one node right now", ErrNoGPUCapacity, g.Count, g.Model, p.MaxPerSandbox)
	}
	return fmt.Errorf("%w: no %s nodes are available", ErrNoGPUCapacity, g.Model)
}
