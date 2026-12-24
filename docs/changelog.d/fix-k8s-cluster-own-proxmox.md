### Upgrade notes

- **Nothing to do with one Proxmox provider.** At its first start ProxCloud writes that provider on each Kubernetes
  provider that has a Proxmox API address of its own (`config.cluster.pveApiUrl`), as
  `config.cluster.proxmoxServiceId`, with an audit event. Clusters and their workers are not touched.
- **With several Proxmox providers, look at the page of each Kubernetes provider.** ProxCloud names the Proxmox provider
  of the managed-services installation, else the one that lists `pveApiUrl` in its `apiUrl` or `apiUrls`. When neither
  answers, a note there says that the key is not set, and a project attached to more than one gets `409` when it creates
  a cluster, where it got the first one attached before. Set the key once
  ([how](docs/managed-k8s.md#which-proxmox-a-cluster-is-on)). When one is named and no Proxmox provider lists the address,
  a note says that too. Existing clusters go on, and Kubernetes providers without `pveApiUrl` work as before.
- **A project that does not have the Proxmox provider of the Kubernetes provider gets `400` when it creates a cluster.**
  Such a cluster got the tokens of one Proxmox and the address of another and never came up.
- **One Proxmox cluster registered as two providers: check `pveApiUrl` before the update.** When both list it nothing
  changes. When only one lists it, or none does and the managed services are installed (the first start then names the
  installation's), creates worked and now stop with `400` in projects that have only the other registration: **add
  `pveApiUrl` to the `apiUrls` of that other registration before the update.** After the update it works too. Where
  ProxCloud names the installation's own registration, projects on that one are not refused.

### Fixed

- **A Kubernetes cluster stays on its own Proxmox in a project with several.** An upgrade, a node group edit, the load
  balancer controller and the worker firewall took the first Proxmox provider attached to the project; they now take
  the one recorded when the cluster was made, and change nothing when that record cannot be read (`502`) or
  contradicts itself (`409`). A new cluster goes on the Proxmox provider that the Kubernetes provider names; when the
  named one does not list the address and another one does, on that one. Before, a project that got another one first
  gave the cluster tokens of one Proxmox and the API address of the other, and it never came up (`internal/platform/project/cloud_kamaji.go`, `cloud_kamaji_create.go`,
  `cloud_lb_cluster_pve.go`, `cloud_kamaji_workerfw.go`).
- **The quota of a node group edit no longer counts clusters that run on the project's other Proxmox**, once a worker
  of the cluster is listed there (`internal/platform/project/cloud_kamaji_create.go`).

### Changed

- The installer and a managed-services run name the Proxmox provider on the Kubernetes provider they register. The API
  refuses a value that is no Proxmox provider, keeps the stored one when a save leaves the key out, and decides it again
  when a save changes `pveApiUrl`. The provider form no longer sends the key back.
- `GET /api/v1/project/{id}/resource-types` has `computeServiceId` on a Kubernetes location: the Proxmox service of
  its workers.
- Not run on a lab with two Proxmox clusters.
