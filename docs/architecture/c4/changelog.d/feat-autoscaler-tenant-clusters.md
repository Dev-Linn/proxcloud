## 2026-12-22: the portal's side of node group autoscaling

**What changed**
- `internal/cloud/kamaji`: a node group may autoscale (`NodeGroup.Autoscale`, `Min`, `Max`). The values then hold each
  Proxmox node's share of the minimum and of the maximum (`LowerMax`); the size is read from the MachineDeployments
  (`LiveReplicas`, which also says what is not Ready, from the same list; `ReadLive`: one list over the whole management
  cluster). The later pass of the cluster sync gets a
  second step, `settleAutoscale`: it lowers the shares of the maximum as machines leave, brings the shares of the minimum
  back after a move to other nodes, and starts an autoscaler again that a suspension paused.
- `internal/platform/project`: placement of such a group starts from what runs; the quota counts it at its maximum, and
  `kamajiReserve` holds the room up to the maximum against everything else of the project, read off the clusters' live
  values, on every Kubernetes provider over the same Proxmox. A create and an edit hold what they add as a server create
  does (`pveQuotaReservation`) until the row or the values are written. `CSIDiskQuota` checks under the same database lock
  and counts those holds, and the other checks read the CSI gateway's registry (`csiVolume`).
- `PlaceLock` (was `kamajiPlaceLock` alone): one lock per Proxmox provider for every decision that gives a node's room
  away: a cluster create and edit, a server create, the second node of a protected server and what a platform run holds.
  Whoever takes it reads the provider again. A server's node is on its reservation (`pveQuotaReservation.node`) before the
  lock is released, and `pveQueuedServers` counts it from there on.
- `ReadLive` and `LiveReplicas` read what the autoscaler may still do by the limits on the MachineDeployments, not only
  what runs: room is given back when ArgoCD has applied the values, and a node that a group leaves counts at its share of
  the maximum for the worker addresses.
- The maximum is held on the Proxmox nodes too: `kamajiPendingWorkers` counts it for every cluster placement and, new,
  for a server create (`pvePlanServer`), over the Kubernetes providers of the Proxmox provider (`kamajiClustersOn`). So a
  server create reads a management cluster: a new use of an edge that exists. Only of a provider where a group was ever set
  to autoscale, which a create and an edit record before they write one (new collection `kamajiAutoscale`,
  `kamajiMarkScaled`); `kamajiReserve` goes by it too. A recorded provider that cannot be read refuses the placement,
  whatever the clusters' rows say.
- What is decided and not built is read before the VMs (`pveQueuedServers` and `PendingVMs` answer a function over the list
  that is read after them), and reservations before rows (`pveHeldAndRows`): what is finished in between is in one of the
  two. Under the place lock the quota check and the placement of a request share one read of a management cluster
  (`kamajiReadOnce`), so the server create of a project whose clusters may grow takes its quota there and not before it. The
  rows that stand for unbuilt servers are not marked running, so `pve.CommittedMem` adds them to what the node uses.
- The limits on the MachineDeployments count for the quota as for the placement until ArgoCD has applied less
  (`kamajiClusterDemand`; `kamajiUnapplied` for the cluster's own next edit, in number and in size), also those of a group that left the values (`kamaji.ClusterValues.Groups`). The
  later pass of the sync deletes such a group's objects when an autoscaler still sizes them.
- A move to other nodes is checked against the worker addresses with every group at its maximum (`kamajiAddresses`).
- `pve.Service.PendingVMs`, set by `cmd/api`, gives the same workers, and the servers being made, to two more readers (`HeldMem`): the choice of the node
  a protected server fails over to, and the platform's Check row `capacity`.
- `internal/cloud/pve`: `ReserveMem` adds `config.reservedPlatformMemory`, what the platform's own groups may still grow
  into, to the memory kept for failovers.
- `cmd/api`: a suspension calls `kamaji.Service.PauseAutoscalers` before it pauses the project's VMs; an operator's
  disable (`internal/platform/admin`) walks a second time after the status is written.
- `internal/cloud/sandbox`: `CheckCapacity` lets a create through that one machine more would take, up to
  `config.sandbox.maxMachines` of the Proxmox provider.
- `internal/platform/admin`: an operator's save of a provider takes the keys a platform run writes for its autoscaled groups
  from the locked row (`writeProvider`), not from the request.
- No new right on any cluster, no new environment variable, no migration.

**Why**
- The size of an autoscaled group belongs to the autoscaler. Every decision of the portal that took the stored count for
  the size (placement, the delete of a replaced MachineDeployment, the status, the quota) would have drained nodes,
  reported a settled group as unsettled, or let two requests take the same room.
- Cluster API's Proxmox provider checks a node's memory only against the VMs its token sees, which for a tenant are the
  tenant's own. Without room held by the portal a cluster would grow into the memory of other customers.
- An autoscaler that runs while a project's VMs are paused adds billed machines for their pods.
- The autoscaler acts on pods that wait: a sandbox refused at once would never make it add a machine.

**Diagrams updated:** none (the autoscaler itself and its edge came with the cluster chart's entry).

**Files:** `internal/cloud/kamaji/{config,values,service,syncprovider,progress}.go`,
`internal/platform/project/{cloud_kamaji,cloud_kamaji_create,cloud_kamaji_placement,cloud_quota_pve,cloud_quota_reserve_pve,cloud_writes_pve,cloud_server_job_pve,cloud_protect_pve,cloud_sandbox}.go`,
`internal/cloud/sandbox/{capacity,spec,startup,netguard}.go`, `internal/cloud/syncjob/sandboxgate.go`,
`internal/platform/externalservice/{kamaji,proxmox}.go`, `internal/platform/admin/{externalservicemut,platform_site,platform_sandbox}.go`, `internal/platform/mcp/tools_client.go`, `cmd/api/main.go`,
`docs/managed-k8s.md`, `docs/managed-sandbox.md`, `docs/managed-functions.md`, `docs/data-model.md`.
