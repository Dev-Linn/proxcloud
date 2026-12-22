## 2026-12-22: a clone whose task lost its vmid is made again (#NNNN, closes #1135, no new element)

**What changed:** no container or relation; one behaviour change in a component.

- Proxmox servers (`internal/cloud/pve/write.go`): when the task of an accepted clone ends because another create has
  the vmid (`vmidTaken`: the lock of that vmid, or its VM or config is there), `CreateServer` and `cloneRetry` ask for
  a fresh vmid and clone again, with the wait of `retryClone` and within the create's 15 minutes.
  `CreateServerReq.Cloned` runs with 0 first, so the job's record names no vmid of another create.
- Diagrams: `c4-code.md` sequence (a) (the retry after a failed clone task).
- Tests: `building_test.go`, `rebuild_test.go`, `cloud_server_job_pve_integration_test.go` (its new test is in the
  project integration list of `test.yml`). Docs: `docs/cloud-integration.md`.

**Why:** `/cluster/nextid` reserves nothing. Two creates that got the same number were both accepted, and only the
second one's task found out, which ended that create in ERROR. The retry covered a refused request only.
