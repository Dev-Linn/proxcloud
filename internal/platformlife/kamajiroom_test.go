package platformlife

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	kamajiApp = "pc-platform-kamaji"
	kamajiOld = kamajiApp + "@26.11.2-edge"
	kamajiNew = kamajiApp + "@26.12.4-edge"
)

// kamajiLimits are the limits the Application of Kamaji names, "<cpu> <memory>".
func (p *platform) kamajiLimits() string {
	limits := dig(p.seed.obj(appsPath+kamajiApp), "spec", "source", "helm", "valuesObject", "resources", "limits")
	cpu, _ := dig(limits, "cpu").(string)
	memory, _ := dig(limits, "memory").(string)
	return cpu + " " + memory
}

// kamajiApplies are the applies of Kamaji's Application since the run started.
func (p *platform) kamajiApplies() []string {
	return slices.DeleteFunc(p.appliedRevisions(), func(s string) bool { return !strings.HasPrefix(s, kamajiApp+"@") })
}

// setKamajiLimits is somebody's edit of the installed Application.
func (p *platform) setKamajiLimits(limits map[string]any) {
	p.seed.mu.Lock()
	defer p.seed.mu.Unlock()
	app := p.seed.objs[appsPath+kamajiApp]
	app["spec"] = mergePatch(app["spec"], map[string]any{"source": map[string]any{"helm": map[string]any{"valuesObject": map[string]any{
		"resources": map[string]any{"limits": limits}}}}})
	source := dig(app, "spec", "source")
	app["status"] = map[string]any{"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "Synced", "comparedTo": map[string]any{"source": source}},
		"operationState": map[string]any{"phase": "Succeeded", "syncResult": map[string]any{"source": source}}}
}

// timeOut ends the wait of stage 9.
func (p *platform) timeOut(t *testing.T) {
	t.Helper()
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
		for i := range run.Stages {
			if past := time.Now().Add(-time.Second); run.Stages[i].ID == stageWorkloadPlatform {
				run.Stages[i].Deadline = &past
			}
		}
	})
	if end := p.once(); !strings.HasPrefix(end, "fail:") {
		t.Fatalf("after the deadline: %s", end)
	}
}

func (p *platform) retry(t *testing.T) {
	t.Helper()
	p.start(t, "", "")
	p.upTo(stageWorkloadPlatform)
}

// waitsForRoom makes one look, which must wait for the installed controller with nothing after it begun.
func (p *platform) waitsForRoom(t *testing.T, what string) {
	t.Helper()
	end, s := p.once(), p.stage(stageWorkloadPlatform)
	_, in, _ := p.state.snapshot()
	if end != "defer:waiting_workload_platform" || s.Code != CodeComponentUnhealthy || in.Status.TenantsDownBefore != nil || len(p.etcd.asked) != 0 ||
		!strings.Contains(s.Message, "Waiting for the installed Kamaji controller (26.11.2-edge)") || !strings.Contains(s.Message, "Deployment kamaji-system/kamaji: 0 of 1 replicas available") {
		t.Fatalf("%s: end %s, note %v, etcd asked %v: %+v", what, end, in.Status.TenantsDownBefore, p.etcd.asked, s)
	}
}

// The controller of 0.16.1 restarts in a loop with the limits of its chart. The run gives it the limits of the target
// before it notes the tenants or looks at etcd, once, and changes nothing else of its Application.
func TestUpgradeGivesTheInstalledKamajiRoom(t *testing.T) {
	p, w := oneMember(t)
	tenants{p}.kamaji(0)
	installed := p.seed.obj(appsPath + kamajiApp)
	p.waitsForRoom(t, "the first look")
	p.waitsForRoom(t, "the second look")
	if got := p.appliedRevisions(); !slices.Equal(got, []string{kamajiOld}) {
		t.Fatalf("applied %v", got)
	}
	app := p.seed.obj(appsPath + kamajiApp)
	values := maps.Clone(dig(app, "spec", "source", "helm", "valuesObject").(map[string]any))
	if got := p.kamajiLimits(); got != "1 1Gi" || dig(values, "resources", "requests", "memory") != "128Mi" {
		t.Fatalf("resources %v", values["resources"])
	}
	delete(values, "resources")
	if !sameJSON(values, dig(installed, "spec", "source", "helm", "valuesObject")) || !sameJSON(dig(app, "spec", "syncPolicy"), dig(installed, "spec", "syncPolicy")) ||
		!sameJSON(dig(app, "metadata", "labels"), dig(installed, "metadata", "labels")) {
		t.Fatalf("more than the resources changed:\n%s\n%s", jsonOf(installed), jsonOf(app))
	}
	// The old pod can still answer while ArgoCD has not synced.
	tenants{p}.kamaji(1)
	p.seed.mu.Lock()
	status := app["status"]
	app["status"] = map[string]any{"sync": map[string]any{"status": "OutOfSync"}, "health": map[string]any{"status": "Healthy"}}
	p.seed.mu.Unlock()
	if end, s := p.once(), p.stage(stageWorkloadPlatform); end != "defer:waiting_workload_platform" || !strings.Contains(s.Message, kamajiApp+" is OutOfSync/Healthy") {
		t.Fatalf("before the sync: %s: %+v", end, s)
	}
	p.seed.mu.Lock()
	app["status"] = status
	p.seed.mu.Unlock()
	w.grown(t, p.until(30))
	got := p.kamajiApplies()
	if got[0] != kamajiOld || slices.Contains(got[1:], kamajiOld) || !slices.Contains(got, kamajiNew) {
		t.Errorf("applied %v", got)
	}
	if app := p.seed.obj(appsPath + kamajiApp); p.kamajiLimits() != "1 1Gi" || str(app, "metadata", "annotations", roomAnnotation) != "" {
		t.Errorf("the Application at the end: %s", jsonOf(app))
	}
}

