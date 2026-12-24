package platformlife

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Which node groups answer for the load balancer addresses, per layout, and that a platform chart before 0.1.5 is
// neither asked nor given the value.
func TestAnnouncers(t *testing.T) {
	g := func(name string, count, most int) RenderNodeGroup {
		return RenderNodeGroup{Name: name, Count: count, Max: most}
	}
	b := plain(t)
	for name, tc := range map[string]struct {
		groups []RenderNodeGroup
		want   []string
	}{
		"two system machines":                     {[]RenderNodeGroup{g("system", 2, 0), g("kamaji", 2, 0), g("dbaas", 2, 0)}, []string{"system"}},
		"one machine per group":                   {[]RenderNodeGroup{g("system", 1, 0), g("kamaji", 1, 0), g("dbaas", 1, 0)}, []string{"system", "dbaas", "kamaji"}},
		"the same in another order":               {[]RenderNodeGroup{g("dbaas", 1, 0), g("kamaji", 1, 0), g("system", 1, 0)}, []string{"system", "dbaas", "kamaji"}},
		"one, and kamaji autoscales":              {[]RenderNodeGroup{g("system", 1, 0), g("kamaji", 1, 3), g("dbaas", 1, 0)}, []string{"system", "dbaas"}},
		"one, and both others autoscale":          {[]RenderNodeGroup{g("system", 1, 0), g("kamaji", 1, 3), g("dbaas", 1, 3)}, []string{"system"}},
		"system autoscales from two":              {[]RenderNodeGroup{g("system", 2, 4), g("kamaji", 1, 0), g("dbaas", 1, 0)}, []string{"system"}},
		"system autoscales from one":              {[]RenderNodeGroup{g("system", 1, 4), g("kamaji", 1, 0), g("dbaas", 1, 0)}, []string{"system", "dbaas", "kamaji"}},
		"sandboxes of a fixed size never answer":  {[]RenderNodeGroup{g("system", 1, 0), g("kamaji", 1, 0), g("dbaas", 1, 0), g(SandboxGroup, 3, 0)}, []string{"system", "dbaas", "kamaji"}},
		"sandboxes that autoscale never answer":   {[]RenderNodeGroup{g("system", 1, 0), g("kamaji", 1, 3), g("dbaas", 1, 3), g(SandboxGroup, 1, 3)}, []string{"system"}},
		"one machine at the minimum of the group": {[]RenderNodeGroup{g("system", 1, 1), g("kamaji", 1, 1), g("dbaas", 1, 0)}, []string{"system", "dbaas"}},
	} {
		if got := announcers(b, tc.groups); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}

	selectors := func(b *BOM) any {
		p, err := componentPart(b, *comp(t, b, ClusterWorkload, platformComponent), renderInput())
		if err != nil {
			t.Fatal(err)
		}
		return dig(p.values, "platform", "metallb", "nodeSelectors")
	}
	want := []any{map[string]any{"matchExpressions": []any{map[string]any{"key": GroupLabel, "operator": "In", "values": []any{"system"}}}}}
	if got := selectors(b); !reflect.DeepEqual(got, want) {
		t.Errorf("chart %s gets %v, want %v", comp(t, b, ClusterWorkload, platformComponent).Chart.Version, got, want)
	}
	every := renderInput()
	every.Cluster.EveryAnnounces = true
	if p, err := componentPart(b, *comp(t, b, ClusterWorkload, platformComponent), every); err != nil || dig(p.values, "platform", "metallb", "nodeSelectors") != nil {
		t.Errorf("a platform of which no run has named the machines gets %v, %v", p.values, err)
	}
	comp(t, b, ClusterWorkload, platformComponent).Chart.Version = "0.1.4"
	if got := selectors(b); got != nil || announcers(b, renderInput().Cluster.NodeGroups) != nil {
		t.Errorf("chart 0.1.4 would drop the value without a word, and gets %v", got)
	}
}

// The L2Advertisement names the machines of the value, and without it is the object of chart 0.1.4.
func TestL2AdvertisementNodeSelectors(t *testing.T) {
	helm := helmBin(t)
	render := func(metallb map[string]any) any {
		metallb["addresses"] = []any{"192.0.2.240-192.0.2.250"}
		for _, o := range helmChart(t, helm, "platform", "proxcloud-platform", "proxcloud-system", map[string]any{"platform": map[string]any{"enabled": true, "metallb": metallb}}) {
			if o["kind"] == "L2Advertisement" {
				return o["spec"]
			}
		}
		t.Fatal("no L2Advertisement")
		return nil
	}
	if got, want := render(map[string]any{}), any(map[string]any{"ipAddressPools": []any{"services"}}); !reflect.DeepEqual(got, want) {
		t.Errorf("without the value: %v, want %v", got, want)
	}
	selectors := []any{map[string]any{"matchExpressions": []any{map[string]any{"key": GroupLabel, "operator": "In", "values": []any{"system", "dbaas"}}}}}
	if got, want := render(map[string]any{"nodeSelectors": selectors}), any(map[string]any{"ipAddressPools": []any{"services"}, "nodeSelectors": selectors}); !reflect.DeepEqual(got, want) {
		t.Errorf("with the value: %v, want %v", got, want)
	}
}

// MetalLB gives the address of a Service with externalTrafficPolicy Local only to a machine that answers for addresses
// and runs a pod of it. system always answers, so the pods of every such Service of the platform cluster run there.
func TestLocalServicesRunOnAnAnnouncer(t *testing.T) {
	helm, b := helmBin(t), storeRunFixture(t)
	in := storeRenderInput()
	in.ObjectStore = storeRunInstallation(t).Spec.ObjectStore
	gw := b.Components[slices.IndexFunc(b.Components, func(c Component) bool { return c.Name == servicesGateway })]
	gateway, err := gatewayChartValues(b, gw, in)
	if err != nil {
		t.Fatal(err)
	}
	proxy := sandboxChartValues(sandboxRender(sharedSandbox()))
	proxy["mode"] = SandboxShared
	for chart, values := range map[string]map[string]any{"proxcloud-services-gateway": gateway, "proxcloud-sandbox": proxy} {
		objs, local := helmChart(t, helm, "x", chart, "x", values), 0
		for _, svc := range objs {
			if svc["kind"] != "Service" || str(svc, "spec", "type") != "LoadBalancer" {
				continue
			}
			if str(svc, "spec", "externalTrafficPolicy") != "Local" {
				t.Errorf("%s: Service %s is not Local: this test does not know it", chart, str(svc, "metadata", "name"))
			}
			local++
			i := slices.IndexFunc(objs, func(o map[string]any) bool {
				return o["kind"] == "Deployment" && reflect.DeepEqual(dig(o, "spec", "selector", "matchLabels"), dig(svc, "spec", "selector"))
			})
			if i < 0 || !reflect.DeepEqual(dig(objs[i], "spec", "template", "spec", "nodeSelector"), any(map[string]any{GroupLabel: GroupSystem})) {
				t.Errorf("%s: the pods of Service %s are not held to group system", chart, str(svc, "metadata", "name"))
			}
		}
		if local == 0 {
			t.Errorf("%s: no Service of type LoadBalancer", chart)
		}
	}
}

