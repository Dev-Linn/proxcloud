### Upgrade notes

- **Publish a new Kubernetes version on every Proxmox node that held the one before.** In a `simple` zone an upgrade, or a
  change of a node group to another `imageVariant`, whose image is not on the cluster's node is refused from now on (409).
  Before, it moved the workers to the nodes with the image. This and the fixes below are for clusters on
  cluster chart 0.1.13 or later: ProxCloud does not place the workers of an older one.

### Fixed

- **An upgrade, another image variant and a larger flavor no longer spread a cluster over Proxmox nodes that a `simple` zone does not connect**
  (#1215). An upgrade or a variant whose image is missing on the cluster's node, and a larger flavor of an autoscaled group that has no
  room there, answer 409 with the reason; 503 while the zone cannot be read. In other zones nothing changes.
- **Clusters that are spread over such nodes already are shown to the operator** (#1215): the page of the Kubernetes
  provider lists them with their nodes and says what to do (`spreadClusters` in the cluster list of the API). ProxCloud
  does not move their workers ([managed-k8s.md](docs/managed-k8s.md#one-proxmox-node-in-a-simple-zone)).
