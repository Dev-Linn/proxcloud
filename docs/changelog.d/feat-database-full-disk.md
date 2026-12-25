### Upgrade notes

- **An instance that does not follow can lose its place** (See #1314). PostgreSQL and FerretDB databases with several instances and
  backups now keep at most a quarter of the disk of their log for an instance that is behind, where there was no limit. The
  upgrade of a managed-services platform sets it on running databases, without a restart; on a database cluster you run
  yourself `bump-chart` does. Turning backups on brings it too, and so do more instances: adding them now also moves a
  database with backups on a chart before 0.6.4 to the provider's chart. Neither moves a database that has or gets several
  instances on a chart before 0.5.1, or one with a backup store you configured: [`bump-chart`](docs/managed-dbaas.md#silent-connections) first. A replication slot that a customer made has the same
  limit there, so tell the ones who use change data capture. A site that does nothing keeps running as before, without the limit.
- **A database without backups has no such limit**, because an instance that lost its place could not catch up. Its disk can
  still fill while an instance does not follow: rebuild the instance or grow the storage, or turn backups on.
- **MySQL storage grows from database chart 0.6.4** (See #1319). On an older chart `RESIZE_STORAGE` now answers `409`;
  use `bump-chart` first, which restarts nothing from 0.6.2 or 0.6.3. A MySQL database whose size was raised before gets its
  larger volumes with the bump, and its instances can restart one after another for it.
- **The provider's credential needs one more right**, `patch` on volume claims, to grow a full disk (See #1314). A managed-services
  platform gets it with `proxcloud-platform` 0.1.7, once the platform BOM names it. On a database cluster you run
  yourself apply `deploy/dbaas-cluster/rbac.yaml` again. Until then the growth of a full disk answers `409` and says so, and
  neither that nor autoscale stores a size that the volumes cannot get.

### Added

- **A PostgreSQL or FerretDB database whose disk is full says so, with the button to grow it beside the message** (See #1314).
  The row has `disk_full` and `status_message`. The admin console shows the message under **Cloud resources**, which can now
  be filtered by databases ([details](docs/managed-dbaas.md#when-the-disk-is-full)).

### Changed

- **An instance that no longer gets its changes from the primary is named on the page although it looks healthy**, with the
  rebuild beside it (See #1314). On PostgreSQL 18 one that fell too far behind goes on from the backups only, some minutes
  behind, until it is rebuilt. Without backups the page says that the disk can fill while an instance does not follow.
- **A larger disk, more instances and turning backups on wait for a new version** of a PostgreSQL or FerretDB database with
  several instances (See #1314). For the seconds until the cluster has the version they answer `409`; stored together, neither would ever be applied.

### Fixed

- **Growing the storage brings back a database that stopped with a full disk** (See #1314). The new size was stored and
  billed, and never reached the volumes. Repeat the same size for a database that is still in that state. Autoscale does it too.
- **With backups, the primary no longer keeps its log without a limit for an instance that cannot follow** (See #1314), which
  filled its disk until it stopped itself. The limit counts from one checkpoint to the next, so a disk of 1 or 2 GiB can still fill.
- **A larger storage of a MySQL database reaches its volumes** (See #1319). It was stored and billed, and the volumes
  kept their size. Where they cannot grow yet nothing is stored any more, by hand or by autoscale.
