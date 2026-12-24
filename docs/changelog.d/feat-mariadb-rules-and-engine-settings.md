### Upgrade notes

- **Nothing goes on sale by itself.** A platform that offers PostgreSQL only offers the same after the upgrade, also where
  MariaDB's operator was installed through the API. No database changes or restarts for this.
- **On a database cluster you run yourself, MariaDB databases take fewer actions from now on.** `SCALE_REPLICAS` and
  `UPGRADE` answer `400`: the first could leave the added instances without the old rows, the second was never
  run. The way to more instances is a restore into a new database
  ([details](docs/managed-dbaas.md#what-a-mariadb-database-does-not-take)). A schedule of a database on a chart before 0.6.4 cannot
  change until you move the database, because the cluster would refuse it and hold every later change. The same goes for a new
  backup store: keep the old one and its key until such databases have moved. Existing schedules and
  retentions stay as they are, and existing databases on 10.6, 10.11 and 11.4 keep running.
- **`bump-chart` no longer moves a database to an older chart.** It answers `409`, also when the provider's chart version is a
  range such as `0.6.x`: put one exact version there.

### Added

- **Database engines in the settings of managed services**: the tick **Sell MariaDB**. It says beforehand how large a
  database can be for its backups to work here, what the backups need in the internal store, whether a price rule covers
  MariaDB, and whether customers can create MariaDB databases now or only after the next apply.
  It stays off, with the reason, while the platform's release cannot sell MariaDB. With it, **Standard** starts a new
  installation with 160 GiB disks for the `dbaas` machines; without it with 40 GiB as before.
- **An engine can be taken off sale without hurting its databases**: `"closed": true` in the provider's
  `config.database.engines` stops new databases and nothing else
  ([details](docs/managed-dbaas.md#provider-registration)).
- **The page of a MariaDB database shows how many instances are ready** and, while it is not ready, what its operator says.
- `config.database.mariadbStagingGi`: the room on a database machine's disk for the copies of a MariaDB backup or restore.

### Changed

- **A new MariaDB database is backed up every day and keeps 7 days**, not every week and 30 days. It ships no log, so a
  weekly backup could lose a week.
- **On the platform's store MariaDB backups have limits**: a schedule of one run a day, 7 days, and no backup by hand while
  three from the last 24 hours are there or the one before is not completed. Each is a full copy in the store that
  PostgreSQL's log archive needs too. A more frequent schedule from before stays until you change it
  ([details](docs/managed-dbaas.md#limits-of-mariadb-backups)).
- **`MANAGE_ACCESS` with `backupFirst` answers `400` for MariaDB.** The backup ran after the change, when the
  data of a removed database was gone. The console says to take the backup first.
- **MariaDB 10.6 is out of support** and refused for a new database.
- `GET /admin/setup/status` has `unpricedDatabaseEngines`.

### Fixed

- **Two changes of one database at the same time no longer undo each other.** On a provider without the platform's backup
  store the later one wrote the whole database back as it had read it, an older chart included. It now answers `409`.
- **A refused backup change leaves the credentials alone.** They were written first, so after a change of the provider's store
  a refused request could stop the backups to the old one.
- **A MariaDB database keeps its backups when the catalog stops listing its version.** They were refused from that moment, and
  so was a restore.