const poolApp = appsPath + "pc-platform-platform"

func announcersRow(changes []PlanChange) *PlanChange {
	if i := slices.IndexFunc(changes, func(c PlanChange) bool { return c.Name == "announcers" }); i >= 0 {
		return &changes[i]
	}
	return nil
}

// The plan's row announcers: what is recorded and which machines the apply changes decide it.
func TestAnnouncersPlanRow(t *testing.T) {
	all := []string{"system", "dbaas", "kamaji"}
	const joins, alone, twice = "one that joins can disturb every address", "NO address answers. Give system two machines.", "an address can move twice"
	for name, c := range map[string]struct {
		system   int
		scaled   []string
		recorded []string
		changed  []string
		sandbox  bool   // switched on in this apply
		to       string // "" = no row
		stage    string
		says     []string
		not      []string
	}{
		"no machine changes":                         {system: 2},
		"recorded and no machine changes":            {system: 2, recorded: []string{"system"}},
		"only sandboxes are switched on":             {system: 2, sandbox: true},
		"the same, recorded":                         {system: 2, recorded: []string{"system"}, sandbox: true},
		"the first change of dbaas":                  {system: 2, changed: []string{"dbaas"}, to: "system", stage: stageCluster, says: []string{"moves, and a connection"}, not: []string{joins, alone}},
		"dbaas afterwards":                           {system: 2, recorded: []string{"system"}, changed: []string{"dbaas"}},
		"system changes, unrecorded":                 {system: 2, changed: []string{"system"}, to: "every group", stage: stageCluster, says: []string{"machines of system answer", joins}},
		"dbaas answers beside one system machine":    {system: 1, changed: []string{"dbaas"}, to: "every group", stage: stageCluster, says: []string{"machines of dbaas answer", joins}},
		"kamaji autoscales":                          {system: 1, scaled: []string{"kamaji"}, changed: []string{"kamaji"}, to: "system, dbaas", stage: stageCluster, not: []string{joins, alone}},
		"both autoscale beside one system machine":   {system: 1, scaled: []string{"kamaji", "dbaas"}, recorded: all, to: "system", stage: stageCluster, says: []string{alone}},
		"system from one machine to two":             {system: 2, recorded: all, changed: []string{"system"}, to: "system", stage: stageCluster, says: []string{joins, twice}},
		"system back to one":                         {system: 1, recorded: []string{"system"}, changed: []string{"system"}, to: "system, dbaas, kamaji", stage: stageCluster, says: []string{joins}},
		"system down to one that is alone":           {system: 1, scaled: []string{"kamaji", "dbaas"}, recorded: []string{"system"}, changed: []string{"system"}, to: "system", stage: stageCluster, says: []string{joins, alone}},
		"a run ended before stage 9 named the rest":  {system: 1, recorded: []string{"system", "dbaas"}, to: "system, dbaas, kamaji", stage: stageWorkloadPlatform},
		"a run ended after it had taken the set off": {system: 2, recorded: all, to: "system", stage: stageWorkloadPlatform},
	} {
		in := builtPlatform(t)
		in.group("system").Count, in.Status.Clusters[0].Announcers = c.system, c.recorded
		for _, g := range c.scaled {
			in.group(g).Autoscale = scale(1, 3)
		}
		if c.sandbox {
			in.Spec.Sandbox = sharedSandbox()
		}
		p, err := PlanFor(in, "")
		if err != nil {
			t.Fatal(err)
		}
		if hasMachines(p.Changes) != c.sandbox {
			t.Errorf("%s: %+v", name, p.Changes)
		}
		p.NeedAnnouncers(in, func() (AnnouncersRead, error) { return AnnouncersRead{Changed: c.changed}, nil })
		row := announcersRow(p.Changes)
		if c.to == "" {
			if row != nil {
				t.Errorf("%s: %+v", name, row)
			}
			continue
		}
		if row == nil || row.To != "the machines of "+c.to || row.Stage != c.stage || row.Blocking != "" {
			t.Errorf("%s: %+v", name, row)
			continue
		}
		for _, s := range c.says {
			if !strings.Contains(row.Impact, s) {
				t.Errorf("%s does not say %q: %s", name, s, row.Impact)
			}
		}
		for _, s := range c.not {
			if strings.Contains(row.Impact, s) {
				t.Errorf("%s says %q: %s", name, s, row.Impact)
			}
		}
	}

	// The upgrade that brings the chart moves nothing. Machines changed with it change before the chart is there.
	prev, err := Previous()
	if err != nil {
		t.Fatal(err)
	}
	ref := refOf(prev[slices.IndexFunc(prev, func(e Embedded) bool { return e.Release == "0.16.1" })])
	in := builtPlatform(t)
	in.Status.BOM, in.group("system").Count = &ref, 2
	for _, changed := range [][]string{nil, {"dbaas"}} {
		p, err := PlanFor(in, "")
		if err != nil || p.Upgrade == nil {
			t.Fatalf("%+v %v", p, err)
		}
		p.NeedAnnouncers(in, func() (AnnouncersRead, error) { return AnnouncersRead{Changed: changed}, nil })
		row := announcersRow(p.Upgrade.Changes)
		if announcersRow(p.Changes) != nil || (changed == nil) != (row == nil) || (row != nil && !strings.Contains(row.Impact, "make the upgrade first")) {
			t.Errorf("from 0.16.1, changed %v: apply %+v, upgrade %+v", changed, announcersRow(p.Changes), row)
		}
		// What customers notice says it too, also after the row of etcd (NeedEtcd) has made that table again.
		p.NeedEtcd(in, func(*BOM) EtcdRead { return EtcdRead{Members: 1} })
		if got := slices.ContainsFunc(p.Upgrade.Effects, func(e Effect) bool { return e.Interrupts && strings.HasPrefix(e.Service, "Addresses") }); got != (row != nil) {
			t.Errorf("from 0.16.1, changed %v: effects %+v", changed, p.Upgrade.Effects)
		}
	}
}

