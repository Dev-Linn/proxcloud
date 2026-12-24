### Upgrade notes

- **A services cluster that the installer built:** `make install` moves the installer's sandbox cluster to chart 0.3.0, whose control
  plane requests CPU, and leaves an etcd that runs as it is, without a request. Give it one by hand before you run it
  ([how](docs/install.md#a-cpu-request-for-an-etcd-that-runs)). When a running cluster takes that chart its API can fail for up to a
  minute: chart 0.2.2 brought the same request, and on three of seven test sites it was 10 to 56 seconds.

### Changed

- **The source of the chart `proxmox-kamaji-cluster` (0.3.0) keeps the small CPU request of 0.2.2 for each container of a hosted control
  plane** (#1276), and the installer gives a new etcd 50m for each member. No platform BOM pins 0.2.2 or 0.3.0, so on a managed
  platform the control planes request no CPU yet, unless the `kamaji` group autoscales
  ([more](docs/managed-k8s.md#cpu-of-a-hosted-control-plane)).
