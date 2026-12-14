### Fixed

- **PostgreSQL and FerretDB restores from path-style S3.** The `database-cluster` chart source `0.5.3`
  passes `--addressing-style=path` to the base restore command, not just WAL restore. This needs a Barman
  plugin and ObjectStore CRD with `data.restoreAdditionalCommandArgs` (for example `v0.15.1`). FerretDB
  recovery now looks up the PostgreSQL backend's Barman server name (`<id>-pg`) in the same source folder.
  The split installer uses the checkout's chart for new providers. Existing providers and the platform BOM
  keep their pins. This change does not publish the chart to GHCR.
