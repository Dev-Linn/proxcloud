## 2026-12-24: The scheduler places GPUs by where they sit

**What changed**
- New `internal/cloud/pve/gputopology.go`: the cards of a provider with their CPU socket, PCIe path, IOMMU group and holder
  (`GPUCards`), and the choice of the closest free set per node (`GPUCards.Sets`). `PickNode` takes these sets
  (`SchedReq.GPUSets`) and ranks them before free memory.
- The node and the cards of a server create are one decision under the provider's place lock, written to the reservation in
  one update (`pvePlaced`). The second lock (`pve-gpu-slots`) and `reservePVEGPUSlots` are gone. The work under the place
  lock ends when the lock is lost (`ShedLock.HoldWork`).
- A restore or a rollback holds the cards it brings back in the same collection (`pveQuotaReservation`, a row with `vmid`),
  one per request, written under the place lock and removed once the VM's config names them (`holdGPUsBack`, `settleGPUHold`).
- New operator script `installer/playbooks/files/gpu-scan.py`. It runs as root on a GPU node and writes the place of each
  card into the description of its PCI mapping, where the portal's token reads it.
- New route `POST /admin/service/{id}/server/{vmid}/sort-gpus`; `gpu-info` lists the cards.

**Why**
- The order of a server's GPUs was random, and cards of two sockets in a mixed order slow the traffic between them. The
  place of a card is not in the Proxmox API, and a mapping's description needs no new right, agent or table.
- While a restore runs, and for good after a failed one, the VM's config names no card. Another create got it, and the next
  restore, the only way back, was then refused.

**Diagrams updated:** `c3-components.md` (GPU, Scheduler and PVE service rows), `c4-code.md` (server create sequence).

**Not verified:** on a Proxmox node with GPUs.
