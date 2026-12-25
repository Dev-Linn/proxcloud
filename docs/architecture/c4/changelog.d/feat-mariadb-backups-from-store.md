## 2026-12-24: the portal reads the backups of a MariaDB database from the store

**What changed**
- Component "DBaaS" (`dbaas/backups.go`): `LIST_BACKUPS`, a restore and the sync list the folder of one database with
  `ListObjectsV2`. The platform's internal store is asked at its admin address with the root key, over the path that the
  per-project backup users are made on. An operator-configured store (`config.database.backup`) is asked at its endpoint
  with the provider's keys, which is a new connection from the portal. A database that still has a store the provider was moved from is asked for
  there, with the keys in its own backup Secret.
- Chart `database-cluster` 0.6.4: the `PhysicalBackup` of a MariaDB has its schedule and its store in its name.

**Why**
- mariadb-operator has no object for a run, so the objects in the cluster cannot say which backups exist, and a restore
  without one waits for ever. Its webhook refuses another schedule on an existing object, and ArgoCD never got past that.

**Diagrams updated:** none; `c3-components.md` (row "DBaaS")
