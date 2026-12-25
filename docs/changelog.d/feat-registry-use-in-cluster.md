### Added

- **A Kubernetes cluster can pull the images of its project's container registry: "Use in cluster"**
  (`internal/platform/project/registry_cluster.go`). In the customer console under **Container registry → Access tokens**, or
  with `POST /api/v1/project/{id}/registry/cluster-access`, a member chooses a cluster and a namespace. The portal writes a login
  that can only pull into that namespace, as the Secret `proxcloud-registry`, and the console shows the `imagePullSecrets`
  lines for the pods. The login is in the list of access tokens under the cluster's name: revoking it there, or deleting the
  cluster, ends it. A Secret of that name that the portal did not make is left as it is
  ([details](docs/managed-k8s.md#the-secret-of-the-container-registry)).
- **Nothing changes on a site that updates.** No site has a container registry yet, and the portal writes into a cluster only
  when a member asks for it. No setting and no Proxmox permission is needed.