// Which groups change against the Application on the seed.
func TestChangedGroups(t *testing.T) {
	templates := map[string]int{"pve1": 101, "pve2": 102, "pve3": 103}
	for name, c := range map[string]struct {
		set  func(in *Installation)
		want []string
	}{
		"nothing":       {func(*Installation) {}, nil},
		"one more":      {func(in *Installation) { in.group("dbaas").Count++ }, []string{"dbaas"}},
		"cores":         {func(in *Installation) { in.group("dbaas").Cores++ }, []string{"dbaas"}},
		"memory":        {func(in *Installation) { in.group("dbaas").MemoryMiB++ }, []string{"dbaas"}},
		"disk":          {func(in *Installation) { in.group("dbaas").DiskGiB++ }, []string{"dbaas"}},
		"one more node": {func(in *Installation) { g := in.group("dbaas"); g.Nodes = append(slices.Clone(g.Nodes), "pve2") }, []string{"dbaas"}},
		"another node":  {func(in *Installation) { in.group("dbaas").Nodes = []string{"pve1"} }, []string{"dbaas"}},
		// Two machines on two nodes stay as they are; of three, the first node has two.
		"the nodes in another order": {func(in *Installation) {
			in.group("dbaas").Nodes, in.group("kamaji").Nodes = []string{"pve1", "pve3"}, []string{"pve1", "pve2"}
		}, []string{"kamaji"}},
		"autoscaling on": {func(in *Installation) { in.group("kamaji").Autoscale = scale(1, 3) }, []string{"kamaji"}},
		"another store":  {func(in *Installation) { in.Spec.Storage.Boot = "other-lvm" }, []string{"system", "kamaji", "dbaas"}},
		"a template":     {func(*Installation) { templates["pve2"] = 202 }, []string{"kamaji"}},
	} {
		in := builtPlatform(t)
		in.group("dbaas").Nodes, in.group("dbaas").Count = []string{"pve3", "pve1"}, 2
		in.group("kamaji").Nodes, in.group("kamaji").Count = []string{"pve2", "pve1"}, 3
		var groups []any
		for _, g := range in.Spec.platformCluster().NodeGroups {
			var pins []string
			for _, n := range g.Nodes {
				pins = append(pins, n+"=10"+strings.TrimPrefix(n, "pve"))
			}
			groups = append(groups, map[string]any{"name": g.Name, "machineImageId": strings.Join(pins, ","), "machineCount": float64(g.Count),
				"machineCores": float64(g.Cores), "machineMemoryMiB": float64(g.MemoryMiB), "machineRootVolume": map[string]any{"diskSize": float64(g.DiskGiB)}})
		}
		live := map[string]any{"spec": map[string]any{"source": map[string]any{"helm": map[string]any{"valuesObject": map[string]any{
			"proxmox": map[string]any{"storage": in.Spec.Storage.Boot}, "nodeGroups": groups}}}}}
		c.set(in)
		if got := in.changedGroups(live, templates); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
		templates["pve2"] = 102
	}
}

// builtRun is a platform a run has built with one machine per group, and a new apply of it with other settings. before:
// it was built before the platform chart could name the machines that answer, and upgraded since.
func builtRun(t *testing.T, before bool, set func(in *Installation)) *platform {
	t.Helper()
	p := newPlatform(t, RunApply)
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("end %s", end)
	}
	if got := p.recorded(); !slices.Equal(got, []string{"system", "dbaas", "kamaji"}) || !slices.Equal(p.named(), got) {
		t.Fatalf("a new installation: the record %v, the Application %v", got, p.named())
	}
	for group, node := range map[string]string{GroupSystem: "pve1", groupKamaji: "pve2", GroupDBaaS: "pve3"} {
		p.size(p.seed, ClusterName, group, node, 1, 1)
	}
	p.speaks(true, systemMachine, kamajiMachine, dbaasMachine)
	if before {
		p.seed.mu.Lock()
		delete(dig(p.seed.objs[poolApp], "spec", "source", "helm", "valuesObject", "platform", "metallb").(map[string]any), "nodeSelectors")
		p.seed.mu.Unlock()
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		if before {
			in.Status.Clusters[0].Announcers = nil
		}
		set(in)
	})
	for _, id := range []string{stageCluster, stageWorkloadPlatform} {
		p.again(id)
	}
	return p
}

// speaks gives the machines a labelled Node, and on it a MetalLB speaker that is ready, or not.
func (p *platform) speaks(ready bool, machines ...string) {
	for _, name := range machines {
		m := p.seed.obj(capiNS + "machines/" + name)
		labels := maps.Clone(m["metadata"].(map[string]any)["labels"].(map[string]any)) // newPlatform gives every machine one map
		labels[nodeGroupLabel] = strings.Split(name, "-")[2]
		m["metadata"].(map[string]any)["labels"] = labels
		node := strings.TrimSuffix(name, "-x")
		m["status"].(map[string]any)["nodeRef"] = map[string]any{"name": node}
		p.labels(node, labels[nodeGroupLabel])
		pod := meta("speaker-"+name, map[string]any{"app.kubernetes.io/name": "metallb", "app.kubernetes.io/component": "speaker"})
		pod["metadata"].(map[string]any)["namespace"], pod["spec"] = "metallb-system", map[string]any{"nodeName": node}
		pod["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": map[bool]string{true: "True", false: "False"}[ready]}}}
		p.wl.put("/api/v1/namespaces/metallb-system/pods/speaker-"+name, pod)
	}
}

