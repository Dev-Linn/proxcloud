### Upgrade notes

- **PostgreSQL databases made before the platform had object storage need one action of their owner for backups.**
  Enabling the store does not touch them. Tell their owners: the Backups tab of such a database now has **Turn on
  backups**. It restarts the database: one instance is down meanwhile; with replicas, the replicas restart first, then
  the primary in place, and there are no writes until it is back. Recovery reaches back to the first completed backup
  only. The first scheduled run can fail during the restart: check the history afterwards and use **Back up now** if
  no backup completed ([managed-dbaas.md](docs/managed-dbaas.md#backups-and-restore)).

### Fixed

- **A PostgreSQL database made before its platform had object storage can have backups**
  (`internal/cloud/dbaas/managed_backup.go`). In `v0.16.0` `SET_BACKUP` and `CREATE_BACKUP` on it answered `409`
  "database or backup settings changed" for good, the console showed "Backup settings unavailable", and it could not be
  a restore source. Its `backup.policy` is now the one of the location with `enabled: false`: available, not turned on.
  `SET_BACKUP` with `enabled: true` writes the project's own credentials, opens the namespace's egress fence to the
  store and wires the database; a failed try is repeated with the same request. `CREATE_BACKUP`, and `SET_BACKUP`
  without `enabled: true`, answer `409` and say to turn backups on first. Databases with another store are never moved.
  Not run on a lab.
- **A Databases provider that offers a second engine keeps working when the platform's backup store arrives**
  (`internal/cloud/dbaas/config.go`). The whole provider was refused and every database action answered `503`. The
  store takes the PostgreSQL databases only; the others get no backup block, and their backup actions answer `400`.
