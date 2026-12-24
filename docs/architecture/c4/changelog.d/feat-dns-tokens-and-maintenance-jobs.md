## 2026-12-25: DNS tokens, and a scheduler for upkeep that does not bill

**What changed**
- New external system "Cloudflare DNS API" (c1-context.md). The API calls it at one fixed address with a token a project or
  the site stored; no provider with an address of the customer's choice is offered.
- New component "DNS tokens", `internal/cloud/dnsnames/{credentials,cloudflare,routes}.go`: collection `dnsCredential`, the
  token sealed with the portal's key and bound to owner and row. The gates are `internal/platform/project/cloud_dns_credentials.go`
  (`api_access` for everything but the list) and `internal/platform/admin/dnscredentials.go` (owner `site`).
- "Scheduler and durable workers": a second scheduler (`registerMaintenance`, `startTimers`, `drainTimers` in `cmd/api/main.go`)
  with a switch of its own, on by default. First job: `dnsTokenCleanup`.

**Why**
- The scheduler is off after an install because it starts billing, so nothing that every site needs could be a scheduled job.
- A test record is stored before it is written and removed by its exact value, so that a crash in a check leaves nothing
  unknown in somebody's domain. No database lock or connection is held while Cloudflare is asked; a claim in the row, which ends
  by itself after two minutes of database time, keeps two checks apart; every write names its claim, so a run that was
  stopped for longer cannot undo what came after it.
- The row is all that names a test record at the provider, so a project's teardown removes the record and then the row
  before the project is `DELETED`, and is tried again when either fails (a record that cannot be removed: a day at most).

**Diagrams updated:** c1-context.md; c2-containers.md (row "Scheduler and durable workers"); c3-components.md (row "DNS tokens")