// labels gives the platform cluster a Ready Node with the group label Cluster API writes, or without one (nil).
func (p *platform) labels(node string, group any) {
	labels := map[string]any{}
	if group != nil {
		labels[GroupLabel] = group
	}
	n := meta(node, labels)
	n["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
	p.wl.put("/api/v1/nodes/"+node, n)
}

const systemMachine, kamajiMachine, dbaasMachine = "pc-platform-system-pve1-x", "pc-platform-kamaji-pve2-x", "pc-platform-dbaas-pve3-x"

func (p *platform) recorded() []string {
	_, in, _ := p.state.snapshot()
	return in.Status.Clusters[0].Announcers
}

func (p *platform) named() []string { return namedAnnouncers(p.seed.obj(poolApp)) }

// asked is how many patches the run made of the platform chart's Application.
func (p *platform) asked() int {
	return len(slices.DeleteFunc(slices.Clone(p.seed.patched), func(s string) bool { return !strings.HasPrefix(s, "pc-platform-platform ") }))
}

// synced has ArgoCD sync the platform chart's Application.
func (p *platform) synced() {
	delete(p.seed.unsynced, "pc-platform-platform")
	p.seed.mu.Lock()
	defer p.seed.mu.Unlock()
	source := dig(p.seed.objs[poolApp], "spec", "source")
	p.seed.objs[poolApp]["status"] = map[string]any{"health": map[string]any{"status": "Healthy"}, "sync": map[string]any{"status": "Synced", "comparedTo": map[string]any{"source": source}},
		"operationState": map[string]any{"phase": "Succeeded", "syncResult": map[string]any{"source": source}}}
}

// announcersRow is the row of the plan as the route makes it, with the live read.
func (p *platform) announcersRow(t *testing.T) *PlanChange {
	t.Helper()
	_, in, sec := p.state.snapshot()
	plan, err := PlanFor(in, "")
	if err != nil {
		t.Fatal(err)
	}
	plan.NeedAnnouncers(in, func() (AnnouncersRead, error) {
		site, err := ReadAnnouncers(t.Context(), in, sec)
		if err != nil {
			t.Fatal(err)
		}
		return site, nil
	})
	if up := plan.Upgrade; up != nil {
		return announcersRow(up.Changes)
	}
	return announcersRow(plan.Changes)
}

// The group whose machines change and that is not to answer stops answering before the cluster's Application carries the
// change: a group of a fixed size under a platform that named no machines yet, and one that starts to autoscale.
func TestRunNamesTheMachinesBeforeTheyChange(t *testing.T) {
	all := []string{"system", "dbaas", "kamaji"}
	for name, c := range map[string]struct {
		before bool
		group  string
		set    func(in *Installation)
		kept   []string
	}{
		"dbaas grows, built before":   {true, GroupDBaaS, func(in *Installation) { in.group(GroupSystem).Count, in.group(GroupDBaaS).Count = 2, 2 }, []string{"system"}},
		"another store, built before": {true, "", func(in *Installation) { in.group(GroupSystem).Count, in.Spec.Storage.Boot = 2, "other-lvm" }, []string{"system"}},
		"another template, built before": {true, "", func(in *Installation) {
			in.group(GroupSystem).Count = 2
			in.Spec.NodeImage = NodeImage{Mode: ImageTemplates, Templates: map[string]int{"pve1": 201, "pve2": 202, "pve3": 203}}
		}, []string{"system"}},
		"kamaji autoscales, built before": {true, groupKamaji, func(in *Installation) { in.group(groupKamaji).Autoscale = scale(2, 3) },
			[]string{"system", "dbaas"}},
		"kamaji autoscales, a new installation": {false, groupKamaji, func(in *Installation) { in.group(groupKamaji).Autoscale = scale(2, 3) },
			[]string{"system", "dbaas"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := builtRun(t, c.before, c.set)
			if row := p.announcersRow(t); row == nil || row.To != "the machines of "+strings.Join(c.kept, ", ") || row.Stage != stageCluster {
				t.Errorf("the plan: %+v", row)
			}
			grows := func() bool {
				if c.group == "" { // every machine is replaced: another store or template
					values := dig(p.seed.obj(appsPath+ClusterName), "spec", "source", "helm", "valuesObject")
					return dig(values, "proxmox", "storage") == "other-lvm" || strings.Contains(fmt.Sprint(dig(values, "nodeGroups")), "pve2=202")
				}
				groups, _ := dig(p.seed.obj(appsPath+ClusterName), "spec", "source", "helm", "valuesObject", "nodeGroups").([]any)
				return slices.ContainsFunc(groups, func(g any) bool { return dig(g, "name") == c.group && dig(g, "machineCount") == 2.0 })
			}
			p.seed.unsynced["pc-platform-platform"] = true
			for range 2 { // the second look patches nothing and still waits
				if end := p.once(); end != "defer:waiting_cluster" || !strings.Contains(p.stage(stageCluster).Message, "Waiting for ArgoCD to sync pc-platform-platform") {
					t.Fatalf("end %s: %+v", end, p.stage(stageCluster))
				}
				if grows() || !slices.Equal(p.named(), c.kept) || !slices.Equal(p.recorded(), all) {
					t.Fatalf("before the sync: the group grows %t, the Application names %v, the record %v", grows(), p.named(), p.recorded())
				}
			}
			p.synced()
			if end := p.once(); end != "defer:waiting_cluster" || !grows() || !slices.Equal(p.recorded(), c.kept) || !strings.Contains(p.stage(stageCluster).Message, "machines are Running") {
				t.Fatalf("after the sync: end %s, the group grows %t, the record %v: %+v", end, grows(), p.recorded(), p.stage(stageCluster))
			}
			if n := p.asked(); n != 1 {
				t.Errorf("%d patches of the platform Application: %v", n, p.seed.patched)
			}
		})
	}
}

// Without a ready speaker on a machine of system the run takes no group off, also when it had asked for that already:
// kamaji and dbaas are all that answers, and the sync could wait for the machine of system that this run is to build.
func TestRunNamesNoMachineWithoutASystemSpeaker(t *testing.T) {
	all := []string{"system", "dbaas", "kamaji"}
	for name, c := range map[string]struct{ before, late bool }{
		"built before": {true, false}, "a new installation": {false, false}, "lost after the patch": {false, true},
	} {
		t.Run(name, func(t *testing.T) {
			p := builtRun(t, c.before, func(in *Installation) {
				in.group(GroupSystem).Count, in.group(GroupSystem).Nodes, in.group(GroupDBaaS).Count = 2, []string{"pve2", "pve3"}, 2
			})
			moved := func() bool {
				return strings.Contains(fmt.Sprint(p.nodeGroups()), "pve2=") && p.seed.obj(capiNS+"machinedeployments/pc-platform-system-pve1") == nil
			}
			p.seed.unsynced["pc-platform-platform"] = true
			named, asked := p.named(), 0
			if c.late {
				named, asked = []string{"system"}, 1
				if end := p.once(); end != "defer:waiting_cluster" || !slices.Equal(p.named(), named) || moved() {
					t.Fatalf("before the machine is lost: end %s, named %v: %+v", end, p.named(), p.stage(stageCluster))
				}
			}
			p.speaks(false, systemMachine)
			for range 2 {
				if end := p.once(); end != "defer:waiting_cluster" || !moved() || !strings.Contains(p.stage(stageCluster).Message, "machines are Running") {
					t.Fatalf("end %s, the machines of system are asked for %t: %+v", end, moved(), p.stage(stageCluster))
				}
				if p.asked() != asked || !slices.Equal(p.named(), named) || (c.before && p.recorded() != nil) || (!c.before && !slices.Equal(p.recorded(), all)) {
					t.Fatalf("%d patches, named %v, the record %v", p.asked(), p.named(), p.recorded())
				}
			}
		})
	}
}

// Machines that move to another node: the last ones with a ready speaker stay until one is ready on a machine that takes
// over. In every case a resize was cancelled after it had named system alone, and the settings and the record have all
// three groups again: only a machine of system counts for sure.
func TestLastAnnouncerStaysUntilAnotherIsReady(t *testing.T) {
	const old, next, kamajis, kamajiNext, dbaas = "pc-platform-system-pve1", "pc-platform-system-pve2", "pc-platform-kamaji-pve2", "pc-platform-kamaji-pve3", "pc-platform-dbaas-pve3"
	mds := []string{old, next, kamajis, kamajiNext, dbaas}
	for name, c := range map[string]struct {
		moves  []string // the groups that move
		speaks []string // the MachineDeployments whose machine has a ready speaker
		kept   string   // "" = none
		then   string   // whose speaker is ready next, and then nothing is kept
	}{
		"system, and the new machine has none yet":         {[]string{GroupSystem}, []string{old, kamajis, dbaas}, old, next},
		"system, and the new machine speaks":               {[]string{GroupSystem}, []string{old, next}, "", next},
		"system, and its old machine is lost":              {[]string{GroupSystem}, []string{kamajis, dbaas}, "", next},
		"system, and no machine speaks":                    {[]string{GroupSystem}, nil, "", next},
		"kamaji, beside system":                            {[]string{groupKamaji}, []string{old, kamajis}, "", kamajiNext},
		"both: one machine stays, not one of each":         {[]string{GroupSystem, groupKamaji}, []string{old, kamajis, dbaas}, old, next},
		"both, system is lost, and kamaji has the last":    {[]string{GroupSystem, groupKamaji}, []string{kamajis}, kamajis, next},
		"both, system is lost, and the new kamaji answers": {[]string{GroupSystem, groupKamaji}, []string{kamajis, dbaas}, kamajis, kamajiNext},
	} {
		t.Run(name, func(t *testing.T) {
			p := builtRun(t, false, func(in *Installation) {
				for _, g := range c.moves {
					in.group(g).Nodes = map[string][]string{GroupSystem: {"pve2"}, groupKamaji: {"pve3"}}[g]
				}
			})
			p.seed.mu.Lock()
			dig(p.seed.objs[poolApp], "spec", "source", "helm", "valuesObject", "platform", "metallb").(map[string]any)["nodeSelectors"] = announcerSelectors([]string{GroupSystem})
			p.seed.mu.Unlock()
			var gone []string // what is not to be there in the end
			for _, md := range mds {
				group, node := strings.Split(md, "-")[2], strings.Split(md, "-")[3]
				moves, isNext := slices.Contains(c.moves, group), md == next || md == kamajiNext
				if isNext && !moves {
					continue
				}
				if moves && !isNext {
					gone = append(gone, md)
				}
				p.size(p.seed, ClusterName, group, node, 1, 1)
				p.madeFrom(md+"-x", md, "small", "Running")
				p.speaks(slices.Contains(c.speaks, md), md+"-x")
			}
			check := func(kept string) {
				t.Helper()
				end, s := p.once(), p.stage(stageCluster)
				if end != "defer:waiting_cluster" || strings.Contains(s.Message, "Kept until") != (kept != "") {
					t.Fatalf("end %s: %+v", end, s)
				}
				for _, md := range gone {
					if there := p.seed.obj(capiNS+"machinedeployments/"+md) != nil; there != (md == kept) {
						t.Fatalf("%s is there: %t: %+v", md, there, s)
					}
				}
			}
			check(c.kept)
			check(c.kept)
			p.speaks(true, c.then+"-x")
			group := strings.Split(c.then, "-")[2]
			p.labels(c.then, nil) // the speaker is ready before Cluster API has labelled the Node: MetalLB cannot select it
			check(c.kept)
			p.labels(c.then, group)
			check("")
			for _, md := range gone {
				p.unmachine(md + "-x")
			}
			if end := p.once(); end == "defer:waiting_cluster" {
				t.Fatalf("the old machines are gone: %+v", p.stage(stageCluster))
			}
		})
	}
}

// A resize that was cancelled after ArgoCD had synced system alone: the record and the settings have dbaas again. A run
// that takes kamaji off does not add dbaas in stage 7, where a machine of it is still to join. Stage 9 does.
func TestRunAddsNoGroupBeforeItsMachinesHaveJoined(t *testing.T) {
	alone, both := []string{"system"}, []string{"system", "dbaas"}
	p := builtRun(t, false, func(in *Installation) {
		in.group(groupKamaji).Autoscale, in.group(GroupDBaaS).Count = scale(1, 3), 2
	})
	p.seed.mu.Lock()
	dig(p.seed.objs[poolApp], "spec", "source", "helm", "valuesObject", "platform", "metallb").(map[string]any)["nodeSelectors"] = announcerSelectors(alone)
	p.seed.mu.Unlock()
	p.synced()
	for range 2 {
		if end := p.once(); end != "defer:waiting_cluster" || !strings.Contains(p.stage(stageCluster).Message, "machines are Running") ||
			p.asked() != 0 || !slices.Equal(p.named(), alone) || !slices.Equal(p.recorded(), alone) {
			t.Fatalf("end %s, %d patches, named %v, the record %v: %+v", end, p.asked(), p.named(), p.recorded(), p.stage(stageCluster))
		}
	}
	p.size(p.seed, ClusterName, GroupDBaaS, "pve3", 2, 2)
	p.madeFrom("pc-platform-dbaas-pve3-y", "pc-platform-dbaas-pve3", "small", "Running")
	p.labels("pc-platform-dbaas-pve3-y", GroupDBaaS)
	if end := p.until(30); end != "complete" || !slices.Equal(p.named(), both) || !slices.Equal(p.recorded(), both) {
		t.Fatalf("end %s, named %v, the record %v: %+v\n%+v", end, p.named(), p.recorded(), p.stage(stageCluster), p.stage(stageWorkloadPlatform))
	}
}

// An apply that changes no machine of a platform built before names none, and neither does one that adds a machine to a
// group that is to answer anyway.
func TestRunNamesNoMachineWithoutAChange(t *testing.T) {
	p := builtRun(t, true, func(*Installation) {})
	if row := p.announcersRow(t); row != nil {
		t.Errorf("the plan: %+v", row)
	}
	if end := p.until(30); end != "complete" || p.asked() != 0 || p.named() != nil || p.recorded() != nil {
		t.Fatalf("end %s, %d patches, the Application names %v, the record %v", end, p.asked(), p.named(), p.recorded())
	}
	p = builtRun(t, true, func(in *Installation) { in.group(GroupDBaaS).Count = 2 }) // beside one system machine dbaas answers
	if end := p.once(); end != "defer:waiting_cluster" || p.asked() != 0 || p.recorded() != nil || !strings.Contains(p.stage(stageCluster).Message, "machines are Running") {
		t.Fatalf("end %s, %d patches, the record %v: %+v", end, p.asked(), p.recorded(), p.stage(stageCluster))
	}
}

// A record from before a run named the machines (a restored portal database): what the Application names is taken over,
// and no machine that had stopped answering answers again.
func TestRunTakesOverTheNamesOfALostRecord(t *testing.T) {
	p := builtRun(t, false, func(in *Installation) {
		in.Status.Clusters[0].Announcers = nil
		in.group(GroupSystem).Count = 1
	})
	want := p.named()
	if end := p.until(30); end != "complete" || p.asked() != 0 || !slices.Equal(p.named(), want) || !slices.Equal(p.recorded(), want) {
		t.Fatalf("end %s, %d patches, the Application names %v, the record %v, want %v", end, p.asked(), p.named(), p.recorded(), want)
	}
}

// names has the platform chart's Application name groups, synced.
func (p *platform) names(groups ...string) {
	p.seed.mu.Lock()
	dig(p.seed.objs[poolApp], "spec", "source", "helm", "valuesObject", "platform", "metallb").(map[string]any)["nodeSelectors"] = announcerSelectors(groups)
	p.seed.mu.Unlock()
	p.synced()
}

// A resize that was cancelled after it had asked for system alone and before ArgoCD had synced that, and then a restored
// record from before it, or one that names system alone from an earlier time: every machine may still answer, so the
// resize waits for the sync, however it is started again.
func TestRunWaitsForTheExclusionOfALostRecord(t *testing.T) {
	alone, all := []string{"system"}, []string{"system", "dbaas", "kamaji"}
	for name, record := range map[string][]string{"no record": nil, "an earlier one": alone} {
		t.Run(name, func(t *testing.T) {
			p := builtRun(t, true, func(in *Installation) { in.group(GroupSystem).Count, in.group(GroupDBaaS).Count = 2, 2 })
			p.synced()
			p.seed.unsynced["pc-platform-platform"] = true
			if end := p.once(); end != "defer:waiting_cluster" || !slices.Equal(p.named(), alone) {
				t.Fatalf("the first try: %s, named %v: %+v", end, p.named(), p.stage(stageCluster))
			}
			p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.Clusters[0].Announcers = record })
			p.again(stageCluster)
			grows := func() bool {
				groups, _ := dig(p.seed.obj(appsPath+ClusterName), "spec", "source", "helm", "valuesObject", "nodeGroups").([]any)
				return slices.ContainsFunc(groups, func(g any) bool { return dig(g, "name") == GroupDBaaS && dig(g, "machineCount") == 2.0 })
			}
			for range 2 {
				if end := p.once(); end != "defer:waiting_cluster" || grows() || !slices.Equal(p.recorded(), all) ||
					!strings.Contains(p.stage(stageCluster).Message, "the machines of dbaas stop answering") {
					t.Fatalf("before the sync: %s, dbaas grows %t, the record %v: %+v", end, grows(), p.recorded(), p.stage(stageCluster))
				}
			}
			p.synced()
			if end := p.once(); end != "defer:waiting_cluster" || !grows() || !slices.Equal(p.recorded(), alone) || p.asked() != 1 {
				t.Fatalf("after the sync: %s, dbaas grows %t, the record %v, %d patches: %+v", end, grows(), p.recorded(), p.asked(), p.stage(stageCluster))
			}
		})
	}
}

