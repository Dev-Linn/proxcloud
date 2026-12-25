package platformlife

// databases.go — spec.databases: the database engines an installation runs an operator for beyond PostgreSQL. Each
// engine is one optional component of the BOM, its operator, on the dbaas node group (databaseEngines). An engine the
// settings do not name renders nothing (BOM.For). This release installs the operators only: the databases provider
// still offers PostgreSQL alone (ProviderBodies).

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/mutex-solutions/proxcloud/internal/cloud/dbaas"
	"github.com/mutex-solutions/proxcloud/internal/cloud/kamajik8s"
)

// GroupDBaaS is the node group of the databases and of their engines' operators.
const GroupDBaaS = "dbaas"

// DatabasesSpec is spec.databases. PostgreSQL is always there and is not named.
type DatabasesSpec struct {
	Engines []string `json:"engines,omitempty"`
}

func (d *DatabasesSpec) engines() []string {
	if d == nil {
		return nil
	}
	return d.Engines
}

// databaseEngine is an engine spec.databases may name: the feature that marks its operator's BOM component, the name of
// that component and of its chart, the chart's own repository, the namespace the operator must run in, and the CRD of its
// databases. The database chart's NetworkPolicy lets operators in by namespace name
// (deploy/charts/database-cluster/templates/networkpolicy.yaml).
type databaseEngine struct {
	engine, feature, operator, repo, namespace, crd string
}

// databaseEngines is the closed list. An engine needs its row here, its component in the BOM, its values in
// componentPart and its row in thirdPartyMoves (plan.go).
var databaseEngines = []databaseEngine{
	{dbaas.EngineMariaDB, "db-mariadb", "mariadb-operator", "https://helm.mariadb.com/mariadb-operator", "mariadb-operator", "mariadbs.k8s.mariadb.com"},
}

func databaseEngineOf(name string) *databaseEngine {
	for i := range databaseEngines {
		if databaseEngines[i].engine == name {
			return &databaseEngines[i]
		}
	}
	return nil
}

// databaseOperatorOf is the engine c is the operator of, or nil. By the names as well as the feature: an entry that
// leaves the feature out must not become a component every installation gets.
func databaseOperatorOf(c *Component) *databaseEngine {
	for i := range databaseEngines {
		if e := &databaseEngines[i]; c.Feature == e.feature || c.Name == e.operator || c.Chart.Name == e.operator {
			return e
		}
	}
	return nil
}

// problems is what BOM.Validate refuses of c as e's operator.
func (e *databaseEngine) problems(c *Component) []string {
	var out []string
	if c.Feature != e.feature || c.Name != e.operator || c.Cluster != ClusterWorkload || c.Install != InstallApplication || c.Group != GroupDBaaS || c.Stateful {
		out = append(out, fmt.Sprintf("the operator of %s is the workload application %s with feature %q, in group %s and not stateful", e.engine, e.operator, e.feature, GroupDBaaS))
	}
	if c.Namespace != e.namespace {
		out = append(out, fmt.Sprintf("the operator of %s must run in namespace %s: the database chart's NetworkPolicy lets no other reach a database", e.engine, e.namespace))
	}
	if (c.Chart.Repo != mirrorRepo && c.Chart.Repo != e.repo) || c.Chart.Name != e.operator || movingZero.MatchString(c.Chart.Version) {
		out = append(out, fmt.Sprintf("feature %q requires a pinned %s chart from the chart mirror or its upstream repository", e.feature, e.operator))
	}
	return out
}

// problems is what Validate refuses of the block.
func (d *DatabasesSpec) problems() []string {
	var known []string
	for _, e := range databaseEngines {
		known = append(known, e.engine)
	}
	var out []string
	for i, name := range d.engines() {
		switch {
		case name == dbaas.EnginePostgreSQL:
			out = append(out, "spec.databases.engines: postgresql is always there, leave it out")
		case databaseEngineOf(name) == nil:
			out = append(out, fmt.Sprintf("spec.databases.engines %q is not one of %s", name, strings.Join(known, ", ")))
		case slices.Contains(d.Engines[:i], name):
			out = append(out, fmt.Sprintf("spec.databases.engines: %s is listed twice", name))
		}
	}
	return out
}

// KeepDatabases makes a spec sent for an installed platform keep the stored block when it names none, as KeepSandbox
// does: a client from before the block must not drop an engine by leaving it out.
func KeepDatabases(old, next *Spec) {
	if next.Databases == nil {
		next.Databases = old.Databases
	}
}

