## 2026-12-23: a restarting portal is no "not found" for sandbox-proxy, and is back sooner on Compose (no new element)

**What changed**
- `sandbox-proxy` (`internal/sandboxproxy/wake.go`) reads a 404 of the two wake routes as the portal's answer only when it
  carries the portal's whole error envelope. Any other 404 is answered `503` with `Retry-After` and is not remembered.
- The API image (`deploy/Dockerfile`) has a `HEALTHCHECK` that asks for its readiness every second during the first minute.
  The Compose stack takes those start settings from the image, so its file stays readable for every Docker version it
  supports; an Engine before 25.0 ignores them. Kubernetes ignores the instruction.
- `proxcloud-up.sh upgrade` reads the number of running server create jobs from `durable_job` for a warning before it
  takes the backup.

**Why:** Traefik answers 404 while the API's container is replaced. A paused sandbox or a function without an instance was
then "not found" for 10 seconds, and most of the time the API was away was the wait for the first health check (#1179).

**Diagrams updated:** none; no container, call or credential changed.
