### Upgrade notes

- **What the platform upgrade from 0.16.x stops for customers.** No machine is replaced. Clusters and
  databases were tried on test clusters, object storage and sandboxes were not tried, and nothing ran on a lab yet.

  | Service | One replica or several |
  |---|---|
  | Kubernetes API | No interruption expected. The API servers of each cluster are replaced once, one cluster at a time: 0 of 39,226 requests on new connections failed in the tests. An open connection, such as a watch, is closed once and must be made again; a request on it in that moment can get a `503` ([what a client does then](docs/managed-services.md#three-members-of-etcd)) |
  | The same, on a site that keeps one member of etcd | The API of **every** cluster stops for about 10 to 16 seconds, for some clusters for minutes. **Tell their owners first** |
  | Webhooks, `kubectl logs` and `exec` | Can fail for a moment while the konnectivity agents are replaced, one node at a time; in a cluster with one node for some seconds |
  | Databases | None restarts, with one instance or several. No write failed in the tests |
  | Object storage | An upload or a download that is still open 30 seconds after its gateway pod began to stop is cut. The next such move lets it finish |
  | Sandboxes and functions | Running ones stay. A connection that is still open two minutes after its `sandbox-proxy` was replaced is cut. On the platform cluster DNS lookups fail on a machine while Cilium restarts there |

- **Upgrade the platform soon after the portal.** Until then
  - a PostgreSQL or FerretDB database with clients connected is away for over three minutes when it restarts, also when its
    owner turns backups on; the platform upgrade gives every such database the short shutdown, without a restart;
  - a customer can give a cluster three control plane replicas on a site whose etcd has one member, with a warning. There is no way
    back from that.
- **A service with one replica still stops with its machine**, and on a platform with one Proxmox node, or one machine in a group,
  services with several replicas do too. Step 4 lists the customers' services that have one replica
  ([what stops when](docs/managed-services.md#when-a-machine-or-a-proxmox-node-stops),
  [how to become highly available](docs/managed-services.md#how-to-become-highly-available)).

### Added

- **Step 4 of the platform page says what customers notice of an upgrade**, for each service, and lists the clusters with one
  control plane replica and the databases with one instance, by name and project. The plan has it as `upgrade.effects`. The page no longer
  says that everything keeps running. When the settings change platform machines in the same run, or a group autoscales, a line says what that does to the
  addresses of clusters and databases.
- **The page of a cluster or a database with one replica recommends high availability**, where the location offers it, and links to
  a new guide, "What stops when".

### Fixed

- **The Kubernetes upgrade dialog no longer promises a rollout without downtime.** Requests to the API can fail for some seconds.
