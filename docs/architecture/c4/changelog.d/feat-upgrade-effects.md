## 2026-12-23: the plan of an upgrade says what customers notice

**What changed**
- In component "Platform runs" `effects.go` fills `Upgrade.Effects` from the rows of the plan, the members of etcd and what the
  installation runs of object storage and sandboxes. A move that replaces machines has none: its rows `roll/...` say it.
- The operator console reads the services with one replica from `GET /admin/cloud-resource` (`cp_replicas`, `replicas`), of the two
  providers the installation registered. No new route, right or read of a cluster.

**Why**
- The page said that tenant clusters and databases keep running. On a site with one member of etcd that is not true, and an
  operator could not see whom to tell.

**Diagrams updated:** none.
