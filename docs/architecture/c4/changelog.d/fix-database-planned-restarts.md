## 2026-12-23: short planned restarts of PostgreSQL databases

**What changed:** the database chart 0.6.1 sets `smartShutdownTimeout: 5` on every CloudNativePG `Cluster` and puts
`ScheduledBackup` and `Backup` in ArgoCD sync wave 1. In component "DBaaS" a change or a delete of a database, and the orphan sweep for one that
is still being deleted, end the ArgoCD sync that still runs (`EndSync` of component "Kubernetes API client"), and turning backups on moves a postgresql or ferretdb
database to the provider's chart. The sync reads each project's `Cluster` objects for the row's `shutdown_wait_seconds`. In component "Platform runs" an upgrade writes the same timeout on the customers'
`Cluster` objects before stage 9's first wave (`shortDatabaseStops`), the run's one write on a tenant's database. The
installer's stages 40 and 50 do so before they move CloudNativePG, and the app chart sets it on the portal's database.

**Why:** the operator's default waits 180 seconds for open connections and refuses new ones, and pooled connections
never end, so every restart took over three minutes; an operator move restarts all databases. A direct patch and not a
chart bump: a bump would break the rule that a database keeps its chart pin, and can restart other engines. The wave
holds the first backup until the instances have the backup sidecar. ArgoCD reads no newer spec while a sync waits for a wave, and
starts no delete, so without the end of that sync a database that cannot start could be neither repaired by a smaller size
nor removed. The console states the live wait: until the platform upgrade it is 180 seconds, whatever the portal's release.

**Diagrams updated:** none (docs/architecture/c4/c3-components.md, rows "DBaaS" and "Kubernetes API client")