// DatabaseProblems is why the installation's BOM cannot run an engine of spec.databases, or nil: a platform an earlier
// release installed has no operator component before its upgrade. The record alone cannot say it, so Validate does not:
// the save and the Check's spec row both ask here, as for SandboxProblems.
func (in *Installation) DatabaseProblems() []string {
	bom, err := bomOf(in)
	if err != nil {
		return nil
	}
	cur, err := Current()
	if err != nil {
		return nil
	}
	var out []string
	for _, name := range in.Spec.Databases.engines() {
		if e := databaseEngineOf(name); e != nil && bom.Feature(e.feature) == nil {
			out = append(out, fmt.Sprintf("spec.databases.engines: the platform's BOM (release %s) has no operator for %s. Upgrade the platform to release %s first, then add the engine", bom.Release, name, cur.Release))
		}
	}
	return out
}

// databasesFixed names the engines next drops and a run took on (Status.DatabaseEngines). This release removes no
// operator: its Application would stay on the seed without the settings, and deleting it with its CRDs deletes every
// database of the engine.
func databasesFixed(old, next *Installation) []string {
	var out []string
	for _, name := range old.Status.DatabaseEngines {
		if !slices.Contains(next.Spec.Databases.engines(), name) {
			out = append(out, "spec.databases.engines ("+name+": a run has started to install its operator, and this release does not remove one)")
		}
	}
	return out
}

// recorded reports whether a run finished installing c: its wave passed on an upgrade (moved), or the run did (done).
func (in *Installation) recorded(c *Component) bool {
	return slices.ContainsFunc(in.Status.Components, func(s ComponentStatus) bool { return s.Cluster == c.Cluster && s.Name == c.Name })
}

// databaseChanges are the plan rows of an installed platform for the engines its settings ask for and no finished run
// has installed.
func (in *Installation) databaseChanges() []PlanChange {
	bom, err := bomOf(in)
	if err != nil {
		return nil
	}
	var out []PlanChange
	for _, c := range bom.Components {
		e := databaseOperatorOf(&c)
		if e == nil || in.recorded(&c) {
			continue
		}
		wave := c.Wave
		out = append(out, PlanChange{Cluster: c.Cluster, Name: c.Name, To: c.Chart.Version, Class: ClassAdded, Stage: stageWorkloadPlatform, Wave: &wave,
			Impact: fmt.Sprintf("The apply installs the operator of %s with its CRDs on the node group %s, in namespace %s. No database restarts and no machine is replaced. "+
				"This release installs the operator alone: the databases provider offers PostgreSQL only.", e.engine, GroupDBaaS, c.Namespace)})
	}
	return out
}

// databaseOperators takes on the operators of the engines the settings ask for, before the waves apply them. An
// operator's namespace or the CRD of its databases (an operator in any namespace, or one removed with its databases left)
// that is there before a run took the engine on is not the platform's: ArgoCD would overwrite the objects of an operator
// installed by hand, and a second operator would reconcile its databases. The run stops there and touches nothing. The record is written before the first Application (Status.DatabaseEngines), so a run
// started again knows its own namespace.
func (x *acq) databaseOperators(ctx context.Context, wl *kamajik8s.Client) error {
	var added []string
	for _, c := range x.bom.Components {
		e := databaseOperatorOf(&c)
		if e == nil || slices.Contains(x.in.Status.DatabaseEngines, e.engine) {
			continue
		}
		ns, err := wl.GetNamespace(ctx, c.Namespace)
		if err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
		crd, err := wl.GetClusterScoped(ctx, crdGroup, crdVersion, crdPlural, e.crd)
		if err != nil {
			return classify(CodeWorkloadUnreachable, err)
		}
		if ns != nil || crd != nil {
			found := "Namespace " + c.Namespace
			if ns == nil {
				found = "CustomResourceDefinition " + e.crd
			}
			return permanent(CodeComponentUnhealthy, "%s is on the platform cluster already and no run made it, so the operator of %s was not installed: an operator installed by hand "+
				"may run there. Its CRDs hold its databases: move those away first, then remove that operator, its CRDs and namespace %s, and Retry; or take %s out of spec.databases.engines.",
				found, e.engine, c.Namespace, e.engine)
		}
		added = append(added, e.engine)
	}
	if len(added) == 0 {
		return nil
	}
	return x.record(ctx, func(_ *Run, in *Installation, _ *Secrets) {
		in.Status.DatabaseEngines = append(in.Status.DatabaseEngines, added...)
	})
}

