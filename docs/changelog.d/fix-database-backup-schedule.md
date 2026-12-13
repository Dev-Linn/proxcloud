### Fixed

- Changing a database backup schedule no longer replaces unlimited retention with 30 days. The console checks the
  database and location before submitting. If the database's creation timestamp changes, the console discards
  the schedule draft and stops displaying the old backup history, even when the ID stays the same
  (#946, `web/client/src/pages/platform/DatabaseBackups.tsx`, `web/client/src/pages/platform/backupPolicy.ts`).
