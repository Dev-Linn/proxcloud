## 2026-12-23: an upgrade reads the memory of the platform's control plane

**What changed**
- In component "Platform installations" the plan has the row `controlPlane.memory` (`internal/platformlife/cpmemory.go`). It
  reads the Machines and ProxmoxMachines of the platform cluster on the seed and takes the smaller of what runs and what the settings
  say. The start of a run asks the same function about the move it would make, with the settings it holds locked (`startApply`), before the record
  names the target.
- In component "Platform runs" an upgrade also compares each node group's MachineDeployments and their machine templates on the seed with
  the settings (`unapplied`), where it looks for machines that it would take away: in the plan, stage 1, 7 and 9. In mode `bom` the import
  receipts of Template updates and the template pool on Proxmox say which node template the run would use.
- The Check has the warning `control-plane-memory`. The presets and the installer give the control plane 6 GiB.

**Why:** the API server needs about half a GiB more while Cilium moves, and a machine of 4 GiB did not come back from that. Once an upgrade
has started no apply gives a machine another size, so the refusal comes before the start and not in stage 1.

**Diagrams updated:** none (no container or relation of the diagrams changed)
