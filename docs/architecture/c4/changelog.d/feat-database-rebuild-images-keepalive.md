## 2026-12-24: rebuild a database instance, pull images before a drain, TCP keepalive

**What changed:**

- Component "DBaaS": the sync reads the log of an instance that is behind its primary and puts it on the row
  (`stuck_instances`, `dbaas/instances.go`). `REBUILD_INSTANCE` deletes one volume claim and one pod on the database
  cluster, by uid. The provider's ClusterRole gets `delete` on pods and `get`, `delete` on volume claims.
- Component "Platform runs": stage `cluster` sets a Cluster API pre-drain hook on the machines of the group `dbaas`
  (`platformlife/databaseimages.go`), runs a pull pod in `kube-system` of the platform cluster and takes the hook off when the
  images are there, after 10 minutes, or when the run ends. `shortDatabaseStops` also writes three TCP keepalive parameters.
- The HAProxy of the load balancer appliances and of MariaDB databases probes silent connections.

**Why:** CloudNativePG never repairs an instance whose history differs, and only a deleted volume makes it build a new one.
Cluster API drains as soon as the new Node is Ready, and its hook is the one way to wait that needs no change of the cluster
chart. The keepalive parameters go on running Clusters before a chart names them, because with a switchover CloudNativePG
refuses an image and a parameter in one change.

**Diagrams updated:** none (docs/architecture/c4/c3-components.md, rows "DBaaS" and "Platform runs")
