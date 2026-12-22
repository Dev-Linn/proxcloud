## 2026-12-22: Platform-managed database backups for every backup-capable engine

**What changed**
- `internal/cloud/dbaas`: the platform-managed store no longer requires a PostgreSQL-only catalog. FerretDB, MariaDB and
  MySQL databases get the same policy marker, retention range, project bucket and limited user. The marker is
  `platform-db-v1`; `platform-postgresql-v1` on existing PostgreSQL Applications is read as the same policy.
- `CheckRestoreSource` (was PostgreSQL only) reads the source Application before a restore of any engine: engine,
  catalog version, store and sync state. For MySQL it also reads the named `PerconaServerMySQLBackup`.
- A MariaDB restore no longer asks for binlog replay: the chart sets no `spec.pointInTimeRecoveryRef` on a source, so
  there is no archive to replay and the operator would retry forever. It lands on the last physical backup.
- `SET_BACKUP` with `enabled: true` wires an older database of any of these engines (no marker, no backup block), not
  only PostgreSQL: namespace fence, project credentials, then marker and block in one patch.

**Why**
- The platform registers one Databases provider and always gives it the internal store, so a second engine made the
  whole provider invalid. The other engines were restored after a check of the cached row alone, which let a source of
  another version or location through.

**Not wired yet** (from the operators' sources and the chart, not tried on a cluster)
- MySQL backups: the Percona backup Job calls the database pod on 6450, which the default deny and the chart's
  NetworkPolicy block because the Job's pod does not carry the database id.
- MySQL restores: the Percona operator lists the backup in the store from its own namespace, which `StoreFencePolicy`
  does not admit. mariadb-operator would need the same for a binlog replay.
- Both rules must land before MySQL is offered on a platform.

**Diagrams updated:** docs/architecture/c4/c3-components.md (DBaaS row). No new container, external call or network
rule. The database pods and the operators' backup and restore Jobs run in the project's database namespace, which the
egress fence and the store's ingress fence already let reach the store.
