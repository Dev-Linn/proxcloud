### Upgrade notes

- **An installed platform moves to these charts from 0.16.0 or 0.16.1 only.** A platform on an older BOM upgrades to 0.16.0 first,
  with the `v0.16.0` build. Started from an older one, the upgrade is refused (`409 upgrade_refused`), and the plan says
  which Kubernetes version, k3s and node image to reach first.
- **Cilium restarts on the platform cluster's nodes, up to two at a time.** Upstream expects little or no effect on open
  connections, and on a node whose agent is down new pods wait. To shorten that, make upstream's pre-flight check before the upgrade: it pulls the images
  and checks the network policies on the cluster
  ([commands](docs/managed-services.md#a-cilium-move)).
  On `kamaji` machines short of processor time new requests to customer APIs with one
  replica failed or waited for 24 to 31 seconds, once ([figures](docs/managed-services.md#what-stops-and-for-how-long)).
- **Volumes stay mounted** while the Proxmox CSI driver is replaced. For that moment no volume is created, attached,
  detached, resized or deleted.

### Changed

- **The platform BOM pins Cilium 1.19.12** (was 1.18.16), **proxmox-csi-plugin 0.5.17** (0.5.15) **and cert-manager
  v1.21.4** (v1.21.3, on the seed and on the platform cluster), from the chart mirror. The installer's `versions.yml` has the
  same versions: `make upgrade` moves cert-manager on the management cluster, the next `make install` all three on
  the services cluster.
- **The upgrade plan says what each of these moves restarts** and what stops meanwhile. A chart that cannot move from
  the installed version now says which version it moves from.
- Tenant clusters and the separate sandbox cluster keep their versions: those come from their cluster chart.

### Fixed

- **The platform's Proxmox CSI driver no longer formats a disk that is not ready yet.** A disk that had just been
  attached and did not answer could be taken for an empty one and lose its data
  ([upstream #688](https://github.com/sergelogvinov/proxmox-csi-plugin/issues/688)).
