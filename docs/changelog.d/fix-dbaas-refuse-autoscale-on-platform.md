### Upgrade notes

- **Autoscale of a managed database can no longer be turned on where a managed-services platform run made the database
  provider.** `SET_AUTOSCALE` with `enabled: true` answers `400` there, also for new ceilings of a database that has
  it on and also where you added a VerticalPodAutoscaler to the platform cluster by hand. A database that has
  autoscale on keeps it, is billed for it and can be stuck: ask its owner to press **Turn off autoscale** on the
  database's page. Changes that waited, such as a new size, then take effect and can restart the database.
  [The guide](docs/managed-dbaas.md#vertical-autoscale-opt-in-surcharge-priced) has a command that lists these
  databases. Providers that you registered yourself are not affected.

### Fixed

- **Autoscale of a managed database is refused where it cannot work, with the reason**
  (`internal/platform/project/cloud_dbaas.go`, `internal/platform/externalservice/dbaas.go`). The platform installs no
  VerticalPodAutoscaler, which autoscale needs. Turning it on answered with success, then the sync of the database
  failed, every later change of it waited, and the autoscale fee was billed. The console no longer offers it there and
  says why (`databaseAutoscaleRefusal` in the project's service list). A database that has it on takes `enabled: false`,
  which frees it ([the guide](docs/managed-dbaas.md#vertical-autoscale-opt-in-surcharge-priced)). Not verified on a lab.
