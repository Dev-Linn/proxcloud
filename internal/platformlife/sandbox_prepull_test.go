package platformlife

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

const (
	prepullDSPath  = "/apis/apps/v1/namespaces/sandbox-system/daemonsets/template-prepull"
	prepullPodPath = "/api/v1/namespaces/sandbox-system/pods/"
	prepullPodName = "template-prepull-x8w9z"
)

func pendingPrepull(t *testing.T, reason string) (map[string]any, map[string]any) {
	t.Helper()
	var containers []any
	for i, ref := range sandboxPrepullRefs() {
		containers = append(containers, map[string]any{"name": fmt.Sprintf("p%d", i), "image": ref})
	}
	if len(containers) != 2 {
		t.Fatal("expected both built-in templates")
	}
	ds := map[string]any{
		"metadata": map[string]any{"namespace": sandboxNamespace, "name": "template-prepull", "uid": "ds-uid"},
		"spec":     map[string]any{"template": map[string]any{"spec": map[string]any{"initContainers": containers}}},
	}
	pod := map[string]any{
		"metadata": map[string]any{"namespace": sandboxNamespace, "name": prepullPodName, "labels": map[string]any{"app": "template-prepull"},
			"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet", "name": "template-prepull", "uid": "ds-uid", "controller": true}}},
		"spec": map[string]any{"initContainers": containers, "nodeName": "fixture-node"},
		"status": map[string]any{"phase": "Pending", "initContainerStatuses": []any{
			map[string]any{"name": "p0", "state": map[string]any{"terminated": map[string]any{"exitCode": float64(0), "reason": "Completed"}}},
			map[string]any{"name": "p1", "state": map[string]any{"waiting": map[string]any{"reason": reason, "message": "private-marker"}}},
		}},
	}
	return ds, pod
}

func blockedSandboxWave(t *testing.T) *platform {
	t.Helper()
	p := sandboxPlatform(t, RunApply, sharedSandbox())
	p.only(stageWorkloadPlatform)
	p.seed.unsynced["pc-platform-sandbox"] = true
	// Let the preceding clusterctl hook finish before setting the status of
	// the sandbox Application to a comparison against the rendered values.
	// The first build applied them without the prepull; here it has come.
	for range 5 {
		if end := p.once(); end != "defer:waiting_workload_platform" {
			t.Fatalf("unexpected end %s: %s", end, p.stage(stageWorkloadPlatform).Message)
		}
		if app := p.seed.obj(sandboxApp); app != nil {
			dig(app, "spec", "source", "helm", "valuesObject").(map[string]any)["prepull"] = sandboxPrepullRefs()
			app["status"] = map[string]any{
				"sync":           map[string]any{"status": "Synced", "comparedTo": map[string]any{"source": dig(app, "spec", "source"), "destination": dig(app, "spec", "destination")}},
				"health":         map[string]any{"status": "Progressing"},
				"operationState": map[string]any{"phase": "Succeeded", "message": "sync complete"},
			}
			return p
		}
	}
	t.Fatal("did not reach the shared sandbox wave")
	return nil
}

