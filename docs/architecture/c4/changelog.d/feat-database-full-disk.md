## 2026-12-25: a full database disk

**What changed:**

- Component "DBaaS": the sync puts `disk_full` on the row of a CloudNativePG database that waits for disk space.
  `RESIZE_STORAGE` and the autoscale tick then patch the volume claims of its instances (`dbaas/diskfull.go`): a dry run of
  each, the size into the values, then the patches, over the revision they read. The provider's ClusterRole gets `patch` on volume claims (platform chart 0.1.7).
- The database chart limits the log kept for a replica (`max_slot_wal_keep_size`, a quarter of the disk) on a database with
  backups. The sync reads the log of every replica, to name one that lost its place at the primary.
- Where that limit moves (the storage, the second instance, backups turned on), `RESIZE_STORAGE`, `SCALE_REPLICAS`,
  `SET_BACKUP` and the tick wait until the `Cluster` has a new image (`dbaas/holds.go`). `SCALE_REPLICAS` moves a database
  with backups on a chart without the limit to the provider's.
- Component "Platform runs": `shortDatabaseStops` also writes that parameter on running Clusters with several instances and backups.
- The chart lets Percona's operator enlarge the volumes of a MySQL database (`enableVolumeExpansion`). On an older chart
  `RESIZE_STORAGE` is refused and the tick leaves the disk alone.

**Why:** an instance that did not follow filled the primary's disk. CloudNativePG then stops before it looks at the volumes, so
a new size in the values never reached them and the owner had no way back. Without backups there is no limit: an instance that
lost its place could not catch up, and a failover to it could lose every write since. A MySQL database was billed for a
size that its volumes never got.

**Diagrams updated:** none (docs/architecture/c4/c3-components.md, row "DBaaS")
