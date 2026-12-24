## 2026-12-25: Proxmox providers are compared, and a dead one is asked once

**What changed**
- Component "Admin provider tools": a save of a Proxmox provider takes one lock for all of them
  (`externalservice.PVEProvidersLock`) and is checked against the others (`admin/proxmoxproviders.go`,
  `externalservice/clusters.go`). New call: when a provider is added beside another, or its address changes, the API reads
  `/cluster/status` of every registered cluster, each with that cluster's own token, and of every new address by itself.
  Test connection also reads the SDN controllers of the other clusters. The operator's answers are in the audit log in
  the same transaction.
- Component "External services": `externalservice/location.go` answers which Proxmox provider a provider belongs to, and
  writes the missing links and regions at the start of the API, each with its audit event in one transaction.
- Component "Sync job": one read of `/version` for each Proxmox provider and run decides whether the run uses it
  (`syncjob/inventory.go`). The state sampler makes the same read first.
- Component "Project provisioning": `BootstrapOnto` refuses a file server together with two clusters of one tenant range.
  A public address is allocated with the provider's row locked and only if the provider still offers it, so that a
  range which moves to another cluster cannot leave an address behind.

**Why**
- Every row, volume handle and Kubernetes label carries the region, so a key that moves, or that two clusters share, is
  damage. Two clusters choose VLAN tags, the EVPN ASN and tenant ranges from the same defaults, which can join networks of
  two customers. The portal cannot see how the clusters are wired, so it refuses what no site needs and asks the rest.
- One cluster that is down used up the sync run for the projects of the others.

**Diagrams updated:** none; `c3-components.md` (rows "Sync job", "Admin provider tools" and "External services").
