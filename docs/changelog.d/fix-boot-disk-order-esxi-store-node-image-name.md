### Upgrade notes

- **Look at servers that ProxCloud did not create**, for example a VM made by hand in Proxmox and moved into a
  project's pool. The boot disk is now the disk the VM boots from, not the one on `scsi0` or `virtio0`. For servers
  made from ProxCloud's images nothing changes: they boot from `scsi0`. For a VM made by hand the next sync can change
  the `bootable` mark of its volumes, and a price rule that filters on `bootable` follows it. The upgrade itself touches
  no disk.
- **A VM made by hand whose only disk is on `sata0` or `ide0`:** that disk is now its boot disk. It cannot be detached,
  and it goes with the server when the server is deleted. Before, it was kept as a detached volume.
- **A VM made by hand whose boot order names none of its disks** (it boots over the network) has no boot disk. Its disks
  are kept when the server is deleted with its volumes kept, and a rebuild or a resize to a flavor with a disk is
  refused. If one of the disks is its system disk, add it to the boot order in Proxmox. The same goes
  for a server from a template of your own whose rebuild failed on an earlier version: that version put the disk back and
  not its place in the order.
- **An `importStorage` that names an ESXi host** stops being accepted for template and image imports. Every import to
  it failed before as well. **Test connection** with all checks says so (`import-store`): choose another store in
  **Platform setup → Storage**.

### Fixed

- **The boot disk of a server is read from its boot order** (`internal/cloud/pve/service.go`, `volume.go`,
  `write.go`). Detach, resize, rebuild, the volume list and "keep the volumes" of a server delete went by the slot's
  name. On a VM that boots from `sata0` and has a data disk on `scsi0`, a rebuild replaced the data disk, a resize
  grew it, a delete of the server destroyed it, and the real boot disk could be detached. A data disk on `virtio0` of
  a server that boots from `scsi0` can now be detached, and is kept when the server is deleted, with its name and its
  bill item.
- **A rebuild stops when the server's boot disk was changed in Proxmox while the new disk was copied**
  (`internal/cloud/pve/write.go`). A rebuild that fails also puts the old disk back into the boot order.
- **A restore no longer destroys a boot disk that its backup left out** (`internal/cloud/pve/backup.go`). A boot disk
  with `backup=0` passed the check, because the backup's configuration still names its slot.
- **The CD with a server's start-up data never takes the slot of a disk** (`internal/cloud/pve/seed.go`). It went to
  `ide2`, also when a disk of a VM made by hand was there.
- **An ESXi host attached to Proxmox as a storage is not offered as an import store**
  (`internal/cloud/pve/capability.go`, `internal/platform/admin/pveadmin.go`,
  `web/admin/src/pages/setup/NetworkStorage.tsx`, `installer/filter_plugins/proxcloud.py`). Proxmox lists it with
  `import` content, but only reads VMs from it, so an upload to it fails. **Platform setup**, **Template updates**,
  the settings and checks of a managed-services install and the store the installer picks by itself leave it out, and
  the customer console offers no image import when it is the import store.
- **Platform setup** proposes the `pvesm set … --content …,import` command only for a store that holds files. For a ZFS,
  LVM or Ceph RBD store Proxmox refuses it; the page now says that a file store is needed.
- **An imported Kubernetes node image is matched by its whole OS name** (`internal/templateupdates/lifecycle.go`,
  `service.go`). An image of an OS named `ubuntu-2604-<variant>` would have counted as one of `ubuntu-2604`: as the
  newest, in the provider's `versions` line, and as the image that is left when the last one is withdrawn. No image
  with such a name is published yet, and the images already imported keep their place.
