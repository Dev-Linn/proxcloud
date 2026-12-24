### Upgrade notes

- **A function deployment that is in progress during the upgrade can take some minutes longer**: when the API process that
  watched it ended, the new release applies it once more after 3 minutes, unchanged. No instance of a function restarts
  because of the upgrade.
- **A function whose deployment was cut off by a restart before this release can show an image that does not run.** Such
  a record is not repaired by itself. When a function answers with an older version than it shows, deploy it again with
  a change, for example another environment variable: an update that changes nothing deploys nothing.

### Fixed

- **A restart of the portal in the middle of a function's deployment is no longer reported as a success while the old
  version serves** (`internal/platform/project/cloud_function_deploy.go`). The portal took the state of any Deployment of
  the function for the new one's. Now each Deployment carries the id of the deployment it was applied for, and only that
  one, with an instance asked for, succeeds or fails. A deployment that never reached the cluster is started again once by the
  deploy sync, also the first one of a new function. If that does not work either, or where functions were switched off or
  the project can no longer be billed, it is `FAILED`, and the function keeps the version, the secrets and the registry
  password that served.
