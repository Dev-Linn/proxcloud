### Fixed

- **A change of the machine size on a separate sandbox cluster is waited for** (#1198). For a group of a fixed size the run
  succeeded at once, with the old machines still there, and nobody heard of a new one that Proxmox refused. The run now
  waits until ArgoCD has synced the settings and every machine has the new size. A machine that Proxmox refuses ends it
  (`machine_failed`) with the reason and what to do, as for the platform cluster's own groups. A refusal from an earlier
  size change that no run reported now ends the next run, an upgrade too: do what the message says, or set the old size
  back and save, then **Retry**.
- **The audit log has the load balancer appliances that the platform builds for a cluster** (#1195). Each is a
  `CLOUD_RESOURCE_CREATE` of the project by the actor `System`. A build that fails is recorded once for each reason
  ([more](docs/managed-k8s.md)).
- **A run that waits for a database names it as its owner does.** When the disruption budget of a customer's database keeps a
  machine from being drained, the message has the customer's name of the database and the project, not only the generated
  name. The plan's `drain_blocked` says the same, and a machine that is being removed now shows what holds it.
- **The plan gives the measured effects of another size of the control plane machines.** The row `controlPlane.size` now says
  how long customers' connections, object storage and webhooks were away on test sites.
