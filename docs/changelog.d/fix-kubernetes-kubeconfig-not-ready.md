### Fixed

- **Downloading a kubeconfig during control plane creation now tells the caller to try again** (#1119, refs #1105,
  `internal/cloud/kamaji/service.go`, `internal/cloud/kamaji/progress.go`, `internal/platform/project/cloud_kamaji.go`,
  `test/integration/kamaji_kubeconfig_test.go`, `docs/api.md`, `docs/managed-k8s.md`). The API and the `get_kubeconfig`
  MCP tool now report `409` instead of an internal error. If the control plane is ready or stalled, or the creation
  window has elapsed, a missing control plane or Secret prompts the caller to contact the operator.
