### Added

- **Managed services: optional stateful components lifecycle** (`internal/platformlife`). The lifecycle rule of
  ADR 0009 A11 is completed for what the release ships. **Feature selection from the settings**: an installation
  renders the components of the features its settings ask for — `spec.sandbox` with placement `shared` selects
  `sandbox`, an enabled `spec.objectStore` block selects both `objectstore` components and the
  `services-gateway` (`Spec.enabledFeatures`, `BOM.For`). **The "delete the data" approval**: a save, an apply or
  a Remove that would drop a recorded store block is refused `409 object_store_preserved` unless the operator
  confirms `deleteData: "delete the data"` (`400 invalid_delete_data` for any other value). On a save it turns an
  enabled store block off to a bare disabled block; on a run it lets a Remove, or an apply whose settings no
  longer enable the pair, delete the store Applications (with ArgoCD's resources finalizer), the recorded store
  volumes and the store records (components, volumes, claim journal); an apply whose settings keep the pair
  enabled is still refused. **Capacity**: the Check row `capacity` counts each selected optional stateful component of the
  `system` group (`512` MiB, `statefulComponentMiB`) on every node of that group. The shipped BOM is unchanged
  (no store components), no store is provisioned and the admin page sends no approval yet.