func TestSharedSandboxPrepullWait(t *testing.T) {
	p := blockedSandboxWave(t)
	ds, pod := pendingPrepull(t, "PodInitializing")
	p.wl.put(prepullDSPath, ds)
	p.wl.put(prepullPodPath+prepullPodName, pod)
	first := p.stage(stageWorkloadPlatform)
	for _, reason := range []string{"PodInitializing", "ErrImagePull", "ImagePullBackOff"} {
		states := dig(pod, "status", "initContainerStatuses").([]any)
		dig(states[1], "state", "waiting").(map[string]any)["reason"] = reason
		if end := p.once(); end != "defer:waiting_workload_platform" {
			t.Fatal(end)
		}
		s := p.stage(stageWorkloadPlatform)
		it := item(s, "pc-platform-sandbox")
		if it == nil || it.State != "Synced/Progressing" || s.Code != CodeComponentUnhealthy || s.Retries != 0 || !s.Deadline.Equal(*first.Deadline) || !s.LastProgressAt.Equal(*first.LastProgressAt) {
			t.Fatalf("wait semantics changed: %+v", s)
		}
		for _, text := range []string{s.Message, it.Message} {
			for _, want := range []string{prepullPodName, "sandbox-code-interpreter", reason, "Retry", "sync complete"} {
				if !strings.Contains(text, want) {
					t.Fatalf("missing %q in %q", want, text)
				}
			}
			if strings.Contains(text, "private-marker") {
				t.Fatal("unfiltered pod diagnostic")
			}
		}
	}
	if len(p.registers) != 0 || len(p.seed.syncs) > 1 {
		t.Fatalf("unexpected registration or resync")
	}
	p.mutate(func(r *Run, _ *Installation, _ *Secrets) {
		for i := range r.Stages {
			if r.Stages[i].ID == stageWorkloadPlatform {
				past := time.Now().Add(-time.Second)
				r.Stages[i].Deadline = &past
			}
		}
	})
	before := len(p.wl.callsOf("sa"))
	if end := p.once(); end != "fail:"+CodeComponentUnhealthy {
		t.Fatal(end)
	}
	r, _, _ := p.state.snapshot()
	if !strings.Contains(r.Message, prepullPodName) || !strings.Contains(r.Message, "ImagePullBackOff") || len(p.wl.callsOf("sa")) != before {
		t.Fatalf("unexpected timeout: %s", r.Message)
	}
	p.leaks(t, "private-marker")
}

// pullingSandboxWave is a platform where the prepull waits for an image and everything else of the sandbox chart is
// ready on both sandbox machines. own are those other objects, by kind/name.
func pullingSandboxWave(t *testing.T) (p *platform, live, ds, pod map[string]any, own map[string]map[string]any) {
	t.Helper()
	p = blockedSandboxWave(t)
	live = p.seed.obj(sandboxApp)
	ds, pod = pendingPrepull(t, "PodInitializing")
	ds["metadata"].(map[string]any)["generation"] = 2.0
	ds["status"] = map[string]any{"observedGeneration": 2.0, "desiredNumberScheduled": 2.0, "updatedNumberScheduled": 2.0, "numberAvailable": 1.0}
	p.wl.put(prepullDSPath, ds)
	p.wl.put(prepullPodPath+prepullPodName, pod)

	// The workloads are those of the chart the run pins, so another kind in it fails here.
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	c := cur.Feature(FeatureSandbox)
	var resources []any
	paths := map[string]string{"DaemonSet": "/apis/apps/v1/namespaces/%s/daemonsets/%s", "Deployment": "/apis/apps/v1/namespaces/%s/deployments/%s", "Service": "/api/v1/namespaces/%s/services/%s"}
	own = map[string]map[string]any{}
	for _, o := range byKindName(t, helmBin(t), pinnedChart(t, c.Chart), c.Name, c.Namespace, dig(live, "spec", "source", "helm", "valuesObject")) {
		kind, ns, name := str(o, "kind"), str(o, "metadata", "namespace"), str(o, "metadata", "name")
		resources = append(resources, map[string]any{"kind": kind, "namespace": ns, "name": name, "status": "Synced"})
		if paths[kind] == "" || name == prepullSet {
			continue
		}
		obj := map[string]any{"metadata": map[string]any{"namespace": ns, "name": name, "generation": 1.0}, "spec": o["spec"]}
		switch kind {
		case "DaemonSet":
			obj["status"] = map[string]any{"observedGeneration": 1.0, "desiredNumberScheduled": 2.0, "updatedNumberScheduled": 2.0, "numberAvailable": 2.0}
		case "Deployment":
			obj["status"] = map[string]any{"observedGeneration": 1.0, "replicas": 2.0, "updatedReplicas": 2.0, "availableReplicas": 2.0} // the chart asks for 2 at most
		case "Service":
			obj["status"] = map[string]any{"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": "192.0.2.150"}}}}
		}
		own[kind+"/"+name] = obj
		p.wl.put(fmt.Sprintf(paths[kind], ns, name), obj)
	}
	for _, want := range []string{"DaemonSet/node-setup", "DaemonSet/sandbox-telemetry", "Deployment/sandbox-proxy", "Service/sandbox-proxy"} {
		if own[want] == nil {
			t.Fatalf("no %s in the chart", want)
		}
	}
	live["status"].(map[string]any)["resources"] = resources
	return p, live, ds, pod, own
}

