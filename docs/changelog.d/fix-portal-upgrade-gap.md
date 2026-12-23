### Changed

- **`proxcloud-up.sh upgrade` warns before it stops running work** (#1179). A server that is being created when the API
  stops is interrupted, and the new release takes it up again unless it was on its last try. A rebuild, an image or a load
  balancer that is being made holds the stop for up to 16 minutes. The warning comes before the backup, with the number of
  servers being created at that moment. `upgrade` does not ask, and goes on.

### Fixed

- **The API is back sooner after an upgrade of a Compose install** (#1179). A new API container was asked for its
  readiness only every 5 seconds. With Docker Engine 25.0 or later it is now asked every second during its first minute;
  a container that needs longer is asked every 5 seconds from then on. Measured on one machine with an API built from
  source, five replacements each: 2.5 to 3.8 seconds away instead of 5.7 to 6.5. With an older Docker Engine nothing changes.
- **Sandboxes and functions: a request that needs a wake while the portal restarts is told to try again** (#1179).
  `sandbox-proxy` took the 404 of the proxy in front of the portal for the portal's own answer: a paused sandbox or a
  function without an instance was "not found", for 10 seconds. It now answers `503` with `Retry-After` and asks again at
  the next request. A platform gets this with the next `proxcloud-sandbox` chart that pins a newer proxy image; this
  change does not move that pin.
