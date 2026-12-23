### Upgrade notes

- **Node group autoscaling is off until somebody turns it on.** Upgrading the portal changes no cluster. A customer turns
  it on per node group; the cluster must be on cluster chart 0.2.0 or later (the platform update on its page), and the
  Kubernetes provider's `config.argocd.chartVersion` must be 0.2.0 or later for new clusters. Before that the switch
  answers 409 and says which of the two is missing.
- **On a site of the installer, run `make install` of this release before a customer turns autoscaling on.** `make upgrade`
  does not run stage 50, which moves the Cluster API provider for Proxmox to build `v0.9.2-pc.2`: the first one that does
  not delete a VM which took the number of a deleted machine. A managed platform gets it with its own upgrade.
- **A project whose clusters autoscale holds quota for their maximum.** New servers, volumes, images, restores and block
  volumes of the project count the room between the workers that exist and the maximum as in use. The quota overview
  shows that room as reserved. A maximum lowered below what runs gives the room back as the nodes leave.
- **The room for a maximum is held on the Proxmox nodes, against every project.** A maximum the nodes cannot hold is
  refused with 409, and new servers and clusters of any project do not get the held memory and vCPUs. Before you offer
  autoscaling, compare the free memory of your nodes with the maxima your customers may set. A VM you make in Proxmox by
  hand is not counted before it exists, as for every other placement.
- **A server create reads the clusters of a Kubernetes provider once a node group there was set to autoscale.** It then
  also counts workers that are still being cloned, and answers 503 while the clusters of that provider cannot be read, also
  after every group is back at a fixed size.
  Turning on protection of a server counts the same: a node whose memory is held for clusters is not chosen for the
  failover. A quota check of a project with a cluster on such a provider reads the clusters too, and waits up to 10 s for a
  management cluster that does not answer. A server create reads them once for both. On a site that never used
  autoscaling none of this is read.
- **One placement at a time on a Proxmox provider.** A server create and turning on protection of a server now take the
  lock that cluster creates and node group edits take, for the moment of the decision. One that waits 30 s answers `409
  Another change is being placed on this provider. Try again in a moment.`

### Added

- **Autoscaling of a cluster's node groups.** A node group takes `autoscale: true` with `min` and `max` instead of
  `count`, at create and in `SET_NODE_GROUPS`, also through the MCP tools. Nodes are added when pods do not fit by
  what they request, and removed after about 10 minutes when they are not needed (up to an hour more for a node with a
  cluster system pod). The row's `node_groups[]` gets `autoscale`, `min` and `max`; `replicas` stays the live size. A
  maximum lowered below the live size removes nothing at once, and what still runs counts toward the quota and the 15
  workers of the cluster; a switch back to a fixed size at the live count moves nothing, and an upgrade that moves a
  group to other Proxmox nodes keeps its live size, or is refused when the cluster's 16 worker addresses cannot hold the old and the new
  nodes together. Every group counts at its maximum there, so at most 8 move at once.
  Nothing is priced anew: a node bills as a server while it exists. See [Autoscaling a node
  group](docs/managed-k8s.md#autoscaling-a-node-group). Run once on a test site: from 2 to 5 nodes within 3 minutes 40 seconds, and back
  to 1 within 11 and a half minutes after the pods were gone.
- **Suspending a project stops the autoscalers of its clusters first**, so that none adds billed nodes for the pods of
  the paused ones. A change that fails is tried again for up to 90 s, and an operator's disable looks a second time after
  the project is disabled. They start again once the project is enabled and its nodes are ready.
- **Sandboxes on machines that autoscale.** A sandbox that fits no machine, but would fit one more, makes the autoscaler
  add it, below the group's maximum. That create still ends with 503, whose text says that a machine was asked for and
  can take up to 45 minutes. A machine with a running sandbox is not removed.
- **Provider settings a managed platform writes:** `config.cluster.controlPlaneRequests` on the Kubernetes provider (new
  control planes state the CPU and memory they need), and on the Proxmox provider `config.sandbox.maxMachines` and
  `config.reservedPlatformMemory` (memory per node the platform's own groups may still grow into; every placement keeps
  it free).

### Changed

- **A placement counts what is decided on the whole Proxmox provider:** the workers of its clusters at the size of their
  own node group (before: of the cluster's largest), those of every other Kubernetes provider where a group autoscales, and
  the servers that are placed and not built yet, on top of what the node reports as used (before: a server in the queue
  could disappear behind the memory of VMs the portal does not see). A lower maximum, a fixed size and a removed group give
  room and quota back once ArgoCD has applied them.
- **A save of a Kubernetes or Proxmox provider keeps what a platform run wrote for its autoscaled groups,** also when the
  page was opened before the run.
- **A check of a project's quota no longer misses a server or a cluster that is finished while it reads.**
- **The quota of a cluster counts more of the project:** clusters that autoscale on another Kubernetes provider over the
  same Proxmox, a volume of a cluster from the moment it is made, and what a new cluster asks for while it is being made.
  A volume of a cluster counts what a server create or a node group edit holds at that moment.
- **A cluster create no longer depends on the client that sent it:** its row is written when the client has left, and when
  the row cannot be written the cluster is deleted again, as the answer says.
- **A cluster with an autoscaled node group is not moved to a cluster chart below 0.2.0** (409), by the customer's
  platform update or by the operator's bump.
- **A new sandbox machine no longer closes the network-guard release gate** while it is still fenced off
  (`proxcloud.io/unsecured`), and one that the autoscaler removes no longer fails the fence gate. Before, one starting
  machine refused every sandbox of the provider until its guard answered.
