package platformlife

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
)

func planePath(ns, name string) string {
	return "/apis/kamaji.clastix.io/v1alpha1/namespaces/" + ns + "/tenantcontrolplanes/" + name
}

// The order of one replacement, as the platform cluster's API saw it: the hold before Kamaji may start, the old pods out
// of the Service before the hold ends, and their delete last. Kamaji is let go once, with the new argument in place.
func TestSwitchTakesOldPodsOutFirst(t *testing.T) {
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 2, 2)
	from := len(p.wl.writes)
	w.grown(t, p.until(40))
	deployment := "/apis/apps/v1/namespaces/pc-a/deployments/a-kamaji-cp"
	var got []string
	for _, line := range p.wl.writes[from:] {
		switch {
		case strings.HasSuffix(line, planePath("pc-a", "a-kamaji-cp")):
			got = append(got, "plane")
		case strings.HasSuffix(line, "/kamajicontrolplanes/a-kamaji-cp"):
			got = append(got, "argument")
		case line == "PATCH "+deployment:
			got = append(got, "hold")
		case line == "PATCH "+seedNS+"pc-a/services/a-kamaji-cp":
			got = append(got, "service")
		case line == "PATCH /apis/discovery.k8s.io/v1/namespaces/pc-a/endpointslices/a-kamaji-cp"+agentSlice:
			if got[len(got)-1] != "agents" { // the same at each look
				got = append(got, "agents")
			}
		case strings.Contains(line, seedNS+"pc-a/pods/"):
			t.Errorf("a pod is written: %s", line)
		}
	}
	// The planes: paused with the others, in hand, let go for the new template, paused until the old pods are gone, let go, the
	// mark off. The Service: the old pods alone, the new ones for the agents, the new ones alone.
	if want := []string{"plane", "plane", "hold", "argument", "plane", "plane", "service", "hold", "hold", "agents", "service", "hold", "plane", "hold", "plane"}; !slices.Equal(got, want) {
		t.Errorf("the order: %v, want %v", got, want)
	}
	var holds []string
	for _, line := range p.wl.patched {
		if spec, ok := strings.CutPrefix(line, "a-kamaji-cp "); ok && strings.Contains(spec, "paused") {
			holds = append(holds, spec)
		}
	}
	const none = `,"progressDeadlineSeconds":2147483647}`
	if want := []string{`{"minReadySeconds":0,"paused":true` + none, `{"minReadySeconds":2147483646,"paused":false` + none, `{"minReadySeconds":2147483646,"paused":true` + none,
		`{"minReadySeconds":0,"paused":true` + none, `{"minReadySeconds":null,"paused":null,"progressDeadlineSeconds":null}`}; !slices.Equal(holds, want) {
		t.Errorf("holds %v", holds)
	}
}

// The new API servers of a cluster on this tree's chart need more than startWait, and Kamaji is let go meanwhile: it writes the
// chart's strategy on the paused Deployment, which has to leave room for all old and all new pods, or old ones that serve stop.
func TestSwitchKeepsTheOldOnesForSlowNewOnes(t *testing.T) {
	var deployment any
	for _, o := range helmObjects(t, "pc-c-a", "", map[string]any{"kamajiControlPlane": map[string]any{"replicas": 3}}) {
		if o["kind"] == "KamajiControlPlane" {
			deployment = dig(o, "spec", "deployment")
		}
	}
	if deployment == nil {
		t.Fatal("the chart renders no hosted control plane")
	}
	p, w := oneMember(t)
	const plane = "a-kamaji-cp"
	w.tenant("pc-a", plane, 3, 3)
	p.wl.obj("/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/pc-a/kamajicontrolplanes/" + plane)["spec"].(map[string]any)["deployment"] = deployment
	before := w.apiPods("pc-a", plane)
	w.stuck["pc-a/"+plane] = true
	p.until(5)
	w.older(2 * startWait)
	for look := range 10 {
		p.until(1)
		for _, path := range before {
			if condition(p.wl.obj(path), "Ready") != "True" {
				t.Fatalf("look %d: an old API server is gone, and no new one is Ready", look)
			}
		}
		if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "0 of 3 new pods are Ready; the old ones serve") {
			t.Fatalf("look %d: %+v", look, s)
		}
	}
	if annotated(p.wl.obj(planePath("pc-a", plane)), kamajiPaused) {
		t.Fatal("Kamaji was not let go, so this proves nothing")
	}
	delete(w.stuck, "pc-a/"+plane)
	w.grown(t, p.until(40))
}

// While an EndpointSlice still names an old pod nobody deletes it, however long that takes.
func TestSwitchSlowSlicesHoldTheDelete(t *testing.T) {
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 3, 3)
	w.slowSlices = true
	w.grown(t, p.until(40))
}

// A cluster that runs on two of three API servers, one of them an old one with the first etcd member alone, keeps that
// member running, and the message names the cluster. One without a Ready API server holds nobody.
func TestFirstEtcdMemberWaitsForEveryAPIServer(t *testing.T) {
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 3, 2)
	w.tenant("pc-off", "off-kamaji-cp", 3, 0)
	w.stuck["pc-a/a-kamaji-cp"] = true
	// Paused by the operator: no run lets it go.
	p.wl.obj(planePath("pc-a", "a-kamaji-cp"))["metadata"].(map[string]any)["annotations"] = map[string]any{kamajiPaused: "by hand"}
	p.until(6)
	s := p.stage(stageWorkloadPlatform)
	if s.Code != CodeEtcdStopped || !strings.Contains(s.Message, "kamaji-etcd-0 is not replaced: the API servers of pc-a/a-kamaji-cp know no other member") || strings.Contains(s.Message, "pc-off") {
		t.Fatalf("%+v", s)
	}
	if !w.running(0) || slices.Contains(w.parts, 0) && w.parts[len(w.parts)-1] == 0 || len(w.broken) != 0 {
		t.Fatalf("partitions %v, felt %v", w.parts, w.broken)
	}
	if end := p.overdue(stageWorkloadPlatform); end != "fail:"+CodeEtcdStopped {
		t.Fatalf("end %s", end)
	}
	// Let go by hand, it follows, and the run goes on.
	delete(w.stuck, "pc-a/a-kamaji-cp")
	p.wl.obj(planePath("pc-a", "a-kamaji-cp"))["metadata"].(map[string]any)["annotations"] = nil
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
	end := p.until(40)
	w.broken = nil // Kamaji's own replacement of that cluster
	w.grown(t, end)
}

