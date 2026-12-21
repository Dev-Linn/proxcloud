### Upgrade notes

- **A server power action on Proxmox answers when Proxmox accepts the task, not when the power change is over**
  (#1044, [api.md](docs/api.md)). A `START`, `STOP`, `REBOOT` or `HARDREBOOT` on a Proxmox server answers `200` as soon
  as the task is accepted (within about a second); a soft stop still lets the guest take up to 60 seconds and a soft
  reboot waits for the guest, both in the background. A client that expected a soft `REBOOT` to answer `409` after about
  60 seconds of an unresponsive guest now gets `200` at acceptance and the failure on the server's row
  (`data.server.fault.message`), which the next power action clears. **Before going back to an earlier release**, let
  the pending power task jobs end: `GET /api/v1/admin/durable-jobs` shows no `pve.server.power/v1` job pending or
  running (each lasts at most 20 minutes after its request).

### Changed

- **Proxmox server power actions answer at task acceptance and follow the task in a background job** (#1044,
  `internal/cloud/pve/write.go`, `internal/platform/project/cloud_writes_pve.go`, `cloud_server_power_job.go`,
  `internal/durablejobs/store.go`, `docs/api.md`, `docs/cloud-integration.md`, `docs/durable-jobs.md`). `PowerAction`
  now returns the UPID of the task Proxmox accepted; every refusal Proxmox answers synchronously (the server is not
  running, its host is down, a lock timeout, a provider error) keeps its status at the call. The request clears the
  row's last power fault, refreshes the row, answers and queues `pve.server.power/v1` (key = the UPID); a runner
  (`ServerPowerRunner`, always on) waits for the task and, for a Protected (HA) server, for the VM to reach the state,
  refreshes the row when it ends, and on a failed task writes `data.server.fault.message` with the tenant-facing reason
  (the former 409 words for a timeout, busy for a lock, a general message otherwise; Proxmox's own exit status is
  logged, never shown on the row). The row records the accepted task's digest (`powerTask`, `pve.UPID.Digest`: the
  digest, never the UPID, which names the node and the PVE user), so a fault and a refresh land only for the last
  accepted task: a task an older action left behind cannot write over a newer action. A sync
  (`MergeCached`), a per-minute sample and a refresh after an action carry the fault over until the next power action
  that Proxmox takes. The MCP tool `server_action` describes the new timing. A job whose task cannot be read for 20 minutes marks
  the row's outcome unknown. Without the job store (tools, tests) the request waits for the task and keeps the old 409
  on a timeout. Tested against a fake cluster (`TestPowerActionReturnsAtAcceptance`, `TestFollowPowerTask`,
  `TestUPIDDigest`, `TestServerPowerActionAnswersAtAcceptanceAndJobShowsFailure`,
  `TestServerPowerActionTaskWriteFailureFallsBackToTheRequest`, `TestServerPowerActionStaleFaultIsIgnored`,
  `TestServerPowerActionUnreadableTaskPastLifetimeWritesOutcomeUnknown`); not run on a lab.