func (p *platform) prepullValue() any {
	return dig(p.seed.obj(sandboxApp), "spec", "source", "helm", "valuesObject", "prepull")
}

// A prepull that waits for an image holds no run once the rest of the chart is ready.
func TestSharedSandboxPrepullHoldsNoRun(t *testing.T) {
	p, live, ds, pod, own := pullingSandboxWave(t)
	resources := dig(live, "status", "resources").([]any)

	// Whatever else is not ready still holds the wave, and so does a prepull that is not at the image. The prepull stays.
	proxy, lb, prepull := own["Deployment/sandbox-proxy"]["status"].(map[string]any), own["Service/sandbox-proxy"]["status"].(map[string]any),
		ds["status"].(map[string]any)
	for _, no := range []struct {
		what, key string
		in        map[string]any
		value     any
	}{
		{"old proxy pods serve, the new ones do not start", "updatedReplicas", proxy, 0.0},
		{"the proxy has no address", "loadBalancer", lb, map[string]any{}},
		{"another prepull pod does not start for another reason", "numberAvailable", prepull, 0.0},
		{"the new prepull is not observed", "observedGeneration", prepull, 1.0},
	} {
		was := no.in[no.key]
		no.in[no.key] = no.value
		if end := p.once(); end != "defer:waiting_workload_platform" || p.prepullValue() == nil {
			t.Fatalf("%s: %s, prepull %v", no.what, end, p.prepullValue())
		}
		no.in[no.key] = was
	}
	for _, kind := range []string{"StatefulSet", "DaemonSet"} { // a kind nobody reads, and an object that is not there
		live["status"].(map[string]any)["resources"] = append(slices.Clone(resources), map[string]any{"kind": kind, "namespace": sandboxNamespace, "name": "new", "status": "Synced"})
		if end := p.once(); end != "defer:waiting_workload_platform" {
			t.Fatalf("a new %s: %s", kind, end)
		}
	}
	live["status"].(map[string]any)["resources"] = resources

	// Its last sync was of another source, so ArgoCD is asked to compare again (compareAgain): only its answer counts.
	refreshed, answer := 0, "OutOfSync"
	p.seed.onRefresh = func(_ string, app map[string]any) {
		refreshed++
		delete(app["metadata"].(map[string]any)["annotations"].(map[string]any), refreshAnnotation)
		status := app["status"].(map[string]any)
		status["reconciledAt"], status["sync"].(map[string]any)["status"] = fmt.Sprint("compared ", refreshed), answer
	}
	if end := p.once(); end != "defer:waiting_workload_platform" || refreshed != 1 {
		t.Fatalf("%s after %d comparisons: the chart was not synced", end, refreshed)
	}
	answer = "Synced"
	dig(p.seed.obj(sandboxApp), "status", "sync").(map[string]any)["status"] = answer

	// A pull error is no other state: one that was cut and runs again reads the same.
	for _, reason := range []string{"ImagePullBackOff", "PodInitializing"} {
		states := dig(pod, "status", "initContainerStatuses").([]any)
		dig(states[1], "state", "waiting").(map[string]any)["reason"] = reason
		p.again(stageWorkloadPlatform)
		if end := p.once(); end != "complete" {
			t.Fatalf("%s: %s: %s", reason, end, p.stage(stageWorkloadPlatform).Message)
		}
		it := item(p.stage(stageWorkloadPlatform), "pc-platform-sandbox")
		if it == nil || it.State != "Synced/Progressing" || !strings.Contains(it.Message, prepullPodName) || !strings.Contains(it.Message, "sandbox-code-interpreter") ||
			!strings.Contains(it.Message, reason) || !strings.HasSuffix(it.Message, "check the pod events.") {
			t.Fatalf("%s: the row does not say what is missing: %+v", reason, it)
		}
	}
}

