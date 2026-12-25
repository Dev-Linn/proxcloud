### Added

- **A customer cluster can leave its load balancer addresses to the nodes of fixed node groups** (#1206). A worker that joins
  announces every address of the cluster's own MetalLB for a moment, which cuts connections, and an autoscaled group adds
  workers at any time. The cluster page of a cluster with such a group has the switch **Only fixed node groups answer for
  load balancer addresses** (action `SET_FIXED_NODES_ANNOUNCE`). It takes effect once the fixed groups have two Ready nodes.
  It is off, for a new cluster too: with it on, no node answers for a Service with `externalTrafficPolicy: Local` whose pods
  run only on autoscaled nodes, and when all fixed nodes are down no address answers until the portal notices, up to about
  15 minutes later. Services on the ProxCloud load balancer are not affected. Not run on a lab yet
  ([managed-k8s.md](docs/managed-k8s.md#autoscaling-a-node-group)).

### Changed

- The chart `proxmox-kamaji-cluster` 0.3.0 takes `proxmox.metallb.nodeSelectors`, the nodes that answer for the addresses.
  Empty, it renders what 0.2.2 rendered; a move from 0.2.1 or older restarts the control plane of the cluster
  ([what to expect](docs/managed-k8s.md#cpu-of-a-hosted-control-plane)). The switch shows for a
  cluster on this chart. No platform BOM pins it yet;
  the chart is published by its own tag.
