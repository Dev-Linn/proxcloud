### Fixed

- **Managed services: object storage install.** With `spec.objectStore` enabled, the two RustFS store charts now
  read the run's data claim at `mode.standalone.existingClaim.dataClaim` (the path the rustfs 1.0.7 chart reads),
  so the chart renders no `PersistentVolumeClaim` and no longer conflicts with the claim the run created on the
  `std` StorageClass. The root-credential Secrets `objectstore-root` and `objectstore-internal-root` carry the
  `RUSTFS_ACCESS_KEY` / `RUSTFS_SECRET_KEY` keys the chart's `secret.existingSecret` envFrom expects. The services
  gateway chart 0.3.1 points its backends at the Service names the RustFS chart renders (`objectstore-svc` and
  `objectstore-internal-svc`, port 9000), matching the database backup endpoint. A new render test runs both
  charts with the exact values the run gives them.
