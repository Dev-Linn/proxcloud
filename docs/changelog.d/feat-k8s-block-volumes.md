### Upgrade notes

- **Block volumes for Kubernetes clusters do not turn on by themselves on a site that runs.** Without the two steps below
  nothing changes: clusters are made as before, and the Check, both provider pages and the customer's create form now say
  that there are none and why. To turn them on (#1163):
  1. turn the gateway listener on at an address the platform's nodes reach: `./proxcloud-up.sh install --cluster-gateway
     <address>` on a Compose install (it restarts the API), `api.csiGateway.enabled`, `.url` and `.allowedCIDRs` with Helm;
  2. press **Turn on block volumes** on the Proxmox provider's page. Nothing has to run as root.

  Clusters made before get them one by one, without replacing a node: **Enable block volumes** in the provider's cluster
  table, or by their owner on the cluster page. A cluster whose default StorageClass is NFS is asked first, because the
  block class becomes the default. Claims that wait without a class get a volume then, billed from that moment. A cluster
  on a chart before 0.1.7 needs the platform update first, which can replace its nodes.
- **The listener also serves load balancer controllers.** Where the Kubernetes provider already has
  `config.cluster.loadBalancer`, turning the listener on gives new clusters the controller in default mode. Existing
  clusters do not change.
- **A gateway token that Proxmox refuses now refuses a new cluster** with a `409`. Before, the cluster was made and its
  volumes never attached. **Check and repair** on the provider's page makes a new token.
- **A storage profile's id becomes the name of a StorageClass.** One that is not lowercase letters, digits, `-` and `.`
  (`Fast_NVMe`) is left out, and so is one named `shared-file` in a cluster with NFS storage. Where block volumes were on
  already, such a profile stopped the storage add-on of new clusters. Add a profile with a valid id for the same store.
- **Going back to v0.16:** that release writes no rows for the token the portal made, so a cluster in a project that had
  none gets StorageClasses whose volumes never attach, until its pool has the row (`docs/managed-k8s.md`, "Going back to
  v0.16").

### Added

- **Every new Kubernetes cluster of a platform set up from the console has block volumes and a default StorageClass**
  (#1163). `./proxcloud-up.sh install --managed-services` asks for the gateway's address when it turns managed services on;
  without a terminal it takes this host's own address, only when it is private and port 8444 on it is free
  (`--no-cluster-gateway` leaves it off). The install then makes the gateway's Proxmox token itself, with rows on the pools
  of projects that have a cluster and on the stores of their classes alone.
- `GET` and `POST /api/v1/admin/service/{id}/block-volumes`: whether clusters get block volumes and why not, and turning
  them on, repairing the token or replacing it while volumes stay attached.
- `POST /api/v1/admin/service/{id}/k8s-clusters/{clusterId}/block-volumes`, the cluster action `ENABLE_BLOCK_VOLUMES` and
  the MCP tool `enable_kubernetes_block_volumes`: block volumes for an existing cluster that has none.
- The Check has the row `block-volumes` (never a failure), the operator's cluster list says per cluster `blockVolumes`,
  `storageClasses` and `rwx`, and `kubernetesBlockVolumes` on a project's Kubernetes service tells the customer, with the
  Kubernetes versions that get none where a storage profile has no store on the node of their image. A
  cluster whose controller stopped calling the gateway is named.

### Changed

- **Moving a cluster onto the CSI gateway revokes the old Proxmox token only after the new controller has called the
  gateway**, for which the call waits up to a minute. Without that the answer says `switched` and has a `note`: run the
  same call again to clean up. It is also refused when the gateway's certificate is not for the host of its URL.
- A cluster with block volumes through the gateway is no longer moved to a chart before 0.1.7: ArgoCD would have removed
  its storage controller.
- **Changing `--cluster-gateway` to another address keeps what the clusters trust.** The API signs a certificate for the new
  address with the key it has; before, the old certificate stayed and no cluster could connect. Clusters made before still
  call the old address: the script warns, and `docs/managed-k8s.md` has the command per cluster.
- `--cluster-gateway` refuses an address this host does not have, before anything is written.
- Without a usable default storage profile, a cluster's default StorageClass is the first profile by name. It was any
  of them.

### Fixed

- **A change of a cluster that was deleted at the same moment no longer makes the cluster again** (node groups, upgrade,
  add-ons, OIDC, platform update and the operator's actions). It is a `404` now, as is any change of a cluster that is
  being deleted.
- **A platform update onto a chart that lacks a controller the cluster runs is a `409` that names the chart it needs.** The
  update was refused before too, for the load balancer controller and NGINX Gateway Fabric, but the customer read
  `internal.error` and the operator a `502`.
- **A provider save no longer puts back an older gateway token.** A form opened before the token was replaced, or a save
  whose live checks ran meanwhile, wrote the old one over the new.
- **A disk Proxmox hides from the gateway's token is no longer taken for deleted.** With a token that lacked
  `Datastore.Allocate` on a store, the sync closed the rows of volumes that existed, and a cluster's release left their
  disks behind.
- The operator's calls for one cluster (block volumes, CSI gateway, load balancer, worker firewall) answered `404` when
  the management cluster did not answer. It is a `502` now.
- The move of a cluster onto the CSI gateway uses the Proxmox provider the cluster was made on. A project with two
  providers could be read on the wrong one.
