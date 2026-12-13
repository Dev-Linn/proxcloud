### Fixed

- PostgreSQL recovery now checks the source database's location, major version and current backup settings before
  creating the new database. A stale database list alone is no longer enough to start a restore
  (#947, `internal/platform/project/cloud_dbaas_create.go`, `internal/cloud/dbaas/restore_source.go`).
