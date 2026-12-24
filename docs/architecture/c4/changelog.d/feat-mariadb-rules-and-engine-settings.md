## 2026-12-24: rules of MariaDB databases, an engine off sale, the engine tick of the operator console

**What changed:**

- Component "DBaaS": a `CREATE_BACKUP` of a MariaDB database on the platform's store lists the database's folder there
  first (`client.ListProjectBackupFiles`, `dbaas.Config.BackupFiles`), with the store's root key at its admin address. It is a
  new call from the API to the internal store; the route and the credential are the ones that create a project's backup user.
- The sync reads the project's `MariaDB` objects for `replicas_ready` and the operator's own sentence.
- `config.database.engines.<engine>.closed` and `config.database.mariadbStagingGi` on the provider.
- The operator console's settings have the tick **Sell MariaDB**, which writes `spec.databases.engines` and `offer`. Beside it
  stand the offer of the databases provider as it is now, and whether a price rule covers the engine
  (`unpricedDatabaseEngines` of `GET /admin/setup/status`).
- Every write of a database's Application names the uid and resourceVersion it was read with, on every provider. Before, only
  providers with the platform's backup store did.

**Why:** a MariaDB backup is a full copy in the store that also takes PostgreSQL's log archive, so what may be added in a day
has to be counted, and only the store knows what is there. Taking an engine out of the catalog would end the backups of its
databases, so an engine off sale stays in it, marked.

**Diagrams updated:** none (docs/architecture/c4/c3-components.md, row "DBaaS")
