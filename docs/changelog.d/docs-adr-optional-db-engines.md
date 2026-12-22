### Added

- **Managed services: ADR 0009 A12 records database engines as optional platform components**
  (`docs/adr/0009-managed-services-platform-lifecycle.md`; documentation only). FerretDB, MariaDB, MySQL (Percona
  Server) and Valkey (beta) become optional components of the platform BOM: `db-mariadb`, `db-mysql` and
  `db-valkey` extend the closed feature list (each the operator installed by Argo CD on the `dbaas` group from a
  third-party chart taken through the chart mirror — `valkey-operator` from `valkey-io/valkey-helm` (BSD-3-Clause),
  which the mirror takes once its licence rule admits BSD-3-Clause; Valkey behind the beta gate; FerretDB has no
  operator),
  selected by the installation's database engine setting and added to an installed platform only as feature-gated
  additions on a release that pins them. Every offered engine that supports it backs up to the platform's internal
  object store with one versioned bucket per project and a project-scoped backup user; the platform-managed backup
  marker becomes the generic `platform-db-v1` and the old `platform-postgresql-v1` stays accepted on stamped
  databases. Switching off an engine with live databases is refused at the save and re-checked by the upgrade run;
  once no database of the engine is left, the run removes the operator's Application. The installer path
  (CloudNativePG and the PostgreSQL-only catalog) is unchanged and documented as such; a database operator chart
  enters through the documented three-step mirror procedure (manifest row with the BOM pin to upstream, owner tag,
  follow-up mirror pin PR, which the release also makes an allow-listed upstream-to-mirror upgrade move in the
  planner). The components, catalog, backup changes and admin settings ship in the release that offers the engines.
