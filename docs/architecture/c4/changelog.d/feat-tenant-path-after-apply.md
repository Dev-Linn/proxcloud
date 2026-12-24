## 2026-12-24: the tenants' path is looked at after each network apply (#1167)

**What changed**
- `pve.Service.Applying`, set where `cmd/api` builds the service and for a platform run (`Runner.SDNApplying`), writes
  `config.networkApplied` on the provider right before `PUT /cluster/sdn`.
- `Job.checkTenantPath` (`internal/cloud/syncjob/tenantpath.go`), in the minutely state sync before each provider's sample:
  for 12 minutes after an apply and while the path is lost it reads `/cluster/resources` and the worker Machines of every
  Kubernetes provider's management cluster (`kamaji.Service.Workers`, a list the service account may read already), and
  stores the Proxmox nodes on which no worker reports any more as `config.tenantPath`: alert, audit rows, a red row on the
  provider's page, an item in the setup status. The machines of the separate sandbox cluster (`kamaji.SandboxNamespace`) are
  left out: they are on the platform network. A save of the provider keeps both keys (`runOwnedConfig`).

**Why**
- The guard before an apply cannot see every leg of a node, and none on a site whose services cluster the installer built.
  The workers' own reports cross the path that a lost leg closes, whatever the node's network looks like.

**Diagrams updated:** `docs/architecture/c4/c3-components.md` (Proxmox state sampler) and the tables of C4.1 in
`docs/architecture/c4/c4-code.md`. No new container, edge or credential.
