### Upgrade notes

- **The upgrade from 0.17.0 replaces the members of the etcd that customers' clusters share, once** (plan row `etcd.cpu`), because
  they get a CPU request. Three members are replaced one at a time and the customer APIs keep serving. On a platform that keeps
  one member (`etcdMembers: 1`) every customer API is away for that, about 10 to 16 seconds; the plan says so. It refuses the upgrade
  there while a customer cluster has several control planes: set `etcdMembers` to 3 and make room for it.
- **A services cluster that the installer built:** `make install` leaves an etcd that runs as it is, without a CPU request. Give it one by
  hand before you run it ([how](docs/install.md#a-cpu-request-for-an-etcd-that-runs)), because it moves the installer's sandbox cluster to chart 0.2.2.
- **An existing cluster gets its CPU request with its own platform update** (*Apply platform update*, or **Bump**), which
  replaces the pods of its control plane once. The platform upgrade does not change it.
- **Look at the Check row `kamaji-cpu` before you upgrade.** When it warns, give the group `kamaji` more machines or more
  cores first ([how](docs/managed-services.md#how-to-upgrade)).

### Fixed

- **A hosted control plane states how much CPU it needs** (cluster chart `proxmox-kamaji-cluster` 0.2.2). Without that it was the
  first to wait when a `kamaji` machine was busy: on test sites with slow processors the API of a cluster with one replica
  was away for up to 79 seconds during an upgrade. The API server requests 30m, the controller manager 10m, the scheduler and the
  konnectivity server 5m each. That is little on purpose, so that a machine with many clusters still has room
  ([the numbers](docs/managed-k8s.md#cpu-of-a-hosted-control-plane)). Where the `kamaji` group autoscales, the larger requests stay. How much
  shorter the gap gets was not measured.
- **The customers' etcd states it too** (50m for each member, `internal/platformlife/etcd.go`), so that a busy machine does not serve it last.
- **The Check and the upgrade plan warn when the `kamaji` machines are short of CPU** (`internal/platformlife/kamajicpu.go`): when one used
  more than half of its cores in the last hour, by the record Proxmox keeps. The new Check row `kamaji-cpu` and the line
  **Kubernetes clusters** of **What customers notice** name the machines, their use and what to do. Nothing is blocked, and no new
  permission is needed.
