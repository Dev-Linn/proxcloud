### Upgrade notes

- **A customer cluster that takes cluster chart 0.2.0 gets new control plane pods once**, also without an autoscaled group:
  the API server, the controller manager and the scheduler. The new pods start beside the old ones, which stop when the
  new ones are ready. The API can fail requests for some seconds in this one update, and `kubectl logs` and `exec` break
  for a moment. No machine or workload is replaced, and of the add-ons only the konnectivity agents, once, unless the
  platform upgrade has done it before. A load balancer controller of an earlier portal release gets
  the portal's image in the same update, which restarts its one pod. A cluster takes the chart when its owner or you apply the
  platform update on its page. The platform's own cluster renders the same objects as before.
- **A database takes `database-cluster` 0.6.2 with its next chart update.** That restarts the pods of a MariaDB or Kafka of
  one instance and of every MySQL and OpenSearch, and the HAProxy pods of every MariaDB, three instances included;
  PostgreSQL and FerretDB get the new annotation on their running pods.

### Added

- **Cluster chart `proxmox-kamaji-cluster` 0.2.0: node groups that grow and shrink.** A group with `autoscale: true`,
  `machineCountMin` and `machineCountMax` is scaled by the upstream cluster autoscaler, which the chart renders next to
  the cluster's Cluster API objects at the version of the cluster's Kubernetes minor. The live number of machines is
  kept when a group is switched on and at every later sync. The minimum and the maximum are shared over the Proxmox
  nodes (`machinePlacement`, `machinePlacementMax`). `autoscaler.paused` stops it, `autoscaler.enabled` keeps it when
  no group autoscales, so that it still frees a node whose removal it did not finish. Its Role cannot delete anything:
  a machine leaves through Cluster API, which drains it and waits for its volumes to be detached, without a time limit.
  A machine whose node stopped answering is not removed. While no node of a cluster is Ready the autoscaler adds none, so
  that a new cluster does not get a second machine while its first one starts.
- **`kamajiControlPlane.resources`**: requests for the containers of a hosted control plane, which had none. With it no
  autoscaler removes the machine of such a pod. Setting it replaces the control plane's pods once.
- **Database chart `database-cluster` 0.6.2 keeps the machine of a database that an eviction would stop**: one instance,
  or any size of MySQL and OpenSearch, whose operators make no disruption budget. The pods carry
  `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`. Not for Valkey, whose operator has no field for pod
  annotations: the autoscaler may move a Valkey of one instance.