// A cluster that serves nobody is let go and not waited for, also when nothing answers to the change.
func TestSwitchDoesNotWaitForADeadCluster(t *testing.T) {
	p, w := oneMember(t)
	w.tenant("pc-off", "off-kamaji-cp", 3, 0)
	p.wl.drop("/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/pc-off/kamajicontrolplanes/off-kamaji-cp") // Kamaji does nothing for it any more
	end := p.until(10)
	if o := p.wl.obj(planePath("pc-off", "off-kamaji-cp")); end != "complete" || annotated(o, kamajiPaused) || annotated(o, etcdPausedMark) || len(p.record().Paused) != 0 {
		t.Fatalf("%s: %v, %+v", end, o["metadata"], p.stage(stageWorkloadPlatform))
	}
}

// Thirty clusters at a minute for each look take far longer than a stage may stand still. The time starts again with each
// cluster, so the run ends well; one that hangs ends it, with the rest paused and named, and Retry goes on.
func TestThirtyClustersFitTheDeadline(t *testing.T) {
	p, w := oneMember(t)
	oneLook(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.group(groupKamaji).Count, in.group(groupKamaji).Autoscale = 1, nil
	})
	for i := range 30 {
		w.tenant(fmt.Sprintf("pc-%02d", i), "k-kamaji-cp", 1, 1)
	}
	looks := 0
	minute := func() string {
		looks++
		w.older(time.Minute)
		p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
			for i := range run.Stages {
				if s := &run.Stages[i]; s.ID == stageWorkloadPlatform && s.Deadline != nil {
					d := s.Deadline.Add(-time.Minute)
					s.Deadline = &d
				}
			}
		})
		return p.once()
	}
	w.stuck["pc-17/k-kamaji-cp"] = true
	end := ""
	for end = minute(); strings.HasPrefix(end, "defer:"); end = minute() {
	}
	run, in, _ := p.state.snapshot()
	paused := in.Status.Etcd.Paused
	if end != "fail:"+CodeTenantsUnhealthy || len(paused) != 13 || paused[0] != "pc-17/k-kamaji-cp" || !strings.Contains(run.Message, "The API servers of pc-17/k-kamaji-cp are half replaced: it serves, a setting that keeps the new ones from starting can be corrected now") ||
		!strings.Contains(run.Message, "12 tenant clusters serve as before and cannot be changed or deleted until Retry: pc-18/") {
		t.Fatalf("a cluster that hangs: %s after %d looks, paused %v: %s", end, looks, paused, run.Message)
	}
	if s := p.stage(stageWorkloadPlatform); s.Message != run.Message { // the console shows the stage's message
		t.Errorf("the failed stage does not name them: %s", s.Message)
	}
	for i := range 30 {
		if got := annotated(p.wl.obj(planePath(fmt.Sprintf("pc-%02d", i), "k-kamaji-cp")), kamajiPaused); got != (i > 17) {
			t.Errorf("cluster %d paused: %v", i, got)
		}
	}
	if looks < 40 {
		t.Fatalf("the clock moved only %d minutes: this proves nothing about the deadline", looks)
	}
	delete(w.stuck, "pc-17/k-kamaji-cp")
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
	for end = minute(); strings.HasPrefix(end, "defer:"); end = minute() {
	}
	w.grown(t, end)
}

// A Cancel during the replacement of a cluster's API servers waits for that cluster and starts no other one.
func TestCancelWaitsForTheClusterInHand(t *testing.T) {
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 3, 3)
	w.tenant("pc-b", "b-kamaji-cp", 3, 3)
	tick := p.wl.tick
	p.wl.tick = func() {
		if switching(w.get(planePath("pc-a", "a-kamaji-cp"))) {
			p.cancel()
		}
		tick()
	}
	end := p.until(40)
	run, in, _ := p.state.snapshot()
	if end != "complete" || run.State != RunCancelled || !slices.Equal(in.Status.Etcd.Paused, []string{"pc-b/b-kamaji-cp"}) || len(w.broken) != 0 || !strings.Contains(run.Message, "1 tenant clusters serve as before") {
		t.Fatalf("%s, run %s %q, paused %v, felt %v", end, run.State, run.Message, in.Status.Etcd.Paused, w.broken)
	}
	a, b := p.wl.obj(planePath("pc-a", "a-kamaji-cp")), p.wl.obj(planePath("pc-b", "b-kamaji-cp"))
	if annotated(a, kamajiPaused) || !annotated(b, kamajiPaused) || number(dig(p.wl.obj("/apis/apps/v1/namespaces/pc-a/deployments/a-kamaji-cp"), "spec", "minReadySeconds")) != 0 {
		t.Fatalf("left half way: %v, %v", a["metadata"], b["metadata"])
	}
	p.wl.tick = tick
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
	w.grown(t, p.until(40))
}

// The autoscaler's requests go the same way: no API server stops while its Service names it, and none is in the Service before it has
// an agent, though no run gave this cluster agentFlag before. Also when a write of the portal takes the requests back while
// the new API servers wait for their agents.
func TestControlPlaneRequestsUseTheSwitch(t *testing.T) {
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("dropped %v", dropped), func(t *testing.T) { controlPlaneRequestsUseTheSwitch(t, dropped) })
	}
}

