## 2026-12-22: the portal asks for the newest version once a day

**What changed:** a new external system, the update receiver (`update-receiver/`, a Go program with a SQLite
database on the project's own cluster), and one call to it from the API (`internal/updatecheck`, started by
`cmd/api/main.go`). The table `updateCheck` holds one row: the installation's random id, the switch and the time of the next request. Every replica looks every 10 minutes; the
scheduler's lock and one `UPDATE … WHERE next_at <= clock_timestamp()` let one of them ask. `GET` and
`PUT /api/v1/admin/update-check` serve the operator console. Each release has its own signing
key, HMAC of a master key and the version: `update_check_key.py` derives it on a release tag, it enters `deploy/Dockerfile`
as a build secret, and `internal/updatecheck/maskkey` writes it masked into the source before the compile. The receiver
derives the same key. It counts an id from its second day on and keeps jumps of new ids apart. It keeps one row per
installation and day for 90 days, and sends those of counted installations to PostHog (EU cloud) under the hash of the id.
The receiver is shared with the project's other apps: the app is in the path (`/v1/proxcloud/check`), each app has a master
key of its own, and every row carries its app.

**Why:** operators did not learn that a newer version exists, and the project did not know how many installations run. The
request carries nothing about the site, waits 24 hours after the first start and can be turned off
([docs/update-check.md](../../update-check.md)). It does not use the scheduler's cron, which is off by default.
