# C4: Code

Code-level views of the components where a mistake costs the most: tenant network
isolation, the VM firewall and public IPs, quota enforcement, and the billing
rating path. Each section lists the key functions with `file:line` (a snapshot,
see the [maintenance rule](README.md#maintenance-rule)), then explains the
invariants the code holds. Four sequence diagrams follow.

Status legend: [README.md](README.md). Everything on this page is **Implemented**.

## Sandbox runtime parity core (EE port)

**What / why:** add bounded phased startup, Ready-clock lifetime, shared environment
budgets, independent builder resources/diagnostic capture, trusted immutable imports
and optional pull-only warming without replacing ProxCloud's isolation/OCI/pin guards.

| Component / symbol | Boundary and invariant |
|---|---|
| `WaitReady`, `armStartup`, `pinRunningSince` | Per-phase read contexts + total/caller cap; finite provisional end; UID/RV durable Ready candidate then atomic billing-origin/runtime-TTL commit. Retry/flap cannot move the persisted origin; expired originals/replaced UIDs refuse. Billable RUNNING is not usable Ready. |
| `sandboxenv.Validate`, `ValidateRuntime`, `setSandboxIDEnv`, PID1 `runMode` | Caller256/32KiB/128KiB and merged Linux exec budget; reserved PROXCLOUD_/KUBERNETES_/authoritative sandbox ID; explicit serve args prevent image CMD selecting utility modes. |
| `BuildConfig.Resources`, `CaptureBuildLogs`, `CleanupBuild` | Independent builder pool/CPU/RAM/disk bounds, stable bounded stage prefixes + terminal tails/loss evidence including prepare-output; terminal cleanup uses UID preconditions, never deadlines/Unknown. OCI directory handoff and P2-A single-use proofs are preserved. |
| `Policy.Source`, `Destination`, `GuardTransport`, `StartImport` | Operator-only exact HTTPS origin/repository policy; current-project digest default, separate source/push/pull identities, exact registry endpoint grammar, no redirects/foreign layers/cross-repo mounts. Fixed digest-pinned trusted worker and distinct durable import proof before writes; no code execution/unpacking or build billing. |
| `PrepareImage`, `ReconcileWarming`, `WarmingAvailable` | OFF default; finite current-config intent/node/size/TTL/parallel caps, cancellation-aware local admission + CAS lease; protected operator runtime capability, read-only static pull-only process, observed node cache coverage, owned UID-fenced cleanup only. No CRI/image deletion or cold-start guarantee. |

Optional manifests and bundle markers are source artifacts only: no worker publication,
RBAC apply, node-label grant or runtime rollout is implied. Snapshot assembly/other
legacy writers remain separate registry-participation prerequisites; both physical
registry-delete paths remain HOLD. [Core adaptation and verification contract](../../sandbox-runtime-parity.md).

## Registry BUILD/template participation (P2-A)

**What / why:** custom builds now commit owned BASE+DEST pins before use/project
transactions, freeze one owner/spec nonce, and require a durable one-shot dispatch
proof. This closes BUILD admission races without claiming other writer coverage
or enabling either physical registry-delete path.

| Symbol | Boundary and invariant |
|---|---|
| `prepareBuild`, `acquireBuildPins` | PREPARING owner CAS; standalone PRIMARY pins before rendering/use, namespace→parent/current row revalidation of exact candidate/inherited settings. |
| `AuthorizeBuildDispatch`, `CancelUnusedDispatch`, `StartBuild` | Retained operation-PK dispatch authorization; opaque shared single-use/cancel bit; canceled unused proof permits exact known-no-effect cleanup, consumed/ambiguous proof never remints. Production constructors require proof before Apply. |
| `RecordBuildPod`, `ObserveBuildPod`, `ReleaseBuildTerminal` | Exact UID/operation/nonce/BASE/DEST; pending alias retained while pod can resolve it; monotonic terminal observations, no timeout/absence release. |
| `finishPinnedBuild`, `recoverPinnedBuild` | Persist TERMINAL_OBSERVED result before per-pin handoff; exact completed steps resume after old pod removal; SDK READY only after BASE cleanup/DEST durable owner binding. Failed owner CAS cannot poison current finished pins. |
| `mergeConcurrent`, trim/delete tombstones | Retain frozen operations/newly completed tags without undoing intentional READY tag edits; compact ID/generation tombstones survive receipt cleanup and reject even stale pre-prepare resurrection. Current retained From/Image refs conservatively HOLD parent binding cleanup; not durable provenance pin transfer. |
| `buildPinSDKStatus`, usable selection | SDK/console projections, default/explicit create and build-parent selection stay building/unusable until handoff finishes; legacy readiness remains unchanged. |

API startup ensures PRIMARY schema and wires BUILD participation only. Other
sandbox writers/catalog edits and legacy adoption remain separate prerequisites;
BOTH real manifest-delete entrypoints remain unconditional HOLD. No lease retry,
clear-UNKNOWN API, registry HTTP or live rollout claim. [Operator contract](../../registry-build-pins.md).

## Dormant registry reference pins and real-delete HOLD (PR1)

**What / why:** add a PRIMARY-only DB fencing core because finite registry scans
cannot exclude concurrent image acquisition, and DB epochs cannot fence a stale
HTTP DELETE. This is infrastructure only: no current writer integration, startup
DDL, registry effects or real-GC authorization is enabled.

| Component / symbol | Boundary and invariant |
|---|---|
| `registrypins.New`, `ParseRef`, `BeginPins` | Trusted Config canonical host only; exact project-template tag/digest, explicit project equality and current ENABLED/DISABLED project row. Short READ COMMITTED transaction locks host namespace → project → receipt rows. |
| `pgdoc.RejectInheritedTransaction` | Reject both owned and cross-DB inherited transactions before a durable fence; no context stripping, hidden nested commit or SQL transaction around network I/O. |
| `ObserveBinding`, `ReleaseBinding` | Full UUID/operation/project/owner/generation/ref/state/epoch CAS; independently observed binding UID + generation + digest. Immutable requested aliases can converge to one digest without losing separate owners. |
| `BeginPrune`, `MarkSending`, `PruneUnknown`, `SettleKnown` | Any unreleased repo pin blocks prune; active intent blocks all acquisitions. One durable send authorization, no TTL/replay/takeover/clear-UNKNOWN API; definitive outcome must exclude stale outstanding effects. Core performs no HTTP. |
| `PruneSandboxRegistryOlderThan`, `deleteProjectImages`, `deleteRepoImages` | Configured real deletion returns typed operator HOLD before registry I/O, including incomplete ON config; teardown remains incomplete. Off/dry-run previews and isolated low-level OCI client tests are preserved. |

Two independent real-PG pools, a both-waiters advisory-lock barrier and RR-default
pool regression verify admission, generation cleanup, UNKNOWN retention and CAS.
This is not complete race-free GC: all writer participation and legacy adoption
(PR2), then separately approved exact current-own scoped GC (PR3), remain required.
[Operator and next-PR contract](../../durable-registry-pins.md).

## Installer PVE registration connection boundary

**What / why:** stage 60 previously rendered only the primary `apiUrl` and a
single node's leaf fingerprint. The provider already supports HA `apiUrls` and
cluster-CA `caCert`; discarding or failing to reconcile these settings can strand
an installed site on one node or bypass the intended trust policy. This is a
bounded registration fix, not a new PVE transport or a site/management-HA rewrite.

| Component / symbol | Boundary and invariant |
|---|---|
| [Stage 60](../../../installer/playbooks/60-register.yml), `registered_pve_provider` | Read providers before rendering; require at most one matching name and a valid `CLOUD`/`proxmox` row. Revalidate the post-create read. A duplicate/colliding name cannot repurpose another provider's config. |
| [Filter `pve_connection`](../../../installer/filter_plugins/proxcloud.py) | Site `portal_api_urls` maps to `config.apiUrls`, public `cluster_ca` PEM to canonical `config.caCert`. Null/omitted preserves stored endpoints/trust; explicit `[]` clears only the URL list. No endpoint discovery or network validation. |
| Optional CA / legacy pin | Explicit CA is bounded certificate-only PEM, parsed offline before provider writes and sets `insecureTls: false` because the existing transport checks that bypass first. Fresh legacy registration still requires its pinned fingerprint; installed system-CA/leaf/CA settings are not silently changed. Never defaults to insecure true. |
| Stage-60 PUT / `applyServiceConnectionBody` | Compare the effective installer-owned overlay, send only its top-level config keys; the API merges them. No secret in PUT, no token rotation, no replay of the entire provider document. Other operator fields remain untouched; equal sequential retries skip the write. |
| Secret/log boundary | Connection selection, validation and config writes use `no_log`; validation errors do not include supplied URLs or PEM. Only the fresh creation reads the existing generated platform-token file. Tests use synthetic inputs and a public disposable CA, never a site's generated directory. |
| Existing `ExternalService.PVEConfig` → `pve.TLSConfigFor` | `apiUrl` + `apiUrls` feed failover; `caCert` feeds `CACert`. CA chain verification intentionally skips hostname checking for PVE IPs/VIPs; insecure mode still has priority. These runtime semantics are unchanged. |

The new inputs default to null; no existing site must adopt the new CA input to
keep working. Sequential no-op/create-retry/connection-only updates, foreign-name
refusal and log redaction are checked by the offline Ansible payload matrix in
[test_registration.py](../../../installer/tests/test_registration.py), also run by
the normal filter test entry point. This is not evidence of live TLS/failover,
clean install, disaster restore, concurrent installer CAS or management HA.
[Operator migration contract](../../install.md#proxmox-endpoints-and-cluster-ca-stage-60).

## Operator PVE incident observations

**Implemented, DB/audit only:** the state sampler issues one provider capture before
GETs and records even untrusted results. No SMTP dispatcher, recipient integration,
cloud remediation, cache mutation or billing-policy change is part of the observer.

| Symbol | Observation invariant |
|---|---|
| `pveincident.BeginCapture`, `Observe` | PRIMARY DB clock, provider-wide monotonic epoch and 60s admission; 2min TTL, three bad observations spanning 2min to open, two healthy spanning 60s to recover. Unknown/gaps reset streaks, never imply recovery. |
| `pve.ObserveNodes` | Same product token, its own `Sys.Audit` on `/` and on `/nodes/<node>` for every cluster member, proved before and after an equal `/nodes`/cluster membership census; nothing on `/access` (the documented grants). A privilege the token lacks is VISIBILITY_UNTRUSTED evidence, never MALFORMED. Explicit offline is permitted evidence; absence/403/partial/malformed/unreachable is not proof of DOWN. Independent of VM visibility. |
| `ServerSyncProvider.ObserveVerified` | Only an already verified current pool/config UUID may export exact platform server/project identities. Fresh GET-only protection reads are bracketed by unchanged inventory proof; no StampProtection/ReconcileProtection or guessed cached ownership. |
| `pveincident.classify`, transition | Fixed safe reason codes, honest unknown/malformed facts, initial replication syncing distinct from degraded. Missing previously known subjects also freeze aggregate visibility recovery. |
| Incident repository | Version-CAS state + append-only episode/event + synchronous `audit.Log` commit together; duplicate/stale epochs and parallel pods emit no duplicate transitions. Event records freeze evidence quality/completeness at transition time. Audit app timestamp is not the observation clock. |
| Admin incident reads | Existing `admin:service:read` AND `admin:cloud_resource:read` before existence lookup; provider-bound cursor, cap100, project filter before pagination. Affected DTO contains only platform server/project IDs, no tenant endpoint or foreign-resource details. |

An opaque digest of the stored encrypted PVE credential plus public connection identity
fences generations; the read service stamps it before decryption, and admission locks
and revalidates the current raw provider row in the same transaction. Same-token-ID
credential rotation rejects outstanding old captures; re-encryption conservatively
starts a new evidence window. Neither plaintext nor ciphertext is retained in incident
records or read DTOs. Shared protection health additionally requires positive current
shared-storage definitions and node availability for every attached disk/CD dependency;
a missing replication job on local ZFS is unknown, never shared healthy.
The sampler only covers enabled project scopes, so affected IDs are last positively
verified references and completeness is conservatively false. Historical unknown
subjects are retained, not silently retired by omission. Existing METERING_STALE
and 30min billing pause semantics are untouched. Shared-HA reserve/affinity remains
separate; fixture tests never power off a real node or call external mail.

## Primary durable native billing

**Why:** original billing cutoff, money mutation, retry ownership and accepted work must survive process crashes without relying on a broker ACK or lagging replica.

| Symbol | Primary invariant |
|---|---|
| `pgdoc.Connect`, `Tx`, `q` | Every new primary connection rejects recovery/read-only; raw transaction bridge and all Store SQL reject a different DB's context. |
| `durablejobs.EnqueueTx` | Same `pgdoc.WithTx` business transaction, fixed kinds, bounded immutable payload and unique kind/key; rollback has no accepted work. |
| `ClaimKinds`, `Renew`, `Retry`, `Complete` | DB-clock due/expiry, SKIP LOCKED; UUID owner + increasing epoch + unexpired CAS; post-row-lock fresh time check. Unsupported provider-mode jobs remain untouched. |
| `Worker.Run` | Bounded concurrency/poll, SQL-only handler deadline and cancellation; final expiry rolls back all effects, retry jitter/attempt bounds/dead letters. |
| `Cycle`, `WithChargeReceipt`, `ChargeBillingResources` | Frozen original cadence/cutoff, one existing profile money lock and joined whole-profile transaction across all services. Retained receipt prevents business-commit-before-ACK duplicate money/units; issued cycles never reopen. The closing pass never opens a bill: a gone bill of a cycle a pass inside it charged (it has a receipt) requires reconciliation, a cycle nothing charged has nothing to close and the pass succeeds. |
| `Engine.At`, `advanceWatermark`, `getTimeUnitsDiff` | Per-call original clock (no shared engine mutation), no accrual past cutoff/deletion or watermark rewind. Current cache/pricing are not historical snapshots, except the size of a container registry: its row remembers its sizes, so its line is rated at the one of the pass's cutoff (`BillingContext.At`, `RegistrySizes`). A resource that reports the start of its running interval (`ChargeFrom`) is counted from the later of the watermark and that start, so idle time between two intervals is not accrued. |
| `ChargeResource` | Units before a change of a resource's values (`Past`: a bucket, a container registry) that no charge has closed are charged at the values of that time, also at zero, before the rest at the values now. |
| `BillSendService.SetChargeBacklog` | Under primary profile money lock defer on original-cycle pending/running/dead jobs; a post-issuance late publish requires reconciliation instead of invoice mutation. |
| Admin durable status/replay | Existing primary RBAC first; history only may use read pool, always marked lag-tolerant. Replay validates fixed original payload and atomically writes operator audit; no arbitrary code/payload editing. |

```mermaid
sequenceDiagram
  participant P as Cron / operator producer
  participant D as PostgreSQL PRIMARY
  participant W as Bounded API worker
  participant H as Optional read-only history pool
  P->>D: EnqueueTx same business commit (original profile/unit/cutoff)
  W->>D: SKIP LOCKED claim UUID owner + epoch + DB lease
  W->>D: begin WithTx; lock job, verify owner/epoch/unexpired
  W->>D: profile money lock; retained receipt check
  W->>D: DB cache resolve; all service bill mutations + receipt
  W->>D: final unexpired owner/epoch ACK CAS; COMMIT
  Note over W,D: Error/expiry/cancel rolls back money + receipt + ACK
  W->>D: fenced bounded retry or visible dead letter
  P->>H: lag-tolerant status only, never claims/auth/finance
```

This is at-least-once execution with atomic native financial effects, NOT exactly-once SMTP/HTTP/cloud execution. External billing HTTP behavior remains separate with no native fallback. Mail/invite delivery remains best-effort; SSE stays pod-local. Schema/resource deployment and legacy queue drain/removal are separate rollout work. [Operator contract](../../durable-jobs.md).

## Durable savings reminder decisions (PR A + enqueue-only PR B)

**Implemented, producer opt-in only:** `PROXCLOUD_MAIL_REMINDER_OUTBOX_ENABLED=false`
by default. True requires the strict >=32-byte key and atomically queues savings-expiry
reminder decisions; it does **not** register production SMTP dispatch or enable other
notification families. Invoice/Collect, activation/dunning and invitations remain best-effort.

| Business symbol | Atomic boundary / why |
|---|---|
| `scheduleDurableReminder`, `queueReminder` | PRIMARY contract -> reminder locks; reread ACTIVE/current UTC expiry generation; deterministic schedule ID and selected window. Render one template snapshot, seal/enqueue and store queued/skipped markers in ONE owned transaction. Failure rolls all back. |
| `ReminderOutbox`, composition adapter | Narrow billing-owned DTO, no billing->mail dependency; sorted per-event recipient ordinals, no public email hashes. `PrepareTemplateSnapshot` does no SMTP and no second template read. |
| `MutateSavingsContract`, `WithSavingsContractMutation`, expiration | Client/admin local edits/delete join the same boundary. Expiry/status/profile changes cancel persisted non-dispatching IDs; admin no-op/render-only edits preserve future windows and frozen selections. |
| `CancelPendingTx` | Keyless capability always wired, even producer OFF. Same primary TX cancels pending/claimed/blocked, fences claim ownership; never cancels DISPATCHING/UNKNOWN/accepted/dead or mutates encrypted payload/attempt journal. |
| Legacy / OFF behavior | `sentAt` remains processed/no-resend evidence; `deliveryQueuedAt`/outbox IDs never mean delivered. Any durable history prevents OFF-mode random legacy rescheduling or direct SMTP fallback. No historical backfill. |

```mermaid
sequenceDiagram
  participant B as Opt-in savings reminder decision
  participant D as PostgreSQL PRIMARY
  participant M as Pure template preparation
  B->>D: WithTx contract lock, reread ACTIVE/endDate/generation
  B->>D: Lock deterministic reminder; choose tightest due window
  B->>M: Render one loaded template snapshot, no SMTP
  M-->>B: Sanitized draft or explicit suppression/error
  B->>D: EnqueueTx seals single-recipient envelopes
  B->>D: Save queued IDs/at + skipped markers; COMMIT together
  Note over B,D: Render/key/enqueue failure rolls back; queued is NOT sent
  B->>D: Cancel/extend/expire/admin change joins same locks + CancelPendingTx
  Note over B,D: Producer OFF retains cancellation; no durable-to-legacy SMTP fallback
```

| Symbol / component | Primary invariant |
|---|---|
| `mailoutbox.EnqueueTx` | Exact owning pgdoc transaction; fixed savings-reminder/v1 DTO, event/generation/window/opaque recipient identity, at most 20 single-recipient immutable envelopes; no hidden transaction. |
| `PrepareReminder`, `textcrypt.BlobKeys` | Stable MIME-safe From/To/subject/Date/Message-ID; max 1 MiB wire, no attachments; strict AEAD bytea with ID/kind/version/key-ID AAD, keyed plaintext fingerprint, retained key IDs and fail-closed missing/corrupt keys. |
| `Claim`, `Renew`, `BeginDispatch` | Primary DB-clock UUID/epoch leases; post-row-wait fresh clock plus final TTL after journal insert. Expired CLAIMED rescues, but intent commits before connect and expired DISPATCHING becomes UNKNOWN, never a retry candidate. |
| `DurableSMTP.Deliver` | Context dial + real socket deadlines/cancellation; mandatory TLS outside explicit literal-loopback test adapter; one RCPT; pre-EOD known-unsent vs possible-EOD UNKNOWN; DATA250 accepted even if QUIT fails. |
| `RecordOutcome`, attempt journal | Append-only attempt-specific receipts. Same UNKNOWN attempt may accept late definitive evidence; older attempt cannot update newer ownership. At most 8 intents, jitter, expiry=min(contract end, frozen decision+30 days). |
| Read-only admin status | Primary RBAC `admin:bill:read` before opaque IDs/state/reasons/counts/times; no recipient, body, subject, credential or raw SMTP error. No resend/edit/replay API or extra read pool. |

```mermaid
sequenceDiagram
  participant B as Opt-in savings reminder producer
  participant D as PostgreSQL PRIMARY
  participant W as Explicit local test dispatcher
  participant S as Loopback SMTP fake
  B->>D: EnqueueTx joins business commit, sealed immutable envelopes
  W->>D: T1 claim UUID owner + epoch + DB lease
  W->>D: T2 row lock, fresh TTL, authenticate payload, append intent
  W->>D: Final TTL CAS after journal write, COMMIT DISPATCHING
  Note over W,S: Network runs with NO SQL transaction
  W->>S: Frozen single-recipient MAIL / RCPT / DATA body
  W->>S: Separate end-of-DATA terminator
  S-->>W: DATA250 or definitive refusal or lost reply
  W->>D: T3 append typed receipt for SAME attempt
  Note over W,D: Lease/crash/ACK loss after intent becomes UNKNOWN, never redispatch
```

Relay acceptance is not inbox delivery and stable Message-ID does not provide exactly-once SMTP.
[Safety limits and local test evidence](../../mail-outbox-safety-limits.md).

## Holder operation fencing (R1)

**Why:** PVE tasks outlive HTTP cancellation and PostgreSQL session loss does not
stop a callback. Timeout-only changes made new-holder/carrier cleanup unsafe.

| Component / symbol | Responsibility and invariant |
|---|---|
| `lock.Leases` | Separate from scheduler ShedLock: UUID owner, retained monotonic epoch, DB clock; renew/check/release CAS only the unexpired acquisition. Row-lock wait is followed by a fresh clock check. |
| `HolderOperationRepo.Begin` | Short transaction commits one unique, nonexpiring `DISPATCHING` intent per provider/project **before** POST. Lease expiry never admits a writer past pending work. No PVE I/O inside SQL transactions. |
| `beginHolders`, `holderTask`, `holderSync` | Renewable local session, cancel on lease loss; journal first, real UPID after response, no unknown cleanup/release. Known recovery observes only and returns refresh-required409, not another mutation. |
| `holderIdentity`, `holderEffect` | Exact node/pool/SMBIOS UUID and disk/config effect readback after stopped task; create UUID is sent in first POST. Delete binds stopped qmdestroy to the original VMID and positively authorized pool absence;403 alone is not absence. |
| `WaitTaskBounded` | Additive typed observation:5minute holder config/power,15minute carrier migration,60second settlement. Timeout/403/404 means uncertain, never task termination or destructive compensation. Generic heavy-operation WaitTask unchanged. |
| `RetireServer`, `DeleteServer`, `DeleteProjectBackups`, `TeardownProjectPool` | Same fence before delete precursors; nested helpers retain the session. Protection tag/HA/replication mutations in this path use dispatch intent adapters. Legacy blank VM auto-destruction disabled when durability is wired. |
| Admin holder status / poll | Admin-only evidence read, exact operation ID for poll-only recovery. No force-clear/no-UPID automatic recovery API. |

```mermaid
sequenceDiagram
  participant W as API worker
  participant D as PostgreSQL
  participant P as PVE
  W->>D: acquire UUID owner + epoch lease (DB clock)
  W->>P: positive node UUID / pool / disk read
  W->>D: short transaction: lease check + DISPATCHING intent, commit
  W->>P: mutation POST (PVE accepts no fencing token)
  P-->>W: real UPID or lost response
  W->>D: append actual UPID, if known
  loop bounded observation; independent renewable lease
    W->>P: poll known UPID only
    W->>D: CAS renew same unexpired acquisition
  end
  W->>P: stopped + fresh owned node identity/effect readback
  W->>D: CAS settle exactly once; release lease
  Note over W,D: Lost response/save/status/lease => pending survives TTL; no cleanup
```

The nonexpiring intent closes the check/POST successor gap. It does not make PVE
exactly once, serialize external administrators or turn a TTL into proof. Unknown
without UPID is an accepted operator-held availability tradeoff. See the
[operator contract and test evidence](../../holder-operation-fencing.md).

## VM-family inventory and orphan address proof

**Why:** VM and pool lists are visibility-filtered too. A successful partial page,
a post-purge403 or an allocation older than two minutes cannot authorize cache
retirement or address reuse. The read/proof boundary is shared by full and sampled
SERVER, VOLUME and IMAGE providers; ordinary known refreshes do not need global read.

| Component | Safety boundary |
|---|---|
| `readVMInventory`, `VerifyInventory` | Same configured credential; strict positive pool membership, current/merged configuration, UUID, pending state, schema and online node. Verify the whole type/project scope before any update, insert or retirement; one unknown preserves exact rows/timestamps/history. |
| `vmGone`, `completeNodes` | Retirement of a row whose VM left the project pool additionally needs the VMID free in the whole cluster (`GET /cluster/nextid?vmid=`, answered from the cluster's guest list whatever the token may audit; only a 2xx that carries the asked id counts) or held by a VM the token reads under another SMBIOS UUID, self `Sys.Audit` on `/`, independent cluster membership/quorum and stable bracketed VM/config/pool reads, with the VMID asked again after them. A held VMID keeps the row. No ACL tree, no alternate seed/root reader, no automatic grants. |
| `completeVMVisibility` | The address release only: self `Sys.Audit` on `/access`, full ACL tree including every restrictive shadow, propagated VM/node visibility. The documented grants do not have it, so on them an address is never released automatically. |
| Pure inventory projections | Config-derived addresses, strict snapshots/protection and detached disk sizes cannot turn null/403/filtered omission into zero. No HA/tag writes during `List`; protection healing runs only after successful project reconciliation and a fresh proof. |
| `DeleteAndArchiveIfUnchanged` | Existing whole-row lock/CAS plus an optional `History.SourceSnapshotHash` receipt in the same transaction. Native/legacy histories lack the receipt and cannot authorize automatic IP cleanup. |
| `ProveVMAndAddressUnused`, `ReleaseIfUnchanged` | After SERVER/IMAGE success, fresh complete absence and global current/pending VM/template address reference checks precede a short allocation-lock/row-lock transaction. Match exact allocation ID + whole JSON and archived whole-server receipt; a new cache generation or reallocated IP wins. Never bulk `ReleaseNIC`. |

**Deliberate availability limits:** real out-of-portal absence under a narrow pool
credential (commonly403 after purge) retains cache and emits repair warnings. An
empty no-op resource type needs no extra privilege. UUID reuse, `BeforeRow`, no
original cache receipt, unresolved seed/holder/move intent, LXC or **any other guest
NIC** retains IPs: declarative configuration cannot prove a static guest is not
using a copied address. Operators must reconcile those allocations explicitly.
This is not a distributed PVE CAS; external administrators can race finite read
proofs. [Repair procedure and focused local evidence](../../vm-inventory-safety.md).

## Volume growth capacity and snapshot retype preflight

**Why:** a cached quota delta is not live storage capacity, and PVE cannot remove
an old retyped disk while VM snapshots reference it. Refuse before starting work,
not after leaving a moving mark or stopping a server.

| Symbol | Invariant |
|---|---|
| `ExtendVolume`, `diskSizeBytes`, `volumeTargetBytes` | Required provider headroom; bounded positive integer GiB target and exact live byte size. Current=1 config agrees with current=0 and has no pending edits/lock. Missing, malformed or overflowing sizes refuse409, never zero/full-target guesses. |
| `checkVolumeGrowth` | Same provider token reads the disk's storage definition and node capacity. Active images storage, present bounded total/used metrics and only `target-current` bytes through `StorageHasRoom`; shared/thin storage keeps the existing conservative headroom policy. No cached size, read replica, root fallback or tenant headroom override. |
| `ResizeServer` | A flavor with another GPU model or count is refused before anything changes. Root growth joins the project holder session and uses `ExtendVolume` before power/flavor writes. A smaller/equal flavor retains the live disk; growth failure propagates instead of silently changing the flavor. |
| `RebuildServer` | Holds the project holder lease for the whole run, so a server delete (`RetireServer`) waits. After the donor clone the config is read again: a different SMBIOS UUID or `pc-c-` stamp is 409 before any stop, detach or disk move on that vmid; only the donor is destroyed. |
| `CheckRetypeVolumeSnapshots`, `checkRetypeSnapshots` | API checks before `MarkMoving`; service repeats under `beginHolders` before the move intent/POST. Ignore only the `current` pseudo-entry, reject ANY real VM snapshot. Null/malformed/permission-failed inventory is unknown409, not snapshot-free evidence. |

```mermaid
sequenceDiagram
  participant A as Volume / resize API
  participant D as PostgreSQL PRIMARY
  participant P as Same-token PVE client
  A->>P: RETYPE snapshot preflight, before MarkMoving
  Note over A,P: Real snapshot or unknown inventory =>409, no moving mark
  A->>D: Existing renewable project holder lease
  A->>P: EXTEND current/pending disk + exact storage/node capacity
  A->>P: RETYPE authoritative snapshot recheck
  Note over A,P: Refusal =>409 before mutation intent/backend write
  A->>D: Existing R1 durable mutation intent, commit
  A->>P: Resize PUT or delete=1 MoveDisk POST
  A->>P: Existing UPID observation + identity/effect verification
  A->>D: Existing fenced settlement
```

Operators: restore the configured token's VM/config/pending/snapshot and storage
inventory visibility when a verification fails; never bypass it with an operator
credential. For retype, explicitly decide whether to retain/delete snapshots in
the server snapshot UI first; the portal never deletes snapshots or forces a move.
An immediate snapshot refusal returns409 without a moving state. External trusted
PVE administrators and changing cluster capacity are not serialized by this lease:
these are conservative admission checks, **not** reserved storage or atomic
external snapshot/mutation transactions. Create/rebuild/full-copy paths and heavy
move budgets are unchanged. Focused fake-wire tests cover refusal-before-intent,
exact byte deltas and root power/config ordering; PostgreSQL retype row-follow tests
retain the existing cancellation/mark-clear behavior.

## C4.0 Permission-filtered network inventory and file-share ownership

**Why:** PVE's SDN list is permission-filtered: `200 []` can mean that the configured
portal token lost visibility, not that all tenant networks were deleted. Archiving
those rows also removes their CIDRs from the next NAS export reconcile. Partial
lists and omitted subnet details have the same failure mode.

| Symbol | Location | Safety boundary |
|---|---|---|
| `InventoryVerifier`, `Reconcile` | `internal/cloud/providers/providers.go` | Optional scoped proof after listing and before **any** cache write. Failed proof leaves all rows unchanged. The vanished scan only archives row versions included in the proof. |
| `NetworkSyncProvider.VerifyInventory` | `internal/cloud/pve/inventory.go` | Same configured token, effective permissions (no `userid`), namespace + zone + exact cached/listed vnet paths. Requires `SDN.Audit` **or** `SDN.Allocate`; a broad grant alone cannot override a narrower `NoAccess`. |
| `GetSDNVnet`, `GetSDNSubnet`, `verifyGlobalSDNVisibility` | `internal/cloud/pve/sdn.go`, `inventory.go` | Revalidate omitted vnets/subnets even in a nonempty list. Actual PVE9 returns the same exact target-specific400 for missing and hidden objects, so absence also requires complete stable ACL visibility: self `Sys.Audit` on `/access`, full ACL snapshots and propagated SDN rights at every SDN shadow boundary. Exact old-path rights alone cannot exclude a move into a hidden zone. A live same-owner omission fails; a positive foreign alias retires only the old project's row. No broad500 substring matching. |
| `NetworkSyncProvider.List` | `internal/cloud/pve/network.go` | Ownership-alias tenant filter remains mandatory. A failed subnet read is an error, never an empty replacement for cached CIDRs. |
| `Job.detectProxmoxCapabilities`, `syncProxmoxService`, `reconcileSandboxWorkers` | `internal/cloud/syncjob/job.go`, `sandboxfw.go` | One project's failed proof stops that project's later types, isolation and cleanup, the provider's seed sweep and the sandbox pass's sweep. Other projects, the load balancer pass, provider isolation, worker firewalls, start at boot and the sandbox fence run: they read Proxmox themselves and delete nothing on a VM's absence |
| `vmInventory.addresses`, `Service.ServerAddresses` | `internal/cloud/pve/vm_inventory_data.go`, `write.go` | A load balancer's appliance (tag `pc-lb-<id>`) is never asked for addresses: its row is its configuration, so a pair's VIP never enters a SERVER row. A stopped or paused VM has no agent and is known, not unknown |
| `InventoryUntrustedError` | `internal/cloud/inventory.go` | Typed failure; sync logs a repair-token warning. No root credential, automatic permission widening, timestamp heuristic or blanket empty-list exemption. Tokens unable to prove completeness retain rows and require operator repair. |
| `UpdateIfUnchanged`, `DeleteAndArchiveIfUnchanged`, `InsertIfAbsent` | `internal/cloud/inventory_repo.go` | Under a transaction row lock compare the complete proved row, then mutate; archive+delete commit together. Concurrent CIDR/owner/externalID changes invalidate proof even with an unchanged timestamp. New inserts never overwrite a concurrent row. |
| `inventoryFailures`, `ReconcileIsolationInventory` | `internal/cloud/syncjob/inventory.go`, `internal/cloud/pve/network.go` | Invocation-local failure suppresses later export callback, isolation/blank-VM passes and provider seed sweep. Scheduled isolation uses cached verified CIDRs, not a second filtered SDN census. A NAS processed earlier still reads unchanged preserved cache rows. |
| `ValidateTrueNASOwners` | `internal/platform/externalservice/truenas_ownership.go` | One provider per project for one canonical API backend + parent dataset. Reject duplicates regardless of credentials, `snatSources` or disabled state; those providers can still own existing exports. |
| `trueNASServices`, `checkShareOwner` | `internal/platform/project/cloud_shares.go` | Refuse automatic export changes, direct share mutations and export-bearing address release on a conflicting project before NAS writes. Sync also refuses duplicate SHARE caching. Other projects and other NAS backends/parents remain usable. |

A genuine empty inventory **does** archive when by-id missing responses and
complete effective visibility prove absence; the normal next share reconcile
removes those CIDRs. Underprivileged legacy tokens retain safely with a warning
rather than guessing whether an object moved into a hidden zone. This keeps delete-of-vanished and billing termination functional. Recovering
permissions preserves the original row IDs/ages and an unchanged second pass
settles at zero. This opt-in capability does not change other providers' existing
`KeepUnread`, node-offline status handling, vanish grace, moving rows, holder/build/
restore exclusions or CSI registry-owned VOLUME rows. Partial VM inventory, orphan-IP
release and independent seed cleanup need their own visibility proofs; this NETWORK
phase does not claim those paths are closed.

The NAS configuration comparison normalizes `https`/`wss`, host case, default port,
trailing API path and parent slashes. It cannot discover that two different hostnames
or proxy addresses lead to the same physical NAS: use one canonical endpoint per NAS
and disjoint parent datasets when separate providers are intentional. Do not resolve
DNS or compare API keys to guess backend ownership.

Regression evidence: fake PVE HTTP200-empty/partial + explicit403/masked404 + exact
ACL shadow + foreign-owner cases; actual PostgreSQL reconciliation and TrueNAS RPC
export updates across two failed rounds, restored visibility/settles0, and legitimate
delete/archive/export revocation. Generic reconciliation, grace and `KeepUnread`
regressions run alongside them. Operator repair: [PVE permissions](../../proxmox-permissions.md#inventory-visibility-repair).

## DNS creation authorization

```mermaid
sequenceDiagram
  participant U as Console / MCP / HTTP
  participant P as project handler
  participant DB as PostgreSQL
  participant R as Fixed trusted resolver
  participant D as PowerDNS authoritative API
  U->>P: challenge(project, provider, canonical zone)
  P->>DB: project try-lock, quota, scoped hash + PENDING(30min)
  P-->>U: TXT name + random256bit value ONCE
  Note over U,R: User publishes at existing DNS host, not a zone created first here
  U->>P: verify(challenge id, provider)
  P->>DB: project try-lock + atomic backoff/PENDING check
  P->>D: live available/foreign overlap check
  P->>R: exact-owner TXT over fixed TCP (total4s)
  P->>D: live available check again
  P->>DB: atomic re-read current auth/config/state → VERIFIED(10min)
  U->>P: create DNS_ZONE(name, ownershipId)
  P->>DB: global CREATE try-lock (all provider aliases)
  P->>D: live preflight
  P->>DB: final DB-only current authorization + row lock, commit CONSUMED
  P->>D: POST zone (no intervening preflight)
  D-->>P: created or uncertain failure
  P->>DB: cache created zone (proof stays CONSUMED even on failure)
  P-->>U: zone or safe actionable failure
```

- `powerdns.CanonicalZone` is the sole identity for new names: IDNA A-label, strict labels, recognized PSL suffix below
  its registry/private boundary. `_proxcloud-ownership.` is a constant record prefix, not a tenant query fragment.
- `LookupProofTXT` connects only to literal endpoints from operator policy, never tenant input or host system DNS. Exact
  question/ID/owner/TXT and no CNAME/DNAME/truncation; multiple RR chunks concatenate within one RR only. Conventional DNS
  trust, not DNSSEC. Any configured trusted endpoint can prove control; stale/missing answers only delay success.
- `dnsUpdate` uses `GetForUpdate` for **every** state mutation: stale verification/backoff/cancel cannot resurrect a
  consumed proof. No external DNS or PowerDNS work occurs inside a row transaction. No nested session lock is needed.
- `dnsProjectLock` uses try-lock429 to prevent one tenant's queued requests occupying the shared lock pool. Global
  create try-lock409 is held only for fresh, scoped, still-valid verified proofs and actual bounded upstream create.
  A10s total create deadline plus durable60s per-project attempt cooldown across every proof/provider bounds one valid
  owner's slow-backend retries. Busy/invalidated proofs spend no attempt; failed live preflight does.
- `CreateWithGate` calls `consumeDNSProof` **after** live preflight and **immediately before** upstream POST. Its short
  row transaction rereads current project/permission/provider/config and state, then commits single-use consumption.
  Revocation after that point is not rollback of an already authorized external request. A timeout requires checking the
  zone list; it never restores the proof. The post-create live overlap guard remains for operator/out-of-band races.
- Existing zones are not retroactively gated/deleted. Same-project parent TXT can prove a child; a foreign/operator
  overlap never can. Pending/verified records exclude no other project from challenge or proof.

## C4.1 Tenant network isolation

| Symbol | Location | Role |
|---|---|---|
| `pveCreateNetwork` | `internal/platform/project/cloud_network_pve.go` | `POST /project/{id}/cloud {type:NETWORK}` on a Proxmox provider |
| `lockSDN`, `withSDNLock` | `cloud_network_pve.go` | Platform-wide `sdn-apply` lock (PostgreSQL), extended while the holder works; busy returns 409, a crashed holder expires after 3 minutes. `withSDNLock` asks `BeforeApply` first: 409, nothing staged |
| `pvePickCIDR` | `cloud_network_pve.go` | Requested CIDR must sit inside `cidrPool`, be `/29` or larger and overlap nothing; blank picks the first free `/24` |
| `Service.SubnetCIDRs` | `internal/cloud/pve/network.go:298` | Every subnet on the cluster (all zones, all projects, foreign vnets), read under the lock |
| `Service.CreateNetwork` | `network.go` | Stages vnet `v<5 base36>` with alias `st:<projectId>:<name>`, then its subnet (gateway, SNAT, and a DHCP range only when the caller asks: the create handler asks only in a zone with a DHCP server) |
| `Service.ZoneDHCP`, `pveNetFlags` | `network.go`, `cloud_network_pve.go` | Whether Proxmox hands out addresses in a zone: the live zone's `dhcp` field, or for a zone not made yet what `EnsureZone` will give it (a simple zone, unless `ZoneConfig.NoDHCP`). The create defaults `enableDhcp` from it and refuses `true` with a `400` where it is false |
| `SubnetDetail`, `Service.NetworkDetail` | `network.go` | The one derivation of a NETWORK row's `cidr`, `gateway`, `snat`, `dhcp` and `subnetDetails`, used by the sync and after a subnet action: `dhcp` is true only when the first subnet has a DHCP range and the live zone runs a DHCP server |
| `Service.VnetStaticPoolFor`, `staticHostRange`, `dhcpRange` | `internal/cloud/pve/network.go` | Platform-assigned IPv4 hosts are independent of PVE DHCP sizing. `/29` and `/30` static pools use usable hosts; `/28` and larger retain network+10. Network/broadcast and gateway endpoints are excluded; `pickPublicIP` skips a gateway inside the span and allocated addresses. Malformed, IPv6 and `/31`–`/32` static subnets fail without returning empty range endpoints. DHCP keeps its `/28` minimum. |
| `ZoneIDFor` | `network.go:341` | Per-project EVPN zone id: `p` + 7 base36 chars of `sha256(projectId)` (8 chars, the PVE limit) |
| `Service.EnsureProjectZone` | `network.go:353` | Stages the project zone from the default EVPN zone template; next free VRF VNI (from 10000); refuses an id collision with another owner |
| `isolationRules`, `projectIsolationRules`, `Service.isolationOwner` | `network.go` | This portal's provider-wide DROPs, one project's ACCEPTs, and the comment that marks the DROPs as this portal's (below) |
| `Service.ReconcileIsolation` | `network.go` | Brings the cluster firewall to the rule set: rebuilds this portal's DROPs when they are missing or the networks changed, then this project's ACCEPTs over all its subnets. Called on every network change and, per project, from the sync job |
| `Service.deleteClusterRule` | `network.go` | Deletes a rule by identity: fresh position, sent with the list's digest, so a list edited in between can never cost another rule |
| `Job.reconcileIsolation` | `internal/cloud/syncjob/job.go` | Per sync cycle and project, under the `sdn-apply` lock; a busy lock skips to the next cycle |
| `Client.ManagementCIDRs` | `internal/cloud/pve/cluster.go` | The networks of the bridges carrying a node's own IP or gateway; always blocked |
| `Service.ApplyAndWait` | `network.go` | `BeforeApply`, then `Applying` (writes `config.networkApplied`), `PUT /cluster/sdn` and wait for the task, 10 minutes at most |
| `Service.BeforeApply`, `Service.LegStates`, `ApplyRefused` | `internal/cloud/pve/applyguard.go` | Refuses an apply while a node has a hand-made leg on the platform bridge of any provider's installation where a node may need one (`LegBridges`, the condition of the node leg command) or could not say so, has an unapplied network edit or cannot be read, and while an SDN edit that is not ProxCloud's is staged; `config.network.applyGuard: "off"` switches it off |
| `Job.checkNetworkChanges` | `internal/cloud/syncjob/job.go` | Per sync cycle and provider: stores the guard's answer as `config.networkChanges`, one alert and audit row per change |
| `Job.checkTenantPath`, `lostPaths` | `internal/cloud/syncjob/tenantpath.go` | Every minute for 12 minutes after an apply, and while the path is lost: the Proxmox nodes on which no worker of a tenant cluster reports to its API server any more, as `config.tenantPath`, one alert and audit row when a node is lost, one audit row when none is left |
| `pveDeleteNetwork` | `cloud_network_pve.go` | Refuses while a pool VM NIC uses the vnet; deletes, re-reconciles, stages an empty project zone for removal, applies once (PVE accepts both in one apply) |
| `Client.AddClusterFirewallRule`, `DeleteClusterFirewallRule` | `internal/cloud/pve/firewall.go` | Cluster firewall REST calls |

**Isolation modes** (`config.network.isolation` on the provider):

- `shared` (default): every tenant vnet sits in the provider's default zone, one
  routing domain. The rule set below drops traffic between tenants.
- `evpn-per-project`: each project gets its own EVPN zone (its own VRF) with id
  `ZoneIDFor(projectId)`. The same rule set still applies, because exit nodes leak
  every VRF into the default table and the VRF alone is not a wall.

**Managed rule set in the cluster firewall**, top to bottom (first match wins):

1. Two per project, comment `proxcloud:isolation:<projectId>`: `FORWARD ACCEPT` and `IN
   ACCEPT`, both `source=<project subnets> dest=<project subnets>` (absent when the project
   has no subnets, since an empty field means "any").
2. `FORWARD DROP source=<cidrPool> dest=<cidrPool>`.
3. `IN DROP source=<cidrPool> dest=<cidrPool>`: a gateway address lives on the node, so
   pinging another tenant's gateway is input, not forward. The project's own `IN ACCEPT`
   keeps its own gateways reachable.
4. `FORWARD DROP source=<cidrPool> dest=<management networks, blockedCidrs, sandboxCidrs>`.
5. `IN DROP source=<cidrPool> dest=<management networks, blockedCidrs, sandboxCidrs>`: an exit
   node's own addresses are reached through input, not forward.
6. Only with `network.sandboxCidrs` (the sandbox cluster's worker vnet): `FORWARD DROP` and `IN
   DROP`, `source=<sandboxCidrs> dest=<cidrPool, management networks, blockedCidrs>`. Sandbox
   workers leave through an exit node that SNATs them to a node address, which the NAS exports and
   the management hosts admit, so their drop must happen here, before the rewrite. An entry that
   overlaps `cidrPool` or a blocked network (the management networks included) is refused (the
   reconcile fails and writes nothing). Above these two, `FORWARD ACCEPT` and `IN ACCEPT` over TCP from
   `<sandboxCidrs>` to each `address:port` the workers' VM firewall opens out (`config.sandbox.registry`,
   `buildStorage`, `portal`; `ExternalService.PVESandboxEndpoints`), one address and port per rule: such an endpoint
   may sit on a management network (the lab's build bucket does), and the DROP would otherwise undo the VM
   firewall's opening. An endpoint inside `cidrPool` or an operator `blockedCidrs` range is never opened. The isolation
   gate reads these as part of the exact rule set. Below the endpoints and still above the two DROPs, only for a
   provider whose `config.sandbox` names `controlPlane` and `peers` (a sandbox group of a managed platform's cluster,
   whose API address and node range are blocked networks): one `FORWARD ACCEPT` from `<sandboxCidrs>` per flow of
   `pve.clusterFlows` (TCP 6443 to the API address; TCP 6443, UDP 8472, TCP 4240 and ICMP to the peers), the same
   list the workers' VM firewall is rendered from (`pve.SandboxClusterAllow`, through
   `ExternalService.PVESandboxEndpoints`). `FORWARD` only: the destinations are guests, and no port of a node opens.
   A flow into `cidrPool` is never opened.

**Layer 1, the sandbox workers' VM firewall** (`internal/cloud/pve/sandboxfw.go`, `syncjob/sandboxfw.go`, provider
`config.sandbox`). The rules above see routed traffic, and on a node with `net.bridge.bridge-nf-call-iptables` at 1
(the legacy firewall sets it; a node moved to nftables keeps it until its next boot) also the frames bridged between
two guests of one bridge. Every VM of the sandbox pool also gets `firewall=1` on each
NIC, VM options `policy_in`/`policy_out` `DROP` with `ipfilter` and `macfilter`, and as its only rule a reference to a
cluster security group `sbx<pool hash><content hash>` whose rules all ACCEPT: its control plane's API and konnectivity
ports, DNS to the configured resolvers, VXLAN, Cilium health, MetalLB memberlist and the kubelet between workers (IP set
`<group>-n`), the kubelet from `kubeletSources`, with `config.sandbox.proxy` TCP 443 from the entry appliance's vnet
address to `sandbox-proxy`'s MetalLB address alone (SB4), with `config.sandbox.registry` TCP out to the sandbox
registry's address and port alone (SB6a), with `config.sandbox.buildStorage` TCP out to the template build bucket's
address and port alone (SB6b), with `config.sandbox.portal` TCP out to the portal API for wakes (SB7), and the
internet (IP set `<group>-o`: everything minus the private
ranges, the management networks, every node address, the sandbox's SNAT address, `blockedCidrs`, `cidrPool`, the
sandbox subnet and the control plane) over TCP on every port but 25 (`1:24,26:65535`: no direct SMTP from a worker),
UDP and ICMP, as three rules and no other IP protocol. With every
rule an ACCEPT under DROP policies, no order or partial write opens anything; a changed set is a new generation that
workers move to before the old one is deleted. `ipfilter-net0` is the worker range until its Node joins, then pinned
to the Node's address once (read only while the worker is tainted, never followed after) plus the MetalLB range. The
sync job applies it every cycle and only then takes the `proxcloud.io/unsecured` taint off a worker at least 20 minutes
old; a cleared worker found unfenced (the datacenter firewall off included) gets the taint back. Details:
[managed-sandbox.md §2](../../managed-sandbox.md#2-layer-1-the-vm-firewall-on-the-workers-sb2b).

**Layer 1b, the host anti-spoof guard** (installer `sandbox-icmp-guard.py` + a systemd timer on every `pve` node).
PVE's bridge firewall accepts ICMP error types and conntrack established/related before the per-NIC `ipfilter`, so a
worker can forge their source. The guard installs a host nftables chain (`table bridge proxcloud-sandbox`, prerouting
priority -300, before PVE's) that drops any IPv4 frame leaving a worker's tap whose source is not in that worker's
`ipfilter` set, read from PVE's cluster config each run; every node pins every worker, so a migrated one is covered. It is the installer's and not the sync's: the portal's PVE token reaches the API, never a node shell.

**Who owns the DROPs.** A cluster normally has one portal, which owns its DROPs outright: a
changed `cidrPool` or `blockedCidrs` replaces them and leaves none behind. Their comment is
`proxcloud:isolation` for the default pool prefix `pc-` (clusters already running need no
migration) and `proxcloud:isolation/<poolPrefix>` for any other. A portal only rewrites DROPs
carrying its own comment, and only moves ACCEPTs inside its own pool, because those are the only
ones its new DROPs can shadow. So a second portal on the cluster, with another pool prefix, can
never remove the DROPs protecting the first one's tenants, whatever its pool. What this does not
give two portals with different pools is isolation between them: add each portal's pool to the
other's `blockedCidrs`.

These are cluster rules, not vnet rules, because traffic between subnets is routed by
the node: on PVE 9.2 with `proxmox-firewall`, vnet `FORWARD` rules only see frames
switched inside one vnet bridge, and a routed packet never hits them. Traffic inside
one vnet is switched and needs no rule. There is deliberately no blanket
`DROP source=<cidrPool>`: it would also drop egress to the internet through SNAT.

Addresses: PVE offers DHCP on simple zones only (`dhcp` on an EVPN zone is refused). On a
zone without DHCP (EVPN, VLAN, a simple zone without `dhcp`) the platform allocates the server's `net0` address when it clones the VM
(`VnetStaticPoolFor`, `staticHostRange`, `PublicIPRepo.Allocate`, a row on NIC `net0`), writes it to `ipconfig0`,
and pins `ipfilter-net0` to that `/32`. A valid `192.0.2.0/29` with gateway `.1` allocates `.2`–`.6`;
large subnets retain the network+10 reservation (an upper `/25` starts at `.138`, not `.10`).
The range uses whole IPv4 addresses and never crosses its subnet or includes network/broadcast.
An interior gateway remains inside the span but is never allocated. The network-create API still
accepts `/29` or larger; accepting backend `/30` static hosts does not widen that API. DHCP ranges
are separate and retain their minimum 16-address subnet. On a DHCP zone the set is the subnet plus `0.0.0.0`,
because `proxmox-firewall` checks ipfilter before `dhcp=1` and would drop DISCOVER. A load balancer's appliance
gets neither: `SecureVM` reads its tag and writes `dhcp=0` and no `0.0.0.0`.

```mermaid
flowchart LR
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a

  subgraph pa["Project A"]
    va1["vnet A1<br/>subnet in cidrPool"]:::impl
    va2["vnet A2<br/>subnet in cidrPool"]:::impl
  end
  subgraph pb["Project B"]
    vb1["vnet B1<br/>subnet in cidrPool"]:::impl
  end
  inet["Internet via SNAT"]:::impl

  mgmt["Node management networks,<br/>blockedCidrs"]:::impl
  sbx["Sandbox workers<br/>sandboxCidrs"]:::impl

  va1 <-->|"ACCEPT: own subnets"| va2
  va1 -.-x|"DROP: dest in cidrPool"| vb1
  va1 -.-x|"DROP"| mgmt
  va1 -.-x|"DROP"| sbx
  sbx -.-x|"DROP: to cidrPool, mgmt"| mgmt
  sbx -.-x|"layer 1, VM firewall: DROP but own CP, DNS, workers, internet"| mgmt
  va1 -->|"egress allowed"| inet
  vb1 -->|"egress allowed"| inet
```

Invariants:

- The CIDR pick and the vnet staging happen under the same lock, so two concurrent
  creates cannot land on one range, and `SubnetCIDRs` also sees staged networks.
- The rule set is reconciled **before** the SDN apply. If reconcile or apply fails, the
  vnet is unstaged and the apply re-run. New DROPs go in before old rules go, so every
  step fails closed.
- Every sync cycle reconciles each project, so a project made before a rule change gets it
  within 15 minutes and a rule deleted or disabled by hand comes back (the compare includes
  `enable`; so does the lookup of a rule to delete, so a disabled copy goes and its enabled twin stays). An
  up-to-date cluster takes no write.
- A node that is down does not block a network change: its networks are left out of the check,
  DROPs already in place stay until it is back, and the project's ACCEPTs are still set.
- Rules are deleted by identity with the list's digest. PVE has no rule ids and refuses a
  stale digest, so an operator or a second portal editing the list cannot make a delete hit
  the wrong rule.
- The test connection (`internal/platform/admin/pveadmin.go:47`) refuses a cluster
  whose datacenter firewall is off or where a node still runs the legacy iptables
  firewall (it ignores FORWARD rules), so the rules above are actually enforced. It warns about
  each network store (NFS, CIFS, GlusterFS, iSCSI, external Ceph monitors) whose server is outside
  the dropped networks: a vnet's NAT gives its
  traffic a node's address, which a NAS export to the nodes admits.
- Verified live on PVE 9.2 in both isolation modes, on one node and across nodes: same
  project reaches its other vnets, another tenant and the management network are dropped,
  SNAT egress works, a spoofed source address is dropped. Verified again with packets for the
  gateway rules, the sync reconcile (rules removed by hand, traffic state before and after) and
  two portals with different pools on one cluster.
- Outside this rule set: a public NIC is bridged straight to the uplink, so no cluster rule
  applies and the VM reaches whatever the uplink routes. Filtering that is the operator's edge
  (see Public networks in the operator docs).

## C4.2a Load balancers

| Symbol | Location | Role |
|---|---|---|
| `Handler.pveCreateLoadBalancer`, `lbPlugPublic` | `internal/platform/project/cloud_lb_pve.go` | Row first, then a server build with no group and no seed; public NIC before first boot, and the address's `FLOATING_IP` row with its allocation (`lbOwnAddressRows`; a failed build releases the address (`releaseBuild`) and `lbDropAddressRows` archives the row of each address that is no longer allocated; every pass writes a row that is missing) |
| `Handler.pveBuildServer` | `internal/platform/project/cloud_writes_pve.go` | The server create shared with `pveCreateServer`; `pveAppliance` is what only the platform can set |
| `Handler.pveLBApply`, `lbApplyLocked` | `cloud_lb_pve.go` | One balancer in line with its row: the project asked first (`lbEnabledProject`: a suspended one gets no push and no start, and it is asked again before each of them, `lbStillEnabled`; a suspension waits for the lock before it lists the VMs, `WaitForLoadBalancers`), members re-resolved, config hash compared, pushed when it differs |
| `Handler.ReconcileLoadBalancers` | `cloud_lb_pve.go`, via `syncjob.WithLoadBalancers` | The pass on every sync; a stopped appliance is started here |
| `Handler.lbMemberAddress` | `cloud_lb_pve.go` | The ownership check of a member: pool, stamp, allocation on the balancer's network and subnet |
| `Handler.pveApplianceGuard`, `lbOwnerOf` | `cloud_lb_pve.go` | 409 on a tenant's direct action on the VM, its disk or its address; the VM's own tag decides, the balancer's record when it has no row yet |
| `refuseAppliance` | `lb.go`, in `AddVolume`, `AttachVolume`, `AttachTargets`, `CreateImage` | A request cannot name the appliance as a target |
| `Service.undoBuild`, `VMLeftError` | `internal/cloud/pve/write.go` | A failed create destroys its VM, only while it has the build's uuid (its build name before the uuid is known) and the job its lease; its addresses go back only when PVE confirms it is gone. Every server create |
| `CheckLBCertificate`, `lbBindTLS`, `haproxyTLS`, `Service.pushCertificates`, `lbCertPrune`, `lbCertStateFn`, `lbCertFaults` | `internal/cloud/pve/lbtls.go` | TLS on an appliance: the checks of an upload (key belongs to the first certificate, chain order, no SHA-1, MD5, MD2 or RIPEMD-160 signature but a certificate's own, RSA 2048 to 8192 or ECDSA P-256 / P-384, no passphrase, 5 certificates, 16 KiB) and the file it makes; the `ssl crt ... [alpn]` of a bind line and the three policy lines of `global`; the delivery before the config (directory made 0700 and proven, the files the appliance does not hold already written inside it, 0600 proven, moved in place) and the removal of files no served config names; what the certificate directory and its files are on an appliance (`certstate`: modes, owners and each file's SHA-256) and which of a config's files are missing, other bytes or not root's alone |
| `Handler.lbCertCreate`, `lbCertList`, `lbCertGet`, `lbCertReplace`, `lbCertDelete`, `lbCertStore`, `lbCertNewContent`, `lbCertDeliver`, `lbCertPlaces`, `lbCertsLocked`, `lbWaitingRefusal`, `lbCertOpen`, `lbResolveCerts`, `lbApplyCerts` | `internal/platform/project/cloud_lb_certs.go` | A project's certificates (`lb_certificates`): the five routes, new content under the same id and its push to every balancer that names it until each appliance was seen with it (`lbCertDeliverTo`), where it was seen in service (per appliance and generation), a certificate still being issued left out of the config, one lock over a save that names a certificate and its delete, the blob sealed with `textcrypt.BlobKeys` and bound to project and id, the 409 while a listener names one, the listener's certificate ids resolved to file names at `UPDATE_CONFIG` and opened at an apply; a certificate that cannot be resolved stops the push and is named in the row |
| `LBSpec.Validate`, `lbPoolProtocolOf`, `lbFamily`, `lbFrontendMode` | `internal/cloud/pve/lb.go` | The listener's protocol (`tcp`, `udp`, `tls`, `http`, `https`) and the pool protocol it needs; `tls` and `https` served by HAProxy with certificates (`lbtls.go`), `udp` served on a pair (`LBSpec.HasUDP`, `lblvs.go`) with its own checks (`udp-connect` with `payload` and `requireReply`, `tcp`, `http`, `none`); one listener per (transport, port); no HAProxy frontend for a protocol HAProxy does not serve; the ranges of the layer 4 options (connection limit, timeouts, persistence, PROXY version, health check type and figures) |
| `lbSpecOfRequest` | `internal/platform/project/cloud_lb_pve.go` | The body of `UPDATE_CONFIG` into an `LBSpec`: a `400` with the reason for what the balancer cannot do; a body from before the listener protocol reads as it did |
| `LBSpec.Validate`, `RenderHAProxy`, `lbBackends` | `internal/cloud/pve/lb.go` | Request checks; the config, safe on any stored row: the members' state read back at a reload, a connection a member does not take tried on another (`option redispatch 1`, connect timeout 2 s), a backend named by its pool so that its name does not move with the pools around it |
| `Service.PushHAProxy`, `HAProxyServing`, `SetVMInboundPorts`, `LBHealth` | `lb.go` | Install if dpkg does not report the packages installed (`lbReadyScript`: installed is asked before "a package manager runs", so an installed appliance is ready while apt runs; `ErrLBPackageBusy` only while dpkg is at work on a package of the appliance's own, asked again as the first step of each apply, `lbPkgGateHAProxy`); sshd masked by the install and by every apply (`lbNoSSH`); a certificate file made empty with mode 0600 before the agent writes into it (`lbCertPrepareScript`); `haproxy -c`, swap, start if stopped, reload through the master socket in every case, then every `bind` must be a socket HAProxy listens on, or the old file goes back and nothing is recorded (`haproxyReload`, `lbServingFn`); before the reload the members' state is saved (`show servers state` to `/var/lib/haproxy/server-state`, which the config reads back; no file when HAProxy does not answer); the same listen check as a read, with the hash of the config file and, for a config with a TLS listener, the state of its certificate files in the same command; listener ports on the VM firewall (the sandbox entry's; a load balancer uses `SetLBRules`); `show stat`, with the listeners and members the running HAProxy does not hold |
| `Client.GuestStart`, `GuestRun`, `GuestWriteFile` | `internal/cloud/pve/agent.go` | Guest agent `exec` and `file-write`; only ever used on a VM with the `pc-lb-` tag |
| `PublicIPRepo.AllocateBeforeRow` | `internal/platform/project/publicip_pve.go` | A public address taken during the build, which `orphanIPs` must not read as a reused vmid |
| `Handler.pveCreateLBPair`, `lbBuildAppliance`, `lbPlugPairPublic` | `internal/platform/project/cloud_lb_pair_pve.go` | The pair (`ha`, default for a new balancer): quota for two servers and the address first, the VIP as an address of owner `lb:<id>` with its `FLOATING_IP` row written then (`lbOwnAddressRows`), two builds in spread group `lb-<id>`, on a `simple` zone the second pinned to the first one's node, and the first of a cluster's pair to its workers' (`pveAppliance.node`, `lbWorkersNode`); `net1` without `ipconfig1`, the VIP in its ip filter set; a public network that is an SDN vnet refused |
| `Handler.lbApplyPair`, `lbPairStatus`, `lbPushOrder`, `lbVMUnseen` | `cloud_lb_pair_pve.go`, `cloud_lb_pve.go` | An appliance missing from the VM list is gone only when its VMID is free (else `down`, out of sight); firewall and ip filter on both before keepalived; each appliance asked what it runs, both at once; keepalived, then HAProxy and the UDP service at once, per appliance, the standby first and an appliance keepalived never ran on last (it gets none in a pass in which an appliance keepalived runs on refused its keepalived push), each when its hash differs or the service does not run its config (a stopped one is started); an appliance with no peer gets keepalived all the same and serves alone; HAProxy never before keepalived; a config an appliance refused goes to no other one in that pass and is logged without the guest's words; a paused appliance holds nothing; state read again after a push; a replace's planned switch waits for the peer's UDP members (`lbPlannedSwitch`, 30 s at most); an appliance that cannot take a push now holds it, the ones after it in the order wait with it for `lbHoldWindow` (`heldSince`), and the platform tries again by itself (`lbRetry`, also for a balancer on one VM and for a cluster's pair: six times, 20 s apart, which the row says in `lbRetrySays`, and one WARN line when they end with the change still waiting); one INFO line per push taken and one WARN per push held or refused, with the reason's class; `ACTIVE` (also while an appliance that serves waits for a change: `up` with the reason, `lbAppWaits`), `DEGRADED` (one up, or both holding the address; the message names the cause and its remedy), `DOWN` (never while an appliance serves) |
| `Handler.lbPairHealth`, `lbCorrectRoles` | `cloud_lb_pair_pve.go` | `GET_HEALTH` of a pair: each appliance's role read at the call, an appliance that cannot be read listed as unreachable, the members asked of the appliance that holds the address now (of one that answers while none does), and the row's roles corrected by that read when they differ; the read's own mark "it cannot be reached", and the pass's two marks for an appliance it could not read ("its VM is stopped; starting it", "it does not answer"), are taken back by a later read that reaches the appliance and finds it serving (`lbUnreachable`; a pass's mark stays on an appliance that is behind a change), and a read that reaches none writes nothing |
| `Handler.pveLBReplace`, `lbReplace`, `lbReplaceStep`, `lbTakeOut`, `lbPutIn` | `cloud_lb_pair_pve.go` | `REPLACE_APPLIANCES`: per old appliance, the standby first, a planned switch (keepalived stopped), the VM destroyed, a new one built and waited for; the row's status stated again whenever an appliance leaves or joins it |
| `Handler.lbDestroy`, `lbDestroyVM` | `cloud_lb_pve.go`, `cloud_lb_pair_pve.go` | Delete of either kind: every VM tagged `pc-lb-<id>`, then the addresses (the VM's, or owner `lb:<id>`) and their `FLOATING_IP` rows. While the VM of a failed build (`left` in the row, `lbLeftUnseen`) is neither listed nor its VMID free, the delete answers `409` and gives nothing back |
| `RenderHAProxyOn`, `LBListenerRules`, `LBVRRPRule`, `Service.SetLBRules` | `internal/cloud/pve/lb.go` | Binds on the VIPs; per listener `maxconn` and `timeout client`, per pool the health check and its figures, source-IP `stick-table`, PROXY v1 or v2 and the member timeouts; listener rules per (address, transport, source list) with at most 15 ports and 512 characters, plus the `vrrp` rule; the writer touches only its own comments |
| `RenderKeepalived`, `Service.PushKeepalived`, `PushPairHAProxy`, `ReadVRRPState`, `StopKeepalived`, `LBIfaces`, `SDNZoneOf` | `internal/cloud/pve/lbpair.go` | keepalived 2.3.x config and its files (sysctl, link-up drop-in, track and notify scripts), with the peer's address or, for an appliance that has none, a loopback one (`lbNoPeer`: its own master, its adverts reach no other appliance); the pair's own install line; state, HAProxy and VIP read back, with what the appliance's three config files hash to, whether its UDP service serves and, when the config has a TLS listener, whether its certificate files are in place; the planned switch; NIC names by MAC; a bridge's zone |
| `RenderLVS`, `lvsFiles`, `LVSHash`, `Service.PushLVS`, `RemoveLVS`, `LVSHealth`, `ParseLVSTable` | `internal/cloud/pve/lblvs.go` | UDP listeners of a pair: the config of a second keepalived (`--check`, unit `proxcloud-lvs.service`) that fills the kernel's IPVS table in NAT mode (`alpha`, `UDP_CHECK` with `PING_CHECK`, payload and required reply, `persistence_timeout`, `uthreshold`); the nftables table (UDP masquerade on the tenant NIC, a forward chain with policy drop, an input chain that drops a first UDP datagram IPVS did not take before its connection entry is confirmed, no tracking of TCP), the `vs.*` sysctls and the script that switches forwarding on only after the table is loaded and, when it found no table before (a start of the unit), empties the kernel's connection table right after the load; an apply that writes the files that differ (`lvsHave`), edits what the kernel's table holds differently from the config after the reload (`lvsset()`: keepalived writes no changed connection limit to a member that stays) and records a hash only when the IPVS table holds every virtual server as the config has it (`lvsdrift()`: scheduler, persistence, weight, limit); a member's first check at once (`warmup 0`); a drop-in that makes the unit part of `nftables.service`; removal with the last UDP listener; members' health from `/proc/net/ip_vs` |
| `lbUDPNeedsPair`, `lbAppliedHash` | `internal/platform/project/cloud_lb_pve.go`, `cloud_lb_pair_pve.go` | A UDP listener refused on a single appliance, by name; the row's applied hash over the HAProxy config and, with a UDP listener, the LVS config |
| `Service.AddIPFilterEntries`, `RemoveIPFilterEntries`, `SetIPFilterEntries` | `internal/cloud/pve/firewallsvc.go` | An ip filter set changed entry by entry, never dropped: a pair's VIP answers only while it is in both sets |
| `lbgw.Handler`, `CheckService`, `Split`, `Store` | `internal/cloud/lbgw` | `PUT /lb/v1/state` on the gateway listener: the cluster's credential (`lb@proxcloud!<id>`, SHA-256, rotate by minting again, revoke, last seen), a cluster's calls bounded before the body is read (`overLimit`: 30 at once and one more every 2 s per cluster id, kept per API process; over it `429` `TooManyRequests` with `Retry-After`, logged and audited once per cluster a minute), the protocol header (`ControllerTooOld`; protocol 2 from v0.11.1, additive), 64 KiB, each Service checked (TCP and UDP, UDP only for a protocol 2 controller, IPv4 only, node ports, source ranges) and its annotations read (`ServiceOptions` in `annotations.go`: the table of `proxcloud.io/lb-*` knobs, the only annotations that are read, the Events and the `ipMode` the answer carries; a Service's certificates by hash and the certificates the portal asked for, on top of the 64 KiB (`tls.go`, the `lbClusterTLS` row below); `Read`: an annotation with a value over 256 characters is not obeyed, and neither that nor the number of annotations refuses a Service; `Internal`: `proxcloud.io/lb-internal` alone fails closed, every value that is not a false boolean refuses the Service), the Services that are being deleted (`Request.Gone`, `Gone`, an addition within protocol 2: a uid and the annotations `GoneAnnotations` names, at most `MaxGone` = 50 a request, measured outside the 64 KiB, dropped for a protocol 1 controller, handed to the portal beside the state), refusals audited once per change; a refused credential logged with the cluster it claimed and the reason (`authenticate`, `denial`) and, for a known cluster's revoked credential or wrong secret, audited once per cluster and reason a minute (`auditDenied`); `/lb/v1/` to it, every other path to the CSI gateway |
| `Handler.LBClusterState`, `lbClusterPass`, `lbClusterDesired`, `lbClusterApply`, `LBReleaseCluster` | `internal/platform/project/cloud_lb_cluster_pve.go` | Refuses a suspended or deleting project; members only from the cluster's 16 worker addresses (`kamajiWorkerPart`); the state stored, a converge started only when the state changed, the balancer is not settled or the last look is a minute old (`lbPassDue`, `lbStateDigest`; the sync's pass always runs), in the background under `lbc-<clusterId>` and, for the apply, the balancer's `lb-<externalId>` (`lbLock`), both one-minute locks their holder extends while it works (`lock.ShedLock.Hold`): the pair built with the first Service, an address per Service (quota), listeners on that address, pools in mode tcp named by Service and node port, `RenderClusterHAProxy` (idle 1 h); a Service ready when the appliance that holds the address serves the config; a removed Service's address released once no appliance holds it (`loadBalancer.settled`), or kept for the cluster when the Service asked so (`lbCluster.Kept`, at most `lbgw.MaxKeptAddresses`; `lbClusterKeepGone` carries the Service's wish to the pass in `State.KeepGone`: what the controller says of a Service that is being deleted (`lbgw.Gone`, the object at its deletion) and, for a Service it names none for, what the state it left had): still allocated to the balancer, so in the quota and billed; a Service without an address that names a kept one in `spec.loadBalancerIP` gets it with no allocation and no quota asked, any other value is answered `LoadBalancerIPIgnored` (`lbClusterAddressEvents`); the tenant's `RELEASE_LOAD_BALANCER_ADDRESS` moves a kept address to the released ones (`lbClusterReleaseKept`, own project only); a tenant's edit or delete 409 (`lbClusterGuard`); the release revokes first, then the pair, its addresses, the row and the state A converge (`lbClusterConverge`) passes a second time, once, when the state stored meanwhile is not the one its pass applied. `lbClusterApply` saves the row twice in a pass that changes it: after `lbClusterDesired`, before the pushes (the Services, their addresses, `Kept` and `Releasing` as decided; a Service that was ready stays ready), and at its end (what the appliances serve). `lbAddressRows` then writes the `FLOATING_IP` row of each address the balancer holds that has none (`project.FloatingIPRow`, the row the provider sync makes of an allocation; `InsertIfAbsent`), and `lbReleaseVIPs` archives it with the address. |
| `Handler.lbClusterTLS`, `lbClusterTakeCerts`, `lbClusterCertNames`, `lbClusterPruneCerts`; `lbgw.CertRef`, `CertificateData`, `SecretHash`, `TLSSecretNames`, `CertProblem`; `controller.certificates` | `internal/platform/project/cloud_lb_cluster_tls.go`, `internal/cloud/lbgw/tls.go`, `cmd/lb-controller` | TLS on a cluster's balancer from the Secrets a Service names (`proxcloud.io/lb-tls-secret`, `lb-tls-ports`, `lb-backend-protocol`). The controller reads a Secret with a GET of one name in the Service's namespace, only type `kubernetes.io/tls`, and sends its name and the SHA-256 of its certificate and key; the answer lists the hashes the portal holds no certificate for (`needCertificates`) and the controller sends those Secrets once, in a second request of the turn, and only ones a Service of that turn names. The portal computes the hash itself, takes only a hash a Service of the request names, checks it with `pve.CheckLBCertificate` and seals it into `lb_certificates` under the owner `lbc:<clusterId>` (a refused one is a row with the reason and no blob); the state keeps hashes (`State.CertHashes` are the rows to keep). A Service whose TLS cannot be set up stays as the last accepted state had it (Event `InvalidCertificate`), or out of the state when it was never served; a TCP port that ends TLS is an `https` listener to an HTTP pool or a `tls` listener to a TCP pool with the rows' ids and files, delivered by `lbApplyCerts` as a project's certificates; rows nothing names go after a settled pass, all with the cluster. A portal of protocol 1 is sent neither such a Service nor a certificate (`protocol1`) |
| `controller.turn`, `readService`, `readNodes`, `gateway.put` | `cmd/lb-controller` (second binary of the `proxcloud-api` image) | A cluster's load balancer controller, next to its control plane: each turn the full list of Services and Nodes through the admin kubeconfig (a turn every 10 s, or with `-watch`, chart 0.1.19, a second after a change: the row below), the finalizer `proxcloud.io/load-balancer` before a Service is sent, the whole state PUT with the cluster's token, a Node sent from its first turn Ready on and then while it exists, every node at the controller's own first turn (`readNodes`), `status.loadBalancer.ingress` written when the Service is answered ready (the ipMode the portal answers), one Event per change, the portal's Events for the annotations and upstream's (`UpdatedLoadBalancer`, `UnAvailableLoadBalancer`, `SyncLoadBalancerFailed`, `DeletingLoadBalancer`, `DeletedLoadBalancer`); a Service the accepted state no longer has loses the finalizer. Members by upstream's node rule (exclusion label read as a boolean, the autoscaler's taint) and, per Service, by its node selector annotation (`parseSelector`, `selects`); the annotations of the prefix `proxcloud.io/lb-` are sent as they are (a value over 256 characters cut), and no other annotation. Every turn sends the whole request, and the request of protocol 1 only after an older portal's `400` or `413`. A Service that is being deleted and still held is left out of the state and named in `gone` with its keep-address annotation as the object has it, the value without the spaces around it and 8 characters at most (`GoneAnnotations`; at most 50 a request; a request with one is always sent, and a Service is let go only after a request that named it); a portal that refuses the field (`400`), or that measures it with the state and answers `413`, gets the request without it in the same call. A `401` is not said on the Services while it is younger than `authGrace` (2 min: a rotated credential reaches the Secret volume with the kubelet's next sync); the turn fails and the next reads the token again. Owned: class `proxcloud.io/lb`, or no class with `-default` |
| `controller.run`, `changed`, `follow`; `kamajik8s.Client.WatchServices`, `WatchNodes`, `WatchSecret`, `watch`, `stream` | `cmd/lb-controller`, `internal/cloud/kamajik8s/watch.go` | When a turn comes. With `-watch`: a raw watch over HTTP on the repo's own client (no informer, no cache) of all Services, all Nodes and, by name (`fieldSelector=metadata.name`), each TLS Secret a Service of the last turn names, at most 16 (`follow`). A watch is only a trigger: an event that is not a bookmark, and every end of a stream, asks for a turn (`changed`), and the turn lists everything. `run` takes the turn 1 s after the first of a burst (debounce), at the latest when the state last sent is 30 s old (resync), and after `-interval` (10 s) while the last turn left something open (`controller.open`: the portal builds, a certificate is asked for, a write failed) or failed. `turn` does not send a state equal to the one the portal last answered before the resync: that answer stands for it, and the rest of the turn runs as after a send. A state that changed is sent once more after `-interval` (`controller.again`), since the portal answered it before its pass ran. `stream` asks for 300 s with bookmarks, decodes of an event only its type, `metadata.resourceVersion` and a Status code, resumes at the last resourceVersion, starts anew after `410 Gone` (status or ERROR event); `watch` waits 1 s between streams, doubling to 30 s after a stream in which the server said nothing; the stream has no overall time limit, and one that outlives its 300 s by 30 s is given up. Without `-watch` (charts 0.1.17, 0.1.18): a turn every `-interval`, the same send rule |
| `Client.PatchService`, `PatchServiceStatus` | `internal/cloud/kamajik8s/client.go` | Merge patches of a Service (its finalizer, at the read resourceVersion) and of its status subresource |
| `LBController`, `LBValues`, `ChartHasLBController`, `LBGatewaySecretName`, `Service.EnableLBController`, `SetChartVersion` | `internal/cloud/kamaji` | The chart's `loadBalancer` block (from 0.1.17) and the controller's Secret; enable in one Application apply keeping a cluster's mode; a bump sets the portal's image (`Config.LBControllerImage`); a cluster whose controller runs another image is behind although its chart is the provider's (`Config.LBControllerBehind`, `ClusterPin.Behind`, the tenant row's `lb_controller_update`), read from the Application and never from the cluster; a cluster with a controller never moved below 0.1.17 (`validateAddonChartTransition`) |
| `Handler.kamajiLBGate`, `lbControllerSecret`, `EnableClusterLB` | `internal/platform/project/cloud_lb_cluster_pve.go`, `cloud_kamaji_create.go` | The gates of a controller (gateway store, URL, image, chart, own workers, the provider's load balancer on a public network the project may use), the first missing one named; a new cluster that passes gets the credential and default mode, an existing one the operator's class-only enable (`POST /admin/service/{id}/k8s-clusters/{clusterId}/load-balancer`) |
| `LBMode`, `Handler.lbClusterView`, `ClusterLBView`, `kamajiClusterLoadBalancerView` | `internal/cloud/kamaji/values.go`, `internal/platform/project/cloud_lb_cluster_pve.go`, `internal/platform/admin/kamajiclusters.go` | What the consoles show: the mode read off the values (`load_balancer` on the cluster row, `loadBalancer` in the operator's cluster list); the controller's minted and last-seen times, the protocol it named at its last call next to the portal's (`Credential.Protocol`, written by the gateway with the last-seen time and at once when it changes; `controllerProtocol`, `protocol`), the certificates its Services end TLS with (`LBClusterCertView`, public fields of the cluster's rows) and the cluster's balancer row with the addresses it keeps (`cluster.kept`), for the tenant (`GET_LOAD_BALANCER`, own project only) and the operator (`GET …/k8s-clusters/{clusterId}/load-balancer`, the cluster's own Kubernetes provider only); no token |
| `PublicIP.OwnedByLB`, `orphanIPs`, `ReleaseIfUnchanged`, `trafficTaps` | `publicip_pve.go`, `internal/cloud/syncjob/pve_meter.go`, `publicip_inventory.go`, `internal/cloud/metrics/pve.go` | A VIP is never an orphan of the VM inventory; a pair's traffic is one counter per (appliance, balancer) |

## C4.2 VM firewall, default security group and public IPs

| Symbol | Location | Role |
|---|---|---|
| `Service.CreateServer` | `internal/cloud/pve/write.go:68` | Clone, configure, resize, firewall, start |
| `nicFirewallParams`, `extraNICKeys` | `internal/cloud/pve/firewallsvc.go:193`, `:211` | `firewall=1` on every NIC; drop every cloned NIC beyond `net0` and its `ipconfigN` |
| `vmFirewallOptions`, `applianceFirewallOptions` | `firewallsvc.go` | `enable=1 ipfilter=1 macfilter=1 dhcp=1 policy_in=DROP`; a load balancer's appliance (tag `pc-lb-<id>`, fixed addresses on both NICs) gets `dhcp=0`; no `policy_out`, so a NIC change keeps the server's outbound policy |
| `DenyEgress`, `AllowEgress`, `EgressResolvers`, `ReadEgress`, `EgressTarget` | `internal/cloud/pve/egress.go` | The outbound filter: `proxcloud:egress` rules (UDP and TCP 53 to the server's resolver) then `policy_out=DROP`; back: `ACCEPT` then the rules go. Only these and `CreateServer` write `policy_out` |
| `pveSetEgressPolicy`, `ReconcileServerEgress`, `stampServerEgress` | `internal/platform/project/cloud_egress_pve.go` | `SET_EGRESS_POLICY`, the record (`server_egress_policies`), the sync's per-server check and repair, the row's `egressPolicy` / `egressEnforced` |
| `Service.SecureVM` | `firewallsvc.go:257` | `ipfilter-netN` = the vnet's subnets for each NIC on a tenant vnet, then the VM firewall options |
| `Service.SetIPFilter` | `firewallsvc.go:295` | Makes an ipfilter set hold exactly the given CIDRs; a changed set is dropped and rebuilt (fail closed) |
| `defaultGroupRules`, `EnsureDefaultSecurityGroup` | `firewallsvc.go:351`, `:361` | Project `default` group: ingress from `cidrPool` only (other tenants are already dropped by the isolation rules) |
| `Service.ServerSecurityGroups` | `firewallsvc.go:386` | Resolve the user's group names or ids to owned groups; none given means the default group |
| `pvePublicNetworkAction` | `internal/platform/project/cloud_network_pve.go` | `ATTACH_PUBLIC_NETWORK` / `DETACH_PUBLIC_NETWORK` on a server |
| `PublicIPRepo.Allocate`, `allocatePublicIP`, `pickPublicIP` | `internal/platform/project/publicip_pve.go:75`, `:101`, `:125` | Lowest free address of the network's pool; insert with primary key `serviceId/networkId/ip`, retry on a duplicate |
| `Client.ManagementBridges` | `internal/cloud/pve/cluster.go:85` | Bridges carrying a node's own IP or gateway; a public network on one is refused |

Invariants:

- A server must sit on one of the project's own networks. The template's NIC is
  replaced by `net0` on the tenant vnet; any other cloned NIC is removed, so a
  template made from a VM with a public NIC cannot hand out that VM's bridge or
  ipfilter. A clone also inherits the source's firewall rules, so they are cleared before
  the chosen groups are added.
- The firewall is configured **before the first boot**. If adding a group or
  `SecureVM` fails, the VM is destroyed rather than started open.
- A NIC on a bridge that is not a tenant vnet gets an empty ipfilter set, which
  drops its IPv4 egress until the public IP pool pins an address to it.
- Public attach order: quota check (`floatingIps`), allocate, `SecureVM`,
  `ipfilter-net1` = the address `/32`, then plug `net1` with `firewall=1`. Detach
  empties the ipfilter set first, unplugs, and only then returns the address.
  Server delete and project teardown release the server's or project's addresses.
- A public NIC takes the default route: a static `net0` loses its gateway while one is
  attached, because replies from the public address must not leave through the overlay.
  The guest picks up `ipconfig1` and the route change at its next boot, so attach and
  detach answer `rebootRequired: true`.

## C4.3 Quota enforcement

| Symbol | Location | Role |
|---|---|---|
| `pveQuotaLimits` | `internal/platform/project/cloud_quota_pve.go:40` | The project's quota, else the provider default (`config.provisioning.quota`) |
| `Handler.enforcePVEQuota` | `cloud_quota_pve.go:49` | Gate a demand against the limits |
| `checkPVEQuota` | `cloud_quota_pve.go:70` | The pure gate: reads usage only for limited keys that are requested; a usage read error returns 503 |
| `Handler.pveQuotaUsage` | `cloud_quota_pve.go:103` | Sums the project's cache rows on the provider: servers, vCPUs, RAM, networks, volume GB |
| `pveResizeDemand` | `internal/platform/project/cloud_writes_pve.go:591` | Resize demand = new flavor minus cached flavor for vCPUs, RAM and boot disk |
| `Handler.enforcePVEGPUQuota` | `cloud_writes_pve.go:605` | GPU quota per model; a resize frees the replaced flavor's GPUs first |
| `kamajiEnforceQuota` / `kamajiSiblingGap` | `internal/platform/project/cloud_kamaji_create.go` | Kubernetes worker quota: rows and `prev`, plus the sibling clusters' requested workers (`ListClusterValues` less their worker rows), read and written under `kamajiPlaceLock` |
| `kamajiApplyPlacement` / `kamajiOneNode` | `internal/platform/project/cloud_kamaji_placement.go` | Where a cluster's workers go: spread over the nodes with room, or all on one node when the zone of its network is `simple` |
| `Handler.SpreadClusters` | `internal/platform/project/cloud_kamaji_placement.go` | The clusters whose workers are on several nodes of a `simple` zone, for the operator's cluster list |
| `kamaji.Announcers` / `Service.SetFixedNodesAnnounce` | `internal/cloud/kamaji/values.go`, `service.go` | The node groups that answer for a customer cluster's own MetalLB addresses, when its owner chose the fixed ones |
| `BootstrapProxmoxOnto` | `internal/platform/project/bootstrap.go` | Pool, default security group, binding; writes no quota (`pveQuotaLimits` applies the provider default live to a project without its own) |

Keys: `servers`, `vcpus`, `ramMb`, `diskGb`, `networks`, `floatingIps`, plus the
`gpu` map. Sandbox keys (`sandboxes`, `sandboxVcpus`, `sandboxRamMb`, `sandboxGpus`) live on the same
document but follow C4.5: an absent one falls back to the sandbox provider's default, never to unlimited. The security
group limits (`securityGroups`, `securityGroupRules`) live there too and are resolved key by key
(`ExternalService.SecurityGroupLimit`: project, provider default, then 10 and 100; never unlimited); they do not make a
document a Proxmox quota (`hasPVEQuota`). Their gate is `Handler.securityGroupLimited`: a live count
(`pve.Service.SecurityGroupUsage`) under an advisory lock per project, held until the Proxmox write returns, in the
tenant's group create, `ADD_RULE` and `UPDATE_RULE` only. A key absent from a non-empty quota is unlimited; with no project quota
and no provider default, everything is unlimited. `floatingIps` usage is counted
from the `pvePublicIp` table, not the cache.

| Gate point | Demand |
|---|---|
| Server create | `servers 1`, flavor vCPUs and RAM, root disk (the user's root size when given) |
| Server resize | `pveResizeDemand` (shrinks count as 0) |
| Volume create / extend | size, or the growth |
| Network create | `networks 1` |
| Public IP attach (new address) | `floatingIps 1` |

```mermaid
flowchart TB
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a

  start["create / resize / attach request"]:::impl
  limits["pveQuotaLimits<br/>project quota, else provider default"]:::impl
  any{"key limited and requested?"}
  usage["read usage<br/>cache rows or pvePublicIp"]:::impl
  err["503 usage unavailable"]:::impl
  cmp{"used + demand > limit?"}
  deny["409 Quota exceeded"]:::impl
  ok["proceed"]:::impl

  start --> limits --> any
  any -->|"no"| ok
  any -->|"yes"| usage
  usage -->|"read error"| err
  usage --> cmp
  cmp -->|"yes"| deny
  cmp -->|"no"| ok
```

## C4.4 Billing rating path

| Symbol | Location | Role |
|---|---|---|
| `MinutelyChargeSpec` and siblings | `internal/platform/scheduler/scheduler.go:20` | Charge crons (minute, hour, month) |
| `nativeProvider.Charge` | `internal/platform/billingprovider/billingprovider.go` | Persist fixed-cutoff per-profile native billing work on the writable PostgreSQL primary; no broker dispatch |
| `chargeCycle` | `internal/platform/billingjob/billingjob.go:326` | The cycle of a pass: a minute or hour pass on the 1st at 00:00 closes the month before |
| `Service.Charge`, `ChargeProfileByID` | `internal/platform/billingjob/billingjob.go:56`, `:104` | Per active billing profile |
| `Service.chargeBillingResource` | `billingjob.go:128` | Per provider: resolve resources, select plans and rules, rate |
| `Service.billingResources` | `billingjob.go:252` | Every active project of the profile bound to the provider |
| `GetBillingResources`, `stampResourceValues` | `internal/cloud/billingresource/billingresource.go:26`, `:55` | Cache rows to billing resources via the type registry; stamps region, service id, createdAt |
| `MergeServerAddons`, `settleAddons` | `internal/cloud/server_addons.go` | A server's snapshots and protection live in its row's data. Every write of a stored server row settles them under the row lock: one that was on the row is live there or archived as a `SERVER_ADDON` history row, never both, never neither; a late writer cannot end what began after its read, nor bring back what ended. A running protection keeps the start its row holds whatever the VM's tag says; one seen after its end is a new one |
| `GetArchivedBillingResources` | `internal/cloud/billingresource/billingresource.go` | History rows of the cycle to billing resources with their end, so the last interval is billed. A `SERVER_ADDON` row goes to the server provider, which makes that add-on's line only |
| Registry | `cmd/api/main.go` (`billingRegistry`) | Server (with its snapshots and protection), volume, floating IP, image, K8s cluster, DB cluster, bucket, share, sandbox, sandbox snapshot, function. A load balancer bills as the VM, disk and address it is made of |
| `FunctionProvider.GetBillingInformation` | `internal/cloud/billingresource/function.go` | `function` unit charged by its running intervals: `chargeFrom` = the interval's start, `variableRate`, the ended intervals as `earlierInterval` resources, not eligible until a start is seen serving, nothing for an interval that ended before the cycle; a stale sandbox provider's function time is written off in `Service.billingResources` |
| `ServerProvider.GetBillingInformation` | `internal/cloud/billingresource/server.go:34` | `instance` unit (flavor, GPU) plus `instance_traffic` unit; not billed in DELETED, ERROR, UNKNOWN, BUILD |
| `SelectPricePlansForService`, `ApplicableRules` | `internal/platform/pricing/planselect.go:46`, `:60` | Profile plans plus public plans for the provider, filtered by time unit |
| `TaxTable` (`ForProfile`, `ForBill`) | `internal/platform/billing/taxrates.go` | The one place that picks tax rates: the profile's tax settings, else automatic; an issued bill keeps the rates stored on it at the send |
| `ChargeBillingResources` | `internal/platform/pricing/charge.go:37` | Under the profile lock: current bill, created on demand (never by the pass closing the month), rate each resource, adjustments, save |
| `Engine.ApplyPricePlanRules` | `internal/platform/pricing/engine.go:30` | Filters, tiers, modifiers per rule |
| `SaveChargingToBill`, `ownApplied`, `getTimeUnitsDiff` | `internal/platform/pricing/bill_build.go:35`, `:199`, `:275` | Bill item upsert; each time unit capped on its own rules (applied rules tagged with their time unit) once another time unit has charged the item; units elapsed since the last rating, or since the start of the resource's running interval when it reports one |
| `Service.billAdjuster` | `billingjob.go:165` | Savings-contract discounts and price-adjustment rules after rating |
| `Service.MoveProject`, `MoveOrganization`, `settleMove` | `internal/platform/billingjob/stopped.go:253`, `:296`, `:343` | A change of who pays, in the write's transaction under both profile locks: the profile left charged up to the change, the profile joined started at it. `MoveOrganization` moves every project of the organization with no profile of its own; the operator surfaces reach it through `project.Handler.MoveOrganizationBilling` (the hold onto a profile that cannot pay) |
| `Service.ChargeStoppedProject`, `pricing.ChargedUpTo` | `internal/platform/billingjob/stopped.go:129`, `internal/platform/pricing/bill_build.go:254` | The deletion job's last charge of a project, up to the end of the unit it stopped in. On a cycle whose bill is issued it charges nothing and raises no reconciliation when every item's watermark already reaches that end; only something left is `ErrChargeReconciliation` |

```mermaid
flowchart LR
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a

  cron["charge cron"]:::impl
  bj["billingjob<br/>per profile, per provider"]:::impl
  cache["cloud.Repo rows"]:::impl
  brp["billingresource registry"]:::impl
  plans["price plans and rules"]:::impl
  eng["pricing.Engine"]:::impl
  bill["current bill<br/>items and adjustments"]:::impl

  queue["PostgreSQL durable jobs<br/>fixed cutoff, bounded workers<br/>owner + epoch, DB-time CAS"]:::impl
  cron --> queue --> bj
  bj --> brp
  brp --> cache
  bj --> plans
  brp -->|"BillingResource"| eng
  plans --> eng
  eng -->|"rule results"| bill
```

Public IPs from the Proxmox pool and project templates are not billing units yet
(Planned); they are bounded by quota (`floatingIps`, `diskGb`) in the meantime.

---

## C4.5 Sandboxes: the usage path and the release gates

### Custom template build image handoff

**Why:** the controlled SDK COPY/RUN diagnostic finished Kaniko successfully but its separate push failed on the
final Docker-schema-2 manifest PUT (Zot 415 / `MANIFEST_INVALID`). `BuildObjects` now forces `--image-format=oci`
and writes `--oci-layout-path=/out/image`; the unchanged pinned crane pushes that directory and reports its digest
through `/dev/termination-log`. Both choices matter: a layout can contain Docker manifests, while crane's tar loader
reconstructs Docker schema 2. Exact pinned Kaniko was checked locally without network/credentials: the explicit
format yields OCI manifest, config and layer types, unlike layout-only output. SDK post-fix acceptance is a separate
rollout check, not implied by this local test.

**Readable output boundary:** the first actual OCI-directory rollout exposed a second issue: root-written OCI layer
blobs may be `0600`, while the pinned push container runs as UID 65532. A credential-free `prepare-output` init now
runs after Kaniko exits and before push, reusing the pinned debug image with only `/out` mounted. Its fixed script
validates the whole physical image tree first, rejecting symlinks, special files and multiply linked files, then makes
files `0444` and directories `0555`. Traversal/chmod errors fail closed. It runs UID/GID 0 with all capabilities
dropped, no privilege escalation and a read-only root filesystem; nonroot push mounts `/out` read-only. The helper
never sees base cache, config, registry CA or any credentials. Local exact-image checks cover untouched root-produced
blobs, identical before/after hashes, nonroot read failure/success, and adversarial rejection before mode changes.

`fetch -> base -> kaniko -> prepare-output -> push` is enforced by normal init sequencing. Project quotas/deadline and
gVisor are unchanged. User-code Kaniko still has no registry credentials and reads the pinned base cache read-only;
only base/push have their existing scoped credentials. No tool-image version, snapshot path or registry acceptance
policy changes. Build status and digest parsing remain unchanged. [Diagnosis and evidence boundary](../../managed-sandbox.md#77-sdk-custom-build-format-diagnosis-2026-11-09).

### Cold project-built template create readiness

**Why:** after both image-format/handoff fixes, the actual SDK build reached READY with all five build containers
exiting 0, but its first runtime image pull took 57.813 s, exceeding create's 50 s wait. This was a readiness-budget
failure, not another failed build or proof of no capacity. `resolveCustomTemplateWithKind` takes the ready image and
kind from the same owned record; only a normal build (`kind == ""`) enters the cold-create path. Built-ins, snapshots,
unknown future kinds, fork and resume retain their original 50 s behavior, including short-lifetime creates.

The cold path permits at most 120 s across readiness/cache work/final access read, bounded by the original request
context and the server-generated saved `shutdownTime` minus 5 s. The original expiry is captured before live data can
replace the cache payload. Checks after slow reads/cache/access prevent a late RUNNING response or shifted live end
from yielding 201. Missing/malformed expiry never grants the extended budget. Failure uses the same uncancelled
native cleanup (`cleanupFailedStartup`: up to three delete tries within 30 s); `sandboxEnd` deletes now and ends the row
without reading the sandbox again, so only a Ready the start itself stored is billed. No lifetime extension, quota
change or minute-minimum billing-policy change is introduced. SDK HTTP timeout
is separate: cold custom clients should explicitly allow 150 s, disable retries and request a useful lifecycle such
as 300 s; stock defaults do not guarantee the longer wait. [Compatibility limits](../../e2b-compat.md#behaviour-that-differs).

### Usage and release gates

| Symbol | Location | Role |
|---|---|---|
| `Handler.sandboxBillingGate` | `internal/platform/project/cloud_sandbox.go` | `refuseNewUsage` (deleting or DISABLED, so an operator's disable and a billing suspension alike), then the billing profile not SUSPENDED |
| `Handler.sandboxReleaseGate` | `cloud_sandbox.go` | The three release gates, cached per provider for a minute, fail closed |
| `Handler.wakeReleaseGate` | `cloud_sandbox.go` | The same for a function's wake only: an expired verdict that held is answered and checked again in the background (one check per provider, at most 30 s); no verdict, a refusal or a background check past its bound waits for a check of its own |
| `ExternalService.SandboxProjectQuota` | `internal/platform/externalservice/sandbox.go` | Per key: the project's value, else `config.sandbox.projectQuota`, else 5 sandboxes / 16 vCPU / 32768 MB / 0 GPU |
| `ProjectQuota.check` | `internal/cloud/sandbox/quota.go` | Live sandboxes plus the new one against the project quota (429); the provider's per-sandbox limits apply first |
| `Job.SandboxReleaseGates` | `internal/cloud/syncjob/sandboxgate.go` | NodeRestriction, isolation and fence, read through the Proxmox provider of the workers (`config.sandbox.proxmoxServiceId`) |
| `probeNodeRestriction` | `sandboxgate.go` | Two dry-run Node creates impersonating a node: plain must pass, with a `node-restriction.kubernetes.io/` label must be refused by NodeRestriction |
| `Service.CheckSandboxIsolation` | `internal/cloud/pve/network.go` | Datacenter firewall on and this portal's isolation DROPs exactly those `ReconcileIsolation` writes for `sandboxCidrs` |
| `Service.WriteProviderIsolation` | `internal/cloud/pve/network.go` | The provider-wide isolation set for a config, with no project and none of the provider-level sync's refusals, read back from the cluster firewall (`ErrIsolationNotInPlace`); nothing written when the set is in place; rules of other owners untouched |
| `acq.sandboxIsolation` | `internal/platformlife/sandbox_provider.go` | A platform run's own write of that set, under the SDN apply lock, right after it added the sandbox range to the provider (stage `cluster`) or took it away (off, Remove) |
| `Service.CheckSandboxFence` | `internal/cloud/pve/sandboxfw.go` | Read-only: the current generation's sets and group exist unchanged, every untainted Node is a pool VM whose firewall reads back in place and whose filter is pinned to its address; and `sandboxReach`: no enabled `FORWARD` rule of the cluster firewall, first match first, drops a flow of `clusterFlows` before an ACCEPT covers it (computed from the rule list by `forwardVerdict`, no probe) |
| `Handler.DeleteProjectSandboxes` | `cloud_sandbox.go` | D9: called by `billingCloudSuspender` on suspend; deletes every live sandbox and ends its row |
| `Handler.teardownSandboxes` | `cloud_sandbox.go` | Project deletion: delete, end and archive every sandbox row, then `DeleteProjectNamespace` |

Allowed while the project is DISABLED: list, `GET_LOGS`, delete. Refused: create, `EXEC`, `SET_TIMEOUT`
(the allow-list of `cloudAction` and the gate above), `REFRESH`.

```mermaid
flowchart TB
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a

  req["create / EXEC / SET_TIMEOUT"]:::impl
  susp{"refuseNewUsage, profile SUSPENDED?"}
  r409["409 / 403"]:::impl
  gates{"release gates hold?<br/>(cached 1 min)"}
  r503["503 not available"]:::impl
  quota{"create: live usage + new > project quota?"}
  r429["429 quota exceeded"]:::impl
  ok["Sandbox CR / exec / patch"]:::impl
  nr["NodeRestriction<br/>dry-run Node as a node"]:::impl
  iso["isolation<br/>cluster firewall DROPs"]:::impl
  fen["fence<br/>VM firewall, pinned filter"]:::impl

  req --> susp
  susp -->|"yes"| r409
  susp -->|"no"| gates
  gates -->|"no"| r503
  gates -->|"yes"| quota
  quota -->|"yes"| r429
  quota -->|"no"| ok
  gates --- nr
  gates --- iso
  gates --- fen
```

## Sequence (a): create server

```mermaid
sequenceDiagram
  autonumber
  participant SPA as web/client
  participant H as project handlers
  participant J as ServerJobRunner
  participant PS as pve.Service
  participant PVE as Proxmox API
  participant R as cloud.Repo
  participant SJ as syncjob
  participant BJ as billingjob

  SPA->>H: POST /project/{id}/cloud type SERVER, Idempotency-Key (one per submission, kept while the form is unchanged)
  alt the key's first request still runs
    H-->>SPA: 409, Retry-After (the console goes to Servers and says the server is still being created)
  else the key's create succeeded, same body
    H-->>SPA: the first answer's status and the server as it is now, Idempotency-Replayed: true
  end
  H->>H: flavor, template, project network required
  H->>R: reservePVEServer: project quota lock, GPU quota and enforcePVEQuota over rows + reservations, insert reservation (503 if usage unreadable)
  H->>PVE: storage detection (storage + cluster resources), template config
  H->>H: profile refuses boot disks (capacity class or bootDisk false): 409
  H->>H: profile nodes = nodes where its storage is active (409 when none)
  H->>H: local template or local profile storage: pin to the template node (409 when the profile is not active there)
  H->>PVE: nodes, cluster resources (vm)
  H->>R: the provider's queued creates (pveServerBuild) whose VM is not listed yet: counted on their node
  opt GPU flavor, under the same place lock
    H->>R: GPUHolds: the mappings of servers being built
    H->>PVE: PCI mappings, then the configs of the VMs on nodes with cards
    H->>H: GPUCards.Sets: the closest free cards per node (409 when gpuSameSocket and none share a socket)
  end
  H->>H: PickNode (capacity, allowed nodes, a set of GPUs, profile storage free >= disk + headroom)
  H->>R: pvePlaced: node and GPU mappings on the reservation (503 when it is gone)
  H->>PS: ServerSecurityGroups (ensure default group)
  H->>R: one transaction: row in BUILD (externalId pc-build-…), job pve.server.create/v1, its record (pveServerBuild)
  H-->>SPA: 202 the row (the idempotency record keeps its id and the job's)
  J->>R: claim the job (lease renewed every third of it, each renewal bounded by a third; the build is cancelled 2/3 of a lease after the last renewal that held, or at a lost lease)
  opt a run that stopped left something
    J->>PS: RemoveBuild: its clone still under the build name is destroyed (locked or node down: Defer 15 s), address, seed and egress record freed
    J->>PS: ResumedServer: its vmid holds the VM of the recorded uuid under the server's name: started if needed and StillWanted passes, read back, no new clone (node down: Defer 15 s)
  end
  J->>R: Checkpoint: the run's build name
  J->>PS: CreateServer
  loop until a clone is done, within the create's 15 minutes
    PS->>PVE: NextID, one create of the provider at a time (takeVMID)
    PS->>PVE: SourceOK: the image resolved again: same vmid and node, still a template (otherwise ERROR "Image … is no longer available")
    PS->>PVE: full clone (target node, profile storage) into project pool under the build name (refused for a taken vmid or a lock: again)
    PS->>J: Cloned: Checkpoint the vmid, no uuid yet
    PS->>PVE: wait for the clone's task (lost polls retried, another create has the vmid: again)
    Note over PS,PVE: again = NextID and the clone once more, after a jittered wait doubling to 15 s
  end
  alt clone failed for another reason or its wait was lost
    PS->>PVE: stop the task, wait for it, destroy the VM only if it has this build name
    PS-->>J: error (VMLeftError while the task is not known to have stopped)
  end
  PS->>PVE: read config
  PS->>J: Cloned: Checkpoint the vmid with the VM's SMBIOS uuid
  Note over PS,PVE: from here a step that fails destroys the VM only if it still has this uuid, asked before its stop and again before the destroy (undoBuild), a lost lease leaves it to the next run
  PS->>PVE: set config: cores, memory, tags, net0 on vnet with firewall=1, drop extra NICs
  PS->>PVE: grow boot disk when it is smaller than asked
  PS->>PVE: add security group rules
  PS->>PVE: SecureVM: ipfilter-net0, firewall options
  alt grow or firewall step failed
    PS->>PVE: destroy VM
    PS-->>J: error: the row shows ERROR with the reason, the reservation goes, the Idempotency-Key is freed, the job is dead
  end
  PS->>J: StillWanted: the project's gate read again (deleting, suspended, gone)
  alt refused
    PS->>PVE: destroy VM
    PS-->>J: the gate's error: J releases the address, seed and egress record made before the destroy (a younger one is another create's, which took the freed vmid), the row shows ERROR
  end
  PS->>PVE: set config: name (the build is whole)
  PS->>PVE: start VM (a failed start keeps the server, createWarning on the row)
  PS-->>J: cache row
  J->>R: Checkpoint: the row moves to the vmid (ChangeExternalID) and takes the server's data, reservation and record deleted
  J->>R: Complete the job; audit CLOUD_RESOURCE_CREATE SUCCESS under the vmid (a failed build: FAILURE with the reason, the ERROR row written by id, key freed in the same transaction)
  SPA->>R: GET the row every 5 s while it reads BUILD
  SJ->>PVE: every 15 min, per project: RemoveStaleBuilds (build-named VMs older than 25 min are destroyed; rebuild donors older than 25 min too, they hold no address; one still locked is logged)
  SJ->>SJ: right after each destroy, PublicIPRepo.ReleaseServerBefore: the project's addresses of that vmid made before it (own 30 s context)
  SJ->>PVE: pool VMs (a build-named VM, or one without the proxcloud tag and without a row, is no server)
  SJ->>R: Reconcile rows
  SJ->>R: a snapshot or protection that ended: its SERVER_ADDON history row, in the row's transaction
  BJ->>R: every minute, GetBillingResources, and the rows archived this month
  BJ->>BJ: instance and traffic units, rate, bill item
```

## Sequence (b): create network

```mermaid
sequenceDiagram
  autonumber
  participant SPA as web/client
  participant H as pveCreateNetwork
  participant L as sdn-apply lock
  participant PS as pve.Service
  participant PVE as Proxmox API
  participant R as cloud.Repo

  SPA->>H: POST cloud type NETWORK, name, cidr optional
  H->>H: enforcePVEQuota networks 1
  H->>L: lock (409 if busy)
  H->>PS: BeforeApply: node legs, unapplied node and SDN edits (409 paused, nothing staged)
  H->>PS: SubnetCIDRs
  PS->>PVE: list vnets and subnets, all projects
  H->>H: pvePickCIDR inside cidrPool, no overlap
  alt isolation evpn-per-project
    H->>PS: EnsureProjectZone ZoneIDFor(projectId)
  else shared
    H->>PS: EnsureZone default zone
  end
  H->>PS: CreateNetwork: stage vnet and subnet
  H->>PS: ReconcileIsolation (cluster firewall rules)
  PS->>PVE: reconcile cluster firewall rules
  opt reconcile failed
    H->>PS: unstage vnet
    H->>L: unlock
    H-->>SPA: 502, stop
  end
  H->>PS: ApplyAndWait
  PS->>PVE: PUT /cluster/sdn, wait task
  opt apply failed
    H->>PS: unstage vnet, reconcile, apply again
    H->>L: unlock
    H-->>SPA: 502, stop
  end
  H->>L: unlock
  H->>R: insert NETWORK row, audit
  H-->>SPA: 200 resource
```

## Sequence (c): project teardown

Triggered either by the operator's delete-project-now action (the `Teardown`
callback wired in `cmd/api/main.go`, run in the background) or by the scheduled
deletion job (`internal/platform/project/deletion.go`, through the
`projectTeardownDeleter` adapter in `cmd/api/main.go`). Both run `TeardownProject`
(`internal/platform/project/teardown.go:76`). Every Proxmox leg is idempotent, so a
failed teardown reports incomplete and can be re-run.

```mermaid
sequenceDiagram
  autonumber
  participant OP as Operator
  participant T as TeardownProject
  participant PS as pve.Service
  participant PVE as Proxmox API
  participant L as sdn-apply lock
  participant IP as PublicIPRepo
  participant R as cloud.Repo

  OP->>T: deletion job sweep (flagged by delete now, or past its grace window)
  T->>T: sandboxes first (delete, end and archive the rows, drop sb-<project>), then managed K8s and DBaaS rows
  T->>PS: TeardownProjectPool
  PS->>PVE: stop and destroy every VM in the pool, delete pool
  T->>L: lock
  T->>PS: TeardownProjectNetworks
  PS->>PVE: remove subnets, vnets (staged), project isolation rule
  T->>PS: DeleteProjectZoneIfEmpty (staged)
  opt anything staged
    T->>PS: ApplyAndWait
  end
  T->>PS: DeleteProjectSecurityGroups
  T->>L: unlock
  T->>IP: ReleaseProject
  T->>R: archive the project's rows
  T->>T: remove the project's invitations, cancel their queued mail
  T->>T: mark project DELETED (or stay DELETE_IN_PROGRESS for the next sweep)
```

## Sequence (d): per-org SSO login

The guard runs in `pkg/auth.Enforce` before any handler, so a refused identity never gets a
ProxCloud user, whichever route it calls first. Keycloak runs before ProxCloud sees anything, so
an IdP asserting a foreign address does get a Keycloak account; `SweepForeignUsers` removes those.

A session through a provider the operator added to the realm for everybody is not in the diagram:
there is no discovery step and no organization. The SPA's sign-in page (`Login.tsx`) shows a button
for each provider of the public `GET /api/v1/auth/providers` and sends `kc_idp_hint` with the alias
of that answer, never one from the URL. The page that asked for the sign-in travels in the OIDC
state and is restored by the router only as a path of the console (`lib/signin.ts`). The guard asks the realm about the alias
(`realmProvider`, Keycloak Admin API, one answer a minute), judges the session like a password one
(enforce-SSO, and never an account bound to an organization's IdP), and `POST /user` creates the
user with no binding and no membership.

```mermaid
sequenceDiagram
  autonumber
  participant U as User
  participant SPA as web/client
  participant API as proxcloud-api
  participant KC as Keycloak customer realm
  participant IDP as Tenant IdP

  U->>SPA: enter email
  SPA->>API: POST /api/v1/auth/sso/discover
  API-->>SPA: alias of the IdP for a verified domain, nothing else
  SPA->>KC: authorize with kc_idp_hint, login_hint
  KC->>IDP: OIDC or SAML brokering
  IDP-->>KC: assertion with email and groups
  KC->>KC: proxcloud first login (stock flow until the realm has it), no silent account linking
  KC-->>SPA: tokens with idp, idp_groups, email_verified, scope proxcloud-sso
  SPA->>API: POST /user
  API->>API: guard: IdP active, verified email in its org's domains, account not bound elsewhere
  alt refused
    API-->>SPA: 403 sso_* and no user row
    SPA-->>U: explains why, offers sign out
  else accepted
    API->>API: bind user to the IdP, JIT membership, role from group mapping, never admin
    API-->>SPA: user
    SPA->>API: later requests
    API->>API: guard again, plus enforce-SSO and break-glass
  end
```
