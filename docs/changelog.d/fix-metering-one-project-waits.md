### Upgrade notes

- **A provider whose billing had stopped because of one project bills the others again** from the first sample after the
  upgrade. The time it was stopped was written off and is not billed later, as before. A project that still cannot be
  proved goes on waiting by itself, and gets its own `METERING_STALE` audit event. Nothing to set.
- **An alert on `alert=pve_metering_stale` can now be about one project**: such a line has the field `project`, and its
  audit event has `projectId`, `project` and `lastOkAt` in the metadata. An event without them is about the whole
  provider, as before.
- **After the API or its scheduler was down for more than 30 minutes, the first sample writes a `METERING_STALE` and a
  `METERING_RECOVERED` audit event** for each Proxmox provider that is not disabled. The hours that closed from 30
  minutes after the last good sample until that first sample are not billed. Before, they were billed when no charge had
  run in them, though nobody had seen the servers.

### Fixed

- **One locked VM or offline node no longer stops the billing of every customer of a Proxmox provider**
  (`internal/cloud/syncjob/pve_meter.go`, `internal/cloud/meter.go`, `internal/platform/billingjob/billingjob.go`). The
  per-minute sampler took one project it could not prove for a failure of the provider, and after 30 minutes nothing on
  it was billed. Such a project now waits alone: it is billed at its last known state for 30 minutes, then its time is
  written off until its VMs are proved again, and the others are metered and billed. The provider's page in the operator
  console lists the projects that wait, since when and why (`meteringWaits` of `GET /api/v1/admin/service/{id}`).
- **A server under a backup or a snapshot is metered and billed** (`internal/cloud/pve/vm_inventory.go`). Its lock alone
  made the project unproved for as long as the task ran, or for good when a dead task left the lock behind. The other
  locks (create, clone, restore, rollback, migrate, disk move) still make the project wait.
- **A VM of another project that changes during a sample no longer fails the proof of this one**, nor does a node that
  has just gone down (`internal/cloud/pve/vm_inventory.go`).
- **The disks of a server that is gone are no longer billed while a VM of the project is locked by a backup**
  (`internal/cloud/pve/syncprovider.go`). Only the full sync retired them, and it reads no locked VM.
- **Hours that were written off are not billed by a later charge** (`internal/platform/pricing/bill_build.go`). A
  snapshot found after an outage was charged from the time it was taken, stale hours included, and so was every server
  when no charge had run in the outage because the API was down.
- **A disabled Proxmox provider is not announced as stale when it is enabled again**
  (`internal/cloud/syncjob/pve_meter.go`). It is billed at its last known state while it is disabled, but the first
  failed sample after that raised `METERING_STALE`, and a charge before the first sample wrote its hour off.
- **A write-off that ended with the next sample is announced** (`internal/cloud/syncjob/pve_meter.go`). When the 30
  minutes passed after the last failed sample, a charge could write an hour off and the good sample after it cleared the
  outage without a `METERING_STALE` event. A provider whose stored settings give no client is announced too.
- **The last hour of a project that stops while its provider or its own servers cannot be verified is billed by one rule**
  (`internal/platform/billingjob/billingjob.go`): it is billed when the project was verified within 30 minutes before
  it stopped. Before, it depended on what the provider said when the hour was charged: an hour nobody saw could be billed,
  and one that was seen could be lost. A charge that runs late goes by its own hour too.
