### Upgrade notes

- **A site with one Proxmox provider: nothing to do.** At the first start the API writes, once and with an audit event for
  each field, the region of a Proxmox provider that names none and the Proxmox provider the Kubernetes (those with a
  `pveApiUrl`), database and sandbox providers belong to. No customer sees a difference.
- **The region of a Proxmox provider can no longer be changed through the API** (`409`). A script that sends another
  `region`, or another key in `regions` or in the switches of `services`, must stop doing so. The names in `regions` can
  still change. `config.provider` can no longer become `proxmox` or stop being it (`400`): add a new provider.
- **A site with several Proxmox providers keeps running as it is.** Nothing stored is refused, and nothing that runs is
  touched. A cluster that is registered twice stays so, and can still be edited; only when none of its stored addresses
  answers does a save of a new address need `differentCluster: true`. Run **Test connection** on each provider: it now names what the clusters share. If they are on one switch, look
  at equal VLAN tags at once: networks of two customers can be on one segment.
- **On such a site a project with a file server is no longer attached to two clusters whose tenant networks use the same
  range.** A project that has all of it keeps it. If you attach new projects to both clusters and to a file server
  automatically, a new project now gets the clusters and no file shares, and the file server's page says why. Give one
  cluster another `cidrPool` while it has no networks, or leave the file server off those projects.
- **A Proxmox provider that another provider names can no longer be deleted** (`400`, with the names). After this upgrade
  the Kubernetes, database and sandbox providers name theirs: delete those first, or save an empty `proxmoxServiceId` and
  delete the provider before the API starts again, as a start writes the link into a provider that has none.
- **A Proxmox provider added beside another is held back from new projects** unless the save sets
  `attachToNewProjects: true`.

### Added

- **Proxmox providers are compared when one is saved** (`internal/platform/externalservice/clusters.go`,
  `internal/platform/admin/proxmoxproviders.go`): one provider per cluster, by the names and addresses of the nodes behind
  every address in `apiUrl` and `apiUrls`; one region key per provider; no public address and no part of `cidrPool` in two
  clusters, and no address that a server of another cluster still has. Equal VLAN tags, EVPN ASNs and
  private public-network addresses are a question, which `acknowledgeOverlap: true` answers; `differentCluster: true`
  answers for two sites that look alike. Both are in the audit log. The operator console does not ask yet: use the API
  ([details](docs/cloud-integration.md#several-proxmox-clusters)).
- **Test connection has the row `other-clusters`** on a site with several Proxmox providers, with the ASN that the EVPN
  controllers of both clusters really have.
- **A database provider, an object store and a file server can name the Proxmox provider they belong to**
  (`config.proxmoxServiceId`).
- **A bulk attach has the result `shared_tenant_range`**, and the attach of one project answers `409` with the reason, when
  the project would get a file server and two clusters of one tenant range
  ([details](docs/cloud-integration.md#several-proxmox-clusters)).

### Fixed

- **A Proxmox cluster that does not answer no longer delays the sync of the others** (`internal/cloud/syncjob`). Every
  project on it waited for it by itself, inside a run of 14 minutes. A run now asks it once and leaves it out until the
  next one; its rows stay. The minutely state sample waits for it half as long.
- **A database is held to the storage profile of its own cluster** (`internal/platform/project/cloud_dbaas.go`). A profile
  of the same name on another cluster could refuse it.
- **The providers of a kind are read in a fixed order**, by name (`internal/platform/externalservice/repo.go`). The order
  of the database, which an edit of a row can change, decided which one came first.
