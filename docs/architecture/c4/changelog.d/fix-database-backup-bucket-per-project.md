## 2026-12-21: Per-project bucket for platform-managed database backups

**What changed**
- The platform-managed backup store on the internal RustFS no longer uses one shared `cnpg-backups` bucket with
  `projects/<projectId>/` prefixes. Each project gets its own versioned bucket `<bucket>-<projectId>`
  (`client.BackupProjectBucket`), created by the portal with the project's limited IAM user
  (`client.EnsureProjectBackupUser`), whose canned policy (`client.ProjectBackupPolicy`) allows only the own bucket
  (no `s3:prefix` condition on `s3:ListBucket`) and denies bucket create/delete and bucket-configuration writes
  everywhere. `dbaas.BackupConfig.BucketFor` / `PrefixFor` and the chart values put the backup and restore paths in
  the project's bucket; operator-configured backup stores are unchanged.
- The object-store platform run no longer creates a shared bucket: `internal/platformlife/objectstore_run.go`
  checks the internal store's admin frontend with the root credential (`client.CheckRustFS`, recorded as
  `storeBootstrapDone`) and the `object-store-admin` Check row says what it proves.

**Why**
- On the v0.16.0-rc.1 lab drill no managed PostgreSQL database could back up: barman calls `HeadBucket` first,
  RustFS 1.0.7 authorizes it as `s3:ListBucket` with the request's query values, and a `HeadBucket` has no `prefix`,
  so the prefix-conditioned Allow on the shared bucket refused every request with 403. One bucket per project
  needs no prefix condition and isolates projects by bucket. No external system, container, credential store or
  route changes; the same RustFS store, admin port and egress fence serve it.

**Diagrams updated:** docs/architecture/c4/c3-components.md (DBaaS row: backup users scoped to the project's own
bucket). No container or sequence change.