// A resize that was cancelled after ArgoCD had synced system alone, and the settings put back: the record names every
// group, as the settings do, and the next apply gives dbaas and kamaji addresses again. The plan says so (#1219).
func TestPlanSaysThatACancelledExclusionIsTakenBack(t *testing.T) {
	alone, all := []string{"system"}, []string{"system", "dbaas", "kamaji"}
	p := builtRun(t, false, func(in *Installation) { in.group(GroupSystem).Count, in.group(GroupDBaaS).Count = 2, 2 })
	p.seed.unsynced["pc-platform-platform"] = true
	if end := p.once(); end != "defer:waiting_cluster" || !slices.Equal(p.named(), alone) || !slices.Equal(p.recorded(), all) {
		t.Fatalf("the resize: %s, named %v, the record %v", end, p.named(), p.recorded())
	}
	p.synced()
	if row := p.announcersRow(t); row == nil || row.From != row.To {
		t.Errorf("a Retry of the resize moves no address, the sync has: %+v", row)
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) {
		in.group(GroupSystem).Count, in.group(GroupDBaaS).Count = 1, 1
	})
	if row := p.announcersRow(t); row == nil || row.From != "the machines of system" || row.To != "the machines of system, dbaas, kamaji" ||
		row.Stage != stageWorkloadPlatform || !strings.Contains(row.Impact, "a connection open to it can be cut") {
		t.Errorf("the plan: %+v", row)
	}
	p.again(stageCluster)
	p.again(stageWorkloadPlatform)
	if end := p.until(30); end != "complete" || !slices.Equal(p.named(), all) {
		t.Fatalf("the next apply: %s, named %v", end, p.named())
	}
	if row := p.announcersRow(t); row != nil {
		t.Errorf("the plan after it: %+v", row)
	}
}

