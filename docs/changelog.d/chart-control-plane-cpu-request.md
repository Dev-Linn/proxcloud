### Upgrade notes

- **A services cluster that the installer built:** `make install` moves the installer's sandbox cluster to chart 0.3.1, whose control
  plane requests CPU, and leaves an etcd that runs as it is, without a request. Give it one by hand before you run it
  ([how](docs/install.md#a-cpu-request-for-an-etcd-that-runs)). When a running cluster takes that chart its API can fail for up to a
  minute: chart 0.2.2 brought the same request, and on three of seven test sites it was 10 to 56 seconds. The APIs of customer clusters
  on the same machine can answer late meanwhile, because `make install` does not wait for the order in which the portal moves clusters.
  Run it at a quiet hour.

### Changed

- **The chart `proxmox-kamaji-cluster` (0.3.0 and 0.3.1, the source) keeps the small CPU request of 0.2.2 for each container of a hosted control
  plane** (#1276), and the installer gives a new etcd 50m for each member. No platform BOM pins 0.2.2, 0.3.0 or 0.3.1, so on a managed
  platform the control planes request no CPU yet, unless the `kamaji` group autoscales
  ([more](docs/managed-k8s.md#cpu-of-a-hosted-control-plane)).