// A Retry, also after a Cancel, writes nothing again and waits for the controller as the first run did: without that it
// would note the controller as down before the upgrade.
func TestKamajiRoomSurvivesARetryAndACancel(t *testing.T) {
	p, w := oneMember(t)
	tenants{p}.kamaji(0)
	p.waitsForRoom(t, "the first run")
	p.timeOut(t)
	p.retry(t)
	p.waitsForRoom(t, "Retry")
	p.cancel()
	p.once()
	if run, _, _ := p.state.snapshot(); run.State != RunCancelled {
		t.Fatalf("the cancelled run is %s", run.State)
	}
	p.retry(t)
	p.waitsForRoom(t, "after the Cancel")
	if got := p.kamajiApplies(); len(got) != 0 {
		t.Fatalf("applied again: %v", got)
	}
	tenants{p}.kamaji(1)
	w.grown(t, p.until(30))
	if got := p.kamajiApplies(); slices.Contains(got, kamajiOld) {
		t.Errorf("applied %v", got)
	}
}

// The swap of the provider's image ends the look between the controller seen available and the note of the tenants. A
// controller that goes down there again was not down before the upgrade: the run waits for it before etcd.
func TestKamajiThatGoesDownAgainIsNotNotedAsDownBefore(t *testing.T) {
	for name, noted := range map[string][]string{"no note yet": nil, "noted by an earlier upgrade": {"Operator kamaji-system/kamaji (0 of 1 replicas available)", "Tenant pc-gone/one (no API)"}} {
		t.Run(name, func(t *testing.T) { kamajiGoesDownAgain(t, noted) })
	}
}

func kamajiGoesDownAgain(t *testing.T, noted []string) {
	p, w := oneMember(t)
	p.wl.put(capmoxPath, capmoxDeployment(capmoxUpstream))
	tenants{p}.kamaji(0)
	p.waitsForRoom(t, "the first look")
	kept := 0
	if noted != nil {
		at := time.Now().UTC()
		run, in, sec := p.state.get()
		in.Status.TenantsDownBefore, in.Status.TenantsBaselineAt = &noted, &at
		p.state.put(run, in, sec)
		kept = 1
	}
	tenants{p}.kamaji(1)
	if end, s := p.once(), p.stage(stageWorkloadPlatform); end != "defer:waiting_workload_platform" || s.Code != CodeCAPMOXSwapFailed || !p.receipt(stageWorkloadPlatform).KamajiRoom {
		t.Fatalf("the swap: end %s: %+v", end, s)
	}
	tenants{p}.kamaji(0)
	capmoxRolls(p.wl)
	end, s := p.until(5), p.stage(stageWorkloadPlatform)
	_, in, _ := p.state.snapshot()
	if end != "defer:waiting_workload_platform" || s.Code != CodeTenantsUnhealthy || !strings.Contains(s.Message, "Operator kamaji-system/kamaji (0 of 1 replicas available)") ||
		in.Status.TenantsDownBefore == nil || len(*in.Status.TenantsDownBefore) != kept || len(p.etcd.asked) != 0 {
		t.Fatalf("end %s, note %v, etcd asked %v: %+v", end, in.Status.TenantsDownBefore, p.etcd.asked, s)
	}
	p.cancel()
	p.once()
	if run, _, _ := p.state.snapshot(); run.State != RunCancelled {
		t.Fatalf("the cancelled run is %s", run.State)
	}
	p.retry(t)
	if end, s := p.once(), p.stage(stageWorkloadPlatform); end != "defer:waiting_workload_platform" || !strings.Contains(s.Message, "Waiting for the installed Kamaji controller") || len(p.etcd.asked) != 0 {
		t.Fatalf("Retry: end %s, etcd asked %v: %+v", end, p.etcd.asked, s)
	}
	tenants{p}.kamaji(1)
	w.grown(t, p.until(30))
}

