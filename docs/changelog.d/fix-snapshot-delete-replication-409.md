### Fixed

- **Proxmox: deleting a snapshot of a server that waits for its copy answers `409` and says so** (#1264,
  `internal/cloud/pve/snapshot.go`, `docs/cloud-integration.md`). On a protected server with replication, Proxmox
  refuses to delete a snapshot until the copy to the second node has run, and while the copy runs. The answer was `502`
  "The compute backend is unavailable". Both are now `409` "Snapshot ... cannot be deleted until the server's next copy
  to the second node is done. See Protection for its state". When the server has no replication job, or one that is
  being removed (protection was just turned off), the same refusals answer `409` "The server is busy with another
  operation. Try again in a moment". The snapshot is not changed by a refused delete. This holds for the API, the
  customer console and the MCP tool `delete_server_snapshot`. The refusal before the first copy was seen on a site; the
  one while the copy runs is read from Proxmox's source. Both answers are checked against a fake Proxmox API only
  (`TestDeleteServerSnapshotNeededByReplication`, `TestCustomerConsoleAcceptanceDefects`).
