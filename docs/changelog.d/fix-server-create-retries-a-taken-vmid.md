### Fixed

- **Creating several servers at once no longer leaves one in ERROR when two of them were given the same VM id**
  (#1152, closes #1135, `internal/cloud/pve/write.go`, `docs/cloud-integration.md`). Proxmox could accept both clones
  and fail the second one's task because the first held the id. Only a clone refused at once was asked for again; now
  such a clone is made again under a fresh id too, and the server stays in BUILD meanwhile. A rebuild does the same.
  A clone that fails for any other reason still ends the create.
