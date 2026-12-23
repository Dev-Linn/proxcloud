### Upgrade notes

- **Changing the version or the parameters of a database right after another change can answer `409`.** `UPGRADE` and
  `SET_PARAMETERS` wait until the earlier change is on the cluster. A script that sends several changes in a row waits
  and sends the refused one again. While it waits, `SET_PARAMETERS` only takes back the parameters applied last.
- **The price preview (`POST /pricing/{projectId}/service/{serviceId}` and `/types`) can answer an error.** It is `500`
  when a price plan, or a server named by its id alone, cannot be read, `404` for a project that is not the caller's, and `422` when a rule cannot rate the
  resource. In a list (`/types`) that last one is an `error` on the resource's own entry, with an empty `billingCycles`,
  and the others keep their price. All of them answered `200` with an empty list or a price that was too low before.
- **A MariaDB database with several instances on a chart before 0.6.2 can no longer be restarted, resized, upgraded or
  given other parameters.** This holds for taking parameters back too. Move it to `database-cluster` 0.6.2 first, and
  wait until that sync succeeded ([why](docs/managed-dbaas.md#actions-a-database-does-not-take-now)).

### Added

- **High availability for an existing Kubernetes cluster.** `SET_HA` gives the control plane three replicas instead of
  one, also from the cluster's page and with the MCP tool `enable_kubernetes_ha`. The console shows the price before and
  after, and sends nothing before it could read it. The two more are billed once they exist, and the page shows "1 of 3
  replicas" until then. It cannot be turned off again. The API can fail requests for some seconds while it is applied; none failed under
  load on a test site. See
  [High availability of the control plane](docs/managed-k8s.md#high-availability-of-the-control-plane).
- **`kubernetesHA` in a project's service list** says whether a location offers it, and why not.
- **Several instances of a database on a small site.** The database provider takes
  `config.database.scheduling.antiAffinity` (`required` or `preferred`) and `machines`. With `preferred` and database
  chart 0.6.2, three instances run on fewer than three machines
  ([table](docs/managed-dbaas.md#several-instances-on-a-small-site)). The console says there that instances on one node
  stop together (`databasePlacementNote`). On a managed-services platform each run writes both, and offers one instance and three
  on every site; before, a site with fewer than three Proxmox nodes for databases offered one. On an older chart a new database gets no more instances than there are
  machines (`databaseMaxNewReplicas`); an existing one may be scaled when its chart is 0.6.2 or later, or becomes it with the change.

### Changed

- **`SCALE_REPLICAS` writes the location's current placement when it adds instances.** Before, a database made with one
  instance kept the placement of its create. A setting that was removed from the provider goes too. It answers `409` when
  the database stays on a chart older than 0.6.2 and the location has fewer database machines than the instances asked for:
  the new ones would have stayed Pending.
- **`SCALE_REPLICAS` moves a PostgreSQL or FerretDB database on a chart before 0.6.2 to the provider's chart** when it adds
  instances. Planned restarts then switch over to a replica, where the primary restarted in place before. The chart alone restarts
  neither engine. A database with backups on a store that the operator configured keeps its chart.
- **The row of a PostgreSQL or FerretDB database carries `replicas_ready`**, the instances that are ready, beside `replicas`, the
  ones asked for. The database's page shows "1 of 3 ready" until all are.
- **A Kubernetes cluster with high availability is refused at create** (`409`) where the platform is known to run its
  shared etcd with fewer than three members in service, or with all of them on one machine: the API would still stop with one machine.

### Fixed

- **The price preview no longer passes a price that could not be read as "no price" or as a lower one.** It answers an
  error. Create server shows it with "Try again" and no total, also when only the price of the volumes is missing.
- **A failed read of the organization no longer lets a suspended project start sandboxes.** The request answers an error.
- **A new database version and new parameters no longer block each other.** Sent one shortly after the other, both
  reached CloudNativePG in one change. With several instances from database chart 0.6.2 on it refuses that.
- **A replicated MariaDB no longer loses writes to a restart from the console or by autoscaling.** On charts before
  0.6.2 the application could write on the old primary while the operator moved it.
