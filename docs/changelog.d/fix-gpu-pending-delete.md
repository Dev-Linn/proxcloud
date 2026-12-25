### Fixed

- **A GPU removed from a running server by hand in Proxmox stays counted as in use until the server stops**
  (`internal/cloud/pve/gputopology.go`, `internal/platform/admin/cloudadmin.go`,
  `web/admin/src/pages/system/CloudProviderDetailPage.tsx`). `GPUCards` now reads both the current (`current=1`) and
  pending-applied (`current=0`) VM configurations so a card that either names is not handed out to another server.
  On the operator console's GPU cards table, a card held only by the running configuration is labeled
  "in use until the server stops" and its problem entry names the server and how to clear it. A server that is off holds
  no card its configuration no longer has. A resize is refused while the GPUs of the server have a pending change.
- **A pending deletion of a non-disk device no longer makes a project's inventory unreadable or blocks deleting that server**
  (`internal/cloud/pve/vm_inventory_data.go`, `internal/cloud/pve/vm_inventory.go`,
  `internal/cloud/pve/holder_operation.go`). Pending deletions on non-disk devices such as `hostpciN` are allowed by
  the strict current-config readers while keeping the live current configuration, and pending changes that still block
  inventory verification now name the server and how to clear them on the provider's page.
