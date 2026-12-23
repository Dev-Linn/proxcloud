package kamaji

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/pkg/httpx"
)

const asID, asProject = "pc-c-1", "p1"

// asGroup is a rendered node group "workers" as it comes back off an Application: numbers are JSON's.
func asGroup(image string, least, most int, share, shareMax map[string]int) map[string]any {
	g := map[string]any{"name": "workers", "machineImageId": image, "machineCount": least, "autoscale": true,
		"machineCountMin": least, "machineCountMax": most, "machinePlacement": placementValue(share), "machinePlacementMax": placementValue(shareMax)}
	var out map[string]any
	b, _ := json.Marshal(g)
	_ = json.Unmarshal(b, &out)
	return out
}

func asMD(node string, want, ready int) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": asID + "-workers-" + node, "labels": map[string]any{labelClusterName: asID, labelNodeGroup: "workers"}},
		"spec":     map[string]any{"replicas": float64(want)}, "status": map[string]any{"replicas": float64(ready), "readyReplicas": float64(ready), "phase": "Running"},
	}
}

func asApp(autoscaler map[string]any, changedAt time.Time, groups ...any) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": asID, "namespace": "argocd", "annotations": map[string]any{AnnotationChangedAt: changedAt.UTC().Format(time.RFC3339)},
			"labels": map[string]any{LabelManagedBy: ManagedByValue, LabelService: "svc-1", LabelProject: asProject}},
		"spec": map[string]any{"source": map[string]any{"targetRevision": AutoscaleChartVersion, "helm": map[string]any{"valuesObject": map[string]any{
			"nodeGroups": groups, "autoscaler": autoscaler}}}},
	}
}

// asAPI counts the Applications written and can answer with ArgoCD's sync state.
type asAPI struct {
	*fakeAPI
	writes  int
	refuse  int // how many writes fail before one is taken
	synced  bool
	onApply func(app map[string]any)
	// onRefuse runs when a write is refused.
	onRefuse func(app map[string]any)
}

func (a *asAPI) ApplyApplication(ctx context.Context, app map[string]any) error {
	a.writes++
	if a.refuse > 0 {
		a.refuse--
		if a.onRefuse != nil {
			a.onRefuse(app)
		}
		return errors.New("the management cluster is away")
	}
	if err := a.fakeAPI.ApplyApplication(ctx, jsonCopy(app)); err != nil {
		return err
	}
	if a.onApply != nil {
		a.onApply(app)
	}
	return nil
}

func (a *asAPI) GetApplication(ctx context.Context, ns, name string) (map[string]any, error) {
	app, err := a.fakeAPI.GetApplication(ctx, ns, name)
	if app == nil || err != nil {
		return app, err
	}
	app = jsonCopy(app)
	if a.synced {
		app["status"] = map[string]any{"sync": map[string]any{"status": "Synced", "comparedTo": map[string]any{"source": dig(app, "spec", "source")}}}
	}
	return app, nil
}

func (a *asAPI) values() map[string]any {
	return dig(a.apps["argocd/"+asID], "spec", "source", "helm", "valuesObject").(map[string]any)
}

func (a *asAPI) group() GroupPlacement { return GroupPlacements(a.values())[0] }

func asService(app map[string]any, mds ...map[string]any) (*asAPI, *Service) {
	api := &asAPI{fakeAPI: newFakeAPI()}
	api.apps["argocd/"+asID] = app
	api.mds = mds
	return api, NewWithAPI(api, testCfg(), "svc-1")
}