// A restored record that names system alone, as the Application does, while the sync of that runs or failed: ArgoCD's
// history says that every group answered until then, so the resize waits for the sync, and the plan has the move (#1219).
func TestRunReadsTheLastSuccessfulSync(t *testing.T) {
	alone, all := []string{"system"}, []string{"system", "dbaas", "kamaji"}
	for _, phase := range []string{"Running", "Failed"} {
		t.Run(phase, func(t *testing.T) {
			p := builtRun(t, false, func(in *Installation) {
				in.group(GroupSystem).Count, in.group(GroupDBaaS).Count, in.Status.Clusters[0].Announcers = 2, 2, []string{"system"}
			})
			before := map[string]any{"helm": map[string]any{"valuesObject": map[string]any{"platform": map[string]any{"metallb": map[string]any{"nodeSelectors": announcerSelectors(all)}}}}}
			p.names(alone...)
			p.seed.mu.Lock()
			status := p.seed.objs[poolApp]["status"].(map[string]any)
			status["history"] = []any{map[string]any{"id": 0.0, "source": map[string]any{}}, map[string]any{"id": 1.0, "source": before}}
			status["operationState"].(map[string]any)["phase"] = phase
			status["sync"].(map[string]any)["status"] = "OutOfSync"
			p.seed.mu.Unlock()
			p.seed.unsynced["pc-platform-platform"] = true
			if row := p.announcersRow(t); row == nil || row.From != "the machines of system, dbaas, kamaji" || row.To != "the machines of system" || row.Stage != stageCluster {
				t.Errorf("the plan: %+v", row)
			}
			if end := p.once(); end != "defer:waiting_cluster" || !slices.Equal(p.recorded(), all) || !strings.Contains(p.stage(stageCluster).Message, "the machines of dbaas stop answering") {
				t.Fatalf("before the sync: %s, the record %v: %+v", end, p.recorded(), p.stage(stageCluster))
			}
			p.synced()
			if end := p.once(); end != "defer:waiting_cluster" || !slices.Equal(p.recorded(), alone) || !strings.Contains(p.stage(stageCluster).Message, "machines are Running") {
				t.Fatalf("after the sync: %s, the record %v: %+v", end, p.recorded(), p.stage(stageCluster))
			}
		})
	}
}