func controlPlaneRequestsUseTheSwitch(t *testing.T, dropped bool) {
	p := scaledPlatform(t, 1)
	const id = "pc-c-9"
	plane := kamaji.ControlPlaneName(id)
	p.hosted(id, "0.2.0")
	w := p.etcd
	p.wl.put(dataStore, map[string]any{"spec": map[string]any{"endpoints": []any{etcdClient(etcdNS, 0), etcdClient(etcdNS, 1), etcdClient(etcdNS, 2)}}})
	w.requests = map[string]string{"pc-p1/" + plane: id}
	w.tenant("pc-p1", plane, 3, 3)
	tick, wait := p.wl.tick, dropped
	p.wl.tick = func() {
		if values, _ := dig(w.get(appsPath+id), "spec", "source", "helm", "valuesObject", "kamajiControlPlane").(map[string]any); wait &&
			number(dig(w.deployment("pc-p1", plane), "status", "readyReplicas")) == 6 && annotated(w.get(planePath("pc-p1", plane)), kamajiPaused) {
			wait = false
			delete(values, "resources")
		}
		tick()
	}
	p.reach(stageDone)
	for range 20 {
		if p.once() == "complete" {
			break
		}
	}
	d := p.wl.obj("/apis/apps/v1/namespaces/pc-p1/deployments/" + plane)
	_, in, _ := p.state.snapshot()
	if !templateRequests(d) || !in.Status.Clusters[0].Autoscale[groupKamaji].Ready || len(w.broken) != 0 || number(dig(d, "spec", "minReadySeconds")) != 0 {
		t.Fatalf("%v, ready %v, felt %v: %+v", d["spec"], in.Status.Clusters[0].Autoscale, w.broken, p.stage(stageDone))
	}
	kcp := p.wl.obj("/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/pc-p1/kamajicontrolplanes/" + plane)
	if wait || len(w.blind) != 0 || jsonOf(dig(kcp, "spec", "addons", "konnectivity", "agent", "extraArgs")) != `["`+agentFlag+`"]` {
		t.Errorf("dropped too late: %v; %v, %v", wait, w.blind, kcp["spec"])
	}
	if !slices.ContainsFunc(p.wl.patched, func(l string) bool { return strings.HasPrefix(l, plane+` {"minReadySeconds":0,"paused":true,`) }) {
		t.Error("the Deployment was not held")
	}
}

// A cluster whose new API servers do not start holds the next one for half an hour only. It is looked at all the same: when its
// setting is corrected the run finishes it. A Cancel meanwhile waits for the cluster in hand and starts no other.
func TestAStuckSwitchHoldsNoOtherControlPlane(t *testing.T) {
	for name, cancel := range map[string]bool{"corrected": false, "cancelled": true} {
		p := scaledPlatform(t, 1)
		w := p.etcd
		p.wl.put(dataStore, map[string]any{"spec": map[string]any{"endpoints": []any{etcdClient(etcdNS, 0), etcdClient(etcdNS, 1), etcdClient(etcdNS, 2)}}})
		w.requests = map[string]string{}
		for _, id := range []string{"pc-c-1", "pc-c-2", "pc-c-3"} {
			p.hosted(id, "0.2.0")
			w.requests["pc-p1/"+kamaji.ControlPlaneName(id)] = id
			w.tenant("pc-p1", kamaji.ControlPlaneName(id), 1, 1)
		}
		first := "pc-p1/" + kamaji.ControlPlaneName("pc-c-1")
		w.stuck[first] = true
		p.reach(stageDone)
		for range 10 {
			p.once()
		}
		if p.requests("pc-c-2") || !switching(p.wl.obj(planePath("pc-p1", kamaji.ControlPlaneName("pc-c-1")))) {
			t.Fatalf("%s: two at a time: %+v", name, p.stage(stageDone))
		}
		p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
			past := time.Now().Add(-requestsStall - time.Minute)
			run.Stages[len(run.Stages)-1].LastProgressAt = &past
		})
		if p.once(); !p.requests("pc-c-2") || item(p.stage(stageDone), "control-plane/pc-c-1").State != "stuck" {
			t.Fatalf("%s: the second does not begin: %+v", name, p.stage(stageDone))
		}
		if cancel {
			p.cancel()
		} else {
			delete(w.stuck, first)
		}
		end := p.until(40)
		run, in, _ := p.state.snapshot()
		if end != "complete" || len(w.broken) != 0 || p.requests("pc-c-3") == cancel || in.Status.Clusters[0].Autoscale[groupKamaji].Ready == cancel || !p.requests("pc-c-2") {
			t.Fatalf("%s: %s, felt %v: %+v", name, end, w.broken, p.stage(stageDone))
		}
		if s := p.stage(stageDone); cancel && (!strings.Contains(s.Message, "in 30 minutes: pc-c-1.") || !strings.Contains(s.Message, "1 were not begun, because the run was cancelled: pc-c-3.")) {
			t.Fatalf("%s: run %s: %+v", name, run.State, s)
		}
	}
}

// cutWhen ends the lease at the first write of the record once when says so.
func (p *platform) cutWhen(when func() bool) {
	p.jobs.loseWhen = func() bool {
		p.wl.mu.Lock()
		defer p.wl.mu.Unlock()
		return when()
	}
}

func (w *etcdWorld) deployment(ns, name string) map[string]any {
	return w.get("/apis/apps/v1/namespaces/" + ns + "/deployments/" + name)
}

// oneLook gives each acquisition of the run one look, and so a write of the record after each.
func oneLook(t *testing.T) {
	pause := lookPause
	lookPause = func(ctx context.Context, d time.Duration) error {
		if d == etcdLookEvery {
			return errors.New("the acquisition is over")
		}
		return ctx.Err()
	}
	t.Cleanup(func() { lookPause = pause })
}