func TestAutoscaleGroupBounds(t *testing.T) {
	d := testCfg().Defaults
	shared := d
	shared.Shared = &SharedWorkers{Pool: "p"}
	for _, c := range []struct {
		name string
		d    ClusterDefaults
		g    NodeGroup
		want string // "" = valid
	}{
		{"bounds", d, NodeGroup{Autoscale: true, Min: 1, Max: 5}, ""},
		{"min and max equal", d, NodeGroup{Autoscale: true, Min: 3, Max: 3}, ""},
		{"the count is ignored", d, NodeGroup{Autoscale: true, Min: 1, Max: 5, Count: -4}, ""},
		{"no min", d, NodeGroup{Autoscale: true, Max: 5}, `node group "x-g": min must be 1 or more`},
		{"no max", d, NodeGroup{Autoscale: true, Min: 1}, `node group "x-g": max must be min or more`},
		{"max below min", d, NodeGroup{Autoscale: true, Min: 3, Max: 2}, `node group "x-g": max must be min or more`},
		{"shared workers", shared, NodeGroup{Autoscale: true, Min: 1, Max: 5}, `node group "x-g": autoscaling is not available on this provider`},
		{"a fixed group still needs a count", d, NodeGroup{Min: 1, Max: 5}, `cluster: node group "x-g": count must be >= 1`},
		{"shared workers, fixed", shared, NodeGroup{Count: 1}, ""},
	} {
		s := testSpec()
		c.g.Name, c.g.FlavorID = "x-g", "f"
		s.NodeGroups = []NodeGroup{c.g}
		got := ""
		if err := s.Validate(c.d); err != nil {
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The chart keys of a group that autoscales, both ways, and that a fixed group carries none of them: its render, and
// so every cluster nobody switches, stays what it was.
func TestAutoscaleValues(t *testing.T) {
	cfg := testCfg()
	cfg.ChartVersion = AutoscaleChartVersion
	spec := testSpec()
	if v := BuildValues(cfg, spec); v["autoscaler"] != nil || mustJSON(v["nodeGroups"]) != mustJSON(NodeGroupValues(cfg.Defaults, spec.Version, spec.NodeGroups)) ||
		strings.Contains(mustJSON(v), "utoscale") || strings.Contains(mustJSON(v), "machineCountM") {
		t.Errorf("a cluster of fixed groups carries autoscaling keys: %s", mustJSON(v))
	}
	spec.NodeGroups[1] = NodeGroup{Name: "burst", FlavorID: "f", Autoscale: true, Min: 1, Max: 5,
		Placement: map[string]int{"pve1": 1}, PlacementMax: map[string]int{"pve1": 3, "pve2": 2}}
	v := BuildValues(cfg, spec)
	g := v["nodeGroups"].([]any)[1].(map[string]any)
	for key, want := range map[string]any{"autoscale": true, "machineCount": 1, "machineCountMin": 1, "machineCountMax": 5,
		"machinePlacement": map[string]any{"pve1": 1}, "machinePlacementMax": map[string]any{"pve1": 3, "pve2": 2}} {
		if !reflect.DeepEqual(g[key], want) {
			t.Errorf("%s = %v, want %v", key, g[key], want)
		}
	}
	if !reflect.DeepEqual(v["autoscaler"], map[string]any{"enabled": true}) {
		t.Errorf("autoscaler = %v", v["autoscaler"])
	}
	row := NodeGroupsFromValues(v)
	if row[1]["autoscale"] != true || row[1]["min"] != 1 || row[1]["max"] != 5 || row[1]["count"] != 1 {
		t.Errorf("row of the group: %v", row[1])
	}
	if _, has := row[0]["autoscale"]; has {
		t.Errorf("row of a fixed group: %v", row[0])
	}
	// The pause of a suspension outlives an edit, and the autoscaler outlives its last group.
	values := map[string]any{"nodeGroups": v["nodeGroups"], "autoscaler": map[string]any{"paused": true}}
	EnableAutoscaler(values)
	values["nodeGroups"] = []any{map[string]any{"name": "workers", "machineCount": 1}}
	EnableAutoscaler(values)
	if !reflect.DeepEqual(values["autoscaler"], map[string]any{"enabled": true, "paused": true}) {
		t.Errorf("autoscaler after the group went back to a fixed size: %v", values["autoscaler"])
	}

	// The control plane's requests: with the provider's flag, on a chart that reads them.
	resources := func(flag bool, chart string) any {
		cfg.Defaults.ControlPlaneRequests, cfg.ChartVersion = flag, chart
		return BuildValues(cfg, testSpec())["kamajiControlPlane"].(map[string]any)["resources"]
	}
	if got := resources(true, AutoscaleChartVersion); !reflect.DeepEqual(got, ControlPlaneRequests()) || dig(got.(map[string]any), "apiServer", "requests", "memory") != "448Mi" {
		t.Errorf("control plane resources = %v", got)
	}
	if a, b := resources(false, AutoscaleChartVersion), resources(true, "0.1.21"); a != nil || b != nil {
		t.Errorf("control plane resources without the flag %v, on chart 0.1.21 %v", a, b)
	}
}

// A placement the chart would refuse never reaches the values.
func TestAutoscaleSetPlacement(t *testing.T) {
	g := asGroup("pve1=1,pve2=2", 2, 4, nil, nil)
	for name, c := range map[string]struct {
		least, most map[string]int
		wantErr     string
	}{
		"fits":                     {map[string]int{"pve1": 1, "pve2": 1}, map[string]int{"pve1": 2, "pve2": 2}, ""},
		"more than the minimum":    {map[string]int{"pve1": 3, "pve2": 3}, map[string]int{"pve1": 3, "pve2": 3}, ""},
		"less than the minimum":    {map[string]int{"pve1": 1}, nil, "places 1 machines, the group has 2"},
		"less than the maximum":    {map[string]int{"pve1": 2}, map[string]int{"pve1": 3}, "places 3 machines, the maximum is 4"},
		"a share below the min's":  {map[string]int{"pve1": 2}, map[string]int{"pve1": 1, "pve2": 3}, "below the minimum's 2"},
		"a node without the image": {map[string]int{"pve1": 2}, map[string]int{"pve1": 2, "pve3": 2}, "does not fit image nodes"},
	} {
		err := SetPlacement(g, c.least)
		if err == nil {
			err = SetPlacementMax(g, c.most)
		}
		if (err == nil) != (c.wantErr == "") || (err != nil && !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: %v, want %q", name, err, c.wantErr)
		}
	}
	if err := SetPlacement(map[string]any{"name": "w", "machineImageId": "pve1=1", "machineCount": 1}, map[string]int{"pve1": 2}); err == nil {
		t.Error("a fixed group takes no more than its count")
	}
}

func TestLowerMax(t *testing.T) {
	three := []string{"pve1", "pve2", "pve3"}
	for _, c := range []struct {
		name              string
		held, live, least map[string]int
		top               int
		want              map[string]int
	}{
		{"max below what runs: no node drops to 0", map[string]int{"pve1": 2, "pve2": 2, "pve3": 1}, map[string]int{"pve1": 1, "pve2": 1, "pve3": 1}, map[string]int{"pve1": 1}, 2,
			map[string]int{"pve1": 1, "pve2": 1, "pve3": 1}},
		{"live 2/2/1, max 2", nil, map[string]int{"pve1": 2, "pve2": 2, "pve3": 1}, map[string]int{"pve1": 1}, 2, map[string]int{"pve1": 2, "pve2": 2, "pve3": 1}},
		{"what is held stays where it is", map[string]int{"pve3": 5}, map[string]int{"pve3": 1}, map[string]int{"pve3": 1}, 5, map[string]int{"pve1": 0, "pve2": 0, "pve3": 5}},
		{"a lower maximum gives held room back", map[string]int{"pve1": 1, "pve3": 4}, map[string]int{"pve1": 1}, map[string]int{"pve1": 1}, 3, map[string]int{"pve1": 1, "pve2": 0, "pve3": 2}},
		{"a higher one is left to the caller", map[string]int{"pve1": 2}, map[string]int{"pve1": 1}, map[string]int{"pve1": 1}, 6, map[string]int{"pve1": 2, "pve2": 0, "pve3": 0}},
		{"a minimum above what is held", map[string]int{"pve1": 1}, map[string]int{"pve1": 1}, map[string]int{"pve1": 1, "pve2": 2}, 3, map[string]int{"pve1": 1, "pve2": 2, "pve3": 0}},
		{"a node the values no longer name is dropped", map[string]int{"pve9": 3}, nil, map[string]int{"pve1": 1}, 1, map[string]int{"pve1": 1, "pve2": 0, "pve3": 0}},
	} {
		if got := LowerMax(c.held, c.live, c.least, c.top, three); !maps.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A maximum lowered from 5 to 2 with five machines: the shares follow the machines down and end at 2, in one write per
// step, and a pass with nothing to lower writes nothing.
func TestSettleLowersTheMaximum(t *testing.T) {
	ctx := context.Background()
	api, svc := asService(asApp(map[string]any{"enabled": true}, time.Now(), asGroup("pve1=1,pve2=2,pve3=3", 1, 2,
		map[string]int{"pve1": 1}, map[string]int{"pve1": 2, "pve2": 2, "pve3": 1})))
	for _, step := range []struct {
		live   [3]int
		want   map[string]int
		writes int
	}{
		{[3]int{2, 2, 1}, map[string]int{"pve1": 2, "pve2": 2, "pve3": 1}, 0},
		{[3]int{1, 2, 1}, map[string]int{"pve1": 1, "pve2": 2, "pve3": 1}, 1},
		{[3]int{1, 1, 1}, map[string]int{"pve1": 1, "pve2": 1, "pve3": 1}, 1},
		{[3]int{1, 1, 0}, map[string]int{"pve1": 1, "pve2": 1}, 1},
		{[3]int{1, 0, 0}, map[string]int{"pve1": 1, "pve2": 1}, 0}, // the sum is the maximum: it stays
		{[3]int{3, 0, 0}, map[string]int{"pve1": 3}, 1},            // one that raced the write is never below what runs
		{[3]int{1, 0, 1}, map[string]int{"pve1": 1, "pve3": 1}, 1}, // nor is one of 0, which the chart renders without replicas
	} {
		api.mds, api.writes = []map[string]any{asMD("pve1", step.live[0], step.live[0]), asMD("pve2", step.live[1], step.live[1]), asMD("pve3", step.live[2], step.live[2])}, 0
		if _, err := svc.SyncProvider("r1", asProject).List(ctx); err != nil {
			t.Fatal(err)
		}
		g := api.group()
		if !maps.Equal(g.PlacementMax, step.want) || api.writes != step.writes || !maps.Equal(g.Placement, map[string]int{"pve1": 1}) || g.Max != 2 {
			t.Errorf("live %v: %+v in %d writes, want shares %v in %d", step.live, g, api.writes, step.want, step.writes)
		}
	}
	if len(api.deleted) != 0 {
		t.Errorf("deleted %v", api.deleted)
	}
}

// A group of 8 with a minimum of 1 moves to an image on another node: its shares are placed for 8, the old object goes
// only when 8 are ready there, and the shares go back to the minimum once it is gone.
func TestSettleAfterAMoveToOtherNodes(t *testing.T) {
	ctx := context.Background()
	api, svc := asService(asApp(map[string]any{"enabled": true}, time.Now(), asGroup("pve2=2,pve3=3", 1, 10,
		map[string]int{"pve2": 4, "pve3": 4}, map[string]int{"pve2": 5, "pve3": 5})))
	pass := func(mds ...map[string]any) {
		t.Helper()
		api.mds, api.deleted, api.writes = mds, nil, 0
		if _, err := svc.SyncProvider("r1", asProject).List(ctx); err != nil {
			t.Fatal(err)
		}
	}
	old := asMD("pve1", 8, 8)
	for _, ready := range [][2]int{{0, 0}, {1, 0}, {4, 3}} {
		if pass(old, asMD("pve2", 4, ready[0]), asMD("pve3", 4, ready[1])); len(api.deleted) != 0 || api.writes != 0 {
			t.Errorf("%v of 8 ready: deleted %v, %d writes", ready, api.deleted, api.writes)
		}
	}
	// A node that already runs more than its share does not stand in for the other.
	if pass(old, asMD("pve2", 5, 5), asMD("pve3", 4, 3)); len(api.deleted) != 0 {
		t.Errorf("deleted %v with one share short", api.deleted)
	}
	if pass(old, asMD("pve2", 4, 4), asMD("pve3", 4, 4)); !slices.Equal(api.deleted, []string{"machinedeployments:pc-p1/" + asID + "-workers-pve1"}) || api.writes != 0 {
		t.Errorf("8 ready: deleted %v, %d writes", api.deleted, api.writes)
	}
	old["metadata"].(map[string]any)["deletionTimestamp"] = "2026-12-22T00:00:00Z"
	if pass(old, asMD("pve2", 4, 4), asMD("pve3", 4, 4)); api.writes != 0 {
		t.Error("the shares changed while the old object is still being deleted")
	}
	pass(asMD("pve2", 4, 4), asMD("pve3", 4, 4))
	g := api.group()
	if sum := g.Placement["pve2"] + g.Placement["pve3"]; sum != 1 || api.writes != 1 || !maps.Equal(g.PlacementMax, map[string]int{"pve2": 5, "pve3": 5}) {
		t.Errorf("after the move: %+v in %d writes, want the minimum of 1 placed", g, api.writes)
	}
	if pass(asMD("pve2", 4, 4), asMD("pve3", 4, 4)); api.writes != 0 {
		t.Error("a settled cluster was written again")
	}
}

// A removed group whose delete failed at the edit goes with the next pass when an autoscaler still sizes it: it holds room
// until then. One without limits stays for the next edit, as before.
func TestRemovedAutoscaledGroupIsDeletedAgain(t *testing.T) {
	left := func(name string) map[string]any {
		md := asMD("pve1", 1, 1)
		md["metadata"].(map[string]any)["name"] = asID + "-" + name + "-pve1"
		md["metadata"].(map[string]any)["labels"].(map[string]any)[labelNodeGroup] = name
		return md
	}
	scales := left("burst")
	scales["metadata"].(map[string]any)["annotations"] = map[string]any{AnnotationMaxSize: "5"}
	api, svc := asService(asApp(map[string]any{"enabled": true}, time.Now(), asGroup("pve1=1", 1, 1, map[string]int{"pve1": 1}, map[string]int{"pve1": 1})), asMD("pve1", 1, 1), scales, left("old"))
	if _, err := svc.SyncProvider("r1", asProject).List(context.Background()); err != nil || !slices.Equal(api.deleted, []string{"machinedeployments:pc-p1/" + asID + "-burst-pve1"}) {
		t.Errorf("deleted %v, %v", api.deleted, err)
	}
}

// What ends the pause of a suspension: an enabled project, on a fresh read, whose machines are ready or have had their
// time. No marked machine is needed, and a pass that cannot take the cluster's lock writes nothing.
func TestSettleUnpauses(t *testing.T) {
	ctx := context.Background()
	long := time.Now().Add(-time.Hour)
	paused := func() map[string]any { return map[string]any{"enabled": true, "paused": true} }
	run := func(changedAt time.Time, ready int, enabled func(context.Context, string) (bool, error), first time.Time) (*asAPI, *Service) {
		t.Helper()
		api, svc := asService(asApp(paused(), changedAt, asGroup("pve1=1", 1, 3, map[string]int{"pve1": 1}, map[string]int{"pve1": 3})), asMD("pve1", 2, ready))
		svc.ProjectEnabled = enabled
		pausedSeen.Delete(svc.pausedKey(asID))
		if !first.IsZero() {
			pausedSeen.Store(svc.pausedKey(asID), first)
		}
		if _, err := svc.SyncProvider("r1", asProject).List(ctx); err != nil {
			t.Fatal(err)
		}
		return api, svc
	}
	yes := func(_ context.Context, id string) (bool, error) { return id == asProject, nil }
	no := func(context.Context, string) (bool, error) { return false, nil }
	for _, c := range []struct {
		name    string
		at      time.Time
		ready   int
		enabled func(context.Context, string) (bool, error)
		first   time.Time
		want    bool // still paused
	}{
		{"enabled and ready", long, 2, yes, time.Time{}, false},
		{"a machine is not ready", long, 1, yes, time.Time{}, true},
		{"not ready for half an hour", long, 1, yes, time.Now().Add(-31 * time.Minute), false},
		{"disabled", long, 2, no, time.Time{}, true},
		{"disabled for longer than the wait", long, 1, no, time.Now().Add(-31 * time.Minute), true},
		{"the project cannot be read", long, 2, func(context.Context, string) (bool, error) { return true, errors.New("down") }, time.Time{}, true},
		{"nobody can say", long, 2, nil, time.Time{}, true},
		// An operator's disable sets the status only after its walk: the pause must outlast the walk.
		{"paused a minute ago", time.Now().Add(-time.Minute), 2, yes, time.Time{}, true},
	} {
		api, svc := run(c.at, c.ready, c.enabled, c.first)
		if got := dig(api.values(), "autoscaler", "paused"); got != c.want {
			t.Errorf("%s: paused %v, want %v", c.name, got, c.want)
		}
		if (api.writes == 0) != c.want || dig(api.values(), "autoscaler", "enabled") != true {
			t.Errorf("%s: %d writes, autoscaler %v", c.name, api.writes, dig(api.values(), "autoscaler"))
		}
		// A disabled project starts its clock again when it is enabled.
		if _, kept := pausedSeen.Load(svc.pausedKey(asID)); kept != (c.name == "a machine is not ready") {
			t.Errorf("%s: the first look is kept: %v", c.name, kept)
		}
	}
	api, svc := asService(asApp(paused(), long, asGroup("pve1=1", 1, 3, map[string]int{"pve1": 1}, map[string]int{"pve1": 3})), asMD("pve1", 2, 2))
	svc.ProjectEnabled, svc.AppLock = yes, memLock()
	release, _, err := svc.lockApp(ctx, asID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SyncProvider("r1", asProject).List(ctx); err != nil || api.writes != 0 {
		t.Errorf("%d writes beside a change that runs: %v", api.writes, err)
	}
	release()
	if _, err := svc.SyncProvider("r1", asProject).List(ctx); err != nil || api.writes != 1 {
		t.Errorf("%d writes once the change is over: %v", api.writes, err)
	}
}

func TestPauseAutoscalers(t *testing.T) {
	ctx := context.Background()
	wait, poll := pauseWait, pausePoll
	pauseWait, pausePoll = 40*time.Millisecond, 5*time.Millisecond
	defer func() { pauseWait, pausePoll = wait, poll }()
	scaled := asGroup("pve1=1", 1, 3, map[string]int{"pve1": 1}, map[string]int{"pve1": 3})

	// It returns once ArgoCD compares against the new source, not when it was in sync with the old one.
	api, svc := asService(asApp(map[string]any{"enabled": true}, time.Now(), scaled))
	api.onApply = func(map[string]any) { api.synced = true }
	if err := svc.PauseAutoscalers(ctx, asProject); err != nil || dig(api.values(), "autoscaler", "paused") != true || dig(api.values(), "autoscaler", "enabled") != true {
		t.Errorf("%v, autoscaler %v", err, dig(api.values(), "autoscaler"))
	}
	// A walk that repeats writes nothing and does not wait.
	api.synced, api.writes = false, 0
	if err := svc.PauseAutoscalers(ctx, asProject); err != nil || api.writes != 0 {
		t.Errorf("second walk: %v, %d writes", err, api.writes)
	}
	// ArgoCD does not answer: an error, after the wait and not before, and the change stays.
	api, svc = asService(asApp(map[string]any{"enabled": true}, time.Now(), scaled))
	api.apps["argocd/"+asID]["status"] = map[string]any{"sync": map[string]any{"status": "Synced", "comparedTo": map[string]any{
		"source": dig(jsonCopy(api.apps["argocd/"+asID]), "spec", "source")}}}
	began := time.Now()
	if err := svc.PauseAutoscalers(ctx, asProject); err == nil || !strings.Contains(err.Error(), asID) || time.Since(began) < pauseWait || dig(api.values(), "autoscaler", "paused") != true {
		t.Errorf("no sync: %v after %s, autoscaler %v", err, time.Since(began), dig(api.values(), "autoscaler"))
	}
	// A change the management cluster refuses is tried again until the wait is over, and the error says why it failed.
	api, svc = asService(asApp(map[string]any{"enabled": true}, time.Now(), scaled))
	api.refuse, api.onApply = 2, func(map[string]any) { api.synced = true }
	if err := svc.PauseAutoscalers(ctx, asProject); err != nil || api.writes != 3 || dig(api.values(), "autoscaler", "paused") != true {
		t.Errorf("two refused writes: %v, %d writes, autoscaler %v", err, api.writes, dig(api.values(), "autoscaler"))
	}
	api, svc = asService(asApp(map[string]any{"enabled": true}, time.Now(), scaled))
	api.refuse = 1 << 20
	if err := svc.PauseAutoscalers(ctx, asProject); err == nil || !strings.Contains(err.Error(), "cluster "+asID+": the management cluster is away") || api.writes < 2 {
		t.Errorf("every write refused: %v after %d writes", err, api.writes)
	}
	// A cluster that is deleted meanwhile, before the change is written or after: nothing is left to stop or to wait for.
	for name, refuse := range map[string]int{"before the write": 1, "after it": 0} {
		api, svc = asService(asApp(map[string]any{"enabled": true}, time.Now(), scaled))
		drop := func(map[string]any) { delete(api.apps, "argocd/"+asID) }
		api.refuse, api.onRefuse, api.onApply = refuse, drop, drop
		if err := svc.PauseAutoscalers(ctx, asProject); err != nil {
			t.Errorf("deleted %s: %v", name, err)
		}
	}
	// A cluster whose groups are fixed again has an autoscaler that adds nothing: left alone.
	api, svc = asService(asApp(map[string]any{"enabled": true}, time.Now(), map[string]any{"name": "workers", "machineImageId": "pve1=1", "machineCount": 2.0}))
	if err := svc.PauseAutoscalers(ctx, asProject); err != nil || api.writes != 0 {
		t.Errorf("fixed groups: %v, %d writes", err, api.writes)
	}
}

// A group that autoscales is settled at what its MachineDeployments ask for, whatever its minimum.
func TestAutoscaledGroupSettlesAtItsLiveSize(t *testing.T) {
	c := func(autoscale bool) map[string]any {
		g := map[string]any{"name": "workers", "count": 1.0, "phase": "Running", "ready_replicas": 4.0}
		if autoscale {
			g["autoscale"], g["min"], g["max"] = true, 1.0, 5.0
		}
		return map[string]any{"id": asID, "endpoint": "192.0.2.1:6443", "cp_status": "Ready", "node_groups": []any{g}}
	}
	mds := []map[string]any{asMD("pve1", 2, 2), asMD("pve2", 2, 2)}
	if needsProgress(c(true), mds) || !groupsReady(c(true)["node_groups"].([]any), mds) {
		t.Error("4 of 4 ready between 1 and 5 is settled")
	}
	if !needsProgress(c(false), mds) {
		t.Error("a fixed group of 1 with 4 machines is not settled")
	}
	mds[1] = asMD("pve2", 3, 2)
	if !needsProgress(c(true), mds) || groupsReady(c(true)["node_groups"].([]any), mds) {
		t.Error("one machine more is asked for: not settled")
	}
	// No object yet: the minimum is what is waited for.
	if !needsProgress(c(true), nil) {
		t.Error("a group without machines is not settled")
	}
}

// The sizes of all clusters come from one list, and only when some group autoscales.
func TestReadLive(t *testing.T) {
	ctx := context.Background()
	api, svc := asService(asApp(nil, time.Now()), asMD("pve1", 2, 1), asMD("pve2", 0, 0))
	// What the objects carry counts, not the values: an autoscaler goes by it until ArgoCD has applied a lower maximum.
	api.mds[1]["metadata"].(map[string]any)["annotations"] = map[string]any{
		"cluster.x-k8s.io/cluster-api-autoscaler-node-group-max-size": "3", "capacity.cluster-autoscaler.kubernetes.io/memory": "7372Mi",
		"capacity.cluster-autoscaler.kubernetes.io/cpu": "2", "capacity.cluster-autoscaler.kubernetes.io/ephemeral-disk": "25395Mi"}
	fixed := ClusterValues{ID: "pc-c-2", Values: map[string]any{"nodeGroups": []any{map[string]any{"name": "workers", "machineCount": 1}}}}
	if err := svc.ReadLive(ctx, []ClusterValues{fixed}); err != nil || len(api.listed) != 0 {
		t.Errorf("fixed groups alone: %v, read %v", err, api.listed)
	}
	clusters := []ClusterValues{fixed, {ID: asID, Values: map[string]any{"nodeGroups": []any{asGroup("pve1=1", 1, 3, nil, nil)}}}}
	if err := svc.ReadLive(ctx, clusters); err != nil || !slices.Equal(api.listed, []string{"all machinedeployments"}) {
		t.Errorf("%v, read %v", err, api.listed)
	}
	if want := map[string]map[string]int{"workers": {"pve1": 2, "pve2": 3}}; !reflect.DeepEqual(clusters[1].Live, want) || len(clusters[0].Live) != 0 || clusters[1].LiveSize["workers"] != (MachineSize{2, 8192, 31}) {
		t.Errorf("live = %v (%v) and %v, want %v", clusters[1].Live, clusters[1].LiveSize, clusters[0].Live, want)
	}
	// A group that left the values is still there while its objects are.
	left := ClusterValues{Values: map[string]any{"nodeGroups": []any{map[string]any{"name": "other", "machineCount": 1}}}, Live: clusters[1].Live, LiveSize: clusters[1].LiveSize}
	if g := left.Groups(); len(g) != 2 || g[1].Name != "workers" || g[1].MemoryMiB != 8192 || len(clusters[1].Groups()) != 1 {
		t.Errorf("groups with one that is only live: %+v", g)
	}
	if live, most, unready, err := svc.LiveReplicas(ctx, asProject, asID); err != nil || live["workers"]["pve1"] != 2 || live["workers"]["pve2"] != 0 || most["workers"]["pve2"] != 3 ||
		unready["workers"]["pve1"] != 1 || unready["workers"]["pve2"] != 0 {
		t.Errorf("LiveReplicas = %v, %v, %v, %v", live, most, unready, err)
	}
	// A group set back to a fixed size: its autoscaler still runs, by the limits on the object.
	off := []ClusterValues{{ID: asID, Values: map[string]any{"autoscaler": map[string]any{"enabled": true}, "nodeGroups": fixed.Values["nodeGroups"]}}}
	if err := svc.ReadLive(ctx, off); err != nil || off[0].Live["workers"]["pve2"] != 3 {
		t.Errorf("fixed again: %v, %v", off[0].Live, err)
	}
	api.crsErr = errors.New("down")
	if err := svc.ReadLive(ctx, clusters); err == nil {
		t.Error("an unreadable management cluster is an error")
	}
}

// What the portal writes is what the chart reads: a created cluster rendered, and again after the later pass took a
// share of the maximum to nothing.
func TestAutoscaleValuesRender(t *testing.T) {
	spec := testSpec()
	spec.ID = asID
	spec.Infra = ClusterInfra{Region: "r", Pool: "pc-p1", Storage: "local-zfs", Bridge: "v1", Gateway: "192.0.2.1", Prefix: 24,
		Addresses: []string{"192.0.2.200"}, LBAddresses: []string{"192.0.2.216/32"}}
	spec.NodeGroups = []NodeGroup{{Name: "workers", FlavorID: "f", ImageID: "pve1=9210,pve2=9211", Autoscale: true, Min: 1, Max: 3, Cores: 2, MemoryMiB: 4096,
		Placement: map[string]int{"pve1": 1}, PlacementMax: map[string]int{"pve1": 2, "pve2": 1}},
		{Name: "fixed", FlavorID: "f", ImageID: "pve1=9210", Count: 2, Cores: 2, MemoryMiB: 4096, Placement: map[string]int{"pve1": 2}}}
	cfg := testCfg()
	cfg.ChartVersion, cfg.Defaults.ControlPlaneRequests = AutoscaleChartVersion, true
	values := jsonCopy(BuildValues(cfg, spec))
	want := func(step string, rows map[string]asRow) {
		t.Helper()
		objs := mustRenderCluster(t, mustJSON(values))
		if got := autoscaleRows(objs); !reflect.DeepEqual(got, rows) {
			t.Errorf("%s: %+v, want %+v", step, got, rows)
		}
		if find(objs, "Deployment", asID+"-autoscaler") == nil {
			t.Errorf("%s: no autoscaler", step)
		}
	}
	fixed := asRow{2, "2", "2"}
	want("created", map[string]asRow{"workers-pve1": {-1, "1", "2"}, "workers-pve2": {-1, "0", "1"}, "fixed-pve1": fixed})
	values["nodeGroups"].([]any)[0].(map[string]any)["machineCountMax"] = 1.0
	groups, changed := settledGroups(asID, values, []map[string]any{asMD("pve1", 1, 1), asMD("pve2", 0, 0)})
	values["nodeGroups"] = groups
	if !changed {
		t.Fatal("a sum of 3 at a maximum of 1 is not settled")
	}
	want("settled", map[string]asRow{"workers-pve1": {-1, "1", "1"}, "workers-pve2": {-1, "0", "0"}, "fixed-pve1": fixed})
}

// A cluster with a group that autoscales never moves to a chart that fails its render: a suspension could not stop its
// autoscaler then.
func TestAutoscaledClusterKeepsItsChart(t *testing.T) {
	ctx := context.Background()
	scaled := asGroup("pve1=1", 1, 3, map[string]int{"pve1": 1}, map[string]int{"pve1": 3})
	api, svc := asService(asApp(map[string]any{"enabled": true}, time.Now(), scaled))
	err := svc.SetChartVersion(ctx, asID, "0.1.21")
	var he *httpx.HTTPError
	if !errors.As(err, &he) || he.Status != 409 || api.writes != 0 {
		t.Errorf("to 0.1.21: %v, %d writes", err, api.writes)
	}
	if err := svc.SetChartVersion(ctx, asID, "0.2.1"); err != nil || api.writes != 1 {
		t.Errorf("to 0.2.1: %v, %d writes", err, api.writes)
	}
	_, svc = asService(asApp(map[string]any{"enabled": true}, time.Now(), map[string]any{"name": "workers", "machineImageId": "pve1=1", "machineCount": 2.0}))
	if err := svc.SetChartVersion(ctx, asID, "0.1.21"); err != nil {
		t.Errorf("fixed groups to 0.1.21: %v", err)
	}
}
