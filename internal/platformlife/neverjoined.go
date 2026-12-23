package platformlife

import (
	"fmt"
	"time"
)

// joinTimeout is how long a machine may stand without a Node once CAPMOX calls its VM provisioned (it runs and has its
// addresses). A join takes 1 to 2 minutes, after up to 5 in which kubeadm waits for an API that is away.
const joinTimeout = 8 * time.Minute

// neverJoined names the machines whose VM has been up for joinTimeout and that have no Node, for the message of a stage that
// waits for them, with what the operator can do. cloud-init runs kubeadm once: a join that met an API that was away (the only
// control plane machine is replaced in the same apply) stays failed, and Cluster API waits for ever.
//
// ponytail: the run deletes no machine itself; it would have to know that the machine never had a Node and that nobody else
// (a rollout, the autoscaler) takes it away. Do that when operators meet this often.
func neverJoined(machines, infra []map[string]any, vmids map[string]int) (note string) {
	for _, m := range machines {
		name := str(m, "metadata", "name")
		if str(m, "status", "phase") != "Provisioned" || str(m, "status", "nodeRef", "name") != "" || str(m, "metadata", "deletionTimestamp") != "" {
			continue
		}
		for _, pm := range infra {
			c := cond(pm, vmProvisioned)
			at, err := time.Parse(time.RFC3339, str(c, "lastTransitionTime"))
			if str(pm, "metadata", "name") != str(m, "spec", "infrastructureRef", "name") || str(c, "status") != "True" || err != nil || time.Since(at) < joinTimeout {
				continue
			}
			note += fmt.Sprintf(" Machine %s (%s) has been up for %d minutes and has not joined the cluster, and nothing runs its join again. ", name, vmText(vmids[name]), int(time.Since(at).Minutes()))
			if ownerOf(m) == ClusterName+"-cp" {
				note += "Read /var/log/cloud-init-output.log in it. Do not delete it before you know that it left no member in etcd."
			} else {
				note += fmt.Sprintf("Once the platform cluster's API answers, delete it on the seed: kubectl -n %s delete machine %s. Cluster API makes a new one, and this run goes on by itself.", ClusterName, name)
			}
		}
	}
	return note
}
