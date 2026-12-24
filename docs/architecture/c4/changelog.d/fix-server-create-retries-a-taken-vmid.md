## 2026-12-25: a clone whose task lost its vmid is made again (#1135, no new element)

**What changed**
- Proxmox servers (`internal/cloud/pve`): `cloneRetry` is the one clone loop of `CreateServer` and `RebuildServer`. It takes a
  vmid in turn (`takeVMID`), asks right before each clone whether the source is still the image's template (`SourceOK`), and
  clones again under a fresh vmid when the clone is refused for a taken one or when its task ends because another VM has it
  (`vmidTaken`).
- Server create job: the record also keeps the VM's SMBIOS uuid, written once the clone's task is done, and the build name
  it was written for. `ResumedServer` takes the VM of that uuid only. A build an earlier release ran has none: a server of its
  name under its vmid is left alone and the create ends in ERROR (`build_unproven`). `pveQueuedServers` takes a listed VM
  off what a create counts for only when that VM is the create's own.
- The undo of a build (`undoBuild`, now the only one) destroys the VM only while it has the build's uuid, or its build name
  before the uuid is known, and leaves it to the job's next run when the lease is lost (`durablejobs.LeaseContext` marks
  that, and `LeaseLost` still answers it after the build ended for another reason, such as a stop of the process). It asks
  before the VM's stop and again before the destroy. A rebuild's clone that was lost track of goes the same way
  (`undoClone`; `dropLostClone` is gone).
- The seed step gets the uuid too: the write that had to wait for the seed lock compares it (`VMConfigOf`), and none starts
  once the build is over: that is asked with the lock held, after the wait.
- What a failed build held (`releaseBuild`), and what a deleted server or load balancer held, is given back only when it is
  older than the VM's destroy, and `lbDropAddressRows` keeps the row of an address that is still allocated. A pair's
  build removes a VM a failed build left only when it has the balancer's tag, read once Proxmox lists the VM
  (`lbAwaitListed`).

**Why:** `/cluster/nextid` reserves nothing. The turn that creates take covers the portal's own, not Cluster API's provider or
a person in Proxmox. The record named the vmid from the moment the clone was accepted, so a run stopped before its task
ended could later take, or undo, another create's VM.

**Diagrams updated:** `c4-code.md`, the sequence of a server create and the rows of `lbPlugPublic` and `undoBuild`.
