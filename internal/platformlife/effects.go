package platformlife

import "slices"

// Effect is what the customers of one service notice of an upgrade.
type Effect struct {
	Service string `json:"service"`
	// Interrupts: the service, or something customers have open through it, stops for a time. They are told first.
	Interrupts bool   `json:"interrupts"`
	What       string `json:"what"`
}

// effects says what customers notice of a move with these rows. The clusters, the databases, load balancers and servers are
// always named; object storage and sandboxes when the move touches what this installation runs of them. None for a move
// that replaces machines.
// Its sentences are for the moves the releases make now: TestEffectsKnowEveryMove fails when a release moves another
// component, so that somebody reads them again.
func (in *Installation) effects(changes []PlanChange) []Effect {
	if hasMachines(changes) || len(in.Spec.Clusters) == 0 {
		return nil
	}
	moves := func(name string) bool {
		return slices.ContainsFunc(changes, func(c PlanChange) bool {
			return c.Cluster != ClusterSeed && c.Name == name && c.Class == ClassChart
		})
	}
	clusters := Effect{Service: "Kubernetes clusters", What: "No interruption expected: no API server is replaced. Nodes and workloads are not touched."}
	oneMember := false // etcd restarts and nothing takes over
	switch etcd := moves("kamaji-etcd") || moves("etcd.members"); {
	case (etcd || moves(etcdCPU)) && in.Spec.etcdMembers() == 1:
		oneMember = true
		clusters.Interrupts = true
		clusters.What = "The API of every cluster stops for about 10 to 16 seconds while etcd restarts, and that of some for minutes: this platform keeps one member of etcd. " +
			"Nodes and workloads keep running."
	case etcd:
		clusters.What = "No interruption expected, with one control plane replica or three. The API servers are replaced once, and the new ones answer before the old ones stop: on a test " +
			"cluster no request on a new connection failed. A connection that stays open, such as a watch, is closed once and must be made again. In a cluster with one node, webhooks, " +
			"kubectl logs and kubectl exec fail for some seconds. Nodes and workloads keep running."
	case moves("kamaji"):
		clusters.What = "No interruption of the API expected. In a cluster with one node, webhooks, kubectl logs and kubectl exec fail for some seconds. Nodes and workloads keep running."
	}
	databases := Effect{Service: "Databases", What: "No interruption expected, with one instance or several: no database restarts."}
	if moves("cnpg") {
		databases.What += " On a test cluster no write failed. A backup or a restore that runs meanwhile can fail and must be started again."
	}
	if moves("barman-cloud") {
		databases.Interrupts = true
		databases.What = "Every PostgreSQL and FerretDB database with backups restarts. With one instance it is away until its pod is back; with several it takes no writes for some seconds."
	}
	out := []Effect{clusters, databases, {Service: "Load balancers and servers", What: "Not touched, those of customer clusters included."}}
	if slices.ContainsFunc(changes, func(c PlanChange) bool { return c.Name == "announcers" }) { // the settings change machines in the same run
		out = append(out, Effect{Service: "Addresses of clusters and databases", Interrupts: true, What: "A platform machine that joins during this run, because the settings change or a group autoscales, can answer for " +
			"these addresses: all of them can then fail for some seconds, and an open connection can be cut, with several replicas too."})
	}
	if moves(servicesGateway) {
		out = append(out, Effect{Service: "Object storage", Interrupts: true, What: "The stores keep running. The two pods of the gateway are replaced one after the other: an upload or a " +
			"download that is still open 30 seconds later is cut and must be repeated, and new requests can fail for some seconds: 1.8 to 17 seconds in upgrades on test sites."})
	}
	if st := in.Status.Sandbox; st != nil && in.Spec.sandboxMode() == st.Placement {
		e := Effect{Service: "Sandboxes and functions", What: "Running sandboxes stay."}
		if moves("sandbox") {
			e.Interrupts = true
			e.What += " A connection to a sandbox or a function that is still open two minutes after its proxy was replaced is cut once."
		}
		if moves("cilium") && st.Placement == SandboxShared {
			e.Interrupts = true
			e.What += " DNS lookups fail on a machine while its network agent restarts."
		}
		if oneMember && st.Placement == SandboxSeparate {
			e.Interrupts = true
			e.What += " While etcd restarts none can be started or stopped, and access to them can fail."
		}
		if e.Interrupts {
			out = append(out, e)
		}
	}
	return out
}
