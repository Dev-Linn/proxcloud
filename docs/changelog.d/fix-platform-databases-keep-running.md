### Changed

- **A platform upgrade no longer restarts tenant databases.** The new CloudNativePG operator replaces its instance
  manager inside the running database pods (`ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES`, from chart cloudnative-pg 0.29.2
  on). On a test cluster, with one and with three instances and with backups on, no write failed and open
  sessions stayed. The installer sets the same on both clusters, so the portal's own database keeps running too
  ([details](docs/managed-services.md#a-database-operator-move)).
- **The backup plugin stays at chart 0.8.1 (v0.15.1)** in the platform BOM and in the installer. It runs inside every
  database with backups, so a new version restarts them all. The next plugin's fix, that a failed backup is no longer taken for a
  good one when the catalog is read, waits until there is a move without that restart.
- **Existing databases with several instances switch to a replica at a planned restart** (`primaryUpdateMethod:
  switchover`) and take no writes for 4 to 9 seconds, where it was 19 or more. With backups the longest gap measured was 14
  seconds. Turning backups on still restarts the primary in place. The platform upgrade sets it, without a
  restart, where the field has CloudNativePG's default.
