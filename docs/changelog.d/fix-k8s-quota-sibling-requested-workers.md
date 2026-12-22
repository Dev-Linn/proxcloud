### Fixed

- **The Kubernetes worker quota counts the workers sibling clusters asked for before their rows exist** (#1043,
  `internal/platform/project/cloud_kamaji_create.go`, `cloud_kamaji.go`). `kamajiEnforceQuota` adds, per key, the
  gap between what another cluster of the same project on the same Proxmox provider asks for in its live Application
  values and the worker rows that cluster has, so two creates or node group edits sent together cannot both pass the
  quota. A cluster create now takes the provider's place lock for its quota check too, and `SET_NODE_GROUPS` checks
  under that lock and keeps it until the values are written; a request that waits 30 s for the lock answers `409
  Another cluster change is being placed on this provider. Try again in a moment.` as with placement.
