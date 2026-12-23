### Fixed

- **Removing a cluster's machine can no longer destroy another server that got its VM number.** The Cluster API
  provider for Proxmox deletes a VM by its number and repeats that every ten seconds until the VM is gone. Proxmox gives
  a freed number to the next VM, so a server or a machine created in that moment, in a pool the provider's token
  reaches, was stopped and destroyed. `proxcloud-capmox` `v0.9.2-pc.2` (`deploy/capmox`) compares the VM's SMBIOS UUID
  with the machine's before each delete, or its name for a machine that has no UUID recorded yet, and leaves another VM alone. It sends no
  second delete while Proxmox still runs a task on the VM, and compares once more on its last read before the stop and
  the delete, so the number cannot change hands between the check and the delete. It also refuses to delete VM 9999,
  whose number the disks of the storage driver carry, and it finishes the removal when the number went to a VM of
  another project, which the token may not read: until now such a machine stayed in deletion, with its address, for as
  long as that VM existed.
