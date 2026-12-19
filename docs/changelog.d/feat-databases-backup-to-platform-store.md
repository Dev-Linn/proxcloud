### Added

- **Databases: PostgreSQL backups to the platform's internal object store, one limited user per project**
  (`feat(databases): back up databases to the platform's object store`). The platform BOM pins `database-cluster`
  0.5.3 (path-style base restore) and adds the CloudNativePG `plugin-barman-cloud` 0.8.1 component
  (`barman-cloud`, in `cnpg-system`, the same wave as `cnpg`; an upgrade adds it to an installed platform as class
  added). Its entry is in `deploy/platform/charts-mirror.yaml`; the BOM pin currently still names the upstream
  `https://cloudnative-pg.github.io/charts` repository with the upstream index digest, because the mirror does not
  serve `plugin-barman-cloud` 0.8.1 yet: per docs/ci-release.md, "A new version of a mirrored chart" (here a new
  chart in the mirror), an owner tags the merge commit on `main` `charts-mirror-v3` to publish it, and a follow-up
  pin change moves the component to `ghcr.io/mutex-solutions/charts-mirror` with the manifest digest of that run.
  With `spec.objectStore` enabled the register stage writes the Databases provider's `config.database.backup` block
  (`platformManaged: true`, endpoint the internal store's in-cluster Service in the BOM's internal store namespace,
  bucket `cnpg-backups`, prefix `projects`, `storeNamespace`, `adminApiUrl` `https://<s3 host>:9444`, path-style)
  and seals the internal store's admin credential in the row secret (`secret.backupAdminAccessKey` /
  `secret.backupAdminSecretKey`), never in config or any project namespace. Each project gets its own limited IAM
  user on the internal store (`cnpg-backup-<projectId>`, created once per (project, provider) and re-asserted on
  every use so a store that lost the user matches the record; policy scoped to
  `arn:aws:s3:::cnpg-backups/projects/<projectId>/*` plus `s3:ListBucket` with that prefix), its secret sealed per
  project in `dbaasBackupCredential`; backups land under
  `projects/<projectId>/<databaseId>`, and a project's backup Secret only ever holds that project's keys. The
  shared `cnpg-backup` user and `objectstore-backup` Secret of the object storage install are gone: no project namespace holds a
  credential that can reach another project's backups. The egress fence (`config.database.egressFence`) admits
  the internal store's namespace (`config.database.backup.storeNamespace`, derived from the BOM) on 9000/TCP and
  the CNPG barman-cloud plugin server (`cnpg-system`, 9090/TCP); the plugin server is the CNPG-I lifecycle endpoint
  the operator calls (the instance-side barman-cloud sidecar in the database pod uploads directly), so the
  database-pod rule is **kept until the lab drill traces the path end to end** — then drop it if the pods do not
  call it. An operator-configured store behind the fence
  stays refused by `dbaas.Config.Validate`, and `platformManaged` counts only beside `config.platformInstallationId`.
  That refusal is surfaced as a `configNotes` row on the provider read. Adopting a row without a backup block
  (object storage off) clears the stored `config.database.backup` and its secret keys. Without object storage, or
  before the store's credential exists, the database provider carries no backup block as before. Project teardown removes the user, its policy and the record.

### Fixed

- **Databases: backup credentials survive a store reset and a concurrent first create.** `dbaascred.Repo.Ensure`
  re-asserts the stored per-project user and policy on the internal store on every use, so turning object storage
  off then on (or Remove then apply) does not leave backups failing on a dead key; the read-mint-store sequence
  is serialised per (project, provider) with an advisory lock, so concurrent first creates mint one secret.
