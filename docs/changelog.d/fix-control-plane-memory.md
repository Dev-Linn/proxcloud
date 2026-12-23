### Upgrade notes

- **The platform upgrade needs 6 GiB of memory in each control plane machine of the platform cluster.** It is refused with less, and the
  presets gave 4 GiB before this release. **Upgrade the portal first**: a 0.16 portal does not wait for resized machines. Then raise the memory in
  step 1, save, and press **Apply this release** on the installed release, before the platform upgrade
  ([how](docs/managed-services.md#how-to-upgrade)). Add the `kamaji` machines you need in the same apply. The Proxmox node needs memory for one
  more machine of the new size.
- **That apply cuts connections once; choose a quiet hour.** On two test sites (4 to 6 GiB, `kamaji` from one to three machines) connections to customer
  APIs and databases were cut or refused for about 10 seconds, and webhooks and metrics of clusters with one worker were away for about 30.
  With one control plane machine the platform's own API is away for about a minute. The upgrade after it failed no API request and no database query.

### Fixed

- **An upgrade no longer starts on a control plane that has no memory for it** (#1179). While Cilium moved, a control plane machine of 4 GiB on a test site
  stopped answering and did not recover, and every customer API behind it was away. The plan has the row
  `controlPlane.memory`, the run is refused with the same text, and memory that is saved and not applied does not count.
- **An upgrade no longer starts with a change of machines that no apply has made**: another size, boot store, node image (also
  its mode), sandbox DNS or Proxmox node of a node group. It stopped in stage 7 after the record said that it had started. The plan and stage 1 now name the group and both sizes
  (`unexpected_rollout`). More machines on the nodes a group runs on still come with the upgrade.

### Changed

- **New platforms get a control plane of 6 GiB**: both presets, the form and the installer's `services.control_plane` (4 GiB before).
  The Check warns below that (`control-plane-memory`). Saved installations keep their size, and so does a services cluster that the
  installer built with 4 GiB.
