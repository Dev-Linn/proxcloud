### Fixed

- **Creating several servers at once no longer leaves one in ERROR when two of them were given the same VM id**
  (#1152, closes #1135, `internal/cloud/pve/write.go`, `internal/cloud/pve/cluster.go`,
  `internal/platform/project/cloud_server_job_pve.go`, `internal/cloud/pve/building_test.go`,
  `internal/cloud/pve/rebuild_test.go`, `internal/cloud/pve/resume_test.go`,
  `internal/platform/project/cloud_server_job_pve_integration_test.go`, `.github/workflows/test.yml`,
  `docs/cloud-integration.md`, `docs/durable-jobs.md`, `docs/architecture/c4/c4-code.md`). Proxmox could accept both
  clones and fail the second one's task because the first had the id. Only a clone refused at once was asked for
  again; now such a clone is made again under a fresh id too, and the server stays in BUILD meanwhile. A rebuild does
  the same. A clone that fails for any other reason still ends the create.
- **A create resumed after a restart no longer takes another create's server** (#1152, refs #1135, the files above).
  When both servers had the same name in one project and had been given the same VM id, the resumed create could end
  with the other one's server. It now takes only the VM whose SMBIOS uuid it recorded.