// databaseKeepalive is what database chart 0.6.3 sets (_helpers.tpl, database-cluster.cnpgParameters): PostgreSQL probes
// a connection that is silent for 60 seconds and closes it after three probes without an answer.
var databaseKeepalive = map[string]string{"tcp_keepalives_idle": "60", "tcp_keepalives_interval": "10", "tcp_keepalives_count": "3"}

// shortDatabaseStops makes the next planned restart of every CloudNativePG database the customers have a short one, before
// an upgrade moves the operator. An existing database keeps its chart, and an older one leaves CloudNativePG's defaults:
//   - smartShutdownTimeout 180: no new connection for that long while open ones are waited for. It gets the 5 seconds of
//     database chart 0.6.1.
//   - primaryUpdateMethod restart: the primary restarts in place although a replica could take over. A database with
//     several instances gets switchover, whatever its timeout is.
//
// The operator reads both when it stops an instance, so the patch restarts nothing, and ArgoCD does not take them back:
// the older chart names neither field. A value somebody else set stays.
//
// The same patch turns on TCP keepalive (databaseKeepalive) where the Cluster names none, and with several instances and
// backups limits the log that the primary keeps for one that does not read it (dbaas.SlotWALLimit; without backups such an
// instance could not catch up). PostgreSQL reloads both.
//
// The operator admits every write to a Cluster. With operatorDown (databaseOperatorDown) a refused patch does not hold
// the run, which may be what repairs the operator: the stage asks again after the operator's wave.
func (x *acq) shortDatabaseStops(ctx context.Context, wl *kamajik8s.Client, operatorDown bool) error {
	const group, version, plural, chartDefault, seconds = "postgresql.cnpg.io", "v1", "clusters", 180, 5
	dbs, err := wl.ListCRsAllNamespaces(ctx, group, version, plural, tenantSelector)
	if kamajik8s.NotFound(err) { // no CRD, no database
		return nil
	}
	if err != nil {
		return classify(CodeWorkloadUnreachable, err)
	}
	for _, d := range dbs {
		spec := map[string]any{}
		if v, ok := dig(d, "spec", "smartShutdownTimeout").(float64); !ok || v == chartDefault {
			spec["smartShutdownTimeout"] = seconds
		}
		if n, _ := dig(d, "spec", "instances").(float64); n > 1 && slices.Contains([]string{"", "restart"}, str(d, "spec", "primaryUpdateMethod")) {
			spec["primaryUpdateMethod"] = "switchover"
		}
		want := maps.Clone(databaseKeepalive)
		if n, _ := dig(d, "spec", "instances").(float64); n > 1 && dbaas.ArchivesWAL(d) {
			want["max_slot_wal_keep_size"] = dbaas.SlotWALLimit(str(d, "spec", "storage", "size"))
		}
		params := map[string]any{}
		for k, v := range want {
			if v != "" && dig(d, "spec", "postgresql", "parameters", k) == nil {
				params[k] = v
			}
		}
		if len(params) > 0 {
			spec["postgresql"] = map[string]any{"parameters": params}
		}
		if len(spec) == 0 {
			continue
		}
		ns, name := str(d, "metadata", "namespace"), str(d, "metadata", "name")
		_, err := wl.MergePatchCR(ctx, group, version, plural, ns, name, map[string]any{"spec": spec})
		if err == nil || kamajik8s.NotFound(err) { // deleted since the list
			continue
		}
		if operatorDown {
			x.r.Log.Warn("platform run: the database operator was down before the upgrade, so its databases are asked again after its wave", "run", x.runID, "err", err)
			return nil
		}
		return classify(CodeWorkloadUnreachable, fmt.Errorf("set the short restart and the PostgreSQL parameters on database %s/%s: %w", ns, name, err))
	}
	return nil
}

// databaseOperatorDown reports whether CloudNativePG's operator was down when the upgrade first reached the platform
// cluster.
func (x *acq) databaseOperatorDown() bool {
	i := slices.IndexFunc(x.bom.Components, func(c Component) bool { return c.Name == "cnpg" })
	down := x.in.Status.TenantsDownBefore
	return i >= 0 && down != nil && slices.ContainsFunc(*down, func(s string) bool {
		return strings.HasPrefix(s, "Operator "+x.bom.Components[i].Namespace+"/")
	})
}
