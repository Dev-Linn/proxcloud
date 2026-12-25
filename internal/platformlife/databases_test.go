package platformlife

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	mariadbApp = appsPath + ClusterName + "-mariadb-operator"
	mariadbNS  = seedNS + "mariadb-operator"
	mariadbCRD = crdsPath + "mariadbs.k8s.mariadb.com"
)

func withMariaDB() *DatabasesSpec { return &DatabasesSpec{Engines: []string{"mariadb"}} }

// Every engine of databaseEngines has its component in the BOM, in the namespace the database chart's NetworkPolicy
// lets in, and its row on the allow-list an upgrade adds it through.
func TestDatabaseEnginesAreWired(t *testing.T) {
	b := embedded(t)
	raw, err := os.ReadFile("../../deploy/charts/database-cluster/templates/networkpolicy.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range databaseEngines {
		c := b.Feature(e.feature)
		if c == nil {
			t.Errorf("%s: the BOM has no component of feature %s", e.engine, e.feature)
			continue
		}
		if databaseOperatorOf(c).engine != e.engine || !thirdPartyMove(c) {
			t.Errorf("%s: component %+v is not its operator, or not on thirdPartyMoves", e.engine, c)
		}
		if !strings.Contains(string(raw), "\n                  - "+c.Namespace+"\n") {
			t.Errorf("%s: the database chart's NetworkPolicy does not let namespace %s in", e.engine, c.Namespace)
		}
		if len((&DatabasesSpec{Engines: []string{e.engine}}).problems()) != 0 {
			t.Errorf("%s is refused in spec.databases", e.engine)
		}
	}
}