// A run that is cut off while a cluster has two sets of API servers, or that ended there, finishes that cluster before any
// wave: Kamaji reports it as Unknown and Kubernetes as unavailable until then, and the gate behind the first wave would
// wait for it. Another cluster that is down still holds that gate.
func TestSwitchIsFinishedBeforeTheGates(t *testing.T) {
	const plane = "a-kamaji-cp"
	for name, again := range map[string]func(*platform){
		"a lost lease": func(p *platform) { p.lease() },
		"a Retry": func(p *platform) {
			p.lease()
			if end := p.overdue(stageWorkloadPlatform); !strings.HasPrefix(end, "fail:") {
				t.Fatalf("end %s", end)
			}
			p.start(t, "", "")
			p.upTo(stageWorkloadPlatform)
		},
	} {
		p, w := oneMember(t)
		oneLook(t)
		w.tenant("pc-a", plane, 3, 3)
		w.tenant("pc-b", "b-kamaji-cp", 1, 1)
		p.cutWhen(func() bool { return len(w.apiPods("pc-a", plane)) == 6 })
		p.until(40)
		if got := str(p.wl.obj(planePath("pc-a", plane)), "status", "kubernetesResources", "version", "status"); got != "Unknown" || !p.jobs.lost {
			t.Fatalf("%s: not cut off in the replacement: Kamaji says %s", name, got)
		}
		again(p)
		w.stuck["pc-b/b-kamaji-cp"] = true
		p.wl.put(planePath("pc-z", "z-kamaji-cp"), map[string]any{"metadata": map[string]any{"name": "z-kamaji-cp", "namespace": "pc-z"}, "spec": map[string]any{"dataStore": "other"}})
		p.until(20)
		if s := p.stage(stageWorkloadPlatform); s.Code != CodeTenantsUnhealthy || !strings.Contains(s.Message, "TenantControlPlane pc-z/z-kamaji-cp") || switching(w.get(planePath("pc-a", plane))) || len(w.apiPods("pc-a", plane)) != 3 {
			t.Fatalf("%s: %+v", name, s)
		}
		p.wl.drop(planePath("pc-z", "z-kamaji-cp"))
		delete(w.stuck, "pc-b/b-kamaji-cp")
		w.grown(t, p.until(99))
	}
}

// The hold is no timer: with two of three new API servers Ready for a day, no run that looks, and a second change of the
// template, the Deployment stops no old one.
func TestOldAPIServersOutlastAnOutage(t *testing.T) {
	p, w := oneMember(t)
	const plane = "a-kamaji-cp"
	w.tenant("pc-a", plane, 3, 3)
	w.now = 1 << 20
	before := w.apiPods("pc-a", plane)
	w.partly = map[string]int{"pc-a/" + plane: 2}
	p.until(5)
	if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "2 of 3 new pods are Ready; the old ones serve") {
		t.Fatalf("%+v", s)
	}
	kcp := p.wl.obj("/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/pc-a/kamajicontrolplanes/" + plane)
	args := dig(kcp, "spec", "apiServer", "extraArgs")
	for i, change := range []any{args, []any{shutdownFlag, "--v=4"}, args} {
		kcp["spec"].(map[string]any)["apiServer"].(map[string]any)["extraArgs"] = change
		if i == 2 { // the machine is back, and still no run looks
			delete(w.partly, "pc-a/"+plane)
		}
		w.now += 86400
		p.wl.mu.Lock()
		for range 30 {
			w.tick()
		}
		w.now += 86400
		for range 30 {
			w.tick()
		}
		p.wl.mu.Unlock()
		for _, path := range before {
			if pod := p.wl.obj(path); condition(pod, "Ready") != "True" || str(pod, "metadata", "labels", kamajiName) != plane {
				t.Fatalf("after a day an old API server is gone: %v, felt %v", pod, w.broken)
			}
		}
	}
	w.grown(t, p.until(40))
}

// Wherever a run stops: after any of its writes the customer changes a setting, no run looks for a day, and no API server stops
// that its Service names. The run that comes back takes the change into the same replacement. Once the Deployment has its own
// fields back the replacement is over, and a change is Kamaji's to roll out.
func TestNothingMovesWithoutARun(t *testing.T) {
	const plane = "a-kamaji-cp"
	places := 0
	for n := 0; ; n++ {
		p, w := oneMember(t)
		w.tenant("pc-a", plane, 3, 3)
		tick, begun, cut := p.wl.tick, 0, false
		p.wl.tick = func() {
			if begun == 0 && switching(w.get(planePath("pc-a", plane))) {
				begun = len(p.wl.writes)
			}
			over := slices.ContainsFunc(p.wl.patched, func(l string) bool { return strings.HasPrefix(l, plane+" ") && strings.Contains(l, `"paused":null`) })
			if begun > 0 && !cut && !over && len(p.wl.writes) >= begun+n {
				cut = true
				w.arguments("pc-a", plane, shutdownFlag, "--v=4")
				for range 2 {
					w.now += 86400
					for range 40 {
						tick()
					}
				}
			}
			tick()
		}
		end := p.until(60)
		if !cut { // the replacement has fewer writes
			break
		}
		places++
		if w.grown(t, end); t.Failed() {
			t.Fatalf("stopped after write %d: %v", n, p.wl.writes[begun:begun+n])
		}
	}
	if places < 8 {
		t.Fatalf("only %d places to stop", places)
	}
}

// A look of Kamaji that began before its pause writes the Service's selector for all pods again, in the moment the new pods are
// the only ones it names: the run sees it before the old ones go.
func TestSwitchSeesALateWriteOfTheService(t *testing.T) {
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 3, 3)
	pause, late := lookPause, 0
	t.Cleanup(func() { lookPause = pause })
	lookPause = func(ctx context.Context, d time.Duration) error {
		if d == leaveWait && late < 3 {
			late++
			p.wl.mu.Lock()
			w.get(seedNS + "pc-a/services/a-kamaji-cp")["spec"] = map[string]any{"selector": map[string]any{kamajiName: "a-kamaji-cp"}}
			w.tick()
			p.wl.mu.Unlock()
		}
		return pause(ctx, d)
	}
	if w.grown(t, p.until(40)); late != 3 {
		t.Fatalf("%d late writes", late)
	}
}