// Which choices of groups can be in force, from what ArgoCD says of the Application.
func TestAnnouncing(t *testing.T) {
	source := func(groups ...string) map[string]any {
		return map[string]any{"helm": map[string]any{"valuesObject": map[string]any{"platform": map[string]any{"metallb": map[string]any{"nodeSelectors": announcerSelectors(groups)}}}}}
	}
	a, b, c, rec := []string{"system"}, []string{"system", "dbaas"}, []string{"system", "kamaji"}, []string{"system", "dbaas", "kamaji"}
	app := func(phase string, newest any, history ...any) map[string]any {
		return map[string]any{"spec": map[string]any{"source": source(a...)}, "status": map[string]any{"history": history,
			"operationState": map[string]any{"phase": phase, "syncResult": map[string]any{"source": newest}}}}
	}
	entry := func(groups ...string) any { return map[string]any{"source": source(groups...)} }
	for name, tc := range map[string]struct {
		live map[string]any
		want [][]string
	}{
		"not read":                     {nil, [][]string{rec}},
		"no sync to go by":             {app("Running", nil), [][]string{rec, a}},
		"the newest sync succeeded":    {app("Succeeded", source(b...), entry(c...)), [][]string{b, a}},
		"it runs, one succeeded":       {app("Running", source(a...), entry(b...), entry(c...)), [][]string{c, a, a}},
		"it failed, and another is on": {app("Error", source(c...), entry(b...)), [][]string{b, c, a}},
		"a chart that names none":      {app("Failed", source(a...), map[string]any{"source": map[string]any{}}), [][]string{nil, a, a}},
	} {
		if got := announcing(tc.live, rec); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if got := mayAnnounce(app("Failed", source(a...), entry(b...)), a); !slices.Equal(got, b) {
		t.Errorf("the last successful sync counts beside a failed one: %v, want %v", got, b)
	}
	if got := mayAnnounce(app("Running", source(a...)), nil); !slices.Equal(got, speakerGroups) {
		t.Errorf("no record and no sync to go by: %v", got)
	}
}

// A run restored from while it stood in stage 9, past the take-over of stage 7: what the platform names is rendered as
// it is, at every look, also where the settings would choose other groups. The next plan names that move.
func TestAResumedRunMovesNoAddress(t *testing.T) {
	alone, all := []string{"system"}, []string{"system", "dbaas", "kamaji"}
	p := builtRun(t, false, func(in *Installation) { in.Status.Clusters[0].Announcers = nil })
	p.names(alone...)
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
		for i := range run.Stages {
			if run.Stages[i].ID == stageCluster {
				run.Stages[i].State = StageDone
			}
		}
	})
	const other = "pc-platform-kamaji" // in the wave of the platform chart
	p.seed.unsynced[other] = true
	p.seed.objs[appsPath+other]["status"] = map[string]any{"sync": map[string]any{"status": "OutOfSync"}}
	for range 2 {
		if end := p.once(); end != "defer:waiting_workload_platform" || !slices.Equal(p.named(), alone) || p.recorded() != nil {
			t.Fatalf("end %s, named %v, the record %v: %+v", end, p.named(), p.recorded(), p.stage(stageWorkloadPlatform))
		}
	}
	delete(p.seed.unsynced, other)
	for range 2 { // the second: the worker was lost between the record and the end of the stage
		if end := p.until(30); end != "complete" || !slices.Equal(p.named(), alone) || !slices.Equal(p.recorded(), alone) {
			t.Fatalf("end %s, named %v, the record %v: %+v", end, p.named(), p.recorded(), p.stage(stageWorkloadPlatform))
		}
		kept := p.receipt(stageWorkloadPlatform)
		p.again(stageWorkloadPlatform)
		p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
			for i := range run.Stages {
				if run.Stages[i].ID == stageWorkloadPlatform {
					run.Stages[i].Receipt = &kept
				}
			}
		})
	}
	if row := p.announcersRow(t); row == nil || row.From != "the machines of system" || row.To != "the machines of system, dbaas, kamaji" || row.Stage != stageWorkloadPlatform {
		t.Errorf("the plan of a new run: %+v", row)
	}
	p.again(stageCluster)
	p.again(stageWorkloadPlatform)
	if end := p.until(30); end != "complete" || !slices.Equal(p.named(), all) || !slices.Equal(p.recorded(), all) {
		t.Fatalf("the next run: %s, named %v, the record %v", end, p.named(), p.recorded())
	}
}

// The upgrade that corrects a restored record, on a platform whose machines a cancelled resize had named: it changes no
// machine and moves no address, although the settings would choose other groups. Once it has recorded them, the plan
// names that move, also the plan of a Retry of the same upgrade.
func TestTheWayOutMovesNoAddress(t *testing.T) {
	alone := []string{"system"}
	p, old, cur := restored(t)
	p.names(alone...)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.Clusters[0].Announcers = nil })
	if row := p.announcersRow(t); row != nil {
		t.Errorf("the plan of the upgrade: %+v", row)
	}
	_, in, _ := p.state.snapshot()
	p.start(t, cur.SHA256, must(PlanFor(in, "")).Upgrade.Confirm)
	moves := func(row *PlanChange) bool {
		return row != nil && row.To == "the machines of system, dbaas, kamaji" && row.Stage == stageWorkloadPlatform
	}
	if end := p.until(30); end != "complete" || p.asked() != 0 || !slices.Equal(p.named(), alone) || !slices.Equal(p.recorded(), alone) {
		t.Fatalf("end %s, %d patches, named %v, the record %v: %+v", end, p.asked(), p.named(), p.recorded(), p.stage(stageWorkloadPlatform))
	}
	if row := p.announcersRow(t); !moves(row) {
		t.Errorf("the plan after it: %+v", row)
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Status.BOM, in.Status.TargetBOM = &old, &cur }) // it failed after stage 9
	if row := p.announcersRow(t); !moves(row) {
		t.Errorf("the plan of a Retry: %+v", row)
	}
}

// The upgrade from 0.16.1, with one and with two machines per group: no machine is named, nothing is asked of the
// platform chart's Application but its new version, and the plan has no row. The first change of machines afterwards
// names them.
func TestUpgradeMovesNoAddress(t *testing.T) {
	for i, count := range []int{1, 2, 2} {
		old, ok := Lookup(previousSHA256["0.16.1"])
		if !ok {
			t.Fatal("this build does not embed the 0.16.1 BOM")
		}
		withCurrentBOM(t, func(b *BOM) { b.Release = "0.17.0" }) // a "-dev" BOM is no target
		cur, _ := Current()
		from, to := refOf(old), refOf(cur)
		p := newPlatform(t, RunApply)
		p.mutate(func(run *Run, in *Installation, _ *Secrets) {
			run.BOM, in.Status.BOM = from, &from
			for _, g := range NodeGroupNames {
				in.group(g).Count = count
			}
		})
		for group, node := range map[string]string{GroupSystem: "pve1", groupKamaji: "pve2", GroupDBaaS: "pve3"} {
			p.size(p.seed, ClusterName, group, node, count, count)
			for i := 1; i < count; i++ {
				m := meta(ClusterName+"-"+group+"-"+node+"-y", map[string]any{"cluster.x-k8s.io/cluster-name": ClusterName})
				m["status"] = map[string]any{"phase": "Running"}
				p.seed.put(capiNS+"machines/"+ClusterName+"-"+group+"-"+node+"-y", m)
				n := meta(ClusterName+"-"+group+"-"+node+"-y", map[string]any{GroupLabel: group})
				n["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
				p.wl.put("/api/v1/nodes/"+ClusterName+"-"+group+"-"+node+"-y", n)
			}
		}
		run := func() (end string) {
			for range 3 { // the provider's pod is replaced on the seed, then on the platform cluster
				if end = p.until(40); end == "complete" {
					break
				}
				capmoxRolls(p.seed)
				capmoxRolls(p.wl)
			}
			return end
		}
		p.upTo(stageSeedPlatform)
		if end := run(); end != "complete" {
			t.Fatalf("%d: the installing run: %s: %+v", count, end, p.stage(stageCluster))
		}
		if row := p.announcersRow(t); row != nil {
			t.Errorf("%d: the plan of the upgrade: %+v", count, row)
		}
		if i == 2 { // the settings change machines too: before the chart is there, so nothing is asked of the old one
			p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(GroupDBaaS).Count = 3 })
			if row := p.announcersRow(t); row == nil || !strings.Contains(row.Impact, "make the upgrade first") {
				t.Errorf("the plan of the upgrade with another size: %+v", row)
			}
			p.start(t, to.SHA256, "upgrade lab to 0.17.0")
			if end := run(); end != "defer:waiting_cluster" || p.asked() != 0 || p.recorded() != nil || !strings.Contains(p.stage(stageCluster).Message, "7 of 8 machines are Running") {
				t.Fatalf("the upgrade with another size: %s, %d patches, the record %v: %+v", end, p.asked(), p.recorded(), p.stage(stageCluster))
			}
			break
		}
		p.start(t, to.SHA256, "upgrade lab to 0.17.0")
		if end := run(); end != "complete" {
			t.Fatalf("%d: the upgrade: %s: %+v\n%+v", count, end, p.stage(stageCluster), p.stage(stageWorkloadPlatform))
		}
		_, in, _ := p.state.snapshot()
		if v := str(p.seed.obj(poolApp), "spec", "source", "targetRevision"); *in.Status.BOM != to || v != "0.1.5" || p.asked() != 0 || p.named() != nil || p.recorded() != nil {
			t.Fatalf("%d: BOM %+v, chart %s, %d patches, the Application names %v, the record %v", count, in.Status.BOM, v, p.asked(), p.named(), p.recorded())
		}
		if count == 1 {
			continue
		}
		p.speaks(true, systemMachine)
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(GroupDBaaS).Count = 3 })
		if row := p.announcersRow(t); row == nil || row.To != "the machines of system" {
			t.Errorf("the plan of the first growth: %+v", row)
		}
		p.again(stageCluster)
		p.seed.unsynced["pc-platform-platform"] = true
		if end := p.once(); end != "defer:waiting_cluster" || !slices.Equal(p.named(), []string{"system"}) || !strings.Contains(p.stage(stageCluster).Message, "the machines of dbaas stop answering") {
			t.Fatalf("the first growth: %s, named %v: %+v", end, p.named(), p.stage(stageCluster))
		}
		// Cancelled here and the settings put back: the next apply finishes the move, and the plan says so.
		p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(GroupDBaaS).Count = 2 })
		if row := p.announcersRow(t); row == nil || row.To != "the machines of system" || row.Stage != stageWorkloadPlatform {
			t.Errorf("the plan after the cancel: %+v", row)
		}
		p.synced()
		p.again(stageCluster)
		p.again(stageWorkloadPlatform)
		if end := run(); end != "complete" || p.asked() != 1 || !slices.Equal(p.named(), []string{"system"}) || !slices.Equal(p.recorded(), []string{"system"}) || p.announcersRow(t) != nil {
			t.Fatalf("after the cancel: %s, %d patches, named %v, the record %v", end, p.asked(), p.named(), p.recorded())
		}
	}
}

