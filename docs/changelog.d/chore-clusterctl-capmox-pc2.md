### Changed

- **The platform BOM and the installer name the Cluster API provider for Proxmox `proxcloud-capmox` `v0.9.2-pc.2`**, the
  build that compares a VM with its machine before it deletes it. An upgrade of a managed platform changes the image on
  the seed and on the platform cluster, before any machine is replaced or removed; no machine and no tenant pod restarts for
  it. `proxcloud-clusterctl` `v1.14.4-3` installs the same image on a new platform; the BOM names it as `pending` until its
  tag publishes it.