// remove deletes a tenant's control plane as its owner does: it stays until Kamaji has finished.
func (w *etcdWorld) remove(ns, name string) {
	w.p.wl.obj(planePath(ns, name))["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-23T10:00:00Z"
}

// A cluster that is deleted while a run holds it paused is let go, during the run and at a Retry, and holds nobody.
func TestADeletedClusterIsNotKeptPaused(t *testing.T) {
	p, w := oneMember(t)
	for _, n := range []string{"a", "b", "c"} {
		w.tenant("pc-"+n, n+"-kamaji-cp", 1, 1)
	}
	w.stuck["pc-a/a-kamaji-cp"] = true
	p.until(5)
	w.remove("pc-b", "b-kamaji-cp")
	p.until(1)
	if p.wl.obj(planePath("pc-b", "b-kamaji-cp")) != nil || !slices.Equal(p.record().Paused, []string{"pc-a/a-kamaji-cp", "pc-c/c-kamaji-cp"}) {
		t.Fatalf("in the run: %v, paused %v", p.wl.obj(planePath("pc-b", "b-kamaji-cp")), p.record().Paused)
	}
	if end := p.overdue(stageWorkloadPlatform); end != "fail:"+CodeTenantsUnhealthy {
		t.Fatalf("end %s", end)
	}
	w.remove("pc-c", "c-kamaji-cp")
	delete(w.stuck, "pc-a/a-kamaji-cp")
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
	w.grown(t, p.until(40))
	if p.wl.obj(planePath("pc-c", "c-kamaji-cp")) != nil {
		t.Error("the cluster is still being deleted after the Retry")
	}
}

// Sandboxes are switched off, or the platform is removed, after a run stopped with the sandbox cluster paused: the stage
// that waits for its deletion lets it go.
func TestTheSandboxClusterIsNotKeptPaused(t *testing.T) {
	for _, kind := range []string{RunApply, RunRemove} {
		p := sandboxPlatform(t, kind, separateSandbox())
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
			in.Status.Sandbox = &SandboxStatus{Placement: SandboxSeparate}
			in.Status.Etcd = &EtcdStatus{Members: 3, Existing: true, Paused: []string{"pc-sandbox/pc-sandbox-kamaji-cp"}}
			if kind == RunApply {
				in.Spec.Sandbox = nil
			}
		})
		path := planePath("pc-sandbox", "pc-sandbox-kamaji-cp")
		p.wl.put(path, map[string]any{"metadata": map[string]any{"name": "pc-sandbox-kamaji-cp", "namespace": "pc-sandbox", "deletionTimestamp": "2026-12-23T10:00:00Z",
			"annotations": map[string]any{kamajiPaused: "true", etcdPausedMark: "paused"}}})
		app := meta(SandboxClusterName, nil)
		app["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-23T10:00:00Z"
		p.seed.put(appsPath+SandboxClusterName, app)
		p.only(map[string]string{RunApply: stageCluster, RunRemove: StageRemoveCluster}[kind])
		if end := p.once(); !strings.HasPrefix(end, "defer:") {
			t.Fatalf("%s: %s: %+v", kind, end, p.run())
		}
		if o := p.wl.obj(path); annotated(o, kamajiPaused) || annotated(o, etcdPausedMark) || len(p.record().Paused) != 0 {
			t.Errorf("%s: the sandbox cluster stays paused: %v, %v", kind, o["metadata"], p.record().Paused)
		}
	}
}

func (p *platform) run() []Stage {
	run, _, _ := p.state.snapshot()
	return run.Stages
}

// The record names the clusters that are paused at every moment a run can end: also when the pause of the next one is
// refused, and when a Cancel comes between two.
func TestThePausedClustersAreNamed(t *testing.T) {
	p, w := oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 1, 1)
	w.tenant("pc-b", "b-kamaji-cp", 1, 1)
	p.wl.refuse = map[string]denial{"PATCH " + planePath("pc-b", "b-kamaji-cp"): {422, "no"}}
	end := p.until(10)
	run, in, _ := p.state.snapshot()
	if !strings.HasPrefix(end, "fail:") || !slices.Equal(in.Status.Etcd.Paused, []string{"pc-a/a-kamaji-cp"}) || !strings.Contains(run.Message, "until Retry: pc-a/a-kamaji-cp.") {
		t.Fatalf("a refused pause: %s, paused %v: %s", end, in.Status.Etcd.Paused, run.Message)
	}
	p.wl.refuse = nil
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
	w.grown(t, p.until(40))

	p, w = oneMember(t)
	w.tenant("pc-a", "a-kamaji-cp", 1, 1)
	w.tenant("pc-b", "b-kamaji-cp", 1, 1)
	p.cutWhen(func() bool {
		if annotated(w.get(planePath("pc-a", "a-kamaji-cp")), kamajiPaused) {
			p.cancel()
		}
		return false
	})
	end = p.until(10)
	run, in, _ = p.state.snapshot()
	if end != "complete" || run.State != RunCancelled || !slices.Equal(in.Status.Etcd.Paused, []string{"pc-a/a-kamaji-cp"}) || annotated(p.wl.obj(planePath("pc-b", "b-kamaji-cp")), kamajiPaused) {
		t.Fatalf("a Cancel between two: %s, run %s, paused %v", end, run.State, in.Status.Etcd.Paused)
	}
	in.Status.Etcd.Paused = []string{"pc-sandbox/pc-sandbox-kamaji-cp"}
	if note := in.pausedNote(nil); !strings.Contains(note, "pc-sandbox is the platform's own cluster for sandboxes") {
		t.Error(note)
	}
	in.Status.Etcd.Paused = nil // thirty of them, each by its name
	for i := range 30 {
		in.Status.Etcd.Paused = append(in.Status.Etcd.Paused, fmt.Sprintf("pc-customer-%02d/pc-c-0a1b2c3d-kamaji-cp", i))
	}
	for _, name := range in.Status.Etcd.Paused {
		if !strings.Contains(in.pausedNote(nil), name) {
			t.Errorf("%s is not named", name)
		}
	}
}

// arguments is a customer's change of a cluster's API server arguments.
func (w *etcdWorld) arguments(ns, name string, args ...any) {
	kcp := w.get("/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/" + ns + "/kamajicontrolplanes/" + name)
	kcp["spec"].(map[string]any)["apiServer"] = map[string]any{"extraArgs": args}
}

