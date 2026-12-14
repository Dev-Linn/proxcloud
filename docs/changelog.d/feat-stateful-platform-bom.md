### Changed

- **Managed services: optional object storage in the bill of materials** (`internal/platformlife/bom.go`,
  `render.go`). The platform now checks that the tenant and internal stores are declared together as separate
  stateful applications, each with a dedicated namespace not used by other workload components.
  Neither is included in the shipped bill of materials or selectable in settings.
  Existing installations and new installs render the same components as before.