// A replacement of the machines names them before its first step, once.
func TestRollNamesTheMachinesFirst(t *testing.T) {
	old := copyBOM(embeddedOld(t))
	compBOM(old, ClusterWorkload, platformComponent).Chart.Version = "0.1.5"
	overridePrevious(t, "0.8.1", Embedded{SHA256: previousSHA256["0.8.1"], BOM: old})
	p, _ := rolling(t)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.group(GroupSystem).Count = 2 })
	p.speaks(true, systemMachine)
	p.seed.unsynced["pc-platform-platform"] = true
	if end := p.once(); end != "defer:waiting_cluster" || p.rollStep() != 0 || !slices.Equal(p.named(), []string{"system"}) {
		t.Fatalf("end %s, step %d, named %v: %+v", end, p.rollStep(), p.named(), p.stage(stageCluster))
	}
	p.synced()
	for range 2 {
		if end := p.once(); end != "defer:waiting_cluster" || p.rollStep() != 1 || p.asked() != 1 || !slices.Equal(p.recorded(), []string{"system"}) {
			t.Fatalf("end %s, step %d, %d patches, the record %v: %+v", end, p.rollStep(), p.asked(), p.recorded(), p.stage(stageCluster))
		}
	}
}

// The sync that stage 7 waits for needs the token of the seed's ArgoCD, which stage 8 renews: an expired one is renewed
// before the wait, also on a Retry of a run that had already taken the group off.
func TestRunRenewsTheRegistrationBeforeTheExclusion(t *testing.T) {
	p := builtRun(t, false, func(in *Installation) { in.group(groupKamaji).Autoscale = scale(2, 3) })
	p.seed.unsynced["pc-platform-platform"] = true
	for i := range 2 {
		tokens := len(p.wl.tokens)
		p.seed.objs[managerSecret]["metadata"].(map[string]any)["annotations"].(map[string]any)[tokenExpiryAnnotation] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		if end := p.once(); end != "defer:waiting_cluster" || !strings.Contains(p.stage(stageCluster).Message, "Waiting for ArgoCD to sync pc-platform-platform") {
			t.Fatalf("look %d: end %s: %+v", i, end, p.stage(stageCluster))
		}
		expires, _ := time.Parse(time.RFC3339, str(p.seed.obj(managerSecret), "metadata", "annotations", tokenExpiryAnnotation))
		if len(p.wl.tokens) != tokens+1 || time.Until(expires) < managerTokenRenew {
			t.Fatalf("look %d waits for a sync with a token that expired: %d new tokens, expires %s", i, len(p.wl.tokens)-tokens, expires)
		}
	}
}

// What answers is recorded until the wave of the platform chart has synced another choice: a run that ends between
// stage 7 and that wave leaves the record, and the plan still says that addresses move.
func TestRunKeepsTheAnnouncersUntilTheyMove(t *testing.T) {
	p := builtRun(t, false, func(in *Installation) { in.Status.Clusters[0].Announcers = []string{"system", "dbaas"} }) // kamaji did autoscale, and does not any more
	p.names("system", "dbaas")
	p.seed.unsynced["pc-platform-cert-manager"] = true // stage 9, wave 1
	p.seed.objs[appsPath+"pc-platform-cert-manager"]["status"] = map[string]any{"sync": map[string]any{"status": "OutOfSync"}}
	if end := p.until(10); end != "defer:waiting_workload_platform" || !slices.Equal(p.recorded(), []string{"system", "dbaas"}) {
		t.Fatalf("end %s, the record %v: %+v", end, p.recorded(), p.stage(stageCluster))
	}
	if row := p.announcersRow(t); row == nil || row.From != "the machines of system, dbaas" || row.To != "the machines of system, dbaas, kamaji" {
		t.Errorf("the plan of the retry: %+v", row)
	}
}

// A system machine that alone answers for the addresses and is deleted before the new one exists takes them all away.
func TestRollSaysWhenNoAddressAnswers(t *testing.T) {
	in, cur := builtPlatform(t), embedded(t)
	says := func() bool {
		rows := rollRows(in, cur, cur, RollRead{DeleteFirst: []string{"system/pve1"}})
		return slices.ContainsFunc(rows, func(c PlanChange) bool {
			return strings.HasPrefix(c.Name, "roll/system@") && strings.Contains(c.Impact, "NO tenant API server, database or other address answers meanwhile")
		})
	}
	if says() {
		t.Error("every machine answers, and the row says that none does")
	}
	in.Status.Clusters[0].Announcers = []string{"system"}
	if !says() {
		t.Error("the row does not say that no address answers")
	}
}
