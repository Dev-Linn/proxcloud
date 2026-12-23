## 2026-12-22: the platform run and the autoscaler

**What changed**
- The platform run (`internal/platformlife`, `autoscale.go`) writes a minimum and a maximum per machine group into the
  values of the Applications `pc-platform` and `pc-sandbox`, and no count for a group that autoscales. It reads the live
  size from the MachineDeployments where it compared the machines with the settings.
- New calls of the run: a merge patch of `autoscaler.paused` on `pc-platform` around a replacement of the machines, read
  back through the autoscaler's Deployment and pods on the seed; and, once for a `kamaji` group that autoscales, a merge
  patch of `kamajiControlPlane.resources` on each customer cluster's Application on the platform cluster. The same pause
  stands around an apply that lowers a maximum or gives a group other nodes.
- New provider settings a run writes: `config.cluster.controlPlaneRequests` (Kubernetes provider), and
  `config.sandbox.maxMachines` and `config.reservedPlatformMemory` (Proxmox provider). The last is the memory per node
  between the minimum and the maximum of the groups; the portal's placement keeps it free. The run's hook for the sandbox
  settings of that provider writes it.
- The Check row `capacity` reads the VMs with the portal's token as well, and what customers' clusters hold for nodes that
  do not run yet, for the maximum alone. It compares memory, not machines (`status.*.autoscale.*.memoryMiB`), and refuses a
  new maximum when a read fails, and when the portal's connection to Proxmox cannot be opened. Without a group that
  autoscales it makes none of these reads. What is held is the maximum less the machines of the minimum that run on the node
  then, so `holdMemory` reads the VMs; a group the settings dropped keeps its part until its record is gone.
- Stage 7 begins with `holdMemory`: the capacity check once more (`Runner.Capacity`) and the write of
  `config.reservedPlatformMemory`, under the portal's place lock of the Proxmox provider (`Runner.PlaceLock`). Stage 11
  takes that lock before each look for control planes without requests, so that a cluster create which read the
  provider before stage 10 is in the list.
- A node that left a group of `pc-sandbox`: the run deletes its MachineDeployment on the platform cluster, once ArgoCD has
  synced, and records nothing before the machines are gone.
- New record: `status.clusters[].autoscale`, `status.clusters[].autoscaler`, the same two in `status.sandbox`, and
  `status.tenantsBaselineAt`.

**Why**
- The count belongs to the autoscaler while the bounds, the order of an upgrade and the moment a group may shrink belong
  to the run. A hosted control plane without requests takes no room for the scheduler: its group would never grow and
  always shrink.
- The autoscaler's machines are placed by the Proxmox provider of Cluster API, which sees the platform's VMs only. So the
  room for them is held where every other placement is decided, in the portal.

**Diagrams updated:** none here; the autoscaler container came with the cluster chart's entry.
