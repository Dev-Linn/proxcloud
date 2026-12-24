### Upgrade notes

- **GPU sites: run `gpu-scan.py --apply` once on each GPU node after the upgrade** (`installer/playbooks/files/gpu-scan.py`,
  as root,
  [Connect a cloud](web/admin/src/docs/content/platform-admin/cloud/connect-a-cloud.md#where-the-cards-sit)).
  It writes the place of each card into the description of its PCI mapping. Until then new servers get their GPUs in the order of the PCI addresses, and
  `gpuSameSocket` is refused for two or more GPUs. Mapping ids, `config.gpus`, flavors and the servers that exist stay as
  they are.
- **Create no GPU servers while old and new API processes run side by side.** The old ones pick cards under another lock, so
  two creates in the same seconds can get one card, and the second server does not start.
- **Two cards in one IOMMU group now only go to one server together.** Before, a flavor with one GPU took one of them and
  the next server did not start. A mapping with several cards of one node counts as one card in the capacity.
- **To split a mapping with several cards**, put the new mappings into `gpus` in place of the old one and leave the old one in
  Proxmox until no server uses it. Its cards stay taken until then, and the servers that use it keep their GPU count.
- **Before you roll the portal back to the previous version**, delete what this one holds for restores, or that version keeps those
  GPUs out of new servers for good: `DELETE FROM "pveQuotaReservation" WHERE doc ? 'vmid';`

### Added

- **A server with several GPUs gets the ones that sit closest together, in the order of their places.** The scheduler
  picks the node and its cards in one step: one CPU socket first, then even shares, then one PCIe switch. A set on two
  sockets is created and shown on the server's page and in `data.server.gpu`. `gpuSameSocket: true` in the create request,
  or the choice in the create wizard, answers 409 instead (`internal/cloud/pve/gputopology.go`,
  `internal/platform/project/cloud_writes_pve.go`).
- **`gpu-scan.py`**, a script for the operator to run as root on a GPU node. It reads the CPU socket, PCIe path, IOMMU
  group and link of each card, names what is wrong, and writes the result into the mappings' descriptions only with
  `--apply`.
- **The provider's GPU tab lists every card**: where it is, who holds it and what is wrong with it. `GET
  /admin/service/{id}/gpu-info` has the same as `cards` and `problems`. **Sort GPUs** there (`POST
  /admin/service/{id}/server/{vmid}/sort-gpus`) gives a stopped server its own cards in order.
- `GET /project/{id}/gpu-capacity` answers `maxPerServer` and `maxOnOneSocket` per model, and the create wizard checks them.

### Fixed

- **The GPUs of a new server were in a random order**, the one in which Proxmox lists the mappings.
- **A GPU create could be refused while another node had free cards**, and two creates could choose a node on the same
  free cards: the node was picked before the cards, under another lock.
- **A server made from an image of a GPU server asked for that server's GPUs**, whatever its flavor and quota. It now drops
  the image's `hostpciN` and `numaN`.
- **A resize to a flavor with other GPUs changed the flavor and not the GPUs.** It is refused with 409 before the disk grows.
- **A server lost GPUs in billing and quota when one of its mappings left `gpus`** and another was still there. It now
  counts up to the number in its `g-<model>x<n>` tag, never more than its passed-through devices, and
  under the model's present name when it was renamed in `gpus` since. The same goes for a resize and for the GPU quota of
  a restore (`gpuDevs` in `internal/cloud/pve/gpu.go`).
- **A rollback or restore could bring back a GPU that another server has by now.** It is refused with 409.
- **A server lost its GPUs to other creates while a backup was restored, and for good when the restore failed.** Proxmox
  leaves its config without devices for that time. They are now held for the server until its config names them again, or
  it is deleted (`holdGPUsBack` in `internal/platform/project/cloud_quota_reserve_pve.go`).
- A card that two mappings name, or that a VM holds by its address, counts as taken. A mapping used on one node no longer
  blocks the card it stands for on another. This also goes for a mapping that `gpus` no longer has and a server still uses.
- A GPU node that does not answer no longer fails creates on the others, and is asked at most once, for 10 seconds.
- The GPU alias in `config.gpus` is compared like the flavor's, whatever its case and underscores.
