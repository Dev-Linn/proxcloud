### Fixed

- **Server backups:** the console disables Create backup when the configured store cannot take new archives (#1123)
  and keeps existing backups reachable. Setup status warns about ineligible stores, and the backup picker offers
  shared stores with backup content that are active on at least one node (`internal/cloud/pve/`,
  `internal/platform/project/`, `internal/platform/admin/setupstatus.go`, `web/admin/`, `web/client/`).