// New API servers that cannot start with a customer's setting hold the run. Once the setting is corrected the Retry goes
// on with the new template: also when the setting was wrong before the run came, and the first replacement hung already.
func TestRetryTakesACorrectedSetting(t *testing.T) {
	const plane, wrong = "a-kamaji-cp", "--oidc-issuer-url=http://id.example"
	for name, before := range map[string]bool{"in the run": false, "before it": true} {
		p, w := oneMember(t)
		w.bad = "=http://id"
		w.tenant("pc-a", plane, 3, 3, "--v=2")
		p.wl.mu.Lock()
		if w.arguments("pc-a", plane, wrong); before {
			for range 20 {
				w.tick()
			}
		} else {
			w.get(planePath("pc-a", plane))["metadata"].(map[string]any)["annotations"] = map[string]any{kamajiPaused: "true", etcdPausedMark: "paused"}
		}
		p.wl.mu.Unlock()
		p.until(5)
		if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "0 of 3 new pods are Ready; the old ones serve") {
			t.Fatalf("%s: %+v", name, s)
		}
		if end := p.overdue(stageWorkloadPlatform); end != "fail:"+CodeTenantsUnhealthy {
			t.Fatalf("%s: end %s", name, end)
		}
		w.older(2 * startWait)
		w.arguments("pc-a", plane, "--oidc-issuer-url=https://id.example")
		p.start(t, "", "")
		p.upTo(stageWorkloadPlatform)
		w.grown(t, p.until(40))
	}
}

// asTheyLeave runs fn once, right after a run made the Service of pc-a name the new API servers alone.
func (w *etcdWorld) asTheyLeave(fn func()) {
	tick, done, old := w.p.wl.tick, false, str(w.get(w.apiPods("pc-a", "a-kamaji-cp")[0]), "metadata", "labels", podHash)
	w.p.wl.tick = func() {
		if h := str(w.get(seedNS+"pc-a/services/a-kamaji-cp"), "spec", "selector", podHash); !done && h != "" && h != old {
			done = true
			fn()
		}
		tick()
	}
}

// A second change of the template comes while two of three new API servers are Ready and in the Service, or in the moment in
// which the old ones leave it. The run takes it into the same replacement, and stops none that its Service names.
func TestSwitchTakesASecondChange(t *testing.T) {
	const plane = "a-kamaji-cp"
	for name, when := range map[string]func(*platform, *etcdWorld){
		"two of three": func(p *platform, w *etcdWorld) {
			w.partly = map[string]int{"pc-a/" + plane: 2}
			p.until(5)
			if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "2 of 3 new pods are Ready") {
				t.Fatalf("%+v", s)
			}
			w.partly = nil
			w.older(2 * startWait)
			w.arguments("pc-a", plane, shutdownFlag, "--v=4")
		},
		"two of three, and the old ones away": func(p *platform, w *etcdWorld) {
			old := w.apiPods("pc-a", plane)
			w.partly = map[string]int{"pc-a/" + plane: 2}
			p.until(5)
			for _, path := range old {
				w.get(path)["status"] = map[string]any{"never": true}
			}
			w.partly = nil
			w.arguments("pc-a", plane, shutdownFlag, "--v=4")
			p.until(1) // until a run looks the Service names the old ones, and so nobody
			if len(w.broken) != 1 || !strings.Contains(w.broken[0], "has no API server in its Service") {
				t.Fatal(w.broken)
			}
			w.broken = nil
		},
		"as the old ones leave": func(p *platform, w *etcdWorld) {
			w.asTheyLeave(func() { w.arguments("pc-a", plane, shutdownFlag, "--v=4") })
		},
		"as the old ones leave, and a third one": func(p *platform, w *etcdWorld) {
			w.asTheyLeave(func() {
				w.arguments("pc-a", plane, shutdownFlag, "--v=3")
				w.partly = map[string]int{"pc-a/" + plane: 2}
			})
			p.until(5)
			if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "2 of 3 new pods are Ready") || !strings.Contains(jsonOf(w.deployment("pc-a", plane)), "--v=3") {
				t.Fatalf("%+v", s)
			}
			w.partly = nil
			w.older(2 * startWait)
			w.arguments("pc-a", plane, shutdownFlag, "--v=4")
		},
	} {
		p, w := oneMember(t)
		w.tenant("pc-a", plane, 3, 3)
		when(p, w)
		w.grown(t, p.until(40))
		for _, path := range w.apiPods("pc-a", plane) {
			if !strings.Contains(jsonOf(w.get(path)["spec"]), "--v=4") {
				t.Errorf("%s: an API server runs without the second change", name)
			}
		}
	}
}

// switchLook is one look of the switch at a Deployment that carries what is asked for.
func (p *platform) switchLook(t *testing.T, ns, name string) func() error {
	run, in, sec := p.state.snapshot()
	x := &acq{r: p.r, j: p.job, lost: func() bool { return false }, run: run, in: in, sec: sec, runID: run.ID, si: slices.IndexFunc(run.Stages, func(s Stage) bool { return s.ID == stageWorkloadPlatform })}
	_, wl := RollClients(t.Context(), in, sec)
	return func() error {
		return x.switchControlPlane(t.Context(), wl, ns, name, func(context.Context) error { return nil }, func(map[string]any) bool { return true })
	}
}

// A control plane that an operator paused is left as it is, with the pause.
func TestSwitchLeavesAPausedClusterAlone(t *testing.T) {
	const plane = "a-kamaji-cp"
	p, w := oneMember(t)
	w.tenant("pc-a", plane, 3, 3)
	p.wl.obj(planePath("pc-a", plane))["metadata"].(map[string]any)["annotations"] = map[string]any{kamajiPaused: "by hand"}
	writes := len(p.wl.writes)
	if err := p.switchLook(t, "pc-a", plane)(); !isWait(err) || !strings.Contains(err.Error(), "somebody paused it") || len(p.wl.writes) != writes {
		t.Fatalf("%v, wrote %v", err, p.wl.writes[writes:])
	}
}

// Two of three new API servers are Ready and no older one is: they are the ones that serve, and are not held, because a
// Deployment stops held ones first when its template changes once more.
func TestSwitchDoesNotHoldTheOnlyOnesThatServe(t *testing.T) {
	const plane = "a-kamaji-cp"
	p, w := oneMember(t)
	w.tenant("pc-a", plane, 3, 3)
	old := w.apiPods("pc-a", plane)
	w.partly = map[string]int{"pc-a/" + plane: 2}
	p.wl.mu.Lock()
	for _, path := range old {
		w.get(path)["status"] = map[string]any{"never": true}
	}
	w.arguments("pc-a", plane, "--v=4")
	for range 20 {
		w.tick()
	}
	p.wl.mu.Unlock()
	if err := p.switchLook(t, "pc-a", plane)(); !isWait(err) || !strings.Contains(err.Error(), "2 of 3") {
		t.Fatal(err)
	}
	if d := w.deployment("pc-a", plane); dig(d, "spec", "paused") != true || minReady(d) != 0 {
		t.Fatalf("%v", d["spec"])
	}
}

