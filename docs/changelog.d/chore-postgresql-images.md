### Upgrade notes

- **The portal's own database restarts once.** The app chart moves it from `ghcr.io/cloudnative-pg/postgresql:18.6`
  (Debian 11) to `18.7-standard-trixie` (Debian 13), pinned by digest. Its databases use the `C` collation, which the
  new Debian release does not change. Keep the old image with `cnpg.imageName` if you made a database, column or index
  in that Cluster with another collation, or if you back it up with CloudNativePG's in-core `barmanObjectStore`: the new
  image has no Barman Cloud binaries. See `docs/managed-postgresql-version-baseline.md`.
- **Existing PostgreSQL databases of customers do not move.** They keep their image on Debian 11, which gets no more
  fixes and whose tags upstream will remove. The console and `GET /api/v1/admin/service/{id}/db-clusters` mark each one
  with a `notice` once the provider pins `database-cluster` 0.6.0. Copy the data into a new database to move; the same
  document has the steps, and those of a move in place.

### Changed

- **New managed PostgreSQL databases run 15.20, 16.16, 17.12 or 18.7 on Debian 13**, on the `standard` images of
  CloudNativePG pinned by digest, once the provider pins `database-cluster` 0.6.0 (new value `postgresql.osBase`; this
  change does not publish the chart, and the platform BOM keeps 0.5.3 until then). An existing database, and
  a restore from one, stays on the Debian release it has: another release sorts text differently and can break its
  indexes without an error
  (`deploy/charts/database-cluster/templates/_helpers.tpl`, `internal/cloud/dbaas/{engines,values,service}.go`).
- **A new PostgreSQL 14 database is refused**: `400` with `errors.details.reason` = `version_retired`. PostgreSQL 14 has
  been out of support since 2026-11-12. An existing one keeps running, keeps its scheduled and manual backups, and can
  be restored, also when the provider's catalog no longer lists 14. The services list names it in `retiredVersions`.
