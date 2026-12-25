### Upgrade notes

- **One customer cluster at a time moves to another cluster chart from 0.2.2 on**, the charts by which control planes request CPU. A tenant's *Apply
  platform update* or a **Bump** answers 409 *Another cluster at this location is replacing its API servers for the same update* while the one
  before is not done, at most 15 minutes. **Bump all** moves them one after the other while its page is open, clusters with one API server first. A site that updates and does nothing
  keeps its clusters as they are.
- **Where a provider has such a chart pinned, move all its clusters with Bump all soon**, at a quiet hour. No platform BOM pins one. While only some
  have a CPU request, every start of one of their API servers (an upgrade, a new cluster, a drained `kamaji` machine) takes the CPU from the others.

### Fixed

- **The move to the CPU request of control planes cuts customer APIs far less** (cluster chart `proxmox-kamaji-cluster` 0.3.1, and the order above). The
  move to chart 0.2.2, whose request 0.3.0 has too, cut the APIs of customer clusters for 10 to 56 seconds on three of seven test sites, also with three
  replicas: the API servers that started requested CPU, and those that served did not yet and got almost none. Now the portal moves one
  cluster after the other, and the scheduler prefers another machine for the new API server of a cluster that has one. In a measurement with six
  clusters 267 of 2,834 requests failed when all moved at once, and none of 12,650 one after the
  other; 107 of those took over a second. Not run on a test site yet, and no platform BOM pins the chart
  ([managed-k8s.md](docs/managed-k8s.md#cpu-of-a-hosted-control-plane)).

### Changed

- `POST /api/v1/admin/service/{id}/k8s-clusters/bump-chart` answers `waiting` too, and takes the version it is meant for in an optional body
  (`{"chartVersion"}`): 409 when the provider pins another one by then.
