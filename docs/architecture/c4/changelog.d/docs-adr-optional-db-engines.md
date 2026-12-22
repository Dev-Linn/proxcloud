## 2026-12-22: ADR 0009 A12: database engines as optional platform components

**What changed**
- ADR 0009 gains amendment A12: FerretDB, MariaDB, MySQL (Percona Server) and Valkey (beta) are offered as optional
  platform components — the operators `mariadb-operator`, `ps-operator` and `valkey-operator` on the `dbaas` group as
  feature-gated BOM components (`db-mariadb`, `db-mysql`, `db-valkey`), taken from third-party charts through the
  chart mirror (`valkey-operator` from `valkey-io/valkey-helm`, BSD-3-Clause, once the mirror's licence rule admits
  that licence), FerretDB as a catalog setting over CloudNativePG; platform-managed backups to the internal store with
  per-project buckets under a generic `platform-db-v1` marker that also accepts the old `platform-postgresql-v1`;
  refusal to switch off an engine with live databases at the save and again in the upgrade run, which removes the
  operator's Application once none is left; the installer path unchanged (console-managed installs only for the new
  engines); new operator charts follow the three-step mirror procedure, and the planner gains an allow-listed
  upstream-to-mirror move for the pin PR.

**Why**
- The engines already had chart templates but only CloudNativePG was in the BOM; optional BOM components bring every
  operator under the same selection, upgrade, health and backup rules as the rest of the platform, without running an
  operator a site does not offer.

**Diagrams updated:** none (documentation only; no component, relation or flow changed in this PR)