// A node pulls one image at a time: on a first build the template images come after the chart's own.
func TestSharedSandboxPrepullComesLast(t *testing.T) {
	p := sandboxPlatform(t, RunApply, sharedSandbox())
	p.only(stageWorkloadPlatform)
	p.seed.unsynced["pc-platform-sandbox"] = true
	for i := 0; i < 5 && p.seed.obj(sandboxApp) == nil; i++ {
		p.once()
	}
	for range 2 {
		if end := p.once(); end != "defer:waiting_workload_platform" || p.seed.obj(sandboxApp) == nil || p.prepullValue() != nil {
			t.Fatalf("the templates are pulled with the chart's own images: %s, prepull %v", end, p.prepullValue())
		}
	}
	delete(p.seed.unsynced, "pc-platform-sandbox")
	if end := p.once(); end != "complete" || !sameJSON(p.prepullValue(), sandboxPrepullRefs()) {
		t.Fatalf("%s, prepull %v: %s", end, p.prepullValue(), p.stage(stageWorkloadPlatform).Message)
	}
}

// The same holds for a sandbox machine that is new on a platform whose Application has the prepull: one that an apply
// adds or replaces, or that an earlier ProxCloud built in a run that failed.
func TestSharedSandboxPrepullWaitsForNewMachine(t *testing.T) {
	for _, no := range []struct {
		set, key string
		value    any
	}{
		{"node-setup", "numberAvailable", 1.0},
		{"node-setup", "updatedNumberScheduled", 1.0},
		{"node-setup", "observedGeneration", 0.0},
		{"sandbox-telemetry", "numberAvailable", 1.0},
	} {
		t.Run(no.set+" "+no.key, func(t *testing.T) {
			p, _, _, _, own := pullingSandboxWave(t)
			status := own["DaemonSet/"+no.set]["status"].(map[string]any)
			was := status[no.key]
			status[no.key] = no.value
			if end := p.once(); end != "defer:waiting_workload_platform" || p.prepullValue() != nil {
				t.Fatalf("the templates are pulled before the machine is ready: %s, prepull %v", end, p.prepullValue())
			}
			status[no.key] = was // ready, but ArgoCD has not said so yet
			if end := p.once(); end != "defer:waiting_workload_platform" || p.prepullValue() != nil {
				t.Fatalf("%s, prepull %v", end, p.prepullValue())
			}
			delete(p.seed.unsynced, "pc-platform-sandbox")
			if end := p.once(); end != "complete" || !sameJSON(p.prepullValue(), sandboxPrepullRefs()) {
				t.Fatalf("%s, prepull %v: %s", end, p.prepullValue(), p.stage(stageWorkloadPlatform).Message)
			}
		})
	}
}

func TestSharedSandboxPrepullRecovery(t *testing.T) {
	p := blockedSandboxWave(t)
	ds, pod := pendingPrepull(t, "ErrImagePull")
	p.wl.put(prepullDSPath, ds)
	p.wl.put(prepullPodPath+prepullPodName, pod)
	if end := p.once(); end != "defer:waiting_workload_platform" || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "ErrImagePull") {
		t.Fatal("missing image hint", end)
	}
	pod["status"] = map[string]any{"phase": "Running"}
	if end := p.once(); end != "defer:waiting_workload_platform" || strings.Contains(p.stage(stageWorkloadPlatform).Message, "ErrImagePull") {
		t.Fatal("stale image hint or healthy gate bypassed", end)
	}
	before := len(p.wl.callsOf("sa"))
	delete(p.seed.unsynced, "pc-platform-sandbox")
	if end := p.once(); end != "complete" {
		t.Fatal(end)
	}
	if it := item(p.stage(stageWorkloadPlatform), "pc-platform-sandbox"); it == nil || it.Message != "" || it.State != "Synced/Healthy" {
		t.Fatalf("unexpected healthy item %+v", it)
	}
	if slices.Contains(p.wl.callsOf("sa")[before:], "GET "+prepullDSPath) {
		t.Fatal("read prepull on a healthy wave")
	}
}

