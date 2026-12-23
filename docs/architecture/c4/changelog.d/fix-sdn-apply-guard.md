## 2026-12-22: No SDN apply while it would remove a node's hand-made leg (#1167)

**What changed**
- `pve.Service.BeforeApply` (`internal/cloud/pve/applyguard.go`), called by `ApplyAndWait` and by its callers before
  they stage: refuses (`ApplyRefused`) while a node reports `error <bridge>`, or an SDN configuration that is too old,
  for the platform vnet (`GET /nodes/{n}/sdn/zones/{zone}/content`), has an unapplied network edit (`changes` of
  `GET /nodes/{n}/network`) or cannot be read, and while a zone or vnet has a staged edit that is not ProxCloud's
  (`GET /cluster/sdn/zones` and `/vnets` with `pending=1`). New reads with the portal token and the rights it has; no
  new container or credential. Proxmox reports one stanza of a bridge only, so a leg on a bridge with any other `iface` stanza
  on the node is not seen.
- The installer asks before its own SDN applies: `installer/playbooks/tasks/sdn-apply-check.yml` in stage 55
  and in `70-add-node.yml`, decided by the filter `pc_sdn_apply_problem`. It looks for a leg on `services.network.bridge`
  only.
- `Service.LegBridges` and `Service.ApplyGuardOff` are set where `cmd/api` builds the service, from the managed-services
  installations of all providers (`platformlife.Store.LegBridges`: two providers can be the same cluster) and the
  provider's `config.network.applyGuard`. A services cluster that the installer built has no installation record, so no
  leg is looked for there. `Installation.legZone` is the one condition of the guard and of the node leg
  command: a vnet of a VLAN zone, and tenant traffic that a node translates.
- The sync job stores the answer as `config.networkChanges` (`checkNetworkChanges`, under the `sdn-apply` lock, so a
  change in progress is not read as a stale node): alert, audit rows, a red row on the
  provider's page, an item in the setup status.
- The `sdn-apply` lock is held with `ShedLock.Hold` (extended while the holder works), and an apply is waited for 10
  minutes at most. `Client.HasPendingSDN` had no caller and is gone.

**Why**
- An apply reloads the network of every node. That removes an address added by hand, so one customer's new network cut
  every tenant cluster and database of a one-node site off the platform.

**Diagrams updated:** `docs/architecture/c4/c4-code.md`, sequence (b) create network, and the tables of C4.1;
`docs/architecture/c4/c3-components.md` (Networks and isolation, Sync job).
