### Upgrade notes

- **The next upgrade or apply of a platform restarts two controllers once**: the Cluster API provider for Proxmox, on the
  seed and on the platform cluster, and the one for Kamaji, for a larger memory limit (#1094). Nothing of a customer
  restarts. For some seconds no machine is made or deleted, and one that is being cloned at that moment can stay stopped: start
  when no customer cluster is being made or gets nodes ([more](docs/managed-services.md#two-controllers-that-restart-once)). The plan's row `release` says it.
- **A Helm install stays as it is**: the gateway listener does not turn on by the upgrade (#1163).

### Fixed

- **Two Cluster API controllers are no longer limited to 128 MiB of memory** (#1094, `internal/platformlife/capmox.go`).
  The providers for Proxmox and for Kamaji keep every Secret of their cluster in memory and are killed at that limit on
  a platform with many customers. They get 512 MiB, on new and on installed platforms and by the installer. A larger limit set by hand stays; a run raises one under 512 MiB.
  The guide lists [what each controller may use](docs/managed-services.md#what-each-controller-may-use) and why the others stay as they are.
- **Turning on block volumes for customer clusters with Helm takes three values**, and the chart says which (#1163):
  `api.csiGateway.enabled`, `api.csiGateway.service.loadBalancerIP` and `api.csiGateway.allowedCIDRs`. The URL is made from
  the address; `api.csiGateway.url` is needed only for a name, a `NodePort` or an address an annotation gives. The notes of
  `helm install` and `helm upgrade` print the values, and warn when no source is allowed. The Check's row `block-volumes` lists
  the addresses to allow, now also when the listener is on before the install and when a controller does not call
  ([more](docs/managed-k8s.md#9-how-a-cluster-lands-on-proxmox)).
