## 2026-12-22: PostgreSQL images on Debian 13 for new databases

**What changed**
- `deploy/charts/database-cluster` 0.6.0: `postgresql.osBase` selects the image map. `trixie` holds 15.20, 16.16, 17.12
  and 18.7 (`standard`, by digest). Without the key the map is frozen at the Debian 11 images of 0.5.1 to 0.5.3.
- `internal/cloud/dbaas`: a new database gets `osBase`, only for a chart that reads it; a restore takes the base of its
  source, read before the first write; a chart pin that would take a database back to Debian 11 is refused. A retired
  version (PostgreSQL 14) is refused for a new database only. Rows and chart pins carry a `notice`.
- `deploy/charts/proxcloud`: the portal's database runs `18.7-standard-trixie`.

**Why**
- Upstream no longer builds the plain tags, and the November fixes exist only on Debian 12 and 13. Another Debian
  release has another glibc and ICU: an ICU index made on Debian 11 failed `amcheck` on Debian 13. So no existing database may
  change its base without its owner.

**Diagrams updated:** docs/architecture/c4/c3-components.md (DBaaS row). No container or sequence change.
