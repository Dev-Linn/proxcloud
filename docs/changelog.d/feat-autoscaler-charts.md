### Upgrade notes

- **Cluster chart 0.2.0 and database chart 0.6.2 change nothing by themselves.** A cluster moved to
  `proxmox-kamaji-cluster` 0.2.0 without an autoscaled group renders byte for byte what 0.1.19 and 0.1.21 rendered: no
  machine, control plane pod or add-on is replaced. A database takes `database-cluster` 0.6.2 with its next chart
  update, which restarts the pods of a MariaDB or Kafka of one instance and of every MySQL and OpenSearch, and the
  HAProxy pods of every MariaDB, three instances included; PostgreSQL and FerretDB get the new annotation on their
  running pods.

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
- **`kamajiControlPlane.resources`**: requests for the containers of a hosted control plane, which had none, and a spread
  over the machines for one of several replicas. With it no autoscaler removes the machine of such a pod. Setting it
  replaces the control plane's pods once.
- **Database chart `database-cluster` 0.6.2 keeps the machine of a database that an eviction would stop**: one instance,
  or any size of MySQL and OpenSearch, whose operators make no disruption budget. The pods carry
  `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`. Not for Valkey, whose operator has no field for pod
  annotations: the autoscaler may move a Valkey of one instance.
