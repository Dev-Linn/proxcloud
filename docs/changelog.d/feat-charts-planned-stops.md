### Upgrade notes

- **MariaDB: the `app` user loses one right with database chart 0.6.2**, `READ ONLY ADMIN`; on MariaDB 10.6 also `SUPER`,
  which contains it there. It keeps every other global right and may still create databases and users. It can no longer
  give the lost right to others. On 10.6 a `SET GLOBAL` that needs `SUPER` is refused: set parameters in the console. A
  user that a customer gave all global rights keeps them; revoke `READ ONLY ADMIN` from it, or its writes can be lost
  during a switchover.

### Changed

- **PostgreSQL and FerretDB databases with several instances restart through a switchover** (#1179, `database-cluster`
  0.6.2). The replicas are updated first; then the old primary shuts down and an updated replica takes over. Nobody can
  write in between, 4 to 9 seconds in a test, and up to 14 with backups. Before, the primary restarted in place and nobody could write until it
  was back. Turning backups on still restarts it in place. Taking the chart restarts neither of the two.
- **`database-cluster` 0.6.2 reads `scheduling.antiAffinity`**: `required`, as before and the default, or `preferred`, with
  which instances share a machine when a site has no other. They then stop together with that machine.
- **Fewer requests to the API of a customer cluster fail when an API server is replaced** (#1179, `proxmox-kamaji-cluster`
  0.2.0). It serves for 10 more seconds while the load balancer takes it out. Under load a few can still fail (2 of 6,553
  in a test), also with `503` on a connection that was already open: a client must try again. A control plane of several replicas is
  spread over the machines where it can be, and a drain takes one replica at a time.
- **The S3 gateway finishes what it holds when a pod is replaced** (#1179, `proxcloud-services-gateway` 0.3.3): new
  connections go to the other pod for 5 seconds before it closes, and an upload or download has up to 295 seconds more
  instead of 30.
- **Sandbox chart 0.2.7 carries the newer `sandbox-proxy`**, which tells a caller to try again while the portal restarts
  (#1179).

### Fixed

- **MariaDB with several instances: writes on the old primary during a switchover are refused instead of lost** (#1179,
  `database-cluster` 0.6.2). The application's user could write on a server that was already read-only. The update also
  replaces the database's proxies after the change, so that no open connection keeps the old right.
