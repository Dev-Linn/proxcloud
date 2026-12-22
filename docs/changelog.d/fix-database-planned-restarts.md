### Upgrade notes

- **Upgrade the platform soon after the portal.** Until then a PostgreSQL or FerretDB database with clients connected is
  still away for over three minutes when it restarts, also when its owner turns backups on or restarts it in the console,
  which says so before the click. The platform upgrade gives every such database the short shutdown first, without a
  restart, and then moves the operator.
- **On a database cluster you run yourself**, set `smartShutdownTimeout: 5` on each `Cluster` before you move
  CloudNativePG ([command](docs/managed-dbaas.md#planned-restarts)), or bump the databases to `database-cluster` 0.6.1.
  The patch restarts nothing. The bump restarted no PostgreSQL database from 0.5.3; other engines can restart, and so
  does a PostgreSQL database of an older chart that named an older image of the same major version.
- **With the installer** `make upgrade` shortens the shutdown of the portal's own database, and the next `make install`
  that of the tenants' databases, each before CloudNativePG moves.

### Changed

- **Databases: the first backup starts after the restart that turning backups on makes** (PostgreSQL and FerretDB,
  `database-cluster` 0.6.1). It started before it and failed, and was not tried again before the next scheduled time.
  The page says that it waits, and follows the run; on an older chart it still says that the first backup may fail. A schedule change, or "Back up now", on a database that is
  not healthy takes effect once it is. This change does not publish the chart, and the platform BOM keeps 0.5.3 until
  it is published.
- **Databases: turning backups on moves a PostgreSQL or FerretDB database to the provider's chart version** if that is
  newer. It restarts once either way. Other engines keep their chart.

### Fixed

- **Databases: a planned restart of a PostgreSQL or FerretDB database no longer takes over three minutes** (#1168).
  CloudNativePG refused new connections and waited 180 seconds for pooled ones to end. Now open connections are closed
  after 5 seconds; with one instance the database was away for 20 to 31 seconds on a test cluster, where it was 200 to
  209. Open transactions roll back, nothing committed is lost. The portal's own database has the same setting.
- **Databases: the restart and turn-on dialogs state how long this database waits for open connections**, read from its
  live setting: 5 seconds, or 180 before the platform upgrade. The row carries it as `shutdown_wait_seconds`.
- **Databases: a database that never became healthy can be deleted while its first sync still runs.** ArgoCD starts no
  delete under a running sync, and one that waits for the database does not end by itself, so the database stayed on the
  cluster with its volumes. The portal ends that sync, and its regular sweep does so for a database deleted earlier.
- **Databases: the backup history says why a backup failed**, for PostgreSQL, FerretDB and MySQL.
- **Databases: a change reaches a database that a running sync waits for.** ArgoCD reads no newer values while a sync
  waits, so the portal ends that sync once the change is stored.
