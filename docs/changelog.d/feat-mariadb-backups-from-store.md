### Upgrade notes

- **The schedule of a MariaDB database's backups can change only on `database-cluster` 0.6.4 or later.** Until the
  database is moved there, `SET_BACKUP` with another schedule answers `409`; the retention and a backup by hand go on. An
  operator moves it with `bump-chart`: its proxies are replaced, which cuts open connections, and it takes one full
  backup. A database that shows `PROGRESSING` since its schedule was changed gets free with the same step, or by setting
  the schedule back.
- **An object store you configured yourself for database backups must be reachable from the portal**, when you run MariaDB
  databases. The portal lists their backups there. While it cannot, the backup list and a restore of MariaDB answer
  `503` after 10 seconds, the page of databases waits 3 seconds once a minute and says `last_backup.phase` `unknown`; the
  backups themselves go on.
- **If you change that store, keep the old one and its keys** until every MariaDB database is on `database-cluster` 0.6.4
  and had its backup settings saved once more. Before that a database cannot follow, and its backup settings answer `409`.
  After it the portal lists only the new store: the older backups leave the list and cannot be restored from the portal.
- **The console no longer offers to restore a MariaDB database**, neither next to a backup nor in the form for a new
  database. Such a database did not start and was billed: if you have one that never came up, delete it.
- A site that does nothing keeps its schedules, backups and files. This changes nothing for the other engines.
- This change publishes no chart. The platform BOM keeps `database-cluster` 0.6.2 until the new one is published.

### Added

- **The Backups tab of a MariaDB database lists the backups in the store**, with their time and size, and the last run
  above them while it is going or when it failed, with the reason. Before, it showed one line without a result.
- **A create can name the MariaDB backup to restore** (`restoreFrom.backupName`). The restored database does not start yet in
  this version, because it needs the root password of its source, so only the API takes it. The
  database's row carries `last_backup`, and a restored one `restored_from`
  ([details](docs/managed-dbaas.md#the-backups-of-a-mariadb-database)).
- **`test/mariadb/drill.py`** runs the MariaDB part of the chart against the real operator on a local cluster
  ([details](docs/ci-release.md#the-mariadb-drill)).

### Fixed

- **Changing the backup schedule of a MariaDB database no longer blocks it.** The operator refuses another schedule on an
  existing backup object, so the change was never applied, the database showed `PROGRESSING` while it served, and later
  changes were refused. From `database-cluster` 0.6.4 a new schedule is a new object, which takes a backup at once; the
  files in the store stay.
- **A finished MariaDB backup no longer shows as `UNKNOWN`.**
- **A restore of a MariaDB database without a usable backup is refused before anything is created.** It made a new
  database that waited for ever, and was billed. No backup, a backup that expired and a store that does not answer are
  three different answers. A restore right after a changed schedule is no longer refused. A backup or a time that is not text
  is `400`; it was taken for "the newest".
- **A create that cannot get its backup credentials leaves nothing behind** in the database cluster.
- **After Back up now the console follows the new run** also when it takes a while to appear.
