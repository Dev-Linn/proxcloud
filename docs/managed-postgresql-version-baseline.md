# Managed PostgreSQL versions and images

Which PostgreSQL images the managed databases run, why an existing database keeps its image, and how to move one.

## In short

- A **new** database of 15, 16, 17 or 18 runs a CloudNativePG `standard` image on Debian 13 (trixie), pinned by digest.
- A new database of **14** is refused: PostgreSQL 14 has been out of support since 2026-11-12.
- An **existing** database keeps its image, on Debian 11 (bullseye). No portal upgrade, chart bump, restore or version
  upgrade moves it to another Debian release. That image gets no more fixes, so plan a [move](#move-an-existing-database).

## Images

`postgresql.osBase` in the values of the `database-cluster` chart selects the map
([`_helpers.tpl`](../deploy/charts/database-cluster/templates/_helpers.tpl)). The portal writes `trixie` on a new
database when the provider pins chart 0.6.0 or later. The installer still offers 17 and 18 (default 18).

| Major | New database (`osBase: trixie`) | Index digest | Existing database (no `osBase`) | Index digest |
|---|---|---|---|---|
| 14 | refused | | `14.23` | `sha256:a946c767823fdf19513b94e8add693bc01baf5978ed30726264872046cd8a3b5` |
| 15 | `15.20-standard-trixie` | `sha256:d49d3aeeefb86de3a8ea68362122ba9f678922a341d310aedd7738a53077c22e` | `15.19` | `sha256:11274300143f02d369ea2ff6082b028b6b662915f06bf59f26b808b53823475a` |
| 16 | `16.16-standard-trixie` | `sha256:d113a4d06ea216c8a52a971f538f73008a94c5ddcc717617c5496b3ea6501264` | `16.15` | `sha256:34cd4159d07b3410a1b29da35072e2e927a0905e717a61afa3814624a2e8859a` |
| 17 | `17.12-standard-trixie` | `sha256:dc2d793bc3dcadc6b956ebe666f0f16e56e8112feda6d3940b9f7d6f37cd7e8b` | `17.11` | `sha256:70664ebcfa1100361b5bdc28bbf06fdbe08db2dc4ad7bd14de33c5e05fe8ea8e` |
| 18 | `18.7-standard-trixie` | `sha256:098d55e73d851849dc7eb0cc4d7f2c93c33c57696bcccccedbde746641e21b54` | `18.6` | `sha256:899d3ed526b659d77935dde0e6bf2d69dbbf17d3d8c6486ca8cfd04bd3c18533` |

All are `ghcr.io/cloudnative-pg/postgresql`, read from the registry on 2026-12-22. The right-hand images stay named by
tag alone: CloudNativePG restarts a database when the image name changes, even to the same image.

What the two sets have in common, and what differs (package lists published with the images):

| | Existing (`system`, Debian 11) | New (`standard`, Debian 13) |
|---|---|---|
| Architectures, user | amd64 and arm64, user 26 | the same |
| PGAudit, Failover Slots, all locales, contrib | yes | yes |
| pgvector | 0.8.6 | 1.0.0 |
| glibc / ICU | 2.31 / 67 | 2.41 / 76 |
| Barman Cloud binaries | yes | no; the chart backs up with the barman-cloud plugin, which brings its own |

**The old tags will go away.** Upstream no longer builds the plain tags (`18.6`, `17.11`) and
[announces](https://github.com/cloudnative-pg/postgres-containers#deprecated-rolling-tags) that it will remove them. A
database whose pod then starts on a node without the image cannot pull it. Until the databases are moved, a site can
keep a copy of these images in a registry mirror for `ghcr.io`.

## Why an existing database does not move by itself

PostgreSQL takes the sort order of text from the operating system (glibc) or from ICU. Another Debian release has other
versions of both. An index on text built with the old order can then miss rows or accept a duplicate in a unique column,
with no error. Upstream says the same: a change of base is a
[manual operation](https://github.com/cloudnative-pg/postgres-containers#automated-updates-with-renovate), and a major
upgrade is supported only
[between images of the same distribution](https://cloudnative-pg.io/documentation/current/postgres_upgrades/).

Tried on 2026-12-22 with the two PostgreSQL 17 images and one data directory, made on Debian 11 and opened on Debian 13,
with an index over 192,920 characters per collation, checked by `amcheck`:

| Collation of the index | On Debian 13 |
|---|---|
| `C`, the default of every database this platform makes | valid |
| `en-x-icu` | **broken** (`item order invariant violated`), valid again after `REINDEX` |
| `en_US.utf8` | valid in this test; PostgreSQL warns `collation version mismatch` |

So the risk is in what a customer made with another collation: a database with its own locale, a column or an index with
`COLLATE`. The platform cannot see that from outside, so it moves no database.

What follows from the rule:

- `bump-chart` from chart 0.5.1 or later to 0.6.0 changes neither the image nor the pod of a PostgreSQL database. From
  0.5.0 it takes the last patch release on Debian 11, as 0.5.1 did.
- A **restore** is a physical copy: the new database takes the base of its source. When the source is gone, or the
  provider pins a chart older than the source needs, the restore is refused with `409`.
- `UPGRADE` to a newer major stays on the Debian release the database has.
- A database on Debian 13 cannot be pinned back to a chart before 0.6.0 (`409`).

## PostgreSQL 14

A create answers `400` with `errors.details.reason` = `version_retired`, also when the provider's catalog still lists
14. The services list names such versions in `databaseEngines.postgresql.retiredVersions` and leaves them out of
`versions`. An existing 14 keeps running, takes scheduled and manual backups, and restores into a new 14, with or
without 14 in the catalog.

## Move an existing database

The database's page in the console and `GET /api/v1/admin/service/{id}/db-clusters` carry a `notice` for every database
that gets no more fixes where it is.

### Copy into a new database (recommended)

Works across Debian releases and major versions, needs no operator, and builds every index anew. Create the new
database, stop the writers, then for each logical database:

```sh
pg_dump --format=custom --no-owner "$OLD_URI" | pg_restore --no-owner --exit-on-error --dbname "$NEW_URI"
```

Use the `pg_dump` of the newer major. Create users and logical databases on the new one first (**Databases & users** tab). Check the
data, switch the application to the new endpoint, and delete the old database when you no longer need its backups.

### In place (operator, same major)

For a database too large to copy. It restarts the database, and its text indexes cannot be trusted until step 4 is done.

1. Take a backup and wait until it is complete. Stop the writers and readers of the database.
2. Pin the provider to chart 0.6.0 or later and `bump-chart` the database.
3. On the database cluster, set the base and wait until the Cluster is healthy on the new image:

   ```sh
   kubectl -n argocd patch application <database id> --type merge \
     -p '{"spec":{"source":{"helm":{"valuesObject":{"postgresql":{"osBase":"trixie"}}}}}}'
   ```

4. In **every** logical database, as `postgres`:

   ```sql
   REINDEX DATABASE;
   ALTER DATABASE <name> REFRESH COLLATION VERSION;  -- 15 and later; not needed for a database with collation C
   SELECT format('ALTER COLLATION %I.%I REFRESH VERSION;', collnamespace::regnamespace, collname)
     FROM pg_collation WHERE collversion <> pg_collation_actual_version(oid);  -- run what it prints
   ALTER EXTENSION vector UPDATE;                    -- if installed
   ```

   `REINDEX` does not repair a table partitioned by a range of text, whose rows can now belong to another partition:
   copy such a database instead. `REINDEX DATABASE` without a name needs PostgreSQL 16; before that, name the database.
5. Start the application again and take a new backup. A backup from **before** the move, restored later, opens on
   Debian 13 like its source, so it needs step 4 again.

## The portal's own database

The `proxcloud` chart runs the portal's database on `18.7-standard-trixie` (before: `18.6`). Unlike a customer's
database it moves with the chart upgrade, with one restart. The chart sets no locale, so CloudNativePG makes the portal
and Keycloak databases with collation `C`, whose order no Debian release changes; a test keeps it that way. Two cases
need a hand, with `cnpg.imageName: ghcr.io/cloudnative-pg/postgresql:18.6` to keep the old image until then:

- you made a database, column or index in that Cluster with another collation: do step 4 above after the move;
- you added CloudNativePG's in-core `barmanObjectStore` backup to that Cluster: the new image has no Barman Cloud
  binaries, so change to the barman-cloud plugin first.

## Update the images

1. Take the new `<minor>-standard-trixie` tag of each major and its index digest from the registry, and change the
   `trixie` map in `_helpers.tpl` and `cnpg.imageName` in the `proxcloud` chart. Compare the package lists.
2. Never change the map without `osBase`, and never point a base at another Debian release: a new release gets its own
   key, and `PostgresOSBase` in [`engines.go`](../internal/cloud/dbaas/engines.go) selects it for new databases.
3. Bump the chart version, and move the tests
   ([`postgresql_patch_test.go`](../internal/cloud/dbaas/postgresql_patch_test.go),
   [`test_postgresql_catalog.py`](../installer/tests/test_postgresql_catalog.py)). The BOM and the providers take the new
   chart after it is published.

## Not proven yet

The operator side of a move (the rolling update of a live Cluster, one and three instances), a restore of an old backup
on the published chart, and WAL archiving from the `standard` image have not run on a lab. The tests render the chart
and drive the portal's code; the collation result above is from containers without the operator.