// Once the wave has moved Kamaji no run puts the old chart back, whatever the new controller does.
func TestKamajiRoomNeverGoesBack(t *testing.T) {
	p, _ := oneMember(t)
	p.seed.unsynced["pc-platform-platform"] = true // of the same wave
	p.seed.objs[appsPath+"pc-platform-platform"]["status"] = map[string]any{"sync": map[string]any{"status": "OutOfSync"}}
	if end := p.until(30); end != "defer:waiting_workload_platform" || !slices.Contains(p.kamajiApplies(), kamajiNew) {
		t.Fatalf("end %s, applied %v: %+v", end, p.kamajiApplies(), p.stage(stageWorkloadPlatform))
	}
	p.timeOut(t)
	tenants{p}.kamaji(0)
	p.setKamajiLimits(map[string]any{"cpu": "200m", "memory": "100Mi"})
	p.retry(t)
	if end, s := p.until(5), p.stage(stageWorkloadPlatform); end != "defer:waiting_workload_platform" || s.Code != CodeTenantsUnhealthy || len(p.kamajiApplies()) != 0 {
		t.Fatalf("Retry with the new controller down: end %s, applied %v: %+v", end, p.kamajiApplies(), s)
	}
	tenants{p}.kamaji(1)
	delete(p.seed.unsynced, "pc-platform-platform")
	if end, got := p.until(30), p.kamajiApplies(); end != "complete" || slices.Contains(got, kamajiOld) || p.kamajiLimits() != "1 1Gi" {
		t.Fatalf("end %s, applied %v, limits %s: %+v", end, got, p.kamajiLimits(), p.stage(stageWorkloadPlatform))
	}
}

// Limits somebody set by hand: enough of them is left alone and not waited for, less is replaced by the release's, and
// the wave that moves Kamaji replaces every one.
func TestKamajiRoomAndLimitsSetByHand(t *testing.T) {
	for name, c := range map[string]struct {
		limits map[string]any
		want   string // "" = nothing is applied before the waves
	}{
		"the same":       {map[string]any{"cpu": "1000m", "memory": "1024Mi"}, ""},
		"larger":         {map[string]any{"cpu": "2", "memory": "4Gi"}, ""},
		"smaller":        {map[string]any{"cpu": "1", "memory": "256Mi"}, "1 1Gi"},
		"one of the two": {map[string]any{"memory": "4Gi"}, "1 4Gi"},
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := oneMember(t)
			p.setKamajiLimits(c.limits)
			tenants{p}.kamaji(0)
			if c.want != "" {
				if p.waitsForRoom(t, "the first look"); p.kamajiLimits() != c.want {
					t.Fatalf("limits %s, want %s", p.kamajiLimits(), c.want)
				}
				tenants{p}.kamaji(1)
			}
			end, applied := p.until(30), p.kamajiApplies()
			if end != "complete" || p.kamajiLimits() != "1 1Gi" || slices.Contains(applied, kamajiOld) != (c.want != "") {
				t.Fatalf("end %s, limits %s, applied %v: %+v", end, p.kamajiLimits(), applied, p.stage(stageWorkloadPlatform))
			}
		})
	}
}

// An upgrade that does not move Kamaji leaves its Application to its wave, and a controller that was down is noted.
func TestUpgradeWithoutAKamajiMoveGivesNoRoom(t *testing.T) {
	p, _, _ := upgrading(t)
	tenants{p}.kamaji(0)
	p.seed.unsynced["pc-platform-capi-tenant"] = true // holds the run before Kamaji's wave
	end := p.until(30)
	_, in, _ := p.state.snapshot()
	if end != "defer:waiting_workload_platform" || len(p.kamajiApplies()) != 0 || p.receipt(stageWorkloadPlatform).KamajiRoom || in.Status.TenantsDownBefore == nil ||
		!slices.Contains(*in.Status.TenantsDownBefore, "Operator kamaji-system/kamaji (0 of 1 replicas available)") {
		t.Fatalf("end %s, applied %v, note %v", end, p.kamajiApplies(), in.Status.TenantsDownBefore)
	}
}
