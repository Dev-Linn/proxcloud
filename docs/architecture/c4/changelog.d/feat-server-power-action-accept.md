## 2026-12-21: Server power actions answer at Proxmox task acceptance (#1044)

**What changed**
- New durable job kind `pve.server.power/v1` (`internal/durablejobs/store.go`, external, never replayed) and its
  runner `project.ServerPowerRunner` (`internal/platform/project/cloud_server_power_job.go`), wired always on in
  `cmd/api/main.go` (4 workers). `pve.Service.PowerAction` returns the task's UPID instead of waiting for it;
  `pve.Service.FollowPowerTask` waits for the task (and for an HA-managed VM to reach the state, `waitHAPower`) and
  maps a failed task to a tenant-facing fault (`powerTaskFault`). `pveAction` answers `200` at acceptance and queues the
  job with key = the UPID. The job writes a failed task as `data.server.fault.message` on the server row
  (`cloud.Repo.SetServerFault`, by id and only while the row still carries that task's digest, `powerTask`, recorded
  by `cloud.Repo.SetPowerTask` when a power action goes through and replacing the last fault) and refreshes the row
  when the task ends. `pve.FollowPowerTask` logs the provider's raw exit status; the row gets the sanitized fault. `pve.CarryServerFault` keeps the fault over a sync (`ServerSyncProvider.MergeCached`), a sample (`sampledData`)
  and a refresh (`KeepRowIdentity`). `pve.Client.WaitTask` returns a typed `TaskFailedError` for a failed task.

**Why**
- A soft stop or reboot held the HTTP request for up to about 65 seconds until the Proxmox task ended (issue #663,
  item 3 / #1044). Proxmox tells the tenant at acceptance (the UPID exists); the row shows the outcome through the
  existing refresh and sync, and a failure now shows on the row instead of only in the request's answer.

**Diagrams updated:** none; same components, routes and flows as the server create job (#591) — the new job kind is a
behaviour detail of the Project cloud handlers row (`c3-components.md`).

**Not verified:** on a lab. `TestPowerActionReturnsAtAcceptance`, `TestFollowPowerTask`, `TestFollowPowerTaskWaitsForHA`,
`TestCarryServerFault`, `TestServerSyncCarriesPowerFault` and
`TestServerPowerActionAnswersAtAcceptanceAndJobShowsFailure`, `TestServerPowerActionStaleFaultIsIgnored`,
`TestServerPowerActionTaskWriteFailureFallsBackToTheRequest`,
`TestServerPowerActionUnreadableTaskPastLifetimeWritesOutcomeUnknown` run against a fake cluster and a real database.
