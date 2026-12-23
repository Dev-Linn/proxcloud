### Added

- **Platform: a database engine's operator as an optional component, first the MariaDB operator.**
  `spec.databases.engines` of a platform installation names the engines beyond PostgreSQL the platform runs an operator
  for (`mariadb`; API only, the settings page keeps the stored value). The BOM pins `mariadb-operator` 26.10.2 from
  `https://helm.mariadb.com/mariadb-operator` by its index digest (`sha256:db364a22…`, licence MIT) with its row in
  `deploy/platform/charts-mirror.yaml`. It runs on the `dbaas` node group in the namespace the database chart's
  NetworkPolicy lets in, in the last wave, with its webhook certificate from cert-manager. **Databases of the engine are
  not offered yet:** the databases provider keeps PostgreSQL only. An installation that names no engine renders what it
  rendered before.
- An upgrade adds the operator to an installed platform as class `added`, installed only where the settings ask. A
  platform whose BOM has no operator is refused the engine until its upgrade; a run stops before it takes over an
  operator installed by hand (its namespace or its CRD is there); an engine a run took on (`status.databaseEngines`) cannot be dropped from
  the settings (`409 fixed_fields`), because this release has no step that removes an operator.
- The Check row `capacity` counts 256 MiB for each operator on every `dbaas` node, and an upgrade run waits for an
  operator that is already installed as it does for CloudNativePG.

### Changed

- **The Homelab preset gives the `dbaas` machine 4 cores and 8 GiB** (it was 2 cores and 4 GiB). With the control plane's 6 GiB Homelab now needs
  32 GiB that can be reserved on its node, 24 before, and warns below 48 GiB. A saved installation keeps its sizes; on
  a smaller node set the machine back by hand.