func TestSharedSandboxPrepullSelection(t *testing.T) {
	refs := sandboxPrepullRefs()
	_, one := pendingPrepull(t, "PodInitializing")
	_, two := pendingPrepull(t, "ImagePullBackOff")
	_, three := pendingPrepull(t, "ErrImagePull")
	two["metadata"].(map[string]any)["name"] = "template-prepull-zzzzz"
	three["metadata"].(map[string]any)["name"] = "template-prepull-yyyyy"
	states := dig(three, "status", "initContainerStatuses").([]any)
	states[0].(map[string]any)["state"] = map[string]any{"waiting": map[string]any{"reason": "ErrImagePull"}}
	states[1].(map[string]any)["state"] = map[string]any{"waiting": map[string]any{"reason": "PodInitializing"}}
	for _, pods := range [][]map[string]any{{one, two, three}, {three, one, two}, {two, three, one}} {
		got, waiting := prepullWait(pods, "ds-uid", refs)
		if waiting != 3 {
			t.Fatalf("%d pods wait", waiting)
		}
		if !strings.Contains(got, "template-prepull-yyyyy") || !strings.Contains(got, "sandbox-base init container waiting (ErrImagePull)") || strings.Contains(got, "code-interpreter") {
			t.Fatalf("wrong pod or image: %s", got)
		}
	}
}

func TestSharedSandboxPrepullIgnoresUnrelatedPods(t *testing.T) {
	for _, name := range []string{"namespace", "unexpected name", "wrong app", "old UID", "not controller", "deleted", "other image", "no node", "running", "first init failed", "first still running", "other reason", "short list", "extra state", "unknown container"} {
		t.Run(name, func(t *testing.T) {
			_, pod := pendingPrepull(t, "ImagePullBackOff")
			meta := pod["metadata"].(map[string]any)
			owner := meta["ownerReferences"].([]any)[0].(map[string]any)
			status := pod["status"].(map[string]any)
			states := status["initContainerStatuses"].([]any)
			switch name {
			case "namespace":
				meta["namespace"] = "other"
			case "unexpected name":
				meta["name"] = "template-prepull-private-marker"
			case "wrong app":
				meta["labels"] = map[string]any{"app": "other"}
			case "old UID":
				owner["uid"] = "other"
			case "not controller":
				owner["controller"] = false
			case "deleted":
				meta["deletionTimestamp"] = "now"
			case "other image":
				dig(pod, "spec", "initContainers").([]any)[1].(map[string]any)["image"] = "different"
			case "no node":
				delete(pod["spec"].(map[string]any), "nodeName")
			case "running":
				status["phase"] = "Running"
			case "first init failed":
				dig(states[0], "state", "terminated").(map[string]any)["exitCode"] = float64(1)
			case "first still running":
				states[0].(map[string]any)["state"] = map[string]any{"running": map[string]any{}}
			case "other reason":
				dig(states[1], "state", "waiting").(map[string]any)["reason"] = "private-marker"
			case "short list":
				status["initContainerStatuses"] = states[:1]
			case "extra state":
				dig(states[1], "state").(map[string]any)["running"] = map[string]any{}
			case "unknown container":
				states[1].(map[string]any)["name"] = "not-p1"
			}
			if got, _ := prepullWait([]map[string]any{pod}, "ds-uid", sandboxPrepullRefs()); got != "" {
				t.Fatalf("misleading hint: %s", got)
			}
		})
	}
}

func TestSharedSandboxPrepullPinnedChart(t *testing.T) {
	p := blockedSandboxWave(t)
	live := p.seed.obj(sandboxApp)
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	c := cur.Feature(FeatureSandbox)
	// Render the chart that the run actually pins, not just a hand-written
	// example of the pod template. The TLS fixtures below do not need Helm.
	ds := byKindName(t, helmBin(t), pinnedChart(t, c.Chart), c.Name, c.Namespace, dig(live, "spec", "source", "helm", "valuesObject"))["DaemonSet/template-prepull"]
	if str(ds, "metadata", "namespace") != sandboxNamespace || str(ds, "spec", "template", "metadata", "labels", "app") != prepullSet || !prepullImages(dig(ds, "spec", "template", "spec", "initContainers"), sandboxPrepullRefs()) {
		t.Fatal("unexpected prepull DaemonSet in pinned sandbox chart")
	}
}

