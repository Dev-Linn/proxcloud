### Fixed

- **Each project's database backups get their own bucket on the platform-managed store.** Every managed
  PostgreSQL database's WAL archiving failed forever on a platform with object storage on (the v0.16.0-rc.1 lab
  drill: the barman-cloud sidecar logged "Permission denied when accessing bucket `cnpg-backups`" and every Backup
  stayed pending). The per-project limited user's policy allowed `s3:ListBucket` on the shared `cnpg-backups`
  bucket only under a `s3:prefix` condition (`projects/<projectId>/`), but barman calls `HeadBucket` first and
  RustFS 1.0.7 authorizes `HeadBucket` as `s3:ListBucket` with the request's query values — a `HeadBucket` carries
  no `prefix`, so it was refused. Now the portal creates one versioned bucket per project,
  `<bucket>-<projectId>` (default `cnpg-backups-<projectId>`), when it creates or re-asserts the project's limited
  user (`client.EnsureProjectBackupUser`), and the user's policy allows only what barman-cloud needs on its own
  bucket (`ListBucket`, `GetBucketLocation`, `ListBucketMultipartUploads`, `ListBucketVersions`, and the object
  actions, with no prefix condition) and explicitly denies bucket create/delete and bucket-configuration writes
  everywhere. Backups land under `<databaseId>/` in the project's bucket; restore reads the source database in
  the same bucket. `config.database.backup.bucket` stays the base name and `config.database.backup.prefix` is no
  longer needed for a platform-managed store. Operator-configured backup stores keep their bucket and prefix as
  before. The platform run no longer creates a shared `cnpg-backups` bucket; it checks that the portal reaches the
  internal store's admin port with the root credential instead (`object-store-admin` Check row). Project teardown
  removes the user and its policy and leaves the project's bucket and data, as before. A shared `cnpg-backups`
  bucket created by an earlier platform candidate is unused by platform-managed backups; an installer-registered
  provider is an operator store and keeps its own `cnpg-backups` bucket and `backups` prefix. This entry supersedes
  the shared-bucket description in the database-backup and object-storage entries above. A real-RustFS integration test
  (`test/integration/rustfs_project_backup_bucket_test.go`) proves HeadBucket/List/Put/Get/Delete/multipart on the
  project's bucket, 403 on another project's, refused CreateBucket and PutBucketPolicy, and that the old policy
  shape refuses HeadBucket.
