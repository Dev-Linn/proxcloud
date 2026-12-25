### Upgrade notes

- **Every load balancer reloads its HAProxy once after the portal's upgrade** (#1211), the ones of Kubernetes clusters
  too. Open connections go on. Clients that a pool keeps on one server by their address can be sent to another one once.
- **The provider's credential on a database cluster you run yourself needs two more rights** for the rebuild of an instance
  (#1213): apply `deploy/dbaas-cluster/rbac.yaml` again. A managed-services platform gets them with `proxcloud-platform`
  0.1.6, once the platform BOM names it. Until then the action answers `409` and says so.
- **On a database cluster you run yourself, bump PostgreSQL and FerretDB databases to `database-cluster` 0.6.4 before a
  later chart that changes the PostgreSQL image.** With several instances CloudNativePG refuses a new image and new parameters in one change. A
  database with several instances on a chart before 0.5.1 needs the parameters set by hand before the bump to 0.6.4
  ([command](docs/managed-dbaas.md#silent-connections)).
- This change publishes no chart. The platform BOM keeps `database-cluster` 0.6.2 and `proxcloud-platform` 0.1.5 until the
  new ones are published.

### Added

- **The page of a PostgreSQL or FerretDB database names an instance that does not follow its primary**, since when and why
  (See #1213). The row carries it as `stuck_instances`.
- **`REBUILD_INSTANCE`, Rebuild on the page, makes that one instance again as a copy of the primary**, after a
  confirmation (See #1213). The primary is never taken, and nothing is deleted while the primary is not ready or when the
  instance's log does not say that it cannot follow
  ([details](docs/managed-dbaas.md#an-instance-that-does-not-follow-its-primary)).

### Changed

- **The images of the databases are on the new machine before the old one is drained** (See #1212). When a run replaces the
  machines of the database group, a database with one instance no longer waits for the pulls. A pull that does not finish
  within 10 minutes is reported on the run and does not hold it. A machine whose node has no room for one more is still
  deleted first, and its databases wait for the new machine and its pulls
  ([details](docs/managed-services.md#the-platform-clusters-machines)).
- **`SCALE_REPLICAS` leaves a PostgreSQL or FerretDB database on a chart before 0.5.1 on that chart** (See #1211). The
  provider's chart has a newer image and the keepalive parameters, and CloudNativePG refuses both in one change. Where the
  location needs the newer chart for the instances, it answers `409` as it does for the other engines.

### Fixed

- **A silent connection whose other end is gone ends after about 90 seconds** (See #1211). PostgreSQL waited for over two
  hours, also behind FerretDB, the MariaDB proxy for up to 8 hours, and the load balancers until their idle timeout.
  `database-cluster` 0.6.3 turns TCP keepalive on; the platform's upgrade also does it on every PostgreSQL and FerretDB
  database that runs, without a restart. A client that only waits still needs a keepalive of its own for the case that the
  machine it is connected to fails
  ([details](docs/managed-dbaas.md#silent-connections)).