func TestSharedSandboxPrepullReads(t *testing.T) {
	p := blockedSandboxWave(t)
	live := p.seed.obj(sandboxApp)
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	a := appOf{c: *cur.Feature(FeatureSandbox), obj: live}
	ds, pod := pendingPrepull(t, "ErrImagePull")
	for _, name := range []string{"current", "set forbidden", "pods forbidden", "set gone", "stale comparison", "sync failing", "old deployment", "separate", "healthy", "unrelated app", "cancelled", "condition", "failed hook", "set being deleted", "old template", "stale destination", "missing destination", "running", "in flight timeout"} {
		t.Run(name, func(t *testing.T) {
			set := ds
			if name == "set being deleted" || name == "old template" {
				set, _ = pendingPrepull(t, "PodInitializing")
				if name == "set being deleted" {
					set["metadata"].(map[string]any)["deletionTimestamp"] = "now"
				} else {
					dig(set, "spec", "template", "spec", "initContainers").([]any)[0].(map[string]any)["image"] = "old"
				}
			}
			var calls atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				call := calls.Add(1)
				if r.Method != http.MethodGet {
					t.Error("unexpected write")
				}
				switch {
				case call == 1 && r.URL.Path == prepullDSPath && r.URL.RawQuery == "":
					if name == "set forbidden" {
						http.Error(w, "private-marker", 403)
						return
					}
					if name == "set gone" {
						http.Error(w, "private-marker", 404)
						return
					}
					_ = json.NewEncoder(w).Encode(set)
				case call == 2 && r.URL.Path == strings.TrimSuffix(prepullPodPath, "/") && r.URL.Query().Encode() == "labelSelector=app%3Dtemplate-prepull":
					if name == "in flight timeout" {
						select {
						case <-r.Context().Done():
						case <-time.After(5 * time.Second):
							t.Error("no deadline for optional pod read")
						}
						return
					}
					if name == "pods forbidden" {
						http.Error(w, "private-marker", 403)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{pod}})
				default:
					t.Error("unexpected route or retry")
					w.WriteHeader(400)
				}
			}))
			defer srv.Close()
			ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
			cfg, err := kamajik8s.BuildKubeconfig("fixture", srv.URL, ca, "fixture-only")
			if err != nil {
				t.Fatal(err)
			}
			client, err := kamajik8s.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			app := a
			var observed map[string]any
			raw, err := json.Marshal(live)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &observed); err != nil {
				t.Fatal(err)
			}
			want := int32(0)
			switch name {
			case "current", "pods forbidden", "in flight timeout":
				want = 2
			case "running":
				dig(observed, "status", "operationState").(map[string]any)["phase"] = "Running"
				want = 2
			case "set forbidden", "set gone", "set being deleted", "old template":
				want = 1
			case "condition":
				observed["status"].(map[string]any)["conditions"] = []any{map[string]any{"type": "ComparisonError", "message": "render failure"}}
			case "failed hook":
				dig(observed, "status", "operationState").(map[string]any)["syncResult"] = map[string]any{"resources": []any{map[string]any{"hookPhase": "Failed"}}}
			case "stale comparison":
				dig(observed, "status", "sync").(map[string]any)["comparedTo"] = nil
			case "stale destination":
				dig(observed, "status", "sync", "comparedTo", "destination").(map[string]any)["namespace"] = "previous"
			case "missing destination":
				delete(dig(observed, "status", "sync", "comparedTo").(map[string]any), "destination")
			case "sync failing":
				dig(observed, "status", "operationState").(map[string]any)["phase"] = "Failed"
			case "old deployment":
				dig(observed, "spec", "destination").(map[string]any)["server"] = "different"
			case "separate":
				dig(observed, "spec", "source", "helm", "valuesObject").(map[string]any)["mode"] = SandboxSeparate
			case "healthy":
				dig(observed, "status", "health").(map[string]any)["status"] = "Healthy"
			case "unrelated app":
				app.c.Feature = ""
			case "cancelled":
				cancel()
			}
			hint, only := sandboxPrepullHint(ctx, client, app, observed)
			if only || (hint != "") != (name == "current" || name == "running") || calls.Load() != want || strings.Contains(hint, "private-marker") {
				t.Fatalf("hint %q after %d reads, wanted %d", hint, calls.Load(), want)
			}
		})
	}
}
