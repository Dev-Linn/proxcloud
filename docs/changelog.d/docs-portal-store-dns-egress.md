### Fixed

- **Operator docs: the network and DNS an enabled object store needs** (`docs/managed-object-storage.md`,
  `docs/managed-services.md`, `docs/api.md`, `docs/install.md`, `deploy/compose/README.md`,
  `deploy/charts/proxcloud/README.md`, `web/admin/src/docs/content/platform-admin/managed-services.md`; text
  only). A "Network and DNS" section in
  managed object storage says what to configure: the `A` record `s3.<site>` to the gateway address, which the
  ProxCloud API host and customers' clients must resolve, and the egress the API host needs to the gateway on
  TCP 443 (tenant S3, used by the provider row's connection check and the console's object calls), 9443 (tenant
  store admin) and 9444 (internal store admin), from a source in `spec.objectStore.adminSources` (default
  `spec.seed.apiSources`); customers' clients need the DNS record and TCP 443 only. It explains what the Check
  rows `object-store-admin` and `object-store-tls` show when a path is missing (warnings that open no connection
  to the gateway), and the error an install shows when the admin ports are blocked: stage 10 stays waiting with
  `component_unhealthy`, "The internal store's admin frontend is not reachable with the root credential: …" or
  "The object store provider could not be checked yet: …", and fails as `component_unhealthy` at the stage's
  time limit. The Managed services guide's `provider_conflict` row no longer says that wait ends as
  `register_timeout`; the Compose and Helm install docs, the API reference and the operator console's Managed
  services help point to the section.
