## 2026-12-22: a clone whose task lost its vmid is made again (#1152, closes #1135, no new element)

**What changed:** no container or relation; two behaviour changes in components.

- Proxmox servers (`internal/cloud/pve/write.go`; the comment of `NextID` in `internal/cloud/pve/cluster.go`): when the
  task of an accepted clone ends because another VM has the vmid (`vmidTaken`), `cloneRetry`, now the one clone loop of
  `CreateServer` and `RebuildServer`, asks for a fresh vmid and clones again, with the wait of `retryClone` and within
  the 15 minutes of either.
- Server create job (`internal/platform/project/cloud_server_job_pve.go`): the record (`pveServerBuild`) also keeps the
  VM's SMBIOS uuid, written once the clone's task is done, and the build name it was written for. `ResumedServer` takes
  the VM of that uuid only. A build an earlier release ran has no uuid of its own and is resumed by name and tag as
  before. `pveQueuedServers` counts a create until its own VM is listed with its created stamp and spread
  group, so one that lost its vmid still counts (the listed size can lag the stamp by one status round).
- Diagrams: `c4-code.md` sequence (a) (the clone loop, both checkpoints, what a resumed run takes).
- Tests: `building_test.go`, `rebuild_test.go`, `resume_test.go`, `cloud_server_job_pve_integration_test.go` (its new
  test is in the project integration list of `.github/workflows/test.yml`). Docs: `docs/cloud-integration.md`,
  `docs/durable-jobs.md`, `docs/changelog.d/fix-server-create-retries-a-taken-vmid.md`.

**Why:** `/cluster/nextid` reserves nothing. Two creates that got the same number were both accepted, and only the
second one's task found out, which ended that create in ERROR. The retry covered a refused request only. The record
named the number from the moment it was accepted, so a run stopped before its task ended could later take the other
create's VM.