func TestValidateDatabaseOperatorComponent(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*Component)
		want string
	}{
		"as shipped":         {func(*Component) {}, ""},
		"from the mirror":    {func(c *Component) { c.Chart.Repo = mirrorRepo }, ""},
		"no feature":         {func(c *Component) { c.Feature = "" }, `with feature "db-mariadb"`},
		"another feature":    {func(c *Component) { c.Feature = FeatureSandbox }, `with feature "db-mariadb"`},
		"another name":       {func(c *Component) { c.Name = "mariadb" }, "workload application mariadb-operator"},
		"the system group":   {func(c *Component) { c.Group = GroupSystem }, "in group dbaas"},
		"stateful":           {func(c *Component) { c.Stateful = true }, "not stateful"},
		"another namespace":  {func(c *Component) { c.Namespace = "databases" }, "must run in namespace mariadb-operator"},
		"another repository": {func(c *Component) { c.Chart.Repo = "https://charts.example.org" }, "from the chart mirror or its upstream repository"},
		"another chart":      {func(c *Component) { c.Chart.Name = "mariadb-cluster" }, "pinned mariadb-operator chart"},
		"a moving version":   {func(c *Component) { c.Chart.Version = "0.0.0+latest" }, "pinned mariadb-operator chart"},
		"an unknown engine's mark": {func(c *Component) {
			*c = Component{Name: "x", Cluster: c.Cluster, Wave: c.Wave, Install: c.Install, Namespace: "x", Chart: comp(t, embedded(t), ClusterWorkload, "cnpg").Chart, Feature: "db-x"}
		}, `unsupported feature "db-x"`},
	} {
		b := embedded(t)
		tc.edit(comp(t, b, ClusterWorkload, "mariadb-operator"))
		if err := b.Validate(); (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	b := embedded(t)
	comp(t, b, ClusterWorkload, "sandbox").Namespace = "mariadb-operator"
	if err := b.Validate(); err == nil || !strings.Contains(err.Error(), `mariadb-operator shares namespace "mariadb-operator" with workload component "sandbox"`) {
		t.Errorf("a shared namespace: %v", err)
	}
}

func TestValidateDatabases(t *testing.T) {
	for name, tc := range map[string]struct {
		spec *DatabasesSpec
		want string
	}{
		"no block":   {nil, ""},
		"no engine":  {&DatabasesSpec{}, ""},
		"mariadb":    {withMariaDB(), ""},
		"twice":      {&DatabasesSpec{Engines: []string{"mariadb", "mariadb"}}, "mariadb is listed twice"},
		"postgresql": {&DatabasesSpec{Engines: []string{"postgresql"}}, "postgresql is always there"},
		"not yet":    {&DatabasesSpec{Engines: []string{"mysql"}}, `"mysql" is not one of mariadb`},
		"empty":      {&DatabasesSpec{Engines: []string{""}}, `"" is not one of mariadb`},
	} {
		in := validInstallation(t)
		in.Spec.Databases = tc.spec
		if err := in.Validate(); (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// A spec that asks for no engine renders the bytes it rendered before the BOM had one, on the BOM and on the site, and
// one that asks for MariaDB gets the operator's Application, its chart repository in the project, and nothing else: the
// two provider bodies stay the ones of every installation, PostgreSQL alone.
func TestDatabaseEngineRender(t *testing.T) {
	full := embedded(t)
	without := copyBOM(full)
	without.Components = slices.DeleteFunc(without.Components, func(c Component) bool { return c.Name == "mariadb-operator" })
	base := renderAll(t, without.For(Spec{}), renderInput())
	for name, d := range map[string]*DatabasesSpec{"no block": nil, "no engine": {}} {
		if got := renderAll(t, full.For(Spec{Databases: d}), renderInput()); !reflect.DeepEqual(got, base) {
			t.Errorf("%s: an installation that asks for no engine renders something else", name)
		}
	}

	got := renderAll(t, full.For(Spec{Databases: withMariaDB()}), renderInput())
	var added []map[string]any
	for _, a := range got.apps {
		if str(a, "metadata", "name") == ClusterName+"-mariadb-operator" {
			added = append(added, a)
		}
	}
	if len(added) != 1 || len(got.apps) != len(base.apps)+1 {
		t.Fatalf("%d operators in %d Applications, %d without the engine", len(added), len(got.apps), len(base.apps))
	}
	repos := dig(got.projects[0], "spec", "sourceRepos")
	golden(t, "render-databases-mariadb.golden.yaml", yamlDoc(t, map[string]any{"application": added[0], "sourceRepos": repos}))
	// Everything but the Application and the project's repository is what it was.
	got.apps = slices.DeleteFunc(got.apps, func(a map[string]any) bool { return str(a, "metadata", "name") == ClusterName+"-mariadb-operator" })
	got.projects[0]["spec"].(map[string]any)["sourceRepos"] = dig(base.projects[0], "spec", "sourceRepos")
	if !reflect.DeepEqual(got, base) {
		t.Error("the engine changed more than its operator's Application and the project's repositories")
	}
	providers, err := os.ReadFile("testdata/render-providers.golden.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(yamlDoc(t, map[string]any{"kubernetes": got.k8sBody, "database": got.dbBd}), providers) {
		t.Error("the engine changed what the providers offer")
	}
}

// The pinned chart with the values a run gives it: every pod it makes goes to the dbaas group and tolerates its taint,
// the CRDs the database chart uses come with it, and the webhook's certificate is cert-manager's.
func TestMariaDBOperatorChart(t *testing.T) {
	helm, err := exec.LookPath("helm")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is required in CI, or this test proves nothing")
		}
		t.Skip("helm not installed")
	}
	b := embedded(t)
	c := comp(t, b, ClusterWorkload, "mariadb-operator")
	p, err := componentPart(b, *c, renderInput())
	if err != nil {
		t.Fatal(err)
	}
	values := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(values, yamlDoc(t, p.values), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(helm, "template", c.Name, pinnedChart(t, c.Chart), "-n", c.Namespace, "-f", values, "--kube-version", b.Kubernetes.Version).Output()
	if err != nil {
		t.Fatal(err)
	}
	kinds, crds, databases := map[string]int{}, []string{}, false
	for _, o := range yamlObjects(t, out) {
		kind := str(o, "kind")
		kinds[kind]++
		switch kind {
		case "CustomResourceDefinition":
			crds = append(crds, str(o, "spec", "names", "kind"))
			databases = databases || str(o, "metadata", "name") == databaseOperatorOf(c).crd
		case "Deployment":
			pod := dig(o, "spec", "template", "spec").(map[string]any)
			want := placementValues(GroupDBaaS)
			if !reflect.DeepEqual(pod["nodeSelector"], want["nodeSelector"]) || !reflect.DeepEqual(pod["tolerations"], want["tolerations"]) {
				t.Errorf("Deployment %s: nodeSelector %v, tolerations %v", str(o, "metadata", "name"), pod["nodeSelector"], pod["tolerations"])
			}
		case "DaemonSet", "StatefulSet", "Job", "ServiceMonitor":
			t.Errorf("the chart renders a %s: place it, or check its CRD", kind)
		}
	}
	if kinds["Deployment"] != 2 || kinds["Certificate"] != 1 || kinds["ValidatingWebhookConfiguration"] != 1 {
		t.Errorf("objects %v, want the controller, the webhook and its certificate", kinds)
	}
	if !databases {
		t.Errorf("the chart brings no CRD %s, by which a run finds an operator installed by hand", databaseOperatorOf(c).crd)
	}
	// Every kind of the operator's API the database chart renders.
	templates, err := filepath.Glob("../../deploy/charts/database-cluster/templates/mariadb/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	used := 0
	for _, f := range templates {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`(?m)^apiVersion: k8s\.mariadb\.com/v1alpha1\nkind: (\w+)$`).FindAllSubmatch(raw, -1) {
			if used++; !slices.Contains(crds, string(m[1])) {
				t.Errorf("%s renders a %s, which the operator's chart brings no CRD for: %v", filepath.Base(f), m[1], crds)
			}
		}
	}
	if used == 0 {
		t.Error("the database chart renders no object of the operator: the check above proves nothing")
	}
}

// On a platform whose installed BOM has no operator the engine is refused at the save and in the Check, with the way
// there; a PUT without the block keeps it; and an engine a run took on stays in the settings, also after a first
// install that failed.
func TestDatabasesOnAnInstalledPlatform(t *testing.T) {
	old, ok := Lookup(previousSHA256["0.15.3"])
	if !ok {
		t.Fatal("this build does not embed the 0.15.3 BOM")
	}
	cur, _ := Current()
	in := validInstallation(t)
	in.Spec.Databases = withMariaDB()
	if got := in.DatabaseProblems(); got != nil {
		t.Errorf("a new installation: %v", got)
	}
	ref := refOf(old)
	in.Status.BOM = &ref
	if got := in.DatabaseProblems(); len(got) != 1 || !strings.Contains(got[0], "(release 0.15.3) has no operator for mariadb. Upgrade the platform to release "+cur.Release+" first") {
		t.Errorf("a platform of 0.15.3: %v", got)
	}
	in.Spec.Databases = nil
	if got := in.DatabaseProblems(); got != nil {
		t.Errorf("no engine on 0.15.3: %v", got)
	}

	stored, next := Spec{Databases: withMariaDB()}, Spec{}
	if KeepDatabases(&stored, &next); !reflect.DeepEqual(next.Databases, withMariaDB()) {
		t.Errorf("a spec without the block: %+v", next.Databases)
	}
	next = Spec{Databases: &DatabasesSpec{}}
	if KeepDatabases(&stored, &next); len(next.Databases.engines()) != 0 {
		t.Errorf("an empty block keeps %v", next.Databases.Engines)
	}

	for _, installed := range []bool{true, false} {
		had, want := validInstallation(t), validInstallation(t)
		had.Spec.Databases = withMariaDB()
		if installed {
			had.Status.BOM = &BOMRef{Release: cur.Release, SHA256: cur.SHA256}
		}
		if got := FixedChanges(had, want); len(got) != 0 {
			t.Errorf("an engine no run took on goes (installed %t): %v", installed, got)
		}
		had.Status.DatabaseEngines = []string{"mariadb"}
		if got := FixedChanges(had, want); len(got) != 1 || !strings.Contains(got[0], "spec.databases.engines (mariadb") {
			t.Errorf("an engine a run took on (installed %t): %v", installed, got)
		}
		if want.Spec.Databases = withMariaDB(); len(FixedChanges(had, want)) != 0 {
			t.Errorf("the same engines (installed %t): %v", installed, FixedChanges(had, want))
		}
	}
}

// The capacity row counts an engine's operator on every node of the dbaas group, and only there.
func TestDatabaseOperatorMemory(t *testing.T) {
	in := validInstallation(t)
	for i := range in.Spec.Clusters[0].NodeGroups {
		g := &in.Spec.Clusters[0].NodeGroups[i]
		if g.Nodes, g.Count = []string{"pve-" + g.Name}, 1; g.Name == GroupDBaaS {
			g.Nodes, g.Count = []string{"pve-db1", "pve-db2"}, 2
		}
	}
	before, spareBefore := in.PlannedMemoryMiB()
	in.Spec.Databases = withMariaDB()
	need, spare := in.PlannedMemoryMiB()
	for node := range need {
		want := before[node]
		if strings.HasPrefix(node, "pve-db") {
			want += databaseOperatorMiB
		}
		if need[node] != want {
			t.Errorf("%s: %d MiB, want %d", node, need[node], want)
		}
	}
	if !reflect.DeepEqual(spare, spareBefore) {
		t.Errorf("the operator changed the spares: %v, before %v", spare, spareBefore)
	}
}

// The operator's own later move, which no pair of BOMs has yet: class chart from a version its entry lists, refused
// from one it does not.
func TestDatabaseOperatorMove(t *testing.T) {
	from, to := embedded(t), embedded(t)
	was := comp(t, from, ClusterWorkload, "mariadb-operator").Chart.Version
	c := comp(t, to, ClusterWorkload, "mariadb-operator")
	c.Chart.Version, c.Chart.Digest = "99.0.0", "sha256:"+strings.Repeat("f", 64)
	if rows := Classify(from, to); len(rows) != 1 || rows[0].Class != ClassRefused || !strings.Contains(rows[0].Blocking, "is not in upgradeFrom") {
		t.Errorf("a version the entry does not list: %+v", rows)
	}
	c.UpgradeFrom = []string{was}
	if rows := Classify(from, to); len(rows) != 1 || rows[0].Class != ClassChart || rows[0].Blocking != "" || rows[0].Stage != stageWorkloadPlatform {
		t.Errorf("a version the entry lists: %+v", rows)
	}
}

// An engine added to an installed platform: the plan names the operator, the apply installs it after every other
// component and records it, and the plan has no row after that. The databases provider still offers PostgreSQL alone.
func TestApplyAddsADatabaseOperator(t *testing.T) {
	p := newPlatform(t, RunApply)
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" {
		t.Fatalf("the installing run: %s", end)
	}
	_, in, _ := p.state.snapshot()
	if p.seed.obj(mariadbApp) != nil || in.Status.DatabaseEngines != nil {
		t.Fatalf("an installation without the engine: %v", in.Status.DatabaseEngines)
	}
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Databases = withMariaDB() })
	_, in, _ = p.state.snapshot()
	plan, err := PlanFor(in, "")
	if err != nil || len(plan.Changes) != 1 {
		t.Fatalf("the plan: %+v %v", plan, err)
	}
	c := comp(t, embedded(t), ClusterWorkload, "mariadb-operator")
	if r := plan.Changes[0]; r.Name != c.Name || r.Class != ClassAdded || r.To != c.Chart.Version || r.Stage != stageWorkloadPlatform || r.Wave == nil || *r.Wave != c.Wave ||
		!strings.Contains(r.Impact, "offers PostgreSQL only") {
		t.Errorf("the row: %+v", r)
	}
	providers := len(p.registers)
	p.start(t, "", "")
	if end := p.until(30); end != "complete" {
		t.Fatalf("the apply: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	_, in, _ = p.state.snapshot()
	if p.seed.obj(mariadbApp) == nil || !slices.Equal(in.Status.DatabaseEngines, []string{"mariadb"}) ||
		!slices.ContainsFunc(in.Status.Components, func(s ComponentStatus) bool { return s.Name == c.Name && s.Version == c.Chart.Version }) {
		t.Errorf("engines %v, components %+v", in.Status.DatabaseEngines, in.Status.Components)
	}
	if last := p.seed.applied[len(p.seed.applied)-1]; last != ClusterName+"-mariadb-operator@"+c.Chart.Version {
		t.Errorf("the operator is not the last Application applied: %v", p.seed.applied)
	}
	if plan, err := PlanFor(in, ""); err != nil || len(plan.Changes) != 0 {
		t.Errorf("the plan after the apply: %+v %v", plan.Changes, err)
	}
	for _, body := range p.registers[providers:] {
		if engines, ok := dig(body, "config", "database", "engines").(map[string]any); ok && (len(engines) != 1 || engines["postgresql"] == nil) {
			t.Errorf("the databases provider offers %v", engines)
		}
	}
	// Applied again with its own namespace there: the record says whose it is.
	p.wl.put(mariadbNS, meta("mariadb-operator", nil))
	p.start(t, "", "")
	if end := p.until(30); end != "complete" {
		t.Errorf("an apply over the platform's own operator: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
}

// An operator that does not come up holds the run at its own wave: every other component is applied and passed.
func TestApplyWaitsForTheDatabaseOperator(t *testing.T) {
	p := newPlatform(t, RunApply)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Databases = withMariaDB() })
	p.upTo(stageSeedPlatform)
	p.seed.mu.Lock()
	p.seed.unsynced = map[string]bool{ClusterName + "-mariadb-operator": true}
	p.seed.mu.Unlock()
	for range 10 {
		p.once()
	}
	s := p.stage(stageWorkloadPlatform)
	if s.State == StageDone || !strings.Contains(s.Message, "Waiting for "+ClusterName+"-mariadb-operator") || strings.Contains(s.Message, "-kamaji") {
		t.Fatalf("stage %+v", s)
	}
	// The record is there before the operator is: a run that ends here leaves the engine in the settings.
	if _, in, _ := p.state.snapshot(); !slices.Equal(in.Status.DatabaseEngines, []string{"mariadb"}) {
		t.Errorf("engines %v", in.Status.DatabaseEngines)
	}
}

// An operator installed by hand is not taken over: its namespace, or its CRD when it runs in another one, is there and
// no run made it, so the run stops before any Application of the platform cluster and records nothing.
func TestApplyRefusesAForeignDatabaseOperator(t *testing.T) {
	for name, tc := range map[string]struct{ path, object, want string }{
		"its namespace":     {mariadbNS, "mariadb-operator", "Namespace mariadb-operator is on the platform cluster already"},
		"another namespace": {mariadbCRD, "mariadbs.k8s.mariadb.com", "CustomResourceDefinition mariadbs.k8s.mariadb.com is on the platform cluster already"},
	} {
		t.Run(name, func(t *testing.T) { refusesForeignOperator(t, tc.path, tc.object, tc.want) })
	}
}

func refusesForeignOperator(t *testing.T, path, object, want string) {
	p := newPlatform(t, RunApply)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Databases = withMariaDB() })
	p.wl.put(path, meta(object, nil))
	p.upTo(stageSeedPlatform)
	end := p.until(30)
	s := p.stage(stageWorkloadPlatform)
	if end != "fail:"+CodeComponentUnhealthy || !strings.Contains(s.Message, want) {
		t.Fatalf("end %s, stage %+v", end, s)
	}
	_, in, _ := p.state.snapshot()
	if p.seed.obj(mariadbApp) != nil || p.seed.obj(appsPath+ClusterName+"-cilium") != nil || in.Status.DatabaseEngines != nil {
		t.Errorf("the run wrote past the refusal: engines %v, applied %v", in.Status.DatabaseEngines, p.seed.applied)
	}
	// The object gone, a Retry installs it.
	p.wl.mu.Lock()
	delete(p.wl.objs, path)
	p.wl.mu.Unlock()
	p.again(stageWorkloadPlatform)
	if end := p.until(30); end != "complete" || p.seed.obj(mariadbApp) == nil {
		t.Errorf("after the object went: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
}

// An upgrade run waits between waves and units for the operator of a selected engine that a run installed, as for
// CloudNativePG's, and not for a Deployment in that namespace on a platform without the engine, nor for an operator no
// run has finished installing.
func TestUpgradeWaitsForTheDatabaseOperator(t *testing.T) {
	p := newPlatform(t, RunApply)
	tenants{p}.deployment("mariadb-operator", "mariadb-operator", 0)
	run, in, sec := p.state.snapshot()
	x := &acq{run: run, in: in, sec: sec, from: embedded(t)}
	seed, err := x.seed()
	if err != nil {
		t.Fatal(err)
	}
	wl, err := x.workload(context.Background(), seed)
	if err != nil {
		t.Fatal(err)
	}
	x.bom = embedded(t).For(Spec{})
	if err := x.tenantGate(context.Background(), wl, false); err != nil {
		t.Errorf("without the engine: %v", err)
	}
	x.bom = embedded(t).For(Spec{Databases: withMariaDB()})
	if err := x.tenantGate(context.Background(), wl, false); err != nil {
		t.Errorf("with the engine and no run that installed its operator: %v", err)
	}
	x.in.Status.Components = append(x.in.Status.Components, ComponentStatus{Name: "mariadb-operator", Cluster: ClusterWorkload})
	if err := x.tenantGate(context.Background(), wl, false); err == nil || !strings.Contains(err.Error(), "Operator mariadb-operator/mariadb-operator (0 of 1 replicas available)") {
		t.Errorf("with the engine: %v", err)
	}
	tenants{p}.deployment("mariadb-operator", "mariadb-operator", 1)
	if err := x.tenantGate(context.Background(), wl, false); err != nil {
		t.Errorf("the operator is back: %v", err)
	}
}

// An upgrade that is the first run to install an operator does not count it among what the tenants had: with its
// Deployment down, the looks after the first, the deadline and a Retry all reach the operator's own wave, where the run
// applies its Application again and names it.
func TestUpgradeThatInstallsADatabaseOperatorReachesItsWave(t *testing.T) {
	op := *comp(t, embedded(t), ClusterWorkload, "mariadb-operator")
	p, _, _ := upgrading(t)
	cur, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	cur.BOM.Components = append(cur.BOM.Components, op)
	p.mutate(func(_ *Run, in *Installation, _ *Secrets) { in.Spec.Databases = withMariaDB() })
	p.seed.unsynced[ClusterName+"-"+op.Name] = true
	waits := func(when string) {
		t.Helper()
		if end := p.until(30); end != "defer:waiting_workload_platform" {
			t.Fatalf("%s: end %s: %+v", when, end, p.stage(stageWorkloadPlatform))
		}
		if s := p.stage(stageWorkloadPlatform); s.Code != CodeComponentUnhealthy || !strings.Contains(s.Message, "Waiting for "+ClusterName+"-"+op.Name) {
			t.Fatalf("%s: stage %+v", when, s)
		}
	}
	waits("the look that applies the operator")
	tenants{p}.deployment(op.Namespace, op.Name, 0) // what its Application made
	waits("the next look")
	p.mutate(func(run *Run, _ *Installation, _ *Secrets) {
		for i := range run.Stages {
			if past := time.Now().Add(-time.Second); run.Stages[i].ID == stageWorkloadPlatform {
				run.Stages[i].Deadline = &past
			}
		}
	})
	if end := p.once(); end != "fail:"+CodeComponentUnhealthy {
		t.Fatalf("after the deadline: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	p.start(t, "", "")
	waits("the Retry")
	if want := ClusterName + "-" + op.Name + "@" + op.Chart.Version; !slices.Contains(p.appliedRevisions(), want) {
		t.Errorf("the Retry did not apply %s: %v", want, p.appliedRevisions())
	}
	delete(p.seed.unsynced, ClusterName+"-"+op.Name)
	tenants{p}.deployment(op.Namespace, op.Name, 1)
	if end := p.until(30); end != "complete" {
		t.Fatalf("the operator is up: %s: %+v", end, p.stage(stageWorkloadPlatform))
	}
	if _, in, _ := p.state.snapshot(); version(in, ClusterWorkload, op.Name) != op.Chart.Version {
		t.Errorf("components %+v", in.Status.Components)
	}
}

// An upgrade gives the customers' CloudNativePG databases a short next restart before its first wave: 5 seconds for open
// connections, and with several instances a switchover, each only where the field has CloudNativePG's default and each by
// itself (own set its timeout by hand and still gets the switchover). TCP keepalive goes on where the Cluster names
// none of it, and the limit of the log kept for a replica on one that has replicas and backups and names none. Only a database of the product is written to, and
// an apply that is no upgrade writes to none.
func TestUpgradeShortensDatabaseStopsFirst(t *testing.T) {
	const clusters = "/apis/postgresql.cnpg.io/v1/namespaces/pc-db-1/clusters/"
	names := []string{"unset", "default", "nobackup", "own", "manual", "foreign"}
	plugins := []any{map[string]any{"name": "barman-cloud.cloudnative-pg.io", "isWALArchiver": true}}
	put := func(p *platform) {
		for name, spec := range map[string]map[string]any{
			"unset":    {"instances": 0.0},
			"default":  {"instances": 3.0, "smartShutdownTimeout": 180.0, "primaryUpdateMethod": "restart", "storage": map[string]any{"size": "20Gi"}, "plugins": plugins},
			"nobackup": {"instances": 3.0, "smartShutdownTimeout": 5.0, "primaryUpdateMethod": "switchover", "storage": map[string]any{"size": "20Gi"}},
			"own": {"instances": 3.0, "smartShutdownTimeout": 60.0, "storage": map[string]any{"size": "20Gi"}, "plugins": plugins,
				"postgresql": map[string]any{"parameters": map[string]any{"max_slot_wal_keep_size": "1GB"}}},
			"manual": {"instances": 1.0, "smartShutdownTimeout": 60.0, "primaryUpdateMethod": "restart", "storage": map[string]any{"size": "20Gi"}, "plugins": plugins,
				"postgresql": map[string]any{"parameters": map[string]any{"tcp_keepalives_idle": "300", "work_mem": "8MB"}}},
			"foreign": {"instances": 3.0, "smartShutdownTimeout": 180.0},
		} {
			c := meta(name, map[string]any{"app.kubernetes.io/managed-by": "proxcloud"})
			c["metadata"].(map[string]any)["namespace"], c["spec"] = "pc-db-1", spec
			if name == "foreign" {
				delete(c["metadata"].(map[string]any), "labels")
			}
			p.wl.put(clusters+name, c)
		}
	}
	stops := func(p *platform) string {
		var out []string
		for _, name := range names {
			c := p.wl.obj(clusters + name)
			params := dig(c, "spec", "postgresql", "parameters")
			one := strings.TrimSuffix(fmt.Sprintf("%v %v %v/%v", dig(c, "spec", "smartShutdownTimeout"), dig(c, "spec", "primaryUpdateMethod"),
				dig(params, "tcp_keepalives_idle"), dig(params, "tcp_keepalives_count")), " <nil>/<nil>")
			if limit := dig(params, "max_slot_wal_keep_size"); limit != nil {
				one += fmt.Sprint(" ", limit)
			}
			out = append(out, one)
		}
		return strings.Join(out, ", ")
	}
	waves := func(p *platform) []string {
		return slices.DeleteFunc(p.appliedRevisions(), func(r string) bool { return !strings.HasPrefix(r, ClusterName+"-") })
	}
	const before = "<nil> <nil>, 180 restart, 5 switchover, 60 <nil> 1GB, 60 restart 300/<nil>, 180 <nil>"
	const after = "5 <nil> 60/3, 5 switchover 60/3 5120MB, 5 switchover 60/3, 60 switchover 60/3 1GB, 60 restart 300/3, 180 <nil>"

	p := newPlatform(t, RunApply)
	put(p)
	p.upTo(stageSeedPlatform)
	if end := p.until(30); end != "complete" || stops(p) != before {
		t.Fatalf("an apply that is no upgrade: %s, %s", end, stops(p))
	}

	p, _, _ = upgrading(t)
	put(p)
	broken := denial{http.StatusInternalServerError, "failed calling webhook"}
	p.wl.refuse = map[string]denial{"PATCH " + clusters + "unset": broken}
	if end := p.until(3); end != "defer:retry_workload_platform" || len(waves(p)) != 0 || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "pc-db-1/unset") {
		t.Fatalf("a patch that fails: %s, applied %v: %+v", end, waves(p), p.stage(stageWorkloadPlatform))
	}
	p.wl.refuse = nil
	if end := p.until(30); end != "complete" || stops(p) != after || len(waves(p)) == 0 {
		t.Fatalf("the upgrade: %s, %s, applied %v: %+v", end, stops(p), waves(p), p.stage(stageWorkloadPlatform))
	}

	// The operator admits the patch: one that was down before the upgrade must not keep the run from repairing it. Its
	// wave brings it back, and the same look then asks again.
	p, _, _ = upgrading(t)
	put(p)
	tenants{p}.cnpg(0)
	down := map[string]denial{}
	for _, name := range names {
		down["PATCH "+clusters+name] = broken
	}
	p.wl.refuse = down
	p.seed.argo = func(app map[string]any) map[string]map[string]any {
		if str(app, "metadata", "name") == "pc-platform-cnpg" {
			p.wl.mu.Lock()
			defer p.wl.mu.Unlock()
			p.wl.refuse = nil
		}
		return nil
	}
	if end := p.once(); end != "complete" || stops(p) != after {
		t.Fatalf("with the operator down before: %s, %s: %+v", end, stops(p), p.stage(stageWorkloadPlatform))
	}

	// Back, and it still refuses: the run says so and does not count as done.
	p, _, _ = upgrading(t)
	put(p)
	tenants{p}.cnpg(0)
	p.wl.refuse = down
	if end := p.until(3); end != "defer:retry_workload_platform" || !slices.Contains(waves(p), "pc-platform-cnpg@0.29.1") || !strings.Contains(p.stage(stageWorkloadPlatform).Message, "database pc-db-1/") {
		t.Fatalf("with an operator that keeps refusing: %s, applied %v: %+v", end, waves(p), p.stage(stageWorkloadPlatform))
	}
}
