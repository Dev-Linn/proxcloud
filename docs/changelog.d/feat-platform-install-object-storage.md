### Added

- **Managed services: object storage run path** (`internal/platformlife/objectstore_run.go`). With
  `spec.objectStore` enabled and a BOM that declares the store components, an apply renders the two RustFS
  stores and the services gateway as BOM components; creates the pair's data claims through the claim
  journal after checking the `std` StorageClass against the boot storage; generates the root credentials
  (sealed in `platformSecret`, written only as Kubernetes Secrets) — per-project limited backup users are
  created later, when a project's first database needs a backup (the shared `cnpg-backup` user and its
  `objectstore-backup` Secret were removed); applies the ingress-fence Cilium policies; checks that the portal reaches the internal
  store's admin frontend over the gateway's TLS admin port 9444 with the root credential (`client.CheckRustFS`, Go
  SigV4, optional `adminSources` and `caCert`) — no shared backup bucket is created; each project's backup bucket
  and limited user are created per project when its first database needs a backup; registers a `rustfs` provider with
  `https://s3.<site>` and `https://s3.<site>:9443` and applies `spec.tenants.attach` to it; and adds Check rows
  for both stores Ready, the admin sources and admin API reachability, system-node free space (omitted once
  inventory is recorded), and a no-copy-outside-the-host warning. The gateway chart 0.2.0 adds the two TLS admin
  frontends and a source-restricted admin Service (`metallb.io/allow-shared-ip`) sharing the gateway address.
  The shipped BOM declares no store components, so the store block stays refused until the BOM pins them; no
  store is provisioned by this change alone.
