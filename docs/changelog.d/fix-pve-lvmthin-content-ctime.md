### Upgrade notes

- **On LVM or LVM-thin, the release of a deleted cluster that was stuck on its block volumes goes on after the upgrade
  and deletes them** (#1268), `Retain` PersistentVolumes included, and its volumes on other stores (ZFS, NFS, Ceph) too:
  the release stopped at the first volume it could not delete, and now deletes the rest as well. **A disk of such a
  cluster that somebody attached to another VM by hand is deleted too: attaching it is not enough, copy it.** The
  release goes by the portal's own list and does not look which VM a disk is attached to. While that VM runs, Proxmox
  may refuse, which only delays it: the release tries again. If you want to keep data of such a cluster, before the
  upgrade:
  1. without the job scheduler (the default), press **Sync** on the page of every project that had a Kubernetes cluster.
     It brings the two lists of step 2 up to date and releases no cluster; a project that is not enabled is skipped.
     "Project synced" does not prove it: if the API log then has `syncjob: provider visibility unverified`,
     `syncjob: build pve client` or `syncjob: reconcile pve` with the project's id, its volume list may be old. Clear
     the cause that the line names (a server locked by a running backup, for example) and press **Sync** again. Do not
     start a full provider sync for this: it tries every stuck release again and can delete volumes on the other stores;
  2. compare `GET /api/v1/admin/cloud-resource?type=VOLUME` with
     `GET /api/v1/admin/cloud-resource?type=KUBERNETES_CLUSTER`. A volume whose `data.volume.k8sCluster` is not the
     `externalId` of any cluster belongs to a deleted one. Write down its own `externalId` (`<store>:<disk>`) and
     `data.volume.availability_zone` (the node). Volumes whose creation was never confirmed, and those of a project that
     is being deleted or no longer exists, can be missing;
  3. check the list against the stores: run `pvesm list <store> --vmid 9999` as root, for each store that clusters use,
     on every node that has it. Every volume of a cluster is there as `vm-9999-pvc-<uuid>`. A disk that the list of step
     2 does not have was missed there, or is not a customer cluster's: the platform's own volumes have such names too,
     so do not delete one because of this;
  4. search the API log for the disks that step 3 leaves open: `syncjob: kamaji orphan sweep` (from a full provider
     sync), `kamaji: release of a deleted cluster, will retry` (in the first 24 hours after the deletion) or
     `teardown: kamaji orphan finalize` (from the deletion of a project), with `csigw: delete <volume>` and `ctime` in
     the error. It names only the first volume that failed: write that one down too. No line does not mean no such
     cluster: a full sync that never ran wrote none, and it skips a disabled Kubernetes provider;
  5. copy what you still need off every one of these volumes, on every store, also off one that is attached to another
     VM. Copy a disk you cannot place, too.

  After the upgrade the release job deletes them in the first 24 hours after the cluster's deletion, later the next
  full provider sync does, or the deletion of the project. Without the job scheduler, start that sync with `POST
  /api/v1/admin/job/external-service/sync` and wait for its `202`: a call that is cut off, by a proxy's timeout for
  example, stops the sync. That sync skips a disabled Kubernetes provider until you enable it; the release job and the
  deletion of a project do not, so disabling the provider does not keep the volumes. The `202` does not say that every
  cluster was released: one that failed is in the log again, as in step 4. Before each disk it deletes, the API log has
  a line `csi gateway: deleting a disk of a deleted cluster` (level `INFO`, so not with `logging.level.root` at
  `WARN` or `ERROR`) with `cluster`, `project` and `volume`; a disk that Proxmox refused has it again at the next try.
  It is done when `pvesm list` as in step 3 no longer shows the disks you wrote down; one you could not place may be the
  platform's and stay. The list of step 2 does not prove it: for a project that is being deleted it can be empty while
  the disks still exist. Read from the code, not run on an installation; the string was seen on LVM-thin, and plain LVM
  sends it by Proxmox's source.
- **Bills for clusters' block volumes on LVM or LVM-thin can change with the first provider sync after the upgrade**
  (#1268), because the portal can compare them with the store again. The volumes of a cluster whose release was stuck
  were billed until now, except those whose creation or deletion was not finished, and so was a volume whose disk is
  gone. A missing disk stops being billed at the first sync, and a stuck cluster's volumes at the first sync after their
  deletion (without the job scheduler, start two full syncs). Nothing is credited. A volume whose creation was never
  confirmed, but whose disk exists, is billed from its creation, at most from the start of the current billing month. A
  volume whose recorded size is wrong is billed at the size Proxmox reports from then on. With a monthly price, a larger
  size is billed for the whole current month, or from the volume's creation if that was in this month. Read from the
  code, not run on an installation.

### Fixed

- **The content of an LVM-thin store can be read** (#1268, `internal/cloud/pve/storage.go`). Proxmox VE sends the
  creation time of such a volume as a string, and one such row made the portal refuse the whole list. The platform's
  Check then warned that the content of the boot store "could not be listed" and did not name the other VMs' disks on
  it. Everything else that lists a store's content through the same call reads the string too, among it the deletion of
  a cluster's block volumes, the check of the billed block volumes against the store, the platform's Remove and the
  deletion of a withdrawn template.
