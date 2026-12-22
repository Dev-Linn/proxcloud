### Fixed

- **Kubeconfig rotation during cluster creation now gives the same retry advice as a download** (#1146, refs #1128,
  `internal/cloud/kamaji/service.go`, `internal/platform/project/cloud_kamaji.go`). If the control plane or its
  generated Secret is missing, rotation now answers `409` instead of `500`. Once the control plane is ready or the
  creation window has elapsed, the message asks the caller to contact the operator.
