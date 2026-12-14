### Changed

- **Managed services: object storage capacity calculation.** The internal capacity check for a new pair counts
  both stores and the requested free space on each eligible system node. It does not add free space across nodes
  or treat an existing volume as a new claim. No storage is reserved or provisioned by this change.
