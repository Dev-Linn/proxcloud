### Upgrade notes

- **Tell the tenants before this upgrade: it stops the API of every tenant Kubernetes cluster for a while and restarts
  every PostgreSQL and FerretDB database.** Pods in the tenant clusters keep running.
- **The tenant APIs fail while etcd restarts.** One etcd server holds the state of all tenant clusters. The gap lasts
  until etcd is back and each tenant API server has reconnected or restarted, for some of them minutes. Pull the etcd
  image first to shorten it ([commands](docs/managed-services.md#a-kamaji-and-etcd-move)). The data, the volume and the
  certificates stay.
- **Each database restarts once, and can restart twice when it has backups.** With one instance it does not answer
  meanwhile: about half a minute a time on a test cluster, longer when the node pulls a new image. With
  more the primary restarts in place, with no switchover, and takes no writes until it is Ready
  ([details](docs/managed-services.md#a-database-operator-move)).
- **In every tenant cluster the konnectivity agent is replaced**, one node at a time: `kubectl logs` and `exec` can fail
  for a moment.
- **A limit set by hand on the Kamaji controller (#1094) is replaced** by the release's: 1 CPU and 512 MiB. There is no
  setting for more; by upstream's figures that holds about 80 tenant clusters.
- **With the installer** `make upgrade` moves CloudNativePG on the management cluster, which restarts the portal's own
  database. The next `make install` moves Kamaji, etcd and CloudNativePG on the services cluster.
- An installed platform makes these moves from 0.16.0 or 0.16.1 only. None of them has run on a lab yet.

### Added

- **etcd is defragmented by a schedule**, Sundays at 03:00 UTC, so that space freed by deleted clusters does not add up
  to the quota at which etcd refuses writes. It runs only when at least 200 MiB can be won back; the tenant APIs wait
  while it does, for seconds on a small database.

### Changed

- **The platform BOM pins Kamaji and its CRDs 26.12.4-edge** (was 26.11.2-edge), **kamaji-etcd 0.19.0** (0.18.1),
  **cloudnative-pg 0.29.2** (0.29.1, operator 1.30.2) **and plugin-barman-cloud 0.9.0** (0.8.1, plugin v0.16.0), from
  the chart mirror. The installer's `versions.yml` has the same versions.
- **Kamaji no longer reports to its vendor.** Until now the controller sent the number of tenant control planes and
  their versions to `telemetry.clastix.io`, the chart's default.
- **The etcd image is pinned by digest**, in the tag of the chart's values, and CI compares it with the registry
  (`bom_verify.py`).
- CloudNativePG no longer supports PostgreSQL 14. A database on it keeps running; plan its move to a newer version.

### Fixed

- **The Kamaji controller no longer restarts in a loop once a tenant cluster exists** (#1094). It gets 1 CPU and 512 MiB
  in place of the chart's 200m and 100 MiB, on the platform and with the installer.
- **An upgrade no longer records a component that ArgoCD did not sync.** After a failed comparison ArgoCD can report the
  new version as Synced while the old one still runs. The run now asks for a new comparison before it counts such a
  component, and it applies `kamaji-etcd` only once the new Kamaji CRDs are in.

### Security

- **etcd v3.6.18** (was v3.6.12) for the tenant control planes. It fixes two faults in etcd's permission check, which
  keeps the tenants' data apart: CVE-2026-73499
  ([advisory](https://github.com/etcd-io/etcd/security/advisories/GHSA-xg4h-6gfc-h4m8)) and [etcd
  #22867](https://github.com/etcd-io/etcd/pull/22867).
