## 2026-12-23: the platform's own server builds have no user, and their faults stay in their goroutine (no new element)

**What changed**
- `pvePlanServer` (`internal/platform/project/cloud_writes_pve.go`) takes no user for a server the platform builds by
  itself, and names the system as the audit log does.
- The goroutines that work on a load balancer recover a panic into one error line (`lbRecover`).
- A quota reservation (`pveQuotaReservation`) names what the platform builds the server for (`holder`, the load
  balancer's id). A holder has one reservation: the next attempt replaces it.
- Whoever builds an appliance holds the lock `lb-build-<external id>` until the balancer's row names the VM
  (`lbBuildLock`). `lock.ShedLock.HoldWork` gives the build a context that ends when the lock is lost. A held lock is
  extended every quarter of its lease, so one failed write does not end the work, and a grant that took the lease's
  length is refused. A balancer is destroyed under the same lock (`lbDestroyIdle`): a cluster's release that finds a
  build at work is run again.
- A builder first removes the VMs that carry the balancer's tag and that its row does not name (`lbRemoveLeft`),
  before it looks for a place for the next one, and gives back the quota their builds held (`lbDropHold`); an apply
  does it for a complete pair (`lbSweepLeft`). A pass takes up the addresses the balancer holds and its row does not
  name (`lbClusterDesired`).
- On a `simple` zone the first appliance of a cluster's pair goes to the node with most of the workers that run
  (`lbWorkersNode`).
- The quota counts a server's disk from the `SERVER` row until its `VOLUME` rows exist (`pveUsageOf`), and a restore's
  demand counts it the same way. An appliance whose `SERVER` row cannot be written is removed (`pveBuildServer`).
- A public address is checked against `floatingIps` and allocated under one lock per project (`pveTakePublicIP`).
- The load balancer gateway's answer carries the Event `LoadBalancerNotReady` for a Service that is building while the
  balancer reads `ERROR`. The protocol does not change: a controller says the Events it is given.

**Why**
- Building a cluster's first load balancer ended the API process in a loop, and the reservations of the attempts filled
  the project's server quota (#1195).
- A process that stopped between a step in Proxmox or the address table and the balancer's row left a server or an
  address that was billed and served nothing.
- An appliance on another node of a `simple` zone reached no worker, and the balancer read `ACTIVE`.

**Diagrams updated:** none; no container, call or credential changed.
