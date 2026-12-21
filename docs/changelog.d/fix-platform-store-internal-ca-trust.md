### Fixed

- **Object storage in `internal` certificate mode trusts its own CA on the admin path.** The register stage created
  the internal backup bucket and the `rustfs` provider row with only `spec.objectStore.caCert` as trust, so with the
  default `internal` mode and no `caCert` the portal refused the gateway's certificate (`x509: certificate signed by
  unknown authority`) and the stage failed at its deadline. It now uses `caCert` when set, else the CA the run recorded
  in `status.objectStore.tlsCa`, for the admin-frontend check, the `rustfs` provider row and the database provider's
  backup block (per-project backup users, project teardown). Registration reads the CA again when the end of the
  workload stage recorded none, and an adopted row drops a `caCert` the new body no longer carries. Found on a lab
  install of the v0.16.0-rc.1 candidate.
