## 2026-12-24: who announces the MetalLB addresses of a customer cluster, and clusters on nodes that are not connected (#1206, #1215)

**What changed**
- Component "Managed Kubernetes": the cluster action `SET_FIXED_NODES_ANNOUNCE`. The portal stores the choice in the cluster's
  values and names the fixed node groups in `proxmox.metallb.nodeSelectors` (`kamaji.Announcers`), which the cluster chart
  0.3.0 renders into the `L2Advertisement` `tenant`. The pass that settles the autoscaling shares adds a group once its
  nodes are Ready; an edit of the node groups only takes groups off.
- `kamajiApplyPlacement` reads the zone of the cluster's network whenever something needs a place, also for an upgrade and a
  larger flavor. In a `simple` zone all of it goes to the cluster's node or is refused.
- The operator's cluster list calls `Handler.SpreadClusters`, which reads the VMs, vnets and zones of the Proxmox providers.

**Why**
- A MetalLB speaker that starts answers for every address until it has found the others, and an autoscaler starts one at any
  time. It is a choice because a Service with `externalTrafficPolicy: Local` can go unanswered by it, and so can
  every address while all fixed nodes are down.
- An upgrade and a larger flavor could still take a cluster to nodes that do not reach each other, and nothing named the
  clusters that are there already.

**Diagrams updated:** none (no container and no edge changes).
