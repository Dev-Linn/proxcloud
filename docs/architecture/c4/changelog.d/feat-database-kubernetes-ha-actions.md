## 2026-12-23: placement and holds of database actions, high availability for existing clusters

**What changed**
- Component "DBaaS": `placement.go` decides where the instances of a database go (`config.database.scheduling`:
  `zoneKey`, `antiAffinity`, `machines`), at create and in `SCALE_REPLICAS` (`Service.SetInstances`). `holds.go` decides
  which actions a database does not take now (`PatchDatabaseAction`), from the Application the change is written over and
  from what ArgoCD last applied (`status.history`), not from the pinned chart or the health of the database. The autoscale tick follows the MariaDB rule
  in its own write. In component "Platform runs" stage 10 writes that block from the `dbaas` group (`ProviderBodies`), and
  the offer of one instance and three on every site. `SetInstances` pins a PostgreSQL or FerretDB database on a chart before 0.6.2 to
  the provider's chart when it adds instances, except on a store the operator configured. The sync writes `replicas_ready` in the row.
- Component "Managed Kubernetes": the cluster action `SET_HA` (`cloud_kamaji_ha.go`, `kamaji.SetHA`). It reads
  `status.etcd` of the managed-services installation that registered the provider
  (`externalservice.Service.SharedEtcd`), a new read of the collection `platformInstallation` outside component
  "Platform runs". Only a run writes it.
- The cluster's row carries `cp_replicas_live`, the replicas that exist, at most those on the TenantControlPlane's spec, beside `cp_replicas`, the ones asked for. Billing
  reads the first.
- The price preview (`clientpricing.go`) answers an error when a read of the store or the rating fails (in a list, on the entry of the resource a rule cannot rate), instead of an empty
  or partial price.
- The project's service list carries `kubernetesHA`, `databasePlacementNote` and `databaseMaxNewReplicas`. New MCP tool `enable_kubernetes_ha`.
- No new right on any cluster, no new environment variable, no migration.

**Why**
- A database that gets several instances after a platform upgrade was not touched by that run, and its old chart names no
  switchover. The portal may only read `Cluster` objects, so the chart brings it.
- The placement of a site can change after a database was made, and an older chart ignores the soft rule: the portal must
  look at the chart the database has after the change.
- CloudNativePG refuses an image and parameters in one change when it switches over, and ArgoCD would try that change for
  ever.
- A pinned chart can wait for minutes, or for ever if its sync fails: neither a MariaDB restart nor a bill may trust it.
- Three API servers on an etcd of one member are paid for and protect from little. An unknown number is not refused:
  sites made by the installer record none.

**Diagrams updated:** none.

**Files:** `internal/cloud/dbaas/{placement,holds,config,values,engines,service,autoscale}.go`, `internal/cloud/kamaji/{values,syncprovider}.go`,
`internal/cloud/billingresource/kubernetescluster.go`,
`internal/platform/externalservice/{dbaas,repo,service}.go`,
`internal/platform/project/{cloud_dbaas,cloud_kamaji,cloud_kamaji_ha,cloud_sandbox,clientcloud,clientpricing}.go`, `internal/platform/pricing/repo.go`, `internal/platform/mcp/tools_client.go`,
`web/client`, `docs/api.md`, `docs/managed-dbaas.md`, `docs/managed-k8s.md`.
