### Upgrade notes

- **A changed node image no longer reaches existing node groups by an edit.** If you changed the image of a version in
  `config.cluster.versions` and counted on the next node group edit to roll it out: from now on an upgrade of the cluster
  or a new node group brings it. The same holds for a node you took out of a version's line: an edit no longer moves the
  workers off it, and the groups that run its template can still get new workers there. Keep the old templates while a
  group uses them, or its new machines cannot be made ([more](docs/managed-k8s.md#a-node-group-keeps-its-image)). The
  portal upgrade itself replaces no machine.

### Fixed

- **An edit of one node group no longer replaces the machines of the others** (`internal/platform/project/cloud_kamaji.go`).
  After the operator had given a Kubernetes version another node image, the next edit of any node group, a new count for
  one group for example, put every group of the cluster on the new image and replaced all their workers. A group now
  keeps the image it runs. A new group, another image variant and an upgrade of the cluster take the new image. An
  image from which no machine came up can still be repaired: correct the version's line and edit the node groups. On a
  cluster with chart 0.1.13 or later, nodes that are added to a version's image line are still used by the next edit, as
  long as the line still names every template the group runs. A cluster on an older chart uses them after its platform
  update or an upgrade.
