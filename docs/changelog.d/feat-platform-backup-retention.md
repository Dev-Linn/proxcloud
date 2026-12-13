### Added

- Prepared a seven-day PostgreSQL backup policy for a future platform-managed store
  (#945, `internal/cloud/dbaas/managed_backup.go`, `internal/platform/project/cloud_dbaas.go`). Schedule changes
  preserve pending runs and accept one to 30 days. No provider enables this policy yet. Operator-configured stores
  keep their existing defaults.
