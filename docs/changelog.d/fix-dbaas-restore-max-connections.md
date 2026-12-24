### Upgrade notes

- **A restored PostgreSQL database has the source's `max_connections`, but at least 100** (#1274). When the source is
  set to 100 or lower, or never set it, the copy allows 100, as before. Databases restored before keep what they have.
  A restore that already hangs does not recover by itself: delete the new database and restore again.

### Fixed

- **A PostgreSQL restore finishes after `max_connections` of the source was raised** (#1274,
  `internal/cloud/dbaas/service.go`, `internal/cloud/dbaas/values.go`). A restore to the latest state, or to any time
  after the raise, stayed in progress for good when no base backup had been taken since: PostgreSQL pauses its recovery
  when the archive asks for more connections than the new database allows, and recovery ran with the value in the base
  backup. The new database now gets the source's current value, but at least 100. Three cases still stop it: the value
  was raised and lowered again since the base backup, it is raised while the restore runs, or the backup was taken below
  100 and the value was cleared since. `docs/managed-dbaas.md` says what to do.
