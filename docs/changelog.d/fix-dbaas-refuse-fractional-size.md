### Upgrade notes

- **Managed databases: a size or an instance count that is not a whole number answers `400`** (#1262,
  `internal/platform/project/cloud_dbaas.go`). `1.5` was cut to `1` and answered `200`, and a `maxStorageGiB` that is
  a string (`"40"`, `""`), `false` or a fraction between `-1` and `1` (`0.5`, `-0.5`) turned the disk leg of the
  autoscale off. A script that sends such a value must send a whole number; `0` still turns the disk leg off. `2.0` is
  still taken as `2`.

### Fixed

- **Managed databases: a fraction in a size is refused, as documented** (#1262,
  `internal/platform/project/cloud_dbaas.go`). `cpu`, `memoryGiB`, `storageGiB` and `replicas` of a create, `RESIZE`,
  `RESIZE_STORAGE`, `SCALE_REPLICAS` and the ceilings of `SET_AUTOSCALE` dropped the fraction, so a request for 1.5
  CPUs made a database with 1 and a success answer. The answer of such a create is now a `400`,
  `database: cpu must be a whole number from 1 to 32` (an action answers without `database: `), and nothing is
  changed. *Test.* `TestDbaasSizesAreWholeNumbers` (`internal/platform/project/cloud_dbaas_test.go`) fails without the
  change. Not verified on a lab.