// A replacement that Kamaji had begun by itself when the run came: the old API servers do not go with its last Ready pod.
func TestSwitchTakesOverAReplacementOnItsWay(t *testing.T) {
	const plane = "a-kamaji-cp"
	p, w := oneMember(t)
	oneLook(t)
	w.tenant("pc-a", plane, 3, 3)
	w.partly = map[string]int{"pc-a/" + plane: 0}
	p.wl.mu.Lock()
	w.arguments("pc-a", plane, "--v=4")
	for range 20 {
		w.tick()
	}
	p.wl.mu.Unlock()
	if n := len(w.apiPods("pc-a", plane)); n != 6 {
		t.Fatalf("%d API servers", n)
	}
	look := p.switchLook(t, "pc-a", plane)
	if err := look(); !isWait(err) || !strings.Contains(err.Error(), "0 of 3") {
		t.Fatal(err)
	}
	w.partly = nil
	for range 20 {
		if err := look(); err == nil {
			break
		} else if !isWait(err) {
			t.Fatal(err)
		}
	}
	if len(w.broken) != 0 || len(w.apiPods("pc-a", plane)) != 3 || switching(w.get(planePath("pc-a", plane))) {
		t.Errorf("felt %v, %d API servers", w.broken, len(w.apiPods("pc-a", plane)))
	}
}

// Webhooks, aggregated APIs and exec go through konnectivity: no new connection comes to an API server that has no agent yet, with
// three replicas or one. A cluster without machines has no agent, and one whose agents do not find the new API servers
// is not waited for longer than startWait.
func TestSwitchWaitsForTheAgents(t *testing.T) {
	const plane = "a-kamaji-cp"
	for _, replicas := range []int{1, 3} {
		p, w := oneMember(t)
		w.tenant("pc-a", plane, replicas, replicas)
		w.grown(t, p.until(40))
		kcp := p.wl.obj("/apis/controlplane.cluster.x-k8s.io/v1alpha2/namespaces/pc-a/kamajicontrolplanes/" + plane)
		if got := jsonOf(dig(kcp, "spec", "addons")); len(w.blind) != 0 || got != `{"konnectivity":{"agent":{"extraArgs":["`+agentFlag+`"]}}}` {
			t.Errorf("%d replicas: %v, addons %s", replicas, w.blind, got)
		}
		if o := p.wl.obj("/apis/discovery.k8s.io/v1/namespaces/pc-a/endpointslices/" + plane + agentSlice); o != nil {
			t.Errorf("%d replicas: the slice for the agents is left", replicas)
		}
	}
	p, w := oneMember(t)
	w.noAgents = true
	w.tenant("pc-a", plane, 3, 3)
	w.grown(t, p.until(40))

	p, w = oneMember(t)
	w.tenant("pc-a", plane, 3, 3)
	w.noAgents = true // the ones that are connected stay, and no other server is found
	p.until(5)
	if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "waiting until the konnectivity agents of the cluster have found them") || len(w.apiPods("pc-a", plane)) != 6 {
		t.Fatalf("%+v", s)
	}
	w.older(2 * startWait)
	w.grown(t, p.until(40))
}

// A question for the agents that does not get to the konnectivity server is no answer: the run asks again, and gives up only
// after startWait.
func TestSwitchAsksForTheAgentsAgain(t *testing.T) {
	const plane = "a-kamaji-cp"
	p, w := oneMember(t)
	w.tenant("pc-a", plane, 3, 3)
	w.mute = 1 << 20
	p.until(5)
	if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "does not say: kubernetes api: 404") || len(w.apiPods("pc-a", plane)) != 6 || len(w.blind) != 0 {
		t.Fatalf("%v: %+v", w.blind, s)
	}
	w.mute = 9
	if w.grown(t, p.until(40)); w.mute != 0 || len(w.blind) != 0 {
		t.Errorf("%d left, %v", w.mute, w.blind)
	}

	p, w = oneMember(t)
	w.tenant("pc-a", plane, 3, 3)
	w.mute = 1 << 20
	p.until(5)
	w.older(2 * startWait)
	w.grown(t, p.until(40))
}

// The new API servers got Ready while no run looked, or took longer than startWait for it: the agents have their time all the same.
func TestTheAgentsHaveTheirTimeAfterAPause(t *testing.T) {
	const plane = "a-kamaji-cp"
	p, w := oneMember(t)
	oneLook(t)
	w.tenant("pc-a", plane, 3, 3)
	p.cutWhen(func() bool { return len(w.apiPods("pc-a", plane)) == 6 })
	p.until(40)
	if !p.jobs.lost {
		t.Fatal("not cut off in the replacement")
	}
	w.older(2 * startWait)
	p.lease()
	if w.grown(t, p.until(99)); len(w.blind) != 0 {
		t.Error(w.blind)
	}
}

// An evicted API server stays listed after its ReplicaSet has made another: nobody waits for it, and it is no server.
func TestSwitchDoesNotCountAnEvictedPod(t *testing.T) {
	const plane = "a-kamaji-cp"
	p, w := oneMember(t)
	w.tenant("pc-a", plane, 3, 3)
	old := w.get(w.apiPods("pc-a", plane)[0])
	p.wl.put(seedNS+"pc-a/pods/evicted", map[string]any{"metadata": map[string]any{"name": "evicted", "namespace": "pc-a", "uid": "evicted", "labels": dig(old, "metadata", "labels")},
		"spec": old["spec"], "status": map[string]any{"phase": "Failed", "reason": "Evicted"}})
	end := p.until(40)
	if p.wl.obj(seedNS+"pc-a/pods/evicted") == nil {
		t.Fatal("the fake deleted it")
	}
	p.wl.drop(seedNS + "pc-a/pods/evicted")
	w.grown(t, end)
}

