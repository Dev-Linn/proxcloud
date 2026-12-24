## 2026-12-25: a Kubernetes cluster keeps the Proxmox it was made on

**What changed**
- Component "Project cloud handlers": `kamajiCompute` answers the Proxmox provider that the Kubernetes provider names
  (`config.cluster.proxmoxServiceId`), or the project's only one, or of several the one that lists the Kubernetes
  provider's Proxmox address; a provider with an address that none lists is refused. An address that a Proxmox provider
  lists goes before the name: the project's provider that lists it holds the workers, and a create is refused when only
  one outside the project does (`externalservice.Service.KamajiAddressElsewhere`). `kamajiHoldCompute` takes the
  place lock of that provider and refuses the request when it is another one by then. Every change of an existing
  cluster goes through `kamajiComputeOf`, by the provider recorded on the cluster's cloud secret and marker
  (`kamaji.Service.ClusterCSI`, and now `ClusterNetwork` too), each read by its name.
- `externalservice.Service.FillLocations` fills the empty key of a Kubernetes provider by its installation and the
  address (`kamajiComputeFor`): at the start of the API and when a further Proxmox provider is stored, in one
  transaction with its audit event. A save that changes the address decides the key again in the same way
  (`admin.Handler.writeProvider`). Every write of the key and every delete of a provider take the lock of the Proxmox
  provider saves (`externalservice.PVEProvidersLock`). Stage 10 of a platform run and the installer write the key
  themselves.
- The room of autoscaled clusters, the pending workers, the block volume state, the spread notice and the users of a node
  image take a Proxmox provider for a possible host also when it lists the address
  (`externalservice.ExternalService.MayHoldWorkers`).

**Why:** the first Proxmox provider of a project is an accident of the order it was attached in. With two of them a
cluster got the tokens of one and the API address of the other, and a later change could go to the wrong one.

**Diagrams updated:** none (no container, relation or credential changed)
