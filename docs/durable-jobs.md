# PostgreSQL durable native billing jobs and transactional enqueue

## Scope and choice

This runtime replaces RabbitMQ for **native billing dispatch and an isolated
selftest only**. Mail/invite delivery is still best-effort and is NOT a durable
outbox until a separate integration wires its business commits and SMTP handler.
SSE is pod-local and this queue is not a broadcast/event-stream substitute.
Deployment broker removal is a separate migration; this PR does not remove live
queues, charts, installer resources, containers or PVCs.

A small internal `durablejobs` module uses existing pgx v5 and pgdoc, with just two
fixed versioned job kinds. River v0.26.0 and v0.44.0 were inspected (the latter is
Go 1.25 compatible, MPL-2.0 core). Their `JobSetStateIfRunningMany` SQL and executor
completion/retry paths check id/running state, not an expected worker acquisition
and unexpired lease; a superseded worker can finalize a newer attempt. Fencing
only the business callback would not fence River's later completion/rescue. Rather
than fork/trigger another engine, this narrow DB-only financial path uses explicit
owner UUID + epoch + DB-clock CAS. No new Go toolchain, broker or dependency added.

## Safety contract

- All claims, renewals, retries, ACKs, replay authorization, receipts, pricing,
  profile locks, and current business data read/write use `PROXCLOUD_DB_URL` on
  **PRIMARY**. `pgdoc.Connect` validates recovery/read-only on every new connection
  and fails startup before DDL/workers on a standby or read-only session.
- Each API starts two workers by default (`PROXCLOUD_JOBS_WORKER_CONCURRENCY`,
  1..16). The scheduler remains OFF by default; workers process only accepted jobs.
  Poll defaults to 1s with empty/error jitter; lease defaults to 1m (10s..10m).
  SQL-only handler transactions have a 3/4-lease context deadline; final DB-clock
  expiry CAS rolls back even if a handler finishes after its lease. Claim recovery
  and bounded attempts cover a process crash. Renewal cannot resurrect an expired
  owner; row-lock waits are followed by a fresh database time check.
- A billing payload is `{version:1,profileId,timeUnit,cycleAt}`. Key = profile +
  cadence + ORIGINAL canonical UTC cutoff; it never uses processing time. Queue
  dedup does not replace payloads. Worker decoding rejects unknown fields/kinds,
  altered identity and malformed cadences. No arbitrary code/commands are jobs.
- The whole profile's **all service** mutations, receipt, and ordinary queue ACK
  are one primary transaction joining pgdoc `WithTx` under the existing profile
  money lock. Callback effects are database/pure math only. Transient config/read
  errors are propagated, not turned into an empty successful financial receipt.
- The independent `billingChargeReceipt` survives queue retention and protects a
  committed business write followed by a crash before ACK. Watermarks never rewind;
  deletion intervals and monthly engine clock honor the original cutoff.
- Current cache/price attributes are resolved at execution time. This is NOT a
  historical pricing/resource snapshot/replay system. Missing intervals require
  reconciliation. No external HTTP, SMTP, card or cloud exactly-once claim.
- SENT/PAID cycles never reopen and closing work cannot silently acknowledge a
  missing nonempty bill of a cycle that a pass inside it charged (it has a receipt).
  Such work returns reconciliation errors and eventually becomes visible dead
  letters with no receipt/ACK. A cycle no pass inside it charged never had a bill:
  its closing work has nothing to close, logs it and succeeds (the cycle is not
  billed, as if the scheduler started after it). Invoice issuance under the same
  primary profile lock defers on pending/running/dead jobs for that original cycle.
  A producer that arrives only after issuance is rejected by the issued-cycle guard;
  manual reconciliation, not implicit invoice mutation, is required.
- External billing keeps its previous HTTP behavior and does not silently fall
  back to native or get new automatic external retries. External workers claim only
  selftests; native backlog stays pending/unclaimed. Drain/reconcile before changing
  providers; never run mixed native/external producer configurations.

## Transactional outbox primitive

Prepare schema before serving. Inside a business transaction:

```go
err := db.WithTx(ctx, func(tc context.Context) error {
    if _, err := db.C("business").InsertOne(tc, business); err != nil { return err }
    _, err := jobs.EnqueueTx(tc, durablejobs.Selftest, key, payload, 3)
    return err
})
```

