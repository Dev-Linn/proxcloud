## 2026-12-22: the portal sets up the CSI gateway's Proxmox token, and existing clusters get block volumes (#1163)

**What changed**
- `csigw.Tokens` (`internal/cloud/csigw/token.go`) makes the gateway's Proxmox token `csi@pve!gateway-<8 hex>` with the
  portal token, writes its ACL rows (`pve.Client.GrantCSIGateway`) and saves the pair on the provider row. Every mint of
  a cluster's credential (create, enable, migrate) goes through it and grants the project's pool first; all of it runs
  under one advisory lock per provider, a session lock outside the portal's main connection pool. A save whose outcome
  is not known deletes neither token.
- `csigw.Handler` reads a task's status with the portal token when Proxmox refuses it to the gateway's: a task started
  before the token was replaced is the old token's.
- `project.MigrateClusterCSI` revokes the old controller's token only after the new controller's first call.
- `csigw.State` (`state.go`) is the one answer to "do clusters get block volumes, and why not": the Check's row
  `block-volumes`, `GET /admin/service/{id}/block-volumes`, the run's item of stage 10 and the enable action use it.
- `platformlife.Runner.BlockVolumes`: stage 10 of a first install makes the token, a later run reports.
- `project.EnableClusterBlockVolumes`: StorageClasses for an existing cluster, as an operator's route and as the
  customer's cluster action `ENABLE_BLOCK_VOLUMES`. It reads the tenant cluster's API as the CSI migration does.
- `kamaji.Service.PatchClusterApp`, the one way every change of a cluster goes, refuses an Application that is being
  deleted and sends the uid it read, so an apply never makes one. It reads the Application again after the apply: one
  whose delete started meanwhile is `ErrNoCluster` too, and one that cannot be read is an error, not a success. The enable
  reads it once more after the tenant cluster's API, and the move at its end, whatever those said. After a cluster deleted
  meanwhile the enable and the move finish it with the sweep's own checks (`FinalizeCluster`) before they release the
  credential they made.
- `kamaji.validateAddonChartTransition` answers a typed `409`, so a chart that cannot serve a cluster's controllers is no
  longer reported as a failed backend.
- The gateway records `csiGatewayCredential.lastSeenAt`. `EnsureSelfSigned` signs a new certificate with the same key when
  the URL's host changes.
- A save of a provider row keeps the token pair the row holds at that moment (`admin.Handler.saveService`).

**Why**
- Only the installer made the token, so a platform set up from the console had no block volumes, silently, also with the
  listener on; and a cluster made without them could not get them.

**Diagrams updated:** `c2-containers.md` (the token's relation). No new container or component.

**Files:** `internal/cloud/csigw/`, `internal/cloud/pve/access.go`, `internal/cloud/kamaji/csimigrate.go`,
`internal/cloud/kamaji/addons.go`,
`internal/cloud/kamaji/service.go`,
`internal/platform/admin/blockvolumes.go`, `internal/platform/admin/externalservicemut.go`,
`internal/platform/project/cloud_kamaji_blockvolumes.go`, `internal/platform/project/cloud_kamaji_create.go`,
`internal/platformlife/cluster.go`, `cmd/api/main.go`, `deploy/compose/proxcloud-up.sh`.

**Not verified:** on a lab. The token, its rows, a rotation during a create and during a provider save, and the enable
action run against a fake Proxmox, a fake management cluster and a real PostgreSQL (`TestBlockVolumes*`).