// Something takes the change back while the new API servers are Ready and the Service still names the old ones: the hold stays
// until those have left it.
func TestSwitchKeepsTheHoldWhenTheChangeIsDropped(t *testing.T) {
	const plane = "a-kamaji-cp"
	p, w := oneMember(t)
	oneLook(t)
	w.tenant("pc-a", plane, 3, 3)
	w.arguments("pc-a", plane, "--v=4")
	run, in, sec := p.state.snapshot()
	x := &acq{r: p.r, j: p.job, lost: func() bool { return false }, run: run, in: in, sec: sec, runID: run.ID, si: slices.IndexFunc(run.Stages, func(s Stage) bool { return s.ID == stageWorkloadPlatform })}
	_, wl := RollClients(t.Context(), in, sec)
	dropped := false
	for range 60 {
		err := x.switchControlPlane(t.Context(), wl, "pc-a", plane, func(context.Context) error { return nil }, func(d map[string]any) bool {
			if ready := len(w.apiPods("pc-a", plane)) == 6 && number(dig(d, "status", "readyReplicas")) == 6; ready && !dropped {
				dropped = true
				return false
			}
			return strings.Contains(jsonOf(d), "--v=4")
		})
		if err == nil {
			break
		}
		if !isWait(err) {
			t.Fatal(err)
		}
	}
	if !dropped || len(w.broken) != 0 || len(w.apiPods("pc-a", plane)) != 3 || switching(w.get(planePath("pc-a", plane))) {
		t.Errorf("dropped %v, felt %v, %d API servers", dropped, w.broken, len(w.apiPods("pc-a", plane)))
	}
}

// Two corrections while no older API server is left and each new set gets two of three Ready: the Service names the newest
// of them before the Deployment stops the ones before.
func TestSwitchKeepsTheNewestThatServe(t *testing.T) {
	const plane = "a-kamaji-cp"
	p, w := oneMember(t)
	w.tenant("pc-a", plane, 3, 3)
	old := w.apiPods("pc-a", plane)
	w.partly = map[string]int{"pc-a/" + plane: 2}
	p.until(5)
	p.wl.mu.Lock()
	for _, path := range old {
		w.get(path)["status"] = map[string]any{"never": true}
	}
	p.wl.mu.Unlock()
	p.until(1) // until a run looks the Service names the old ones, and so nobody
	if len(w.broken) != 1 || dig(w.get(seedNS+"pc-a/services/"+plane), "spec", "selector", podHash) != nil {
		t.Fatalf("the Service still names the ones that are away; felt %v", w.broken)
	}
	w.broken = nil
	for _, v := range []string{"--v=3", "--v=4", "--v=5"} {
		w.older(2 * startWait)
		w.arguments("pc-a", plane, shutdownFlag, v)
		p.until(5)
		if s := p.stage(stageWorkloadPlatform); !strings.Contains(s.Message, "2 of 3 new pods are Ready") || !strings.Contains(jsonOf(w.deployment("pc-a", plane)), v) {
			t.Fatalf("%s: %+v", v, s)
		}
	}
	w.partly = nil
	w.grown(t, p.until(40))
}

// What a run finds gone in the middle of a replacement: the Service, which Kamaji makes again, and the Deployment, in whose place
// somebody else's stands. That one is not written to.
func TestSwitchOutlastsWhatIsGone(t *testing.T) {
	const plane = "a-kamaji-cp"
	const deployment = "/apis/apps/v1/namespaces/pc-a/deployments/" + plane
	p, w := oneMember(t)
	w.tenant("pc-a", plane, 3, 3)
	w.partly = map[string]int{"pc-a/" + plane: 2}
	p.until(5)
	p.wl.drop(seedNS + "pc-a/services/" + plane)
	p.until(1)
	if p.wl.obj(seedNS+"pc-a/services/"+plane) == nil {
		t.Fatalf("Kamaji did not get the cluster to make its Service: %+v", p.stage(stageWorkloadPlatform))
	}
	w.partly, w.broken = nil, nil
	w.grown(t, p.until(40))

	p, w = oneMember(t)
	w.tenant("pc-a", plane, 3, 3)
	w.stuck["pc-a/"+plane] = true
	p.until(5)
	other := w.deployment("pc-a", plane)
	other["metadata"].(map[string]any)["ownerReferences"] = nil
	from := len(p.wl.writes)
	_ = p.switchLook(t, "pc-a", plane)()
	if writes := p.wl.writes[from:]; slices.Contains(writes, "PATCH "+deployment) || annotated(w.get(planePath("pc-a", plane)), kamajiPaused) {
		t.Errorf("wrote %v", writes)
	}
}

// A cluster is deleted while the autoscaler's change has Kamaji paused: it is let go.
func TestControlPlaneRequestsLetADeletedClusterGo(t *testing.T) {
	p := scaledPlatform(t, 1)
	const id = "pc-c-9"
	plane := kamaji.ControlPlaneName(id)
	p.hosted(id, "0.2.0")
	w := p.etcd
	p.wl.put(dataStore, map[string]any{"spec": map[string]any{"endpoints": []any{etcdClient(etcdNS, 0), etcdClient(etcdNS, 1), etcdClient(etcdNS, 2)}}})
	w.requests = map[string]string{"pc-p1/" + plane: id}
	w.tenant("pc-p1", plane, 3, 3)
	w.stuck["pc-p1/"+plane] = true
	p.reach(stageDone)
	for range 9 {
		p.once()
	}
	if o := p.wl.obj(planePath("pc-p1", plane)); !annotated(o, kamajiPaused) {
		t.Fatalf("not in the middle: %v", o["metadata"])
	}
	w.remove("pc-p1", plane)
	p.wl.obj(appsPath + id)["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-23T10:00:00Z"
	p.once()
	p.once()
	if o := p.wl.obj(planePath("pc-p1", plane)); annotated(o, kamajiPaused) || annotated(o, etcdPausedMark) {
		t.Errorf("Kamaji does not get it back: %v", o["metadata"])
	}
}