`EnqueueTx` REQUIRES the same DB's transaction context, never calls `Pool.Begin`
behind the business write. `db.Tx(tc)` is a controlled raw-pgx bridge and must not
be committed/rolled back by callers. Wrong-DB contexts are rejected at **every**
pgdoc SQL boundary (including reads and advisory locks), not silently redirected
or downgraded to another pool. Rollback gives no job and no business mutation;
commit makes both durable. The first phase proves this primitive, not mail wiring.

## External-effect kinds

These kinds do external I/O and are never registered on the DB-only `Worker`. Each
is claimed by a dedicated runner that renews its lease and commits every step through
`Store.Checkpoint`: `templateupdate.vm/v1` and `templateupdate.smoke/v1` (one runner,
docs/template-updates.md §3 and §4), `templateupdate.sandbox/v1` (its own runner,
docs/template-updates.md §5) and `providerattach.run/v1`, the bulk attach of a provider
to existing projects (docs/cloud-integration.md "Attaching a provider to existing
projects"). Replay of any of them needs `admin:service:manage`. A dead bulk attach is
not replayed (`409`); its run's *Retry failed projects* starts a new run instead. A smoke
test is never replayed (`409`): a new one is started from Template updates. A template
import or sandbox mirror is replayed only when its receipt shows it died mid-flight.
`Store.ClaimDead` re-acquires dead jobs for cleanup only for the kinds with a dead-job
pass (`ClaimDeadKinds`: import, smoke, sandbox, server create — not the bulk attach).

`kamaji.release/v1` releases one deleted tenant Kubernetes cluster
(docs/managed-k8s.md, "Deletion and orphan finalization"). The cluster's delete queues
it, key `<provider id>/<cluster id>`. Its runner (`project.KamajiReleaseRunner`, always
on) looks whether the delete cascade is over and, when it is, revokes the cluster's
Proxmox token and releases its addresses, dataset and Secrets. A look that finds the
cascade running, or cannot ask, returns the job to `pending` through `Store.Defer`
(last result `cascade_running` or `release_failed`) without spending an attempt. It
keeps no receipts and does not renew its lease: one look is bounded to three quarters
of a 5-minute lease and every step may run twice. After 24 hours the job is `dead`
(`cascade_not_finished`) and is not replayed (`409`): the provider sync's sweep does
the same release.

`pve.server.create/v1` builds one Proxmox server whose create answered `202`
([api.md](api.md#a-server-create-answers-202-proxmox), `cloud_server_job_pve.go`). The
request queues it in the transaction that writes the server's row in `BUILD` and the
job's record (collection `pveServerBuild`: the checked plan, user data encrypted, the
password only as its hash), key = the row's first `externalId`. Its runner
(`project.ServerJobRunner`, always on, 8 builds at a time per process) renews a lease of
`PROXCLOUD_JOBS_LEASE_DURATION` every third of it while the build runs, and stops the
build when the lease is lost. Before each run it records the clone's build name, then
the vmid once PVE accepted the clone, and the VM's SMBIOS uuid once the clone's task is
done (`Store.Checkpoint`): an accepted vmid can still be another create's, so a server
is taken only by its uuid. A run that finds what a
stopped run left removes a clone still under its build name, with its address and seed
(`pve.Service.RemoveBuild`), and builds again, or takes a server that already has its
name (`pve.Service.ResumedServer`). A clone that is still locked (PVE goes on with a
clone whatever became of the process) returns the job to `pending` for 15 s through
`Store.Defer` (`clone_busy`), for up to an hour (`clone_left_busy`). At the end the row
moves to the vmid; a failed build leaves the row in `ERROR` (`build_failed`; an image
whose template is gone or changed since the request, or while a clone waited to be made
again, `image_gone`; a project that no longer exists, `project_gone`; a server of that name
under the vmid of a build an earlier release ran, which recorded no uuid to know it by,
`build_unproven`). Both release the quota reservation, which the request
set to last as long as the row may stay pending (24 hours). A store or provider that
cannot be read retries after 30 s and spends an attempt (10): the last one fails the
create. A run stops changing the cluster before another process may take its job: when
a renewal finds the lease lost, and two thirds of a lease after the last renewal that held,
even while a renewal hangs (each one gets a third of a lease). It leaves its clone and what
that holds (address, seed, egress record) to the next run. A process that stops
cancels its builds and waits, within the shutdown grace, for them to undo what they made;
their leases run out and another process resumes the jobs. A clone or a named server
on a node that is down is waited for like a locked clone (`clone_busy`), never built a
second time. A job that died without ending its create (`lease_expired` on its last
attempt) is ended by the runner's dead-job pass, once a lease: `Store.ClaimDead`, the
row in `ERROR`, the reservation, record and `Idempotency-Key` released, last result
`cleaned_up`. Never replayed (`409`): the tenant creates the server again.

`pve.server.power/v1` follows one Proxmox power task a server action answered at acceptance
([api.md](api.md), "Server power actions answer at acceptance", `cloud_server_power_job.go`). The request queues it
with key = the task's UPID, once Proxmox accepted the task; a refusal Proxmox answers at once never queues a job.
Its runner (`project.ServerPowerRunner`, always on, 4 workers per process) claims one job at a time with a 5-minute
lease (bounded to three quarters of it), waits for the task (`pve.Service.FollowPowerTask`, which for a Protected
server also waits for the VM to reach the state) and writes a failed task's reason on the server's row
(`data.server.fault.message`), while the row still carries that task's digest (`powerTask`, `pve.UPID.Digest`): a task an older action
left behind, or one a newer accepted action took over, does not put its failure on the row. A task that ended OK has
the row refreshed with the live state instead (unless a newer action's task took the row over). A look that cannot
read what it needs is returned to `pending` through `Store.Defer` (5 s), no attempt spent, for up to 20 minutes; its
`last_error` code is `task_unreadable` (the task's end could not be read), `provider_unreadable`/`provider_unavailable`
(the provider or its client) or `row_unreadable` (the row could not be written). Past the 20 minutes the job fails
with that code and the row says the outcome is not known (when it still carries this task), and the next sync shows
the real state. A provider that no longer exists fails the job at once (`provider_gone`). Never replayed (`409`): the
tenant runs the power action again. No dead-job pass: waiting spends none (`Defer`), a crash spends one of 10 attempts.

`certificate.issue/v1` is one try to get a certificate from an ACME authority such as Let's Encrypt (`internal/acme`).
**Nothing queues one yet, and the API does not start its runner.** Key = the id of the try's row in `certificateOrder`
([data-model.md](data-model.md)). `Engine.Start` writes row and job in the caller's transaction, `Engine.Run` works on
them with a lease that is renewed while the try runs.

What a try does outside is in its row before it is done: `startedAt`, each TXT value, and `finalizingAt` directly before the
order is finalized, the only step after which the authority makes a certificate. The step is refused when the lease is
lost. The new private key is in memory until the certificate is there; both are then handed to `Engine.Publish` in the
transaction that ends the try.

- A run that finds a try of a stopped run ends it (`STOPPED`), queues the next try with a row and a job of its own, and
  removes the TXT values the old one left. Before `finalizingAt` a stop costs nothing. After it the authority may have made
  one certificate whose key is lost; the row counts it.
- A process that stops cancels a try that has not finalized, and finishes one that has.
- Whatever has to wait (the next try after a failure, a limit, a CAA record the customer has to add) goes back through
  `Defer`, an hour at most each time; `nextTryAt` in the row says until when. Failures wait 1, 2, 4, 8, 16, then 24 hours.
  A time the authority names is waited for and is no failure.
- Writing a TXT value may take a minute. When a run stopped in the middle of it, or it failed, the value may still get into
  the DNS a moment later: it is removed at once, stays named in the row (`landsUntil`, two minutes) and is removed once more
  after that.
- An authority may answer a new order for the same names with the one that is still pending, as Let's Encrypt does. The next
  try then has the same TXT value as the one that was stopped. So a value that an open order has in its row is not removed
  for another row, which looks again a minute later. A removal is in the row before it is sent (`removingUntil`, one minute),
  and nobody writes the same value until it is done or that time is over. A run that has lost its lease removes nothing.
- A TXT value that cannot be removed is tried five times over about two hours and then stays named in the row.
- A row holds a fixed `reason` and sentence. The log adds the HTTP status of the authority. Neither has the words of the
  authority or of a DNS provider. A fault of the portal before there is a certificate has a reason of its own: `database` when
  the row could not be written, `panic` with the stack in the log.
- CAA records are read before a try starts. When they shut the authority out the order waits, and the row has the lines to
  add, at the name where the rules stand (for a name that is an alias, that can be the name it leads to). A name whose records
  cannot be read decides nothing: the authority looks itself.
- Codes in `last_error` are the row's `reason`, or `stopped` and `txt_left`. An operator does not replay these jobs (`409`): the
  runner starts over with a dead one itself, once a lease (`Engine.Sweep`).

The limits are counted from the rows, over all projects and per authority, under a database lock for each registered domain
and owner (`internal/acme/limits.go`):

| Limit | Value | Why |
|---|---|---|
| Certificates for one registered domain in 7 days | 40 for projects, 50 for the site itself | The authority makes 50. The difference (`Site.Reserve`, 5 or more) is for certificates the owner of the domain makes elsewhere, which the portal does not see |
| The same, of one project, for names below the site's own zones | 5 | All projects share that domain's 50 |
| Certificates for exactly the same names in 7 days | 3 | The authority makes 5 |
| Orders one owner asks for in 24 hours | 20 | A bound for a loop. The engine's own next tries do not count |

An order that does not fit waits with the date at which a place is free. A free place of any of these limits goes to the
order that waits for it longest: a later one that looks first is held. The site does not stand behind projects, whose
orders cannot use the places kept for it.

The first try to renew a certificate in the window the authority gives for it (RFC 9773) is free of all but the last limit,
as it is at the authority. That is looked at again when the try starts: when the window is over by then, or the certificate
has ended or is gone, the order is counted and waits like any other.

## Status, selftest and replay

- `GET /api/v1/admin/durable-jobs`: `admin:bill:read`; primary authorization first,
  then bounded lag-tolerant counts and 50 recent rows; payload/owner excluded.
- `POST /api/v1/admin/durable-jobs/{id}/replay`: `admin:bill:manage`, body only
  `{"reason":"confirmed repaired cause"}` (8..500 characters). UUID ID, known job,
  dead state and immutable payload validated on PRIMARY; reason/principal/previous
  attempts audit commits in `durable_job_replay` with dead→pending. No payload edit,
  arbitrary command, replay-success job, or hidden force operation. The standard
  admin audit middleware also records the authenticated HTTP mutation.
- With debug triggers on (`PROXCLOUD_JOBS_DEBUG_TRIGGERS=true`; the scheduler alone
  no longer mounts them): `POST :8081/debug/jobs-selftest` verifies
  enqueue→running worker→ACK without billing fixtures, and `jobs-status` reports
  history. They have no authentication, and the flag mounts every trigger at once
  (`gen-hmac-key`, `run-project-deletion`, `send-test-mail` included), so
  `jobs-selftest` is a development or lab check only; it has no admin equivalent.
  Keep the flag off on a production install, even for a short check: an Admin API
  key minted through `gen-hmac-key` meanwhile stays valid after the flag is off
  again. On a production install the supported view is the history from
  `GET /api/v1/admin/durable-jobs` above. Keep management port private as before.
  `run-charge` now means durable enqueue acceptance, not synchronous completion.
  Old rabbit-selftest/fanout debug endpoints are gone.

`PROXCLOUD_DB_READ_URL` opens a separate max-two-connection read-only history pool.
Empty uses primary **for history only**. Configured-unavailable history returns
503 without affecting financial workers. Responses say `lagTolerant:true`, source,
observed DB time and optional WAL replay timestamp/seconds. This lag is not a bound
on data age (an idle primary may produce no WAL). No auth/security reads or replay
validation uses this handle. This setting does NOT deploy physical replicas.

## RabbitMQ migration — never drop an unknown backlog

1. Inventory the installed version, all replicas, producer schedule/debug callers,
   `PROXCLOUD_JOBS_RABBIT_FANOUT`, broker messages-ready/unacknowledged and consumers.
   Preserve broker volumes and export evidence. Do not uninstall the broker first.
2. Stop old timed/manual producers. Drain old consumers **before** upgrading them;
   retain exact ready/unacknowledged/consumer counts and billing watermarks/issued
   cycle evidence. Old payloads contain only profile/unit, no original timestamp;
   do NOT invent a timestamp or bulk-republish them as today's cycle.
3. Reconcile remaining legacy messages with authoritative schedule/log/bill evidence.
   If original cutoffs are unknown, hold the migration for operator review rather
   than promise an import. No automatic destructive drop or overlap backfill exists.
4. Stop old workers; confirm no mixed versions/engines remain. Upgrade all replicas
   with scheduler OFF, clear the retired fanout flag, keep correct primary DSN.
   `PROXCLOUD_JOBS_RABBIT_FANOUT=true` now fails startup with a drain/reconcile message;
   legacy Rabbit host/credentials alone are ignored with a secret-free warning.
5. Run isolated selftest/status, confirm primary-only claims and migration evidence;
   separately authorize enabling cron producers. Explicitly reconcile any old/new
   overlap or issued-month late work. Never run old Rabbit consumers alongside new
   PostgreSQL workers for a billing migration.
6. Remove default broker deployment dependencies in the deployment PR only after the
   drain/reconciliation attestation. Do not delete an existing queue/PVC just because
   the new application no longer connects to it. Rollback also requires stopping
   producers and reconciling accepted PostgreSQL jobs, not reverting to Rabbit blindly.

## Attempts, retention and vacuum

Attempts are 8 for billing, 3 for selftest, max20 at the store boundary; retries
use exponential backoff plus jitter, bounded below15m. Invalid payloads become dead
immediately; transient handler failure/crash exhausts to dead. Errors stored in the
queue are fixed safe classifications, not raw provider strings/credentials.

`Store.Prune(keep)` removes at most500 **succeeded** rows per call, minimum24h;
recommended keep7d and operator-controlled periodic invocation. It is not an
implicit admin deletion API. Dead letters, independent financial receipts and
replay audits are never automatically deleted. Deleting financial receipts while
allowing historical publication/replay loses dedupe protection; archive and reconcile
under a separate approved retention policy first. Unresolved dead billing jobs block
invoice issuance and must not be hidden by deleting evidence.

Partial indexes cover pending schedule, running expiry, financial profile backlog
and succeeded/dead completion; unique `(kind,key)` covers publication. Monitor queue
age/counts, dead rows, `pg_stat_user_tables.n_dead_tup`, autovacuum/analyze times,
transaction duration and connection saturation. Keep autovacuum enabled; tune per
workload with the DBA. Bounded deletes generate WAL and do not shrink files immediately;
use normal VACUUM/ANALYZE scheduling. Do not use blocking VACUUM FULL on a live queue
without an outage plan. Job/receipt backup consistency is database consistency; queue
acceptance is not an off-site backup or synchronous-replication durability promise.

## Reproducible tests (only disposable local PostgreSQL)

Use a local Go toolchain that satisfies the `go.mod` minimum (1.27.3 or newer;
CI uses exactly 1.27.5). `GOTOOLCHAIN=local` makes an older toolchain fail
instead of silently downloading another one.

```sh
export GOTOOLCHAIN=local
export GOCACHE="$R/.claude/go-build"
go test ./internal/durablejobs ./internal/pgdoc ./internal/platform/billingjob ./internal/platform/chargefanout ./internal/platform/pricing ./internal/config ./cmd/api
go test -tags=integration ./test/integration -run 'TestDurable|TestPgdocOwned|TestPrimaryStartup' -count=1 -v
```

Real PostgreSQL tests exercise competing claimers, duplicate publishing, leases
and stale owner denial, expiry-mid-transaction rollback, crash recovery, poison
and audited replay, worker selftest/cancellation, transactional enqueue visibility,
whole-profile two-provider rollback, business-commit-before-ACK replay without
extra money/units, completed payload retention with retained receipt, provider-mode
backlog preservation, two actual DB transaction isolation, read-only startup,
monthly clocks/deletion delay across month boundaries and issued-cycle/invoice gates.
Physical streaming-replica topology is separate operator evidence, not simulated
by a read-only-session unit test or automatically deployed by this PR.
