package platformlife

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mutex-solutions/proxcloud/internal/cloud/kamaji"
	"github.com/mutex-solutions/proxcloud/internal/cloud/pve"
)

func scale(lo, hi int) *Autoscale { return &Autoscale{Enabled: true, Min: lo, Max: hi} }

// group is a node group of the installation's platform cluster.
func (in *Installation) group(name string) *NodeGroup {
	for i := range in.Spec.Clusters[0].NodeGroups {
		if g := &in.Spec.Clusters[0].NodeGroups[i]; g.Name == name {
			return g
		}
	}
	return nil
}

func TestAutoscaleValidate(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*Installation)
		want string // "" = valid
	}{
		"on, the count is not read":    {func(in *Installation) { g := in.group("kamaji"); g.Autoscale, g.Count = scale(1, 6), 0 }, ""},
		"off, the bounds are not read": {func(in *Installation) { in.group("kamaji").Autoscale = &Autoscale{Min: 9} }, ""},
		"min below the nodes": {func(in *Installation) {
			g := in.group("system")
			g.Nodes, g.Autoscale = []string{"pve1", "pve2"}, scale(1, 4)
		}, "nodeGroups[0].autoscale.min 1: at least one machine per chosen node (2)"},
		"no min":        {func(in *Installation) { in.group("dbaas").Autoscale = scale(0, 4) }, "nodeGroups[2].autoscale.min 0"},
		"max below min": {func(in *Installation) { in.group("dbaas").Autoscale = scale(3, 2) }, "nodeGroups[2].autoscale.max 2: min (3) or more"},
		"max above all": {func(in *Installation) { in.group("dbaas").Autoscale = scale(3, 65) }, "at most 64"},
		"off, no count": {func(in *Installation) { g := in.group("dbaas"); g.Autoscale, g.Count = &Autoscale{}, 0 }, "nodeGroups[2].count 0"},
		// 20 addresses: 2 of the control plane, three groups with one surge each. 14 machines at the maximum still fit.
		"the addresses at the maximum":          {func(in *Installation) { in.group("dbaas").Autoscale = scale(1, 13) }, ""},
		"one address too few at the maximum":    {func(in *Installation) { in.group("dbaas").Autoscale = scale(1, 14) }, "nodeRange holds 20 addresses"},
		"the sandbox range at the maximum":      {func(in *Installation) { in.Spec.Sandbox = sharedSandbox(); in.Spec.Sandbox.Autoscale = scale(1, 15) }, ""},
		"one address too few for the sandboxes": {func(in *Installation) { in.Spec.Sandbox = sharedSandbox(); in.Spec.Sandbox.Autoscale = scale(1, 16) }, "need 17"},
		"the sandbox cluster's own group": {func(in *Installation) {
			in.Spec.Sandbox = separateSandbox()
			in.Spec.Sandbox.System.Autoscale = scale(1, 0)
		}, "spec.sandbox.system.autoscale.max 0"},
	} {
		in := validInstallation(t)
		c.edit(in)
		if err := in.Validate(); (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// A PUT without the object keeps the stored one, group by group, as a console from before it sends every PUT; off is
// said. The JSON is the one of the API.
func TestAutoscaleKeepAndOff(t *testing.T) {
	old := validInstallation(t).Spec
	old.Clusters[0].NodeGroups[0].Autoscale, old.Clusters[0].NodeGroups[1].Autoscale = scale(1, 3), scale(2, 4)
	old.Sandbox = separateSandbox()
	old.Sandbox.Autoscale, old.Sandbox.System.Autoscale = scale(1, 5), scale(1, 2)
	var next Spec
	raw, _ := json.Marshal(old)
	if !strings.Contains(string(raw), `"autoscale":{"enabled":true,"min":1,"max":3}`) || !strings.Contains(string(raw), `"diskGiB":40,"autoscale":{"enabled":true,"min":1,"max":5}`) {
		t.Fatalf("the settings as JSON: %s", raw)
	}
	if err := json.Unmarshal(raw, &next); err != nil {
		t.Fatal(err)
	}
	for i := range next.Clusters[0].NodeGroups {
		next.Clusters[0].NodeGroups[i].Autoscale = nil
	}
	next.Clusters[0].NodeGroups[1].Autoscale = &Autoscale{}
	next.Sandbox.Autoscale, next.Sandbox.System.Autoscale = nil, &Autoscale{Enabled: false}
	KeepAutoscale(&old, &next)
	g := next.Clusters[0].NodeGroups
	if !reflect.DeepEqual(g[0].Autoscale, scale(1, 3)) || g[1].Autoscale.on() || g[2].Autoscale != nil || !reflect.DeepEqual(next.Sandbox.Autoscale, scale(1, 5)) || next.Sandbox.System.Autoscale.on() {
		t.Fatalf("kept: %s", jsonOf(next))
	}
	off := Spec{Clusters: old.Clusters, Sandbox: &SandboxSpec{Placement: SandboxOff}}
	KeepAutoscale(&old, &off)
	if off.Sandbox.Autoscale != nil {
		t.Fatal("sandboxes that are off keep a group's autoscale")
	}
}

// A platform whose BOM names a cluster chart without the autoscaler is refused the switch until its upgrade.
func TestAutoscaleNeedsTheChart(t *testing.T) {
	old, ok := Lookup(previousSHA256["0.16.0"])
	if !ok {
		t.Fatal("this build does not embed the 0.16.0 BOM")
	}
	ref := refOf(old)
	in := validInstallation(t)
	in.Status.BOM, in.Spec.Sandbox = &ref, separateSandbox()
	if p := in.AutoscaleProblems(); p != nil {
		t.Fatalf("nothing asked for: %v", p)
	}
	in.group("dbaas").Autoscale, in.Spec.Sandbox.Autoscale = scale(1, 3), scale(1, 3)
	p := in.AutoscaleProblems()
	if len(p) != 2 || !strings.Contains(p[0], "node group dbaas: autoscale: the platform's BOM (release 0.16.0) names cluster chart 0.1.19") || !strings.Contains(p[1], "node group sandbox: autoscale: ") ||
		!strings.Contains(p[1], "cluster chart 0.1.21") {
		t.Fatalf("problems %q", p)
	}
	in.Status.BOM = nil
	if p := in.AutoscaleProblems(); p != nil {
		t.Fatalf("this build's BOM: %v", p)
	}
	rin := renderInput()
	rin.Cluster.Autoscaler = true
	if _, err := ClusterValues(old.BOM, rin); err == nil || !strings.Contains(err.Error(), "which has no node autoscaler") {
		t.Fatalf("a render on that chart: %v", err)
	}
}

// helmObjects renders the cluster chart of this tree, or chart, with values.
func helmObjects(t *testing.T, release, chart string, values map[string]any) []map[string]any {
	t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	if chart == "" {
		chart = "../../deploy/charts/proxmox-kamaji-cluster"
	}
	f := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(f, yamlDoc(t, values), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(helm, "template", release, chart, "-n", release, "-f", f, "--api-versions", "cilium.io/v2").CombinedOutput()
	if err != nil {
		t.Fatalf("helm template %s: %v\n%s", chart, err, out)
	}
	return yamlObjects(t, out)
}

// A provision time written as a bare number is refused in the chart's own words, not with a template error.
func TestAutoscalerProvisionTimeWithoutAUnit(t *testing.T) {
	v, err := ClusterValues(embedded(t), scaledInput())
	if err != nil {
		t.Fatal(err)
	}
	helmObjects(t, ClusterName, "", v) // renders, and skips without helm
	v["autoscaler"].(map[string]any)["extraArgs"].(map[string]any)["max-node-provision-time"] = 90
	f := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(f, yamlDoc(t, v), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("helm", "template", ClusterName, "../../deploy/charts/proxmox-kamaji-cluster", "-f", f).CombinedOutput()
	if err == nil || !strings.Contains(string(out), `max-node-provision-time "90": hours, minutes and seconds as in 1h5m30s`) {
		t.Fatalf("%v: %s", err, out)
	}
}

func named(objs []map[string]any, kind, name string) map[string]any {
	for _, o := range objs {
		if o["kind"] == kind && str(o, "metadata", "name") == name {
			return o
		}
	}
	return nil
}

// scaledInput is renderInput with every kind of group: system and the shared sandbox group autoscale, kamaji does
// and is held, dbaas has a fixed size.
func scaledInput() RenderInput {
	in := sandboxRender(sharedSandbox())
	for i := range in.Cluster.NodeGroups {
		switch g := &in.Cluster.NodeGroups[i]; g.Name {
		case "system":
			g.Count, g.Max = 2, 5
		case "kamaji", SandboxGroup:
			g.Count, g.Max = len(g.Nodes), 3*len(g.Nodes)
		}
	}
	in.Cluster.Autoscaler, in.Cluster.HoldKamaji, in.Cluster.Autoscaled = true, true, []string{"system", "kamaji"}
	return in
}

// The values of a platform with autoscaled groups, and what the chart makes of them.
// `go test ./internal/platformlife -run TestAutoscaleRender -update` rewrites the file.
func TestAutoscaleRender(t *testing.T) {
	b, in := embedded(t), scaledInput()
	v, err := ClusterValues(b, in)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "render-cluster-values-autoscale.golden.yaml", yamlDoc(t, v))
	objs := helmObjects(t, ClusterName, "", v)
	args := func(objs []map[string]any, cluster string) (string, int) {
		d := named(objs, "Deployment", cluster+"-autoscaler")
		if d == nil {
			t.Fatalf("%s has no autoscaler", cluster)
		}
		c, _ := dig(d, "spec", "template", "spec", "containers").([]any)
		return jsonOf(dig(c[0], "args")), dig(d, "spec", "replicas").(int)
	}
	if a, n := args(objs, ClusterName); n != 1 || !strings.Contains(a, "--startup-taint="+UnsecuredTaintKey+`"`) || !strings.Contains(a, "--max-graceful-termination-sec=1800") ||
		!strings.Contains(a, "--scale-down-enabled=false") || !strings.Contains(a, "--"+keepCustomPods+"=true") {
		t.Errorf("the platform cluster's autoscaler: %d replicas, %s", n, a)
	}
	const size = "cluster.x-k8s.io/cluster-api-autoscaler-node-group-"
	for _, c := range []struct {
		md       string
		min, max string
		replicas any
	}{{"system-pve1", "1", "3", nil}, {"system-pve2", "1", "2", nil}, {"dbaas-pve1", "1", "1", 1}, {"sandbox-pve2", "1", "3", nil}} {
		md := named(objs, "MachineDeployment", ClusterName+"-"+c.md)
		a, _ := dig(md, "metadata", "annotations").(map[string]any)
		if a[size+"min-size"] != c.min || a[size+"max-size"] != c.max || dig(md, "spec", "replicas") != c.replicas {
			t.Errorf("%s: %v, replicas %v", c.md, a, dig(md, "spec", "replicas"))
		}
		if got := a["cluster.x-k8s.io/autoscaling-options-scaledownunneededtime"]; (got == "60m") != strings.HasPrefix(c.md, SandboxGroup) {
			t.Errorf("%s: unneeded time %v", c.md, got)
		}
	}
	// A roll stops it, and the held kamaji group is let go once it is ready.
	in.Cluster.Paused, in.Cluster.HoldKamaji = true, false
	if v, err = ClusterValues(b, in); err != nil {
		t.Fatal(err)
	}
	if a, n := args(helmObjects(t, ClusterName, "", v), ClusterName); n != 0 || strings.Contains(a, "scale-down-enabled") {
		t.Errorf("paused and ready: %d replicas, %s", n, a)
	}
	// What must not be moved says so: the stores once their group autoscales and from then on, kamaji-etcd always, so that
	// turning its group on restarts nothing. A release before the etcd move of this BOM renders its pod as before.
	old := *comp(t, b, ClusterWorkload, "kamaji-etcd")
	old.Chart.Version = "0.18.1"
	if etcd, err := componentPart(b, old, in); err != nil || str(etcd.values, "podAnnotations", safeToEvict) != "" {
		t.Errorf("an older release's kamaji-etcd: %v, %v", etcd.values["podAnnotations"], err)
	}
	for once, want := range map[bool]string{true: "false", false: ""} {
		if in.Cluster.Autoscaled = nil; once {
			in.Cluster.Autoscaled = []string{"system", "kamaji"}
		}
		etcd, err := componentPart(b, *comp(t, b, ClusterWorkload, "kamaji-etcd"), in)
		if err != nil {
			t.Fatal(err)
		}
		store, err := storeChartValues(b, in, *comp(t, b, ClusterWorkload, objectStoreTenant))
		if err != nil {
			t.Fatal(err)
		}
		if e, s := str(etcd.values, "podAnnotations", safeToEvict), str(store, "podAnnotations", safeToEvict); e != "false" || s != want {
			t.Errorf("autoscaled %v: kamaji-etcd says %q, the store %q", once, e, s)
		}
	}

	// The separate sandbox cluster, with its control plane on an autoscaled kamaji group.
	in = sandboxRender(separateSandbox())
	in.Sandbox.ChartVersion, in.Sandbox.Autoscaler, in.Cluster.Autoscaled = "", true, []string{"kamaji"}
	for i := range in.Sandbox.Groups {
		if g := &in.Sandbox.Groups[i]; g.Name == SandboxGroup {
			g.Max = 4
		}
	}
	if v, err = SandboxClusterValues(b, in); err != nil {
		t.Fatal(err)
	}
	objs = helmObjects(t, SandboxClusterName, "", v)
	if a, n := args(objs, SandboxClusterName); n != 1 || !strings.Contains(a, "--startup-taint="+UnsecuredTaintKey) || strings.Contains(a, "max-graceful-termination") ||
		!strings.Contains(a, "--"+keepCustomPods+"=true") { // running sandboxes, also those from before this release
		t.Errorf("the sandbox cluster's autoscaler: %d replicas, %s", n, a)
	}
	if kcp := named(objs, "KamajiControlPlane", SandboxClusterName+"-kamaji-cp"); !sameJSON(dig(kcp, "spec", "apiServer", "resources"), kamaji.ControlPlaneRequests()["apiServer"]) {
		t.Errorf("the sandbox cluster's control plane states no memory: %v", kcp["spec"])
	}
	if cfg := SandboxSiteConfig(in); cfg["maxMachines"] != 4 {
		t.Errorf("config.sandbox.maxMachines %v", cfg["maxMachines"])
	}
	if cfg := SandboxSiteConfig(sandboxRender(separateSandbox())); cfg["maxMachines"] != nil {
		t.Errorf("a fixed group has config.sandbox.maxMachines %v", cfg["maxMachines"])
	}
	in.Sandbox.ChartVersion = "0.1.21"
	if _, err := SandboxClusterValues(b, in); err == nil || !strings.Contains(err.Error(), "has no node autoscaler") {
		t.Errorf("an autoscaled group on chart 0.1.21: %v", err)
	}
}

// The provider flag: absent on a platform that never autoscaled its kamaji group, so nothing changes for it; true with
// it, and false again after, also on the row a run adopts.
func TestControlPlaneRequestsFlag(t *testing.T) {
	flag := func(in RenderInput) any {
		k, _ := ProviderBodies(embedded(t), in, "kc")
		v := dig(k, "config", "cluster", "controlPlaneRequests")
		row := map[string]any{"name": k["name"], "config": map[string]any{"provider": "kamaji", ProviderMarker: in.ID, "cluster": map[string]any{"rootVolumeGiB": 50, "controlPlaneRequests": true}}}
		got, err := AdoptProvider([]map[string]any{row}, k)
		if err != nil || dig(got, "config", "cluster", "rootVolumeGiB") != 50 {
			t.Fatalf("adopted %v: %v", got, err)
		}
		if v != nil && dig(got, "config", "cluster", "controlPlaneRequests") != v {
			t.Errorf("the adopted row says %v, the body %v", dig(got, "config", "cluster", "controlPlaneRequests"), v)
		}
		return v
	}
	in := renderInput()
	if v := flag(in); v != nil {
		t.Errorf("never autoscaled: %v", v)
	}
	if v := flag(scaledInput()); v != true {
		t.Errorf("autoscaled: %v", v)
	}
	in.Cluster.Autoscaled = []string{"kamaji"}
	if v := flag(in); v != false {
		t.Errorf("switched off: %v", v)
	}
}

// builtPlatform is an installed platform whose last run built what its settings say.
func builtPlatform(t *testing.T) *Installation {
	t.Helper()
	cur, _ := Current()
	ref := refOf(cur)
	in := validInstallation(t)
	in.Status.BOM, in.Status.Clusters = &ref, []ClusterStatus{{Name: ClusterName}}
	return in
}

func planRow(t *testing.T, in *Installation, r *AutoscaleRead, name string) (row *PlanChange, p Plan) {
	t.Helper()
	p, err := PlanFor(in, "")
	if err != nil {
		t.Fatal(err)
	}
	if r != nil {
		p.NeedAutoscale(in, func() AutoscaleRead { return *r })
	}
	for i := range p.Changes {
		if p.Changes[i].Name == autoscaleRow+name {
			return &p.Changes[i], p
		}
	}
	return nil, p
}

func live(node string, n int) groupLive {
	return groupLive{Nodes: map[string]int{node: n}, Replicas: n, Ready: n, Settled: true}
}

func TestAutoscalePlanRows(t *testing.T) {
	const runs = "The group runs between 1 and 3 machines. Machines are added when pods do not fit and removed when they are not needed. No machine is replaced by this apply." +
		" The memory up to the maximum is held on its nodes, also against customers' servers and clusters."
	in := builtPlatform(t)
	if row, _ := planRow(t, in, nil, "dbaas"); row != nil {
		t.Fatalf("a fixed group that never autoscaled has a row: %+v", row)
	}
	(&Plan{}).NeedAutoscale(in, func() AutoscaleRead { t.Fatal("no row, and the site is read"); return AutoscaleRead{} })

	// On: the text, the class and the stage; the databases that are not protected.
	in.group("dbaas").Autoscale = scale(1, 3)
	r := &AutoscaleRead{groups: map[string]groupLive{"dbaas": live("pve3", 1)}, oldDatabases: []string{"pc-d-1", "pc-d-2"}}
	row, p := planRow(t, in, r, "dbaas")
	if row == nil || row.Class != ClassChart || row.Stage != stageCluster || row.From != "" || row.To != "1 to 3 machines" || len(p.Blocking) != 0 || row.Impact != runs+
		" A machine with an instance of PostgreSQL, FerretDB or Kafka, or with a MariaDB of one instance, is not removed."+
		" Not protected, because their database chart is older than 0.6.2: pc-d-1, pc-d-2. Update them first, or they can be restarted on another machine." {
		t.Fatalf("on: %+v, blocking %v", row, p.Blocking)
	}
	// Built: no row, whatever the count says; another maximum is a row again.
	in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{"dbaas": {Min: 1, Max: 3, Nodes: "pve3"}}
	in.group("dbaas").Count = 7
	if row, _ := planRow(t, in, nil, "dbaas"); row != nil {
		t.Fatalf("as built: %+v", row)
	}
	// The maximum below what a node runs blocks.
	in.group("dbaas").Autoscale = scale(1, 2)
	r.groups["dbaas"] = live("pve3", 3)
	if row, p = planRow(t, in, r, "dbaas"); row == nil || row.From != "1 to 3 machines" || len(p.Blocking) != 1 || p.Blocking[0] != "autoscale/dbaas: Node pve3 runs 3 machines of group dbaas and its share "+
		"of the new maximum is 2. Lower the minimum first, wait until the autoscaler has removed what is not needed, then lower the maximum." {
		t.Fatalf("the maximum below what runs: %+v, blocking %q", row, p.Blocking)
	}
	// The same maximum over other nodes, or over the same in another order, is other shares: a row, and the same block.
	in.group("dbaas").Autoscale, in.group("dbaas").Nodes = scale(1, 3), []string{"pve3", "pve1"}
	const split = " Both are split again over its nodes: pve3, pve1. A larger maximum gives each node a larger share."
	if row, p = planRow(t, in, r, "dbaas"); row == nil || !strings.HasPrefix(row.Impact, runs+split+" A machine with") || len(p.Blocking) != 1 ||
		!strings.Contains(p.Blocking[0], "Node pve3 runs 3 machines of group dbaas and its share of the new maximum is 2.") {
		t.Fatalf("another node: %+v, blocking %q", row, p.Blocking)
	}
	in.Status.Clusters[0].Autoscale["dbaas"] = AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve1,pve3"}
	if row, _ = planRow(t, in, r, "dbaas"); row == nil {
		t.Fatal("another order of the nodes has no row")
	}
	in.Status.Clusters[0].Autoscale["dbaas"] = AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve3,pve2"}
	if row, _ = planRow(t, in, r, "dbaas"); row == nil || !strings.Contains(row.Impact, split+" Its machines on pve2 are drained and removed.") {
		t.Fatalf("a node that leaves: %+v", row)
	}
	in.Status.Clusters[0].Autoscale["dbaas"] = AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve3"}
	in.group("dbaas").Autoscale, in.group("dbaas").Nodes = scale(1, 2), []string{"pve3"}
	// A site that does not answer blocks too: what runs is what decides.
	if _, p = planRow(t, in, &AutoscaleRead{err: "the machines could not be read; read the plan again"}, "dbaas"); len(p.Blocking) != 1 {
		t.Fatalf("not read: %q", p.Blocking)
	}
	// Off, with what runs now. Nothing blocks.
	in.group("dbaas").Autoscale, in.group("dbaas").Count = &Autoscale{}, 2
	if row, p = planRow(t, in, r, "dbaas"); row == nil || len(p.Blocking) != 0 || row.Impact !=
		"The group becomes 2 machines, spread evenly over its nodes. 3 run now. Machines above that are drained and removed; Cluster API chooses them, whatever runs there." {
		t.Fatalf("off: %+v %q", row, p.Blocking)
	}

	// system restarts the stores once, and only with object storage.
	in = builtPlatform(t)
	in.group("system").Autoscale = scale(1, 3)
	const answers = " Its machines answer for the load balancer addresses: one that is added can disturb every address for some seconds, so choose a minimum that rarely needs more."
	if row, _ = planRow(t, in, nil, "system"); row == nil || row.Impact != runs+answers {
		t.Fatalf("system: %+v", row)
	}
	in.Spec.ObjectStore = &ObjectStoreSpec{Enabled: true}
	if c := in.autoscaleChanges(nil); len(c) != 1 || c[0].Impact != runs+answers+" Both object stores restart once." {
		t.Fatalf("system with object storage: %+v", c)
	}
	in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{"system": {Min: 1, Max: 2, Nodes: "pve1"}}
	if c := in.autoscaleChanges(nil); len(c) != 1 || c[0].Impact != runs+answers {
		t.Fatalf("another maximum restarts no store: %+v", c)
	}

	// The sandbox groups, shared (a group of the platform cluster) and separate.
	for _, sb := range []*SandboxSpec{sharedSandbox(), separateSandbox()} {
		in = builtPlatform(t)
		now := time.Now()
		in.Spec.Sandbox = sb
		in.Status.Sandbox = &SandboxStatus{Placement: sb.Placement, NodeRange: sb.NodeRange, ProxyAddress: sb.ProxyAddress, Count: 1, Nodes: []string{"pve1"}, SystemCount: 1, SystemNodes: []string{"pve2"}, BuiltAt: &now}
		sb.Autoscale = scale(1, 3)
		row, p = planRow(t, in, nil, SandboxGroup)
		if row == nil || (row.Cluster == SandboxClusterName) != (sb.Placement == SandboxSeparate) || row.Impact != runs+" A new machine takes sandboxes after about 25 to 45 minutes. The autoscaler removes "+
			"no machine with a running sandbox." {
			t.Fatalf("%s: %+v", sb.Placement, row)
		}
		if sb.System != nil { // no sandbox runs on it: nothing of theirs is said
			sb.System.Autoscale = scale(1, 3)
			if row, _ := planRow(t, in, nil, SandboxSystemGroup); row == nil || row.Impact != runs+" No sandbox runs on this group. A new machine takes pods after about 25 to 45 minutes." {
				t.Errorf("the system group: %+v", row)
			}
			in.Status.Sandbox.Autoscale = map[string]AutoscaleStatus{SandboxSystemGroup: {Min: 1, Max: 3, Nodes: "pve2"}}
			sb.System.Autoscale = &Autoscale{}
			if row, _ := planRow(t, in, nil, SandboxSystemGroup); row == nil || strings.Contains(row.Impact, "sandbox") {
				t.Errorf("the system group switched off: %+v", row)
			}
			in.Status.Sandbox.Autoscale, sb.System.Autoscale = nil, nil
			// Built with a chart before 0.2.0 the cluster moves to this BOM's, and the first row that asks for it says so.
			const moved = " The cluster pc-sandbox moves to the cluster chart of this release with it. That replaces the pods of its control plane once: requests to its API can fail for some seconds. " +
				"None of its machines is replaced."
			for chart, want := range map[string]bool{"0.1.21": true, kamaji.AutoscaleChartVersion: false} {
				in.Status.Sandbox.ChartVersion = chart
				if row, _ := planRow(t, in, nil, SandboxGroup); row == nil || strings.HasSuffix(row.Impact, moved) != want {
					t.Errorf("a sandbox cluster on chart %s: %+v", chart, row)
				}
			}
			in.Status.Sandbox.ChartVersion, in.group(groupKamaji).Autoscale = "0.1.21", scale(1, 3)
			k, _ := planRow(t, in, nil, groupKamaji)
			if s, _ := planRow(t, in, nil, SandboxGroup); k == nil || !strings.HasSuffix(k.Impact, moved) || strings.Contains(s.Impact, moved) {
				t.Errorf("with the kamaji group in the same apply: %+v, %+v", k, s)
			}
			in.Status.Sandbox.ChartVersion, in.group(groupKamaji).Autoscale = "", nil
		}
		// Nothing of the sandboxes is built for it: no rows of the pool, the access and the machines.
		if slices.ContainsFunc(p.Changes, func(c PlanChange) bool { return c.Name == "sandbox" || c.Name == "sandbox-pool" }) {
			t.Errorf("%s: turning it on lists the machines of a build: %+v", sb.Placement, p.Changes)
		}
		// A fixed group that loses a node says so: a sandbox there is lost.
		sb.Autoscale, in.Status.Sandbox.Nodes = nil, append(slices.Clone(sb.Nodes), "pve3")
		if p, err := PlanFor(in, ""); err != nil || !slices.ContainsFunc(p.Changes, func(c PlanChange) bool {
			return c.Name == "nodes/sandbox" && c.Impact == "The machines of the group on pve3 are drained and removed. A running sandbox on them is lost."
		}) {
			t.Errorf("%s: a node less: %+v, %v", sb.Placement, p.Changes, err)
		}
		in.Status.Sandbox.Nodes = slices.Clone(sb.Nodes)
		sb.Autoscale = scale(2, 3) // a machine more than a run built
		if _, p = planRow(t, in, nil, SandboxGroup); !slices.ContainsFunc(p.Changes, func(c PlanChange) bool {
			return c.Name == "sandbox" && strings.Contains(c.To, "sandbox: 2 to 3 x 2 cores")
		}) {
			t.Errorf("%s: a larger minimum: %+v", sb.Placement, p.Changes)
		}
	}
}

// kamaji: the text with the replacement, the clusters on an older chart, the room for every control plane and one
// more; and the row stays until the control planes state their memory.
func TestAutoscalePlanKamaji(t *testing.T) {
	in := builtPlatform(t)
	in.group("kamaji").Autoscale = scale(1, 3)
	r := &AutoscaleRead{groups: map[string]groupLive{"kamaji": live("pve2", 1)}, controlPlanes: []int{1, 1, 1}, oldClusters: []string{"pc-c-1", "pc-c-2"}}
	const only = " A machine is removed only when no tenant API server runs on it."
	const replaced = " Each tenant API server is replaced once by one with a memory request, one after the other; the old one leaves the load balancer before it stops. The group can grow meanwhile and shrinks only when all are done." + only
	row, p := planRow(t, in, r, "kamaji")
	if row == nil || !strings.HasSuffix(row.Impact, "customers' servers and clusters."+replaced) || len(p.Blocking) != 1 ||
		p.Blocking[0] != "autoscale/kamaji: 2 clusters run a cluster chart older than 0.2.0, whose control planes cannot state the memory they need: pc-c-1, pc-c-2. Update them first." {
		t.Fatalf("on: %+v, blocking %q", row, p.Blocking)
	}
	// A machine of 4 GiB holds 5 (nine tenths of 4096 MiB, 640 MiB each), three hold 15: 14 clusters and one more fit.
	r.oldClusters = nil
	g := in.group("kamaji")
	for _, c := range []struct {
		clusters, ha, max, cores int
		want                     string
	}{
		{14, 0, 3, 2, ""},
		{15, 0, 3, 2, "16 control planes need 10 GiB and the group holds 9.4 GiB at its maximum. Raise the maximum. Larger machines also help, but an apply replaces the ones that run, and while the only one is replaced every tenant API server is away, for minutes."},
		{15, 0, 4, 2, ""},
		{0, 0, 3, 2, ""},
		{0, 4, 3, 2, ""}, // four of three replicas: 12 pods, 3 more while one of them is replaced
		{0, 5, 3, 2, "18 control planes need 11.2 GiB"},
	} {
		r.controlPlanes = nil
		for range c.clusters {
			r.controlPlanes = append(r.controlPlanes, 1)
		}
		for range c.ha {
			r.controlPlanes = append(r.controlPlanes, 3)
		}
		g.Autoscale, g.Cores = scale(1, c.max), c.cores
		got := kamajiRoom(*g, r.controlPlanes, 1)
		if (c.want == "") != (got == "") || !strings.HasPrefix(got, c.want) {
			t.Errorf("%d clusters and %d of three replicas on %d machines: %q, want %q", c.clusters, c.ha, c.max, got, c.want)
		}
	}
	// Three etcd members take two of the fifteen places.
	g.Autoscale, g.Cores = scale(1, 3), 2
	for clusters, want := range map[int]string{12: "", 13: "14 control planes and 3 etcd members need 10 GiB and the group holds 9.4 GiB"} {
		if got := kamajiRoom(*g, slices.Repeat([]int{1}, clusters), etcdThree); (want == "") != (got == "") || !strings.HasPrefix(got, want) {
			t.Errorf("%d clusters beside etcd: %q, want %q", clusters, got, want)
		}
	}
	// 32 GiB with 2 cores: the cores are what is short (14 of 140 thousandths each).
	if got := kamajiRoom(NodeGroup{Cores: 2, MemoryMiB: 32768, Count: 1}, slices.Repeat([]int{1}, 14), 1); !strings.HasPrefix(got, "15 control planes need 2.1 CPU cores and the group holds 2.0. Add machines to the group. ") {
		t.Errorf("many small cores: %q", got)
	}
	// What one asks for is the constant the plan counts with.
	mem, cpu := 0, 5 // the konnectivity server's, which the chart's defaults keep
	for _, c := range kamaji.ControlPlaneRequests() {
		m, err1 := strconv.Atoi(strings.TrimSuffix(str(c.(map[string]any), "requests", "memory"), "Mi"))
		n, err2 := strconv.Atoi(strings.TrimSuffix(str(c.(map[string]any), "requests", "cpu"), "m"))
		if err1 != nil || err2 != nil {
			t.Fatalf("requests %v", c)
		}
		mem, cpu = mem+m, cpu+n
	}
	if mem != controlPlaneMiB || cpu != controlPlaneCPU {
		t.Errorf("a control plane asks for %d MiB and %dm, the plan counts %d and %d", mem, cpu, controlPlaneMiB, controlPlaneCPU)
	}
	// Built, and not ready: the row stays.
	g.Autoscale = scale(1, 3)
	// It blocks nothing any more, whatever was made since: an apply that repairs or upgrades must go on.
	in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{"kamaji": {Min: 1, Max: 3, Nodes: "pve2"}}
	r.controlPlanes, r.oldClusters = slices.Repeat([]int{1}, 40), []string{"pc-c-1"}
	if row, p = planRow(t, in, r, "kamaji"); row == nil || !strings.HasSuffix(row.Impact, "customers' servers and clusters."+replaced) || len(p.Blocking) != 0 {
		t.Fatalf("not ready: %+v %q", row, p.Blocking)
	}
	in.Status.Clusters[0].Autoscale["kamaji"] = AutoscaleStatus{Min: 1, Max: 9, Ready: true, Nodes: "pve2"}
	if row, p = planRow(t, in, r, "kamaji"); len(p.Blocking) != 1 || !strings.Contains(p.Blocking[0], "41 control planes and 3 etcd members need") || strings.Contains(row.Impact, "replaced once") || !strings.HasSuffix(row.Impact, only) {
		t.Fatalf("a lower maximum that does not hold them: %q", p.Blocking)
	}
	in.Status.Clusters[0].Autoscale["kamaji"] = AutoscaleStatus{Min: 1, Max: 3, Ready: true, Nodes: "pve2"}
	if row, _ = planRow(t, in, nil, "kamaji"); row != nil {
		t.Fatalf("ready: %+v", row)
	}
	// Smaller machines at the same maximum hold fewer control planes: by their memory, or by their cores.
	for what, size := range map[string][3]int{"memory": {8192, 2, 1}, "cores": {4096, 4, 1}, "larger now": {2048, 1, 0}} {
		in.Status.Clusters[0].Autoscale["kamaji"] = AutoscaleStatus{Min: 1, Max: 3, Ready: true, Nodes: "pve2", MemoryMiB: size[0], Cores: size[1]}
		if row, p = planRow(t, in, r, "kamaji"); row == nil || len(p.Blocking) != size[2] || (size[2] == 1 && !strings.Contains(p.Blocking[0], "41 control planes and 3 etcd members need")) {
			t.Errorf("%s: %+v, blocking %q", what, row, p.Blocking)
		}
	}
	// Turned on again at the count it was fixed at: nothing has checked it for that many control planes.
	in.Status.Clusters[0].Autoscale["kamaji"] = AutoscaleStatus{Min: 3, Max: 3}
	r.oldClusters = nil
	if _, p = planRow(t, in, r, "kamaji"); len(p.Blocking) != 1 || !strings.Contains(p.Blocking[0], "41 control planes and 3 etcd members need") {
		t.Errorf("fixed at 3 to 1-3: %q", p.Blocking)
	}
}

// Memory: the maximum must fit when it is set, as the minimum must, against all that runs on the node, and only warns once
// a run built it; what runs above a minimum is taken; and a larger maximum of a sandbox group is machines no run has placed.
func TestAutoscaleCapacity(t *testing.T) {
	const gi = 1 << 30
	in := validInstallation(t)
	in.ID = "pi-0a1b2c3d"
	for i := range in.Spec.Clusters[0].NodeGroups {
		in.Spec.Clusters[0].NodeGroups[i].Nodes = []string{"pve1"}
	}
	used, capiVMs, portalVMs, jobs := 0, `[]`, "", `[]`
	var pending func(context.Context) (func([]pve.ClusterResource) []pve.ClusterResource, error)
	noPortal, own := false, map[string]int64(nil)
	row := func(gib int) Check {
		serve := func(vms string) *httptest.Server {
			f := &preflightPVE{extra: map[string]string{"/nodes": `[{"node":"pve1","status":"online","maxmem":` + strconv.Itoa(gib*gi) + `,"mem":` + strconv.Itoa(used*gi) + `}]`, "/cluster/resources": vms, "/cluster/replication": jobs}}
			return httptest.NewServer(http.HandlerFunc(f.serve))
		}
		f, srv := &preflightPVE{}, serve(capiVMs)
		defer srv.Close()
		p := Preflight{Installation: in, CAPI: f.client(t, srv.URL, pve.CAPITokenID)}
		if !noPortal {
			other := serve(cmp.Or(portalVMs, `[]`))
			defer other.Close()
			p.Portal = &pve.Service{C: f.client(t, other.URL, pve.DefaultPlatformTokenID), PendingVMs: pending, ReservedPlatformMemory: own}
		}
		return p.capacity(context.Background())
	}
	vm := func(id, gib int, name, tags string) string {
		return fmt.Sprintf(`{"vmid":%d,"type":"qemu","node":"pve1","status":"running","maxmem":%d,"name":%q,"tags":%q}`, id, gib*gi, name, tags)
	}
	// Seed, two of the control plane, three groups of one: 24 GiB, and 12 of spares. dbaas may grow by three.
	in.group("dbaas").Autoscale = scale(1, 4)
	if c := row(48); c.Status != CheckOK {
		t.Errorf("room for the spares and the maximum: %+v", c)
	}
	if c := row(35); c.Status != CheckFail || !strings.Contains(c.Message, "Node pve1 has room for the minimum and not for the maximum of the groups that autoscale: 1 GiB short.") {
		t.Errorf("room for the minimum: %+v", c)
	}
	if c := row(23); c.Status != CheckFail {
		t.Errorf("no room for the minimum: %+v", c)
	}
	// The maximum is a promise to keep against everything on the node: what the node uses, whoever uses it, and the
	// tenants' stopped VMs, which only the portal's token lists. The minimum is counted as before.
	const lack = "not for the maximum of the groups that autoscale: 1 GiB short."
	used = 5
	if c := row(41); c.Status != CheckOK {
		t.Errorf("room beside what others use: %+v", c)
	}
	if c := row(40); c.Status != CheckFail || !strings.Contains(c.Message, lack) {
		t.Errorf("used by others: %+v", c)
	}
	used, portalVMs = 0, "["+vm(901, 5, "customer", "")+"]"
	if c := row(40); c.Status != CheckFail || !strings.Contains(c.Message, lack) {
		t.Errorf("a customer's VM: %+v", c)
	}
	// Free, and kept for a protected server that fails over to the node.
	portalVMs, jobs = `[{"vmid":902,"type":"qemu","node":"pve2","status":"running","maxmem":5368709120,"name":"ha"}]`, `[{"id":"902-0","guest":902,"target":"pve1"}]`
	if c := row(40); c.Status != CheckFail || !strings.Contains(c.Message, lack) {
		t.Errorf("room kept for a failover: %+v", c)
	}
	// Held for the maximum of a customer's cluster, whose nodes do not run yet; and not known what is held.
	jobs, portalVMs = `[]`, `[]`
	asked := 0
	pending = func(context.Context) (func([]pve.ClusterResource) []pve.ClusterResource, error) {
		asked++
		return func([]pve.ClusterResource) []pve.ClusterResource {
			return []pve.ClusterResource{{Type: "qemu", Node: "pve1", MaxMem: 5 * gi}}
		}, nil
	}
	if c := row(40); c.Status != CheckFail || !strings.Contains(c.Message, lack) {
		t.Errorf("room held for a customer's cluster: %+v", c)
	}
	// With fixed groups alone nothing of it is read: the platform's API may be what is away when an operator checks.
	asked, in.group("dbaas").Autoscale = 0, nil
	if c := row(40); c.Status != CheckOK || asked != 0 {
		t.Errorf("fixed groups: what customers hold was read %d times, %+v", asked, c)
	}
	in.group("dbaas").Autoscale = scale(1, 4)
	pending = func(context.Context) (func([]pve.ClusterResource) []pve.ClusterResource, error) {
		return nil, errors.New("away")
	}
	if c := row(100); c.Status != CheckFail || !strings.Contains(c.Message, "what is held there for customers could not be read: away") {
		t.Errorf("what is held cannot be read: %+v", c)
	}
	pending = nil
	if noPortal = true; row(100).Status != CheckFail {
		t.Errorf("a new maximum without the portal's connection: %+v", row(100))
	}
	noPortal = false
	portalVMs = "[" + vm(901, 5, "pc-platform-dbaas-pve1-a", "pc-platform-pi-0a1b2c3d") + "]" // counted once, and its own
	if capiVMs = portalVMs; row(36).Status != CheckOK {
		t.Errorf("the platform's own machine is no other's: %+v", row(36))
	}
	capiVMs, portalVMs = `[]`, ""
	// What the provider holds for the platform's own groups is part of that maximum, and does not come on top of it.
	if own = map[string]int64{"pve1": 12 << 10}; row(36).Status != CheckOK {
		t.Errorf("beside the platform's own hold: %+v", row(36))
	}
	own = nil
	cur, _ := Current()
	ref := refOf(cur)
	in.Status.BOM = &ref
	in.Status.Clusters = []ClusterStatus{{Name: ClusterName}}
	if c := row(35); c.Status != CheckFail || !strings.Contains(c.Message, lack) {
		t.Errorf("a new maximum on an installed platform: %+v", c)
	}
	// Short even for the minimum, or not known: a new maximum is refused there too, and only a new one.
	if c := row(23); c.Status != CheckFail {
		t.Errorf("a new maximum on a node too small for the minimum: %+v", c)
	}
	if c := row(0); c.Status != CheckFail || !strings.Contains(c.Message, "did not report its memory") {
		t.Errorf("a new maximum on a node of unknown memory: %+v", c)
	}
	if capiVMs = `not json`; row(100).Status != CheckFail {
		t.Errorf("a new maximum while the VMs cannot be read: %+v", row(100))
	}
	in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{"dbaas": {Min: 1, Max: 5, Nodes: "pve1"}}
	if row(100).Status != CheckWarn {
		t.Errorf("a lower maximum while the VMs cannot be read: %+v", row(100))
	}
	capiVMs = `[]`
	for _, gib := range []int{0, 23} {
		if c := row(gib); c.Status != CheckWarn {
			t.Errorf("a lower maximum at %d GiB: %+v", gib, c)
		}
	}
	// The same number of machines, twice as large.
	in.Status.Clusters[0].Autoscale = map[string]AutoscaleStatus{"dbaas": {Min: 1, Max: 4, Nodes: "pve1", MemoryMiB: 2048}}
	if c := row(35); c.Status != CheckFail || !strings.Contains(c.Message, lack) {
		t.Errorf("larger machines: %+v", c)
	}
	in.Status.Clusters[0].Autoscale = nil
	in.Status.Clusters[0].Roll = &RollStatus{Step: 2}
	if c := row(35); c.Status != CheckWarn {
		t.Errorf("a Retry in the middle of a roll: %+v", c)
	}
	in.Status.Clusters[0] = ClusterStatus{Name: ClusterName, Autoscale: map[string]AutoscaleStatus{"dbaas": {Min: 1, Max: 4, Nodes: "pve1"}}}
	if c := row(35); c.Status != CheckWarn || !strings.Contains(c.Message, "Node pve1 no longer has room for the maximum of the groups that autoscale: 1 GiB short.") {
		t.Errorf("built: %+v", c)
	}
	in.Status.Clusters[0].Autoscale["dbaas"] = AutoscaleStatus{Min: 1, Max: 5, Nodes: "pve1"}
	if c := row(35); c.Status != CheckWarn {
		t.Errorf("a maximum lowered from 5 to 4 on a node without the room: %+v", c)
	}
	in.Status.Clusters[0].Autoscale["dbaas"] = AutoscaleStatus{Min: 1, Max: 3, Nodes: "pve1"}
	if c := row(35); c.Status != CheckFail || !strings.Contains(c.Message, lack) {
		t.Errorf("raised from 3 to 4: %+v", c)
	}
	// No group autoscales: a node that customers have filled is none of this row's business.
	in.group("dbaas").Autoscale, used, portalVMs = nil, 13, "["+vm(901, 13, "customer", "")+"]"
	if c := row(36); c.Status != CheckOK {
		t.Errorf("fixed groups beside a customer's VM: %+v", c)
	}
	in.group("dbaas").Autoscale, used, portalVMs = scale(1, 4), 0, ""
	in.Status.Clusters[0].Autoscale["dbaas"] = AutoscaleStatus{Min: 1, Max: 4, Nodes: "pve1"}
	// Two machines above the minimum are taken: a control plane that grows to three does not get their memory.
	in.Spec.Clusters[0].ControlPlane.Replicas = 3
	in.Status.Clusters[0].ControlPlaneReplicas = 1
	if c := row(33); c.Status != CheckWarn {
		t.Errorf("at the minimum the control plane fits: %+v", c)
	}
	capiVMs = "[" + strings.Join([]string{vm(1, 4, "pc-platform-dbaas-pve1-a", "pc-platform-pi-0a1b2c3d"), vm(2, 4, "pc-platform-dbaas-pve1-b", "pc-platform-pi-0a1b2c3d"),
		vm(3, 4, "pc-platform-dbaas-pve1-c", "pc-platform-pi-0a1b2c3d")}, ",") + "]"
	if c := row(33); c.Status != CheckFail || !strings.Contains(c.Message, "from 1 to 3 machines") {
		t.Errorf("with two machines above the minimum: %+v", c)
	}
	in.Spec.Clusters[0].ControlPlane.Replicas, capiVMs = 1, `[]`
	in.Status.BOM, in.Spec.Sandbox = &ref, sharedSandbox()
	in.Status.Sandbox = &SandboxStatus{Placement: SandboxShared, Count: 3, Nodes: []string{"pve1"}}
	in.Spec.Sandbox.Autoscale = scale(1, 3)
	if got := in.sandboxGrowth(); len(got) != 0 {
		t.Errorf("as built: %v", got)
	}
	in.Spec.Sandbox.Autoscale.Max = 4
	if got := in.sandboxGrowth(); !slices.Equal(got, []string{"pve1"}) {
		t.Errorf("a larger maximum: %v", got)
	}
}

// Every version the cluster chart's entry lists in upgradeFrom, with the values this build renders: the chart in the
// BOM renders the same control plane and the same machines. TestUpgradeRollsNoMachine does it with each release's own
// values, for the pairs an upgrade may make today.
func TestClusterChartReplacesNoMachineFromAnyListedVersion(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	cur := embedded(t)
	c := comp(t, cur, ClusterSeed, ClusterName)
	const values = "testdata/render-cluster-values.golden.yaml"
	want := machineFacts(t, helm, clusterChart(t, helm, c.Chart), values)
	for _, v := range c.UpgradeFrom {
		if got := machineFacts(t, helm, publishedClusterChart(t, v), values); !reflect.DeepEqual(got, want) {
			t.Errorf("from %s to %s another control plane or machine template is rendered", v, c.Chart.Version)
		}
	}
	prev, _ := Previous()
	for _, b := range prev {
		if v := comp(t, b.BOM, ClusterSeed, ClusterName).Chart.Version; !slices.Contains(c.UpgradeFrom, v) && v != c.Chart.Version && kamaji.ChartHasPlacement(v) {
			t.Errorf("release %s pins cluster chart %s, which upgradeFrom does not list", b.Release, v)
		}
	}
}

// publishedClusterChart is the cluster chart at version as some kept BOM pins it, for the platform or for tenants.
func publishedClusterChart(t *testing.T, version string) string {
	t.Helper()
	prev, err := Previous()
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range prev {
		for _, c := range []Chart{comp(t, b.BOM, ClusterSeed, ClusterName).Chart, b.TenantCharts.Kubernetes} {
			if c.Version == version {
				return pinnedChart(t, c)
			}
		}
	}
	t.Fatalf("no kept BOM pins cluster chart %s", version)
	return ""
}

// The separate sandbox cluster is pinned to the chart it was built with, and the pin moves to the BOM's when a group of
// it is set to autoscale. That move replaces no machine: every machine and bootstrap template and every
// MachineDeployment's machine template is the one the old chart rendered, and so is the control plane but for the
// arguments of its API server and of konnectivity (0.2.0), the probe times (0.2.1), the CPU requests (0.2.2) and the spread of a single one (0.3.1), which replace the control plane's pods and the agents once.
func TestSandboxChartMoveReplacesNoMachine(t *testing.T) {
	facts := func(chart string, in RenderInput) map[string]any {
		v, err := SandboxClusterValues(embedded(t), in)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]any{}
		for _, o := range helmObjects(t, SandboxClusterName, chart, v) {
			key := fmt.Sprintf("%s %s", o["kind"], str(o, "metadata", "name"))
			switch o["kind"] {
			case "KamajiControlPlane":
				withoutPlaneArgs(o)
				out[key] = o
			case "ProxmoxMachineTemplate", "KubeadmConfigTemplate", "ProxmoxCluster", "InClusterIPPool":
				out[key] = o
			case "MachineDeployment":
				out[key] = dig(o, "spec", "template")
			}
		}
		return out
	}
	for _, v := range []string{"0.1.20", "0.1.21"} {
		in := sandboxRender(separateSandbox())
		in.Sandbox.ChartVersion = v
		old := facts(publishedClusterChart(t, v), in)
		in.Sandbox.ChartVersion, in.Sandbox.Autoscaler, in.Sandbox.Groups[0].Max = "", true, 4
		if now := facts("", in); len(old) < 8 || !reflect.DeepEqual(old, now) {
			t.Errorf("the move from chart %s renders other machines or another control plane:\n%s\n%s", v, jsonOf(old), jsonOf(now))
		}
	}
}

// withoutPlaneArgs takes from a rendered KamajiControlPlane what cluster charts 0.2.0 to 0.3.1 add to one replica without sign-in. The run
// writes shutdownFlag and agentFlag on a cluster of an older chart (controlPlaneArgs), so the chart must have both.
func withoutPlaneArgs(kcp map[string]any) {
	spec, _ := kcp["spec"].(map[string]any)
	// The chart the BOM pins can still be one before 0.2.2, without the CPU requests.
	for _, c := range []struct{ path, cpu string }{{"apiServer", "30m"}, {"controllerManager", "10m"}, {"scheduler", "5m"}, {"addons.konnectivity.server", "5m"}} {
		m, _ := dig(spec, strings.Split(c.path, ".")...).(map[string]any)
		if sameJSON(m["resources"], map[string]any{"requests": map[string]any{"cpu": c.cpu}}) {
			if delete(m, "resources"); len(m) == 0 {
				delete(spec, c.path)
			}
		}
	}
	if d, _ := spec["deployment"].(map[string]any); sameJSON(d["podAdditionalMetadata"], map[string]any{"annotations": map[string]any{safeToEvict: "false"}}) {
		delete(d, "podAdditionalMetadata")
	}
	if d, _ := spec["deployment"].(map[string]any); sameJSON(d["topologySpreadConstraints"], []any{map[string]any{"maxSkew": 1, "topologyKey": "kubernetes.io/hostname", "whenUnsatisfiable": "ScheduleAnyway"}}) {
		delete(d, "topologySpreadConstraints") // from 0.3.1 with one replica too
		delete(d, "additionalMetadata")        // from 0.3.1, on the Deployment and not on its pods
	}
	// Or 0.2.0, without the times.
	if api, _ := spec["apiServer"].(map[string]any); sameJSON(api["probes"], map[string]any{"readiness": map[string]any{"timeoutSeconds": 15, "periodSeconds": 1}}) {
		delete(api, "probes")
	}
	if sameJSON(spec["apiServer"], map[string]any{"extraArgs": []any{shutdownFlag}}) {
		delete(spec, "apiServer")
	}
	if sameJSON(spec["deployment"], map[string]any{"probes": map[string]any{
		"startup":   map[string]any{"initialDelaySeconds": 10, "timeoutSeconds": 15, "periodSeconds": 10, "failureThreshold": 24},
		"liveness":  map[string]any{"initialDelaySeconds": 10, "timeoutSeconds": 15, "periodSeconds": 10, "failureThreshold": 8},
		"readiness": map[string]any{"timeoutSeconds": 15}}}) {
		delete(spec, "deployment")
	}
	if addons, _ := spec["addons"].(map[string]any); sameJSON(addons["konnectivity"], map[string]any{
		"server": map[string]any{"port": 8132, "extraArgs": []any{"--keepalive-time=60s"}}, "agent": map[string]any{"extraArgs": []any{agentFlag, "--keepalive-time=60s"}}}) {
		addons["konnectivity"] = map[string]any{}
	}
}
