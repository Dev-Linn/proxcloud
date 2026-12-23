### Upgrade notes

- **Node autoscaling of the platform is off until you turn it on**, group by group. An upgrade changes nothing for a
  platform without it: `pc-platform` moves from cluster chart 0.1.19 to 0.2.0, which renders the same objects, and no
  machine is replaced. Before you turn it on:
  - `kamaji`: update every customer cluster to chart 0.2.0 first (the plan names the ones that are not). That replaces its
    API server once. When you turn autoscaling on, each tenant API server is replaced once more, one after the other.
  - `system` with object storage: both object stores restart once.
  - `dbaas`: update databases of one instance to chart 0.6.2 first (the plan names the ones that are not), or they can be
    restarted on another machine.
  - Every group: a maximum that the Proxmox nodes cannot hold is refused, and the memory up to the maximum is held for the
    group. The portal places no server and no cluster there, so choose no larger maximum than you need.
- **An upgrade no longer waits for tenants made after it began** (`status.tenantsBaselineAt`). An upgrade that an earlier
  release began keeps waiting for every tenant.

### Added

- **Machine groups of the platform that grow and shrink.** `system`, `kamaji`, `dbaas` and the sandbox groups take
  `autoscale: {enabled, min, max}` in the settings (`spec.clusters[].nodeGroups[]`, `spec.sandbox`,
  `spec.sandbox.system`). Machines are added when pods do not fit and removed when they are not needed. The plan has a
  row `autoscale/<group>` that says what restarts, and blocks a maximum below what runs (also when a group gets other
  nodes), customer clusters whose control plane cannot state its memory, a `kamaji` group too small for its control
  planes, and a maximum a node has no room for. Addresses and memory are checked at the maximum, and the memory is
  held on the Proxmox provider (`config.reservedPlatformMemory`), also against other customers
  ([managed-services.md](docs/managed-services.md#node-autoscaling)). The run checks the memory once more in the step that
  holds it, with no other placement in between, and stops with `capacity_short` when a customer took it meanwhile. A
  machine of the minimum that is still to be made is held too, and smaller `kamaji` machines are checked like a lower
  maximum.
- **An upgrade that replaces machines pauses the autoscaler** and starts it again when the last one is replaced, also when
  the run stops for a tenant or for a node without room. When it stays paused the run's message says so. The plan counts
  the machines that run, waits while a group is being scaled, and refuses the upgrade while a node that left a group still
  has machines of it, which would stay on the old version.
- **An apply that lowers a maximum or changes a group's nodes pauses it too**, until the new limits are in place, and waits
  until the machines of a dropped node are gone. The separate sandbox cluster now gives up the machines of a dropped node
  as well; before, such an apply waited for its deadline and failed. The plan has a row `nodes/<group>` for a sandbox group
  of a fixed size that loses a node: a sandbox that runs there is lost.
- **What keeps its machine:** every tenant API server, `kamaji-etcd`, the object stores, every PostgreSQL, FerretDB and
  Kafka instance, and every running sandbox, also one started before this release.
- **Tenant API servers state the memory they need** once the `kamaji` group autoscales. The run gives it to the existing
  ones, one after the other, and to new clusters through the Kubernetes provider. One that does not come up for 30 minutes
  holds none of the others back; every later apply waits 30 minutes for it again. The group does not shrink before the last one is through.
- `GET /api/v1/admin/platform/installations/{id}?live=1` answers `live.groups`, the machines each group has now, on a
  platform with an autoscaler.

### Changed

- The platform BOM names `proxmox-kamaji-cluster` 0.2.0 for the platform cluster and for new customer clusters, and
  `database-cluster` 0.6.2. A release BOM with that cluster chart does not validate with a build of the Proxmox provider
  before `v0.9.2-pc.2`.
- A separate sandbox cluster keeps the cluster chart it was built with until one of its groups, or the `kamaji` group,
  autoscales; it then moves to the chart of the BOM. That replaces the pods of its control plane once, so requests to its API
  can fail for some seconds, and none of its machines.
