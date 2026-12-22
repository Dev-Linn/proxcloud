### Changed

- **Databases: the platform's internal store is wired to every backup-capable engine.** A provider with a
  platform-managed store was refused unless its catalog was PostgreSQL alone. FerretDB, MariaDB and MySQL now get the
  same policy: the project's own bucket, the project's limited user, 1 to 30 days of retention with 7 as the default.
  No new engine is offered by this change. MySQL backups and restores are still blocked by the network rules of the
  chart and the store; `docs/managed-dbaas.md` lists what must be opened before MySQL is offered.
  The policy the service and the database report is now `platform-db-v1`; databases created with
  `platform-postgresql-v1` keep working, with nothing to migrate.
- **Databases: backups can be turned on for an older FerretDB, MariaDB or MySQL database too.** One made before the
  platform had object storage, or while its store took PostgreSQL only, reports the policy with `enabled: false`, and
  its owner turns backups on as for PostgreSQL (`SET_BACKUP` with `enabled: true`, or the Backups tab). FerretDB
  restarts as PostgreSQL does; the console says that MariaDB and MySQL can restart. Not run on a lab.
- **Databases: a restore checks its source for every engine, not only PostgreSQL.** The source must be in the selected
  service and region, run the same engine at the same version, and point at the configured backup store. This also
  applies to operator-configured stores: a FerretDB, MariaDB or MySQL restore from another location or version is now
  refused before anything is created.
  - MySQL: the named backup must belong to the source and have succeeded. A recovery time answers `400`, because the
    operator could not honor it and left the new database empty; the console no longer asks for one.
  - MariaDB: a restore to a time uses the last physical backup taken before it, also for a replicated source. It asked
    for a binlog replay there, which never finished because nothing archives the binlogs yet.

### Fixed

- **Databases: scheduled MySQL backups are listed, and can be picked for a restore.** The Percona operator names them
  `cron-<databaseId>-…`, so the backup history left them out.
- **Databases: the backup history is ordered newest first.** It came in name order, and the console shows ten entries,
  so a longer history could hide the latest backups.
- **Databases: changing a MySQL schedule on the platform-managed store also moves its incremental runs.**
