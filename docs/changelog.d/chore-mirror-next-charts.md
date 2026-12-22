### Changed

- **The chart mirror manifest names the next versions of eight platform charts**
  (`deploy/platform/charts-mirror.yaml`): cert-manager v1.21.4, cilium 1.19.12, cloudnative-pg 0.29.2,
  proxmox-csi-plugin 0.5.17, kamaji-etcd 0.19.0, plugin-barman-cloud 0.9.0, and kamaji and kamaji-crds 26.12.4-edge
  (upstream commit `d0c56578b9d7`, with kamaji-etcd 0.19.0 vendored as its `Chart.lock` pins). The next
  `charts-mirror-v<n>` tag publishes them. No installation changes: the platform BOM keeps its pins until a later
  change takes the published digests, and the versions the mirror already serves stay published.
