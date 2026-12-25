# Billing subsystem

A deep guide to ProxCloud billing — the metering, rating, invoicing, payment, and
dunning engine that turns Proxmox VE and object-storage usage into money owed and money
collected. Audience: contributors working anywhere in the billing code.

For a shorter operator guide to idle resources, failed starts and reconciliation, see
[Billing accuracy](billing-accuracy.md).

Everything here is grounded in the Go source. Money is **never** a float; all
arithmetic is exact decimal.

---

## 1. Package map

| Package | Path | Responsibility |
|---|---|---|
| `pricing` | `internal/platform/pricing` | The rating core: price-plan/rule domain + the pure rating math, bill assembly, tax, FX, credits, settlement, and the suspension **decision** predicates. Golden-tested, mostly pure. |
| `billing` | `internal/platform/billing` | The billing-profile aggregate, the PostgreSQL repos, and the stateful services: balance/due, bill send, pay-by-credit, savings contracts + reminders, suspension **orchestration**, gateways, cards, activation. |
| `billingjob` | `internal/platform/billingjob` | The charge cron driver — loads active profiles + resources and drives `pricing` to accrue costs onto the current bill; also the charge of a project that stops, is deleted or moves (`stopped.go`). |
| `chargefanout` | `internal/platform/chargefanout` | Native billing adapter to primary PostgreSQL durable jobs; frozen original profile/cadence/cutoff, no broker. The historical package name does not imply RabbitMQ support. |
| `durablejobs` | `internal/durablejobs` | Bounded competing workers, DB-clock acquisition fencing, retry/dead-letter state and the financial receipt/ACK transaction. |
| `payment` | `internal/platform/payment` | Money-in flows: add funds, deposit/collect by card, register card, the Stripe and Airwallex gateways, and the stuck-transaction scanner. |
| `promotion` | `internal/platform/promotion` | Client promo-code redemption → promotional credit. |
| `catalog` | `internal/platform/catalog` | Cloud-catalog config reads (flavor categories / image groups). |
| `billingresource` | `internal/cloud/billingresource` | The cloud → billing bridge: turns a cloud resource (server, volume, bucket, …) into the priced `BillingResource`(s) the rating loop consumes. |
| `admin/*` | `internal/platform/admin` | Admin CRUD for pricing config, savings, tax, and manual transactions/credits. |
| `pkg/money` | `pkg/money` | The `Money` decimal type (JSON string ↔ shopspring/decimal). |

---

## 2. Concepts & entities

### Billing profile — the billed entity

`billing.BillingProfile` (table **`billingProfile`**) is the account that
gets charged. It is attached to an **organization** (`organizationId`) and owns
the projects whose usage it pays for. Key fields:

- **`status`** — `NEW` → `ACTIVE` → `SUSPENDED` → back to `ACTIVE`, plus `SKIP`
  (a profile whose invoices are never sent). Only `ACTIVE` profiles are rated; a `SUSPENDED` one is
  still passed over by the charge so its time is written off (see *What is rated, and what is not*).
- **`currency`** — the profile's invoice currency (defaults to the platform base
  currency at create time).
- **`company` / `country`** — drive tax-rate selection, unless **`taxConfiguration`**
  (`TaxConfiguration`: `disableAutomaticTaxCalculation` + `taxRuleId`) says no tax or pins a rate.
- **`pricePlanConfig`** (`PricePlanConfiguration`: `pricePlanIds` + `includePublicPricePlans`)
  — which price plans apply to this profile.
- **`overwriteSuspension` / `suspensionConfiguration`** — per-profile dunning
  override of the global policy.
- **`defaultCardId`**, **`reseller`** (resellers are never auto-suspended),
  **`activationConstraints`**, **`activatedAt`**.

A profile is created for an org with `Repo.CreateForOrganization` — status `NEW`,
base currency, a default `pricePlanConfig` (`includePublicPricePlans: true`), and a
single contact.

### Price plans and price-plan rules

A **price plan** (`pricing.PricePlan`, table **`pricePlan`**) is a named,
enabled bundle of pricing. Its `accessMode` is one of:

- **`PUBLIC`** — applies to every profile that opts into public plans.
- **`SCOPED`** — applies only to profiles that reference it by id in
  `pricePlanConfig.pricePlanIds`.

A plan may be narrowed to specific external services via `serviceProviders`
(match by `serviceId`); an empty list means "all services"
(`PricePlan.IsServiceProviderScoped`).

A **price-plan rule** (`pricing.PricePlanRule`, table **`pricePlanRule`**,
FK `pricePlanId`) is where the money lives. Each rule targets a **resource type**
and a **time unit**, and carries:

- **`prices[]`** — a priced **attribute** (`attributeName`) with graduated
  **tiers** (`from` / `to` / `value`). Tiers are additive and graduated: the
  charge for a value walks every tier and sums each tier's `Δquantity × value`
  (`Engine.applyTier`). `from == nil` is a flat per-unit tier; an open-ended top
  tier has `to == nil`; a non-zero `from` is treated inclusively (`from-1`).
- **`filters[]`** — match gates on resource attributes (`eq`/`neq`/`gt`/`gte`/
  `lt`/`lte`/`contains`/`startsWith`/`in`). ALL filters must pass for the rule to
  apply. Number comparisons are resource-vs-rule.
- **`modifiers[]`** — conditional post-adjustments to a rated amount (`add`/
  `subtract`, flat or `asPercentage`). Chained; each modifier's output feeds the
  next.
- **`applyMethod`** — `ADD_TO_TOTAL` (default) or `OVERWRITE_TOTAL`. Effect is
  applied during the monthly bill rollup, not inside the per-rule engine.

The rule create and update (`POST /price-plan/rule`, `PUT /price-plan/rule/{id}`)
refuse with 400 a `timeUnit` other than exactly `minute`, `hour` or `month`, and
a `resourceType` that is no type of `billingresource.Catalog()` (the list
`GET /price-plan/resource-types` answers) in any letter case; the charge matches
types ignoring case, and the type is stored in the catalog's spelling. The create
answers 404 for a `pricePlanId` that names no plan.

**Time units and their divisors.** Rules are cadenced. The cadence controls both
how often a rule is charged and the per-cycle **cap** (`BillingContext.timeUnitLimit`,
from `billingConfiguration.settings.timeUnitLimits`, else defaults):

| Time unit | Default limit (per month) | Meaning |
|---|---|---|
| `minute` | 43200 | 30 days × 24 × 60 |
| `hour` | 720 | 30 days × 24 |
| `month` | 1 | one charge per cycle |

The limit is one setting with two readers, and they agree: the charge stops counting a resource's
units at it (`billingjob.Service.billingContext`), and the price display multiplies the per-unit
price by it to show a monthly price (`project.timeUnitSizeInMonth`). A unit left unset, or set to
0 or less, keeps the default. With the defaults a resource that runs a whole month is billed 720
hours, in a 31-day month too (the last 24 hours are free) and in February as far as the month
goes (672 hours), and the price shown for a month is 720 × the hourly price: 8.64 for a 1 vCPU / 1 GB
server at the seed's 0.012 an hour. A site that wants every hour of a 31-day month billed sets
`hour: 744` (and `minute: 44640`), and its displayed monthly price becomes 744 × the hourly price.
The 730 hours in [pricing-rate-card.md](pricing-rate-card.md) are the convention of the vendors it
compares with (8760 hours a year ÷ 12; 8.76 for that server) and configure nothing here: a site that wants the
displayed month to be that one sets `hour: 730`, and is then billed at most 730 hours a month.

A `month`-cadenced rule on a non-display resource created mid-month is **prorated
by the hour**: `pricePerHour = tier.value ÷ (daysInMonth × 24)` (a DECIMAL128
division), then `× hoursElapsedSinceCreation` (`Engine.getTierValue`).

### Price adjustment rules

`pricing.PriceAdjustmentRule` (table **`priceAdjustmentRule`**, FK
`pricePlanId`) is a bill-level, enabled, tiered add/subtract applied **after**
rating. Its `targets[]` (resourceType + filters) select which bill items feed the
"usage" amount; tiers are sorted **descending** by `startAmount`, and the first
tier whose `startAmount ≤ usage` supplies a modifier (flat or `asPercentage`,
`add`/`subtract`). No targets → the rule applies to the whole bill's item sum.

### Resource types & billable attributes

`internal/cloud/billingresource` declares what is metered. `Catalog()` returns the
billable resource types; each provider maps a cloud resource into a
`pricing.BillingResource` with a `Values` map (attribute name → value) and a typed
attribute schema (`BillingResourceType`):

| Resource type | Provider | Metered attributes (selected) | Not billed when |
|---|---|---|---|
| `instance` | `ServerProvider` (`server.go`) | `instance_type`, `ram_mb`, `ram_gb`, `vcpus`, `root_disk_gb`, `gpu_count`, `gpu_model`, `is_bareMetal`, `availability_zone`, `image`, `status` | server status `DELETED`/`ERROR`/`UNKNOWN`/`BUILD` (the Proxmox status is mapped by `pve.MapVMStatus`; a clone/create lock maps to `BUILD`). `BUILD` is billed back once the server is up; the time in the other three is written off (`skipInterval`). A stopped server is billed |
| `instance_traffic` | `ServerProvider` | `incoming/outgoing × private/public × _traffic_mb`, `total_*_traffic_mb` (usage attrs, month to date, from `config.metrics.source`: `pve`, the Proxmox default, reads public-NIC counters every minute, and for an appliance of a load balancer pair one counter of its `net1` per balancer, however many VIPs it carries, so the pair's traffic is counted once; `prometheus` reads a compatible source hourly; `none` meters nothing; see `docs/jobs-scheduling.md`). A rule pricing them must be `OVERWRITE_TOTAL` on an hour or minute cadence (the admin API refuses anything else) | server ineligible |
| `volume` | `VolumeProvider` (`volume.go`) | `size`, `bootable`, `type`, `status`, `availability_zone` | status `error`/`deleting`/`creating`/`error_deleting` (a legacy set: Proxmox volumes report only `in-use`/`available`) |
| `floating_ip` | `FloatingIPProvider` (`floatingip.go`) | `existence` (typically a flat per-IP charge), `status`, `floating_network_id`. Rows derive from the public-IP allocations (`pvePublicIp`), one per allocation, billed from the moment of allocation. A load balancer pair's address (VIP) is an allocation of owner `lb:<id>` (`server_id` on the row), billed the same way; the VM inventory's orphan sweep never releases it, it goes with the balancer | — |
| `image` | `ImageProvider` (`image.go`) | `size_gb` (a project template's disk, rounded up to whole GiB), `status`. Catalog templates are the operator's and never bill | — |
| `server_snapshot` | `ServerProvider` | `size_gb` (the server's provisioned disks, not the blocks the snapshot pins: Proxmox reports no per-snapshot usage). One line per snapshot, billed from the moment it was taken, read at each full sync and after a portal action on the server; replication and backup snapshots do not count. One removed before the next charge still owes the hour it started in (see *Accrual onto the bill*) | — |
| `server_protection` | `ServerProvider` | `size_gb` (the replica's space), `state`. The Protected add-on, one line per protection from its first successful replication sync until it is disabled; one disabled before the next charge still owes the hour it started in (see *Accrual onto the bill*). A server on shared storage has no replica and costs nothing | before the first sync |
| `kubernetes_cluster` | `KubernetesClusterProvider` (`kubernetescluster.go`) | `version`, `status`, `endpoint`, `cp_replicas` (the replicas that exist, at most those the control plane was given), `node_groups`. The control-plane fee only: the worker VMs are the project's own servers and bill as such | until the control plane has an endpoint |
| `database_cluster` | `DatabaseClusterProvider` (`databasecluster.go`) | `engine`, `version`, `status`, `replicas`, `vcpus_total`, `ram_gb_total`, `storage_gb_total`, `autoscale_enabled`, `read_endpoint_lb`. The full price (it runs on platform nodes), totals already multiplied by replicas | until it has an endpoint |
| `bucket` | `BucketProvider` (`bucket.go`) | `size_gb` (used, rounded up), `quota_gb` (the quota, or the used size without one), `object_count`. The size changes while the bucket lives: *Resources whose values change*, below | — |
| `share` | `ShareProvider` (`share.go`) | `protocol`, `size_gb` (used), `quota_gb` (allocated) | — |
| `sandbox` | `SandboxProvider` (`sandbox.go`) | `template`, `status`, `vcpus`, `ram_gb`, `gpu_count`, `gpu_model`. Priced with `minute` rules, from the minute the sandbox became RUNNING to its end rounded up to whole minutes (at least one) | while PENDING (no item at all) |
| `sandbox_snapshot` | `SandboxSnapshotProvider` (`sandboxsnapshot.go`) | `kind` (`pause` or `snapshot`), `size_gb`. From the moment it is stored until it is deleted | — |
| `function` | `FunctionProvider` (`function.go`) | `status`, `vcpus` and `ram_gb` (one instance's size times the running count), `instances`, `gpu_count` and `gpu_model` (always 0 and empty). Priced with `minute` rules, charged by its running intervals (below): the wall minutes with at least one instance, each interval from the minute it started to its end rounded up to whole minutes, at least one | at zero instances; while a start has not been seen serving (billed back from its start once it has); a start ended as void; a provider whose function sync has not listed its cluster for 30 minutes (written off, see *Metering staleness*) |
| `registry` | `RegistryProvider` (`registry.go`) | `size_gb` (what the project has stored in the container registry, layers without a tag and unfinished uploads included, rounded up). The last measurement, at most about 10 minutes old; a registry that cannot be read keeps the last one. The line begins when the first bytes are measured, and follows the size up and down (`variableRate`). A pass that runs late bills the size at the moment it closes: the row keeps its changes of size for 7 days (`sizes`). Hours that no pass closed are billed at the size they had: *Resources whose values change*, below | while nothing is stored: that time is written off |

Every resource additionally gets `region` and `service_id` stamped in (so plan
filters on those resolve) and `createdAt` (drives mid-month proration) — see
`stampResourceValues`. A special attribute name **`existence`** always rates to
`1` (a flat "resource exists" charge). Usage attributes (`IsUsage`) are skipped on
"display price" resources.

### Tax rates and currencies

`pricing.TaxRate` (table **`taxRate`**) has whole-percent `rateLevels[]`, a
`country`, a `level` audience (`BUSINESS_ONLY` / `CONSUMERS_ONLY` / `ALL`), an
`accessMode`, and an optional active window (`startDate`/`endDate` +
`*Enabled` flags). `SelectTaxRates` picks the country-matching, in-window,
audience-matching, non-`SCOPED` rates for a profile — falling back to
country-less (global) rates when none match.

`billing.TaxTable` (`taxrates.go`) is the only caller of it, and every amount with tax goes
through `TaxTable`: bill DTOs, `PayableAmount`, PDFs, mails, card charges, deposits, credit
settlement, recorded payments and orders. `ForProfile` applies the profile's
`taxConfiguration`: no tax, or the pinned rate alone; a pinned rate that is deleted or outside
its window falls back to the automatic selection, and is an error (`ErrTaxRuleUnresolved`, 409)
when that selects nothing: the bill is not issued, the deposit or order is refused. `ForBill`
uses `ForProfile` for an open bill, and shows it without tax while the rule is unresolved. The
send stores the rates on the bill (`bill.taxRates`, an empty list for no tax), and an issued bill
keeps them. A bill issued before they were stored (before 0.17) gets the automatic selection at its
`sentAt`; every start of the API stores that selection on the bills that hold none
(`Repo.KeepIssuedTaxRates`), so later edits of a rate or of the customer's country do not move them.
Rates that cannot be read are an error: nothing is issued or charged.

`sendBill` reads the profile and the rates again under the profile lock: the daily run loads the
profiles at its start, and a tax setting or a country saved since then counts. A change of a
profile's status writes only its own fields (`Repo.setFields`), so it does not undo what an operator
saves at the same moment. The update and the delete of a rate and the pin of a profile to one hold
one advisory lock (`withTaxRates`).

An order (API only) keeps the tax it was made with, rounded for each item. A payment that names an
unpaid order of the paying profile charges the order's stored total, whatever amount the client sends
and whatever the tax is by then (`order.Repo.Owed`); a total with a fraction of the currency's smallest
unit is rounded up. The tax of an order with a net above zero is never below zero. A payment that names
any other order, or one with a net of zero, is charged as a deposit.

The **base (product) currency** is `billingConfiguration.baseCurrency`
(`Repo.BaseCurrency`). On a site with several billing configurations it is the first one's by id, while every other
setting is the default configuration's (section 15). A profile's own `currency` is its invoice currency. Bills
are accrued in base currency and converted to the profile currency for display
and collection (`pricing.Exchanger`). Live FX is an optional integration; when no
rate client is wired, same-currency conversions short-circuit to rate `1` and a
cross-currency conversion errors cleanly.

---

## 3. Money handling

**`pkg/money.Money`** wraps `shopspring/decimal.Decimal` and (de)serializes as a
JSON string — never an IEEE float. Domain money fields use
`decimal.Decimal` directly (round-tripping as a decimal string) or
`json.Number` on the wire where a bare number is required.

Rounding is deliberate and centralized in `pricing/mathctx.go`:

| Helper | Semantics | Used for |
|---|---|---|
| `divDecimal128` | 34 significant digits, HALF_EVEN (banker's) | month-proration per-hour division; percentage modifier `÷100` |
| `percentFraction` | 2 significant digits, HALF_UP | tax percentage `÷100` only: a tax level is a whole percent, which two digits hold exactly. A savings discount rate is not (12.5%), and divides with `divDecimal128` |
| `scaleHalfUp` | scale 2, HALF_UP | final amounts, applied-credit sub-docs, unpaid total. At the send every item is rounded by itself, with one addition: what the `sandbox` items that round to 0.00 accrued is summed per project and added as one item, rounded once (`ScaleUpItems`), so many short sandboxes are not invoiced nothing. A `function` item is not summed: it stays its own line |
| `scaleTotal` | scale 4, HALF_UP | balance / due totals |
| `round16` | scale 16, HALF_UP | the running bill-item accrual |

The rating engine itself does **no rounding** except those two DECIMAL128
division sites; the running accrual keeps scale 16 and is only re-rounded to
scale 2 at bill-send time (`ScaleUpItems`).

Running totals and forecasts are before invoice rounding, so the total can differ
when we issue your invoice and round each item to two decimal places.

For example, 10,000 sandbox runs at 0.0051 each accrue 51.00. Each item rounds to
0.01 on its own, so the invoice totals 100.00 before tax.

---

## 4. Usage → cost accrual

### The charge job

`billingjob.Service.Charge(ctx, timeUnit, now)` is the cron entry point, run once
per cadence (minutely / hourly / monthly). Flow:

1. Gate on billing being enabled (a `billingConfiguration` doc exists).
2. Load all **`ACTIVE`** and **`SUSPENDED`** profiles + every external service + the billing
   context (the configured time-unit limits).
3. For each profile, `chargeBillingResource`:
   - Gather the profile's projects (direct + via its orgs) that have services, scoped to each
     external service. Those of an `ACTIVE` profile that are **`ENABLED`** are rated. The others are
     held on a minute or hour pass: nothing accrues and their watermarks move (see *What is rated,
     and what is not*). A month pass leaves them out.
   - Turn each project's cloud resources into `BillingResource`s via the
     type → `Provider` registry (`billingresource.GetBillingResources`).
   - Select applicable price plans for the service, flat-map to their rules for
     this time unit (`SelectPricePlansForService` → `ApplicableRules`).
   - Rate + accrue onto the locked current bill (`pricing.ChargeBillingResources`).

Per-profile errors are logged-and-skipped so one bad profile can't stall the run.
The charge job reads the PostgreSQL **cache** (`cloudResource` + `usageMetrics`, the traffic usage table, +
`pricePlan`), never live cloud — populating that cache is the separate sync +
metrics jobs.

### Which engine charges (native vs external)

Everything in this document describes the **native** provider: the billing engine
in this repository, which is the default and needs no external service.

`PROXCLOUD_BILLING_PROVIDER=external` changes exactly one step — the rating and
accrual — by POSTing the resolved resources to a separate billing service instead
of pricing them here. Resolution stays local because it reads the resource
cache. Under `external` the billing-only crons in section 14 are not
scheduled here; the billing service owns them. See `docs/configuration.md`.
Requests still carry the wall-clock month, because a service without the native
closing pass would open a second bill for a month that has ended and re-bill it.
So the last hour of each month stays unbilled under `external` until that service
has the same charge code and `remote.go` sends the closing cycle. A resource charged by
its running intervals is not posted either (see *Resources charged by their running
intervals*).

### Native durable dispatch (no RabbitMQ)

With cron producers explicitly enabled, the native charge dispatcher calls
`chargefanout.Publish` to enqueue one frozen original-cycle payload per active
profile on **primary PostgreSQL**. Competing bounded workers decode that cycle and
call the same rating logic. All-service financial mutations, the durable financial
receipt and ordinary job ACK commit together; current pricing/resource attributes
are resolved at execution time, so this is not historical-state replay.

Scheduler/debug gates default off. Turning the scheduler off stops new timed work,
not already-accepted jobs: workers continue draining them. Cron locks suppress
concurrent tick admission but do not promise exactly-once external side effects.
See [durable jobs](durable-jobs.md) for fencing, retry and replay boundaries.

`PROXCLOUD_JOBS_RABBIT_FANOUT=true` is now a **startup migration error**, not an
optional execution mode; no Rabbit consumer is wired. Existing broker messages
are neither imported nor silently dropped. Follow the
[drain/reconcile/retain runbook](postgres-jobs-migration.md) before upgrading.

### Rating math (per resource)

```mermaid
flowchart TD
    R[BillingResource<br/>Values map + type schema] --> F{rule.resourceType<br/>matches?}
    F -- no --> SKIP[no result]
    F -- yes --> FT{all filters pass?}
    FT -- no --> SKIP
    FT -- yes --> P[for each priced attribute:<br/>resolve value from Values]
    P --> T[walk graduated tiers<br/>Σ Δqty × tier value]
    T --> MON{month rule and<br/>created mid-month?}
    MON -- yes --> PR[prorate tier value<br/>÷ hours in month × elapsed hours]
    MON -- no --> M
    PR --> M[apply modifiers<br/>add/subtract, flat or %]
    M --> A[PricePlanRuleResultAmount<br/>attribute, quantity, netAmount]
```

`SumNetAmount` reduces all results to a per-resource net.

### Accrual onto the bill (`SaveChargingToBill` / `updateBillItems`)

Each cadence tick **accumulates** onto a per-resource `BillItem`:

- Find-or-create the item (keyed by `resourceId` + `resourceType`).
- Skip if the resource is `NotEligibleForBilling` (its watermark stays, so a `BUILD`
  VM is back-billed when it comes up; `SkipInterval` advances it instead, see below), or if this
  time unit's share of the item is already at its cap (share ≥ `getTotalCap` = Σ `timeUnitLimit ×
  ruleSum` over this pass's rules) — the cap freezes a runaway line. See *Each time unit has its own
  cap* below for what the share is.
- Advance the cadence counter by `getTimeUnitsDiff`: `month` is always `+1`;
  `minute`/`hour` add the units **started** since the last rate time (or `+1` on the
  first charge), clamped to `[0, remaining headroom to the cap]`. A started hour is a
  billed hour: a resource pays for every clock unit it existed in, so created 10:20 and
  deleted 12:50 is 3 hours (10, 11, 12).
- Rows archived during the cycle are fed back in with their `deletedAt` (the charge job,
  `GetArchivedBillingResources`), which is what bills the last partial interval. Re-rating
  one is a no-op: its `deletedAt` is behind the watermark and the floor at 0 keeps that
  from being a refund. A row deleted after the cycle's timestamp but before its charge ran is
  rated up to its `deletedAt`, and the watermark moves there, not to the cycle: otherwise the
  next charge rates the unit between the two again. `month` rules skip them, being paid up front when first rated.
- A server's snapshots and its protection have no row of their own: they are part of the server's data. Once one was
  written to the server's row it is either on that row (live) or archived on its own (ended), never both and never
  neither (`internal/cloud/server_addons.go`). A write of the row that ends one archives it in the same transaction,
  and the rule above then bills it: created and removed between two hourly charges is one hour, once, on the line it
  would have had. A write that started from an older read of the row decides only on what it knew: what another
  request added or ended since stays as that one left it (`MergeServerAddons`).
  A protection is one unbroken time that the server was seen protected. The start on the VM's tag gives the line its
  start, or, if the tag has none yet, the moment the portal first sees a completed sync, but a tag that a rollback, a
  restore or an operator changes neither ends the line nor moves its start. A protection is billed from its first
  completed sync on, also while it reads `syncing` again because its HA resource is gone: that time is billed at the
  next charge, not only once it is active again. One whose replication job has never completed a sync is not billed,
  whatever start an earlier protection left on the tag: a job made again by hand is another job, also when no read saw
  the server without one, and is billed from its own first completed sync on. A protection seen again after its end
  (its replication job removed and made again by hand) is a new line from then on, and so is one that a server's new
  row gets, or whose tag is more than an hour old when the row first gets it: the time before is not billed again. A
  new line costs what it costs for a server or a volume deleted and made again: with an `hour` rule the hour the job
  is made again in can be on both lines, and with a `month` rule the new line, if it is still there on a later day
  (UTC), is charged for the rest of the month on top of what the ended line paid. The upgrade to this behaviour
  changes no running protection: one that is on its server's row keeps its line and its start. A snapshot on a
  server's new row is billed from when that row was made, on a line of its own: the time before is on the old row's
  line. With an `hour` rule the hour of the change can be on both, and with a `month` rule the rest of the month is
  charged again, as for the server itself (see the known limits below). For a server that the portal takes over with
  its snapshots there is no old row: they are billed from that moment, and the time before is not billed.
  It ends when the portal sees it gone: right after a portal action, at the next full sync for a removal made in
  Proxmox. A read that fails or is incomplete ends nothing: the row keeps what it had until a read can tell. One that
  came and went without any read seeing it is not billed. Lifetimes that ended before the upgrade to this behaviour are
  not on record, and no issued bill changes. One charge of the running month can: a server deleted this month while its
  protection read `syncing` after a completed sync owes the time from that protection's last charge to the delete, once.
- Update per-rule/per-attribute applied amounts: `round16(perUnit) × diff` (a new
  amount), accumulated for `ADD_TO_TOTAL`. Each applied rule carries the time unit of the pass
  that charged it (`timeUnit`). `OVERWRITE_TOTAL` stores the amount as is, on
  the first charge too: it is a month-to-date total, not a per-unit price.
- Re-derive `item.NetAmount = round16(the other time units' share + min(Σ this time unit's
  applied, cap))`.

The result is a bill whose items track a running, capped, cadence-accurate cost.

**Known limits of the snapshot and protection lines.** What is billed in cases the portal cannot tell apart, or does not
see in time:

- A removal made in Proxmox is seen at the next full sync, up to 15 minutes later: at most one started hour too much.
  The same when a protection is disabled while a refresh of the server is running.
- A snapshot or protection that came and went without any read seeing it is not billed, also a protection whose first
  sync completes and that ends before the next full sync or refresh: its short life is lost.
- A server deleted while a refresh is just seeing its protection's first completed sync is not billed for that
  protection: at most one started hour lost.
- A job made by hand after a full sync has read the VM, whose first sync completes before that sync's repair step
  seconds later: the VM gets its start tag and its HA resource although the server has no bill line yet. An operator
  sees high availability on and no protection line until the next full sync or refresh. If the protection ends before
  that, it is not billed: at most one started hour lost.
- A row that the release before this one left with a completed sync and no start, and whose protection ends before the
  row's next write after the upgrade (15 minutes at most), is not billed: at most one started hour lost, once.
- A row that the release before this one billed for a job that had never synced, because its HA resource was there,
  stays billed after the upgrade until the protection ends.
- A replication job made again by hand with its HA resource left in place, and no read in between, stays billed
  through its first sync, however long that takes: it reads the same as a server that HA has just moved to its other
  node. The same if Proxmox still holds the old job's last sync, which a forced removal can leave for a moment.
- A server that HA has moved, and whose HA resource is removed before its first sync from the new node, reads like a
  job made again: its line ends, the time until that sync is not billed, and a new line starts there. The same if
  Proxmox has lost its record of the last sync and the HA resource is gone. With a `month` rule that new line is
  charged for the rest of the month again.
- Every end and return that the portal sees is a new line, with no upper bound: with an `hour` rule, a job removed and
  made again by hand ten times in an hour is ten more started hours. With a `month` rule only a line that is still
  there at a month pass of a later day (UTC) pays, for the rest of the month from its start: ten times within an hour
  is paid once, and such a protection pays at most once a day.
- A protection that no read could see for more than an hour after its start is billed from when it is seen: the time
  before is lost.
- When a server gets a new row, for example because its VM got another hardware UUID, its snapshots and its protection
  get new lines. With an `hour` rule the hour of the change can be on both lines: one started hour too much for each.
  With a `month` rule the rest of the month is charged again on each new line, as for the server itself: with a rule
  of 10 a month that is 9.96 too much for a change on the 1st, 5.01 on the 16th and 0.50 on the 30th. Only a site that
  prices snapshots, protection or servers by the month is affected; the default prices have no `month` rule. The
  customer cannot avoid it. The old row is archived and the new one made in two steps, and the time between them is
  not billed.
- While Proxmox cannot be read, the row keeps what it had and stays billed until a read can tell; after 30 minutes
  without a good read nothing on that provider is billed (*Metering staleness*).
- Hours are counted from elapsed time. If the charge at a full hour did not run, something that lived from 05:50 to
  06:10 is one hour at the next charge and not two: one started hour lost. This holds for servers and volumes too.

**Each time unit has its own cap** (`ownApplied`, #596). A pass rates the rules of its own time unit
only, so once another time unit has charged an item (its `minute`, `hour` or `month` counter is above
0), this pass's share of the item is what its applied rules of this time unit hold, capped at this
pass's cap; the rest of the net is the other time units' share, as their own passes capped it. A
resource type priced on two time units therefore bills both in full: an hour rule of 0.064 and a
month rule of 10 over a whole 30-day month bill 10 + 720 × 0.064 = 56.08. Before, the cap of one time
unit was compared with the net of all of them: the hours stopped at 564 (46.08 billed), and with a
month rule of 100 the hour rule never charged. The applied rules of this time unit are those tagged
with it, a rule that no longer rates the resource (a plan change, a resize onto a rule with another
filter) included, so a month rule replaced mid-month is not paid twice: a month rule of 10 replaced
by another of 10 still bills 56.08 with the hours, and one replaced by a rule of 20 bills 66.08 (the
highest month rule). Each pass tags the applied rules of its results before the gate, so an entry
written by a build without tags is tagged while its rule still rates the resource; until then it
counts when its rule is in the pass's results. An untagged entry whose rule no longer rates the
resource (a month rule replaced before the upgrade, say) has no known time unit, so its item keeps
the old cap (its whole net) until the month ends: it bills what the build before did, never a
month rule on top of the one it replaced. An item no other time unit has charged is all this
time unit's, as before; a resource type priced on one time unit (every one of the seed) bills as
before. The share is re-derived at today's cap: a time unit that was
clamped and whose cap then rose above its applied total in the same month (its rate down, then up)
moves the difference into the other time units' share. The forecast (`ProjectedAccrual`) projects
each time unit against its own share in the same way.

### What is rated, and what is not

A resource is rated while its project is `ENABLED` **and** the profile that pays for it is `ACTIVE`,
and at no other time. In particular none of these is billed, then or later:

- the time a project is `DISABLED`, scheduled for deletion or being deleted;
- the time its profile is `SUSPENDED`;
- the time a server is in `ERROR` or `UNKNOWN` (its `instance` line: compute and the flavor's root
  disk. Its volumes, snapshots, protection replica and public IPs are separate lines and go on being
  billed: they hold storage and addresses whatever the VM does. A **stopped** server is billed in
  full, like a running one: it holds its node's resources). `BUILD` is the one state billed back,
  from the server's creation, once it is up;
- the time a provider's metering, or one project's on it, was stale (see *Metering staleness*).

A watermark moves only when a pass moves it, so "not billed later" needs a pass to move it while
nothing accrues. That is what the charge does (`billingjob/stopped.go`):

- **Every minute and hour pass covers the projects that are not rated, and the `SUSPENDED`
  profiles.** Their resources are fed as not eligible with the interval skipped: nothing accrues and
  the watermark follows the pass. When the project comes back the next pass counts from the unit it
  came back in, not from the unit it stopped in. A suspended profile therefore still gets a bill
  opened each month while it holds resources; it carries the watermarks, stays at zero, and is
  deleted at the send.
- **What a project ran up to the moment it stopped is billed.** Leaving `ENABLED` stamps
  `project.billingStoppedAt` (the status writes: a disable, a suspension, a scheduled deletion, an
  operator's status change). The passes that follow feed each resource once more ending at that
  moment rounded up to the unit, so the unit the project stopped in is billed, as a started unit
  always is, and the watermark rests on that unit's end. Feeding it again counts nothing.
- **A project is charged once more before it is deleted** (`ChargeStoppedProject`, called by the
  deletion job before the cascade). After the cascade the project's doc is gone and no pass lists it,
  so a project created and deleted between two hourly passes was never charged at all. This is the
  pass that would have closed the unit the project stopped in, run for that one project under the
  profile lock, and it is safe to repeat. A failure keeps the project for the next sweep; a cycle
  whose bill is already issued (`ErrChargeReconciliation`) is logged with
  `alert=project_final_charge_unbilled` and the deletion goes on. That is only when the issued bill
  did not count what the project ran: when every item's watermark is at or past the end of the unit
  it stopped in (or of its deletion, for a row deleted earlier), nothing is left to charge and the
  final charge returns without an alert. A project stopped at 23:50 on the 31st whose cascade keeps
  failing past the send at 00:30 is the case: the passes that held it billed the hour to 00:00
  before the bill was sent. The same check spares the profile a project leaves
  (`alert=project_move_unsettled`).
- **A project moving to another profile is settled on both** (`MoveProject`, around the write of
  `POST /project/{id}/billing/{bp}`, of the organization change and of the operator's
  `PUT /admin/project/{id}`), in one transaction with the write and under both profiles' locks: the
  profile it leaves is charged up to the move, and the profile it joins gets the project's items with
  their watermarks at the end of the unit the move fell in. Without that the joined profile opened
  each item at the start of the month and billed the month to date a second time. The unit of the
  move is billed once, to the profile that had the project when the unit started.
- **An organization re-pointed at another profile moves its projects with it** (`MoveOrganization`,
  around the write of the operator's `PUT /admin/organizations/{id}` and the Admin API's
  `PUT /admin-api/v1/organizations/{id}`). Every project of the organization with no profile of its
  own is settled as a project move is, all in the one transaction of the write. Before the write the
  hold of a project move applies to each `ENABLED` or `DISABLED` one (`MoveOrganizationBilling`): onto
  a profile that is `NEW` or `SUSPENDED`, or onto none, a project holding anything billable refuses the
  change with `409` (the message names the project), and an `ENABLED` project holding nothing is
  disabled in the same transaction. A project the hold disables is still charged up to the move on the
  profile left: it was being rated there until then. The Admin API's `POST /admin-api/v1/billing_profiles`
  with an `organization_id` re-points that organization at the `NEW` profile it makes, through the same
  move; a refusal removes the new profile again.

The same holds across a month boundary: a new month's bill is opened by the held passes too, so a
profile suspended on the 31st and resumed on the 2nd starts the new month's items at the resume.

Limits, all on the side of billing less:

- A `month` rule is paid up front, once per profile per month, at the first month pass that rates
  the resource. A project disabled over the 1st is charged it in full when it comes back, and a
  project moved between profiles is charged it by both. The seed has no month rule.
- A pass is a queued job that resolves the state it finds when it runs (`docs/durable-jobs.md`). A
  pass delayed past a resume sees the project up and bills its unit as running.
- With the scheduler off no pass moves anything. The first pass after it is switched on bills a
  rated resource back to its last watermark. A held one is billed only up to the end of the unit
  its project stopped in (`billingStoppedAt`), and the time it was held is written off. The pass
  goes by the state it finds: a project that stopped and came back while the scheduler was off is
  rated by then, and billed for the whole time.
- A project that left `ENABLED` on a build older than `billingStoppedAt` has no stop recorded: the
  unit it stopped in is not billed, and the time after is written off as above.
- Under `PROXCLOUD_BILLING_PROVIDER=external` none of this runs here: the requests carry the
  `ENABLED` projects of the `ACTIVE` profiles, as before, and what a gap costs is that service's rule.

### Resources charged by their running intervals

A server exists from its creation to its deletion and is charged for all of it. A resource that
stops and starts while its row lives (one that scales to zero) must be charged for the time it ran
only, on one bill item. The watermark alone cannot do that: it moves only when a pass charges or
skips, never with the clock, so after an idle hour the next pass would count the hour. Three optional
fields on the billing resource (`pkg/billingapi/resource.go`, copied by `pricing.FromAPIResource`)
say what such a resource needs. The `function` provider sets them (*Functions*, below), and a bucket and a container
registry set `variableRate`; a resource that sets none of them is charged exactly as before, and serializes as before
(all three are `omitempty`).

| Field | What it says | What the engine does with it |
|---|---|---|
| `chargeFrom` | The start of the running interval the resource is charged for | A `minute` or `hour` pass counts from the later of the watermark and `chargeFrom` cut to the unit (`getTimeUnitsDiff`). Never earlier than the watermark, so a unit two intervals share is charged once, at the first one's size. After the pass: nothing is counted, and the watermark still moves to the pass |
| `variableRate` | The rate changes while the resource lives | A `minute` or `hour` pass has no money cap (`updateBillItems`): the cap is one month at the pass's rate, and would freeze an item, and its watermark, whose rate fell. The unit limit still holds. A `month` pass keeps the cap for every resource: it counts one unit each time and runs every hour, so the cap is what makes a month rule charge once |
| `earlierInterval` | A closed interval (`chargeFrom` to `deletedAt`) that ended before the one the same resource reports after it | Rated on `minute` passes only, and only with both ends set (`SaveChargingToBill`). Its end is on a minute boundary, not an hour boundary: on an hour pass it would leave the hour watermark inside the hour and the running interval would count that hour again |

What stays as it is for every resource: the watermark moves only forward, never past the pass and
never past a deletion (`advanceWatermark` is unchanged); started units are counted up; the two
rounding functions; the unit limit per item per month.

What a provider of such a resource hands the engine:

- `chargeFrom` stamped once per interval, when it starts. If it moved forward while the interval
  runs and a pass was missed, the minutes before the new value would be lost.
- The end of an interval on a minute boundary: the start's minute plus the runtime rounded up to
  whole minutes, at least one (the rule of a sandbox, `billedEnd`). A stopped resource is returned
  with that `deletedAt` so its last part-minute is charged; fed again later it counts nothing.
- Earlier intervals before the resource's own, oldest first. The wrong order charges less, never
  more: the earlier interval is then behind the watermark.
- While a start has not served yet: `notEligibleForBilling` WITHOUT `skipInterval`. The watermark
  stays, and the first eligible pass bills back from `chargeFrom`, not from the end of the interval
  before it and not from the row's creation.
- `variableRate` on every such resource.

For whoever prices such a resource:

- **Per minute only.** An `hour` rule charges each clock hour in which an hour pass saw the resource
  running or just ended, and misses an interval that starts and ends between two hour passes. A
  `month` rule charges once a month, at the rate of the first month pass that saw it.
- Never price an attribute that is zero while the resource is stopped, and never filter on its
  status: a stopped interval that rates to nothing is skipped at the cap gate, and its last
  part-minute is then never charged.

Known limits. A pass that runs out of order charges the same minutes, all at the later pass's rate.
An earlier interval that no minute pass saw while the provider still reported it is not charged. A
stale pass (see *Metering staleness*) writes its time off for a running interval as for any
resource. Under `PROXCLOUD_BILLING_PROVIDER=external` a resource with `chargeFrom` or `earlierInterval` is not
posted at all (`ResolveByProfileID`): a rating service that does not know the fields would bill every idle gap as
running, so it bills nothing there instead. One with `variableRate` alone (a bucket, a container registry) is posted.

**The guard of this path.** `test/integration/billing_equality_test.go` charges one profile with a
row of every billable type through 23 passes on PostgreSQL (a repeated pass, passes out of order, a
stale meter, an archived row, the month-closing passes, the first passes of the next month) and
compares every bill after every pass with `testdata/billing_equality.golden.txt`: each applied
amount as an exact decimal, each counter, each watermark. The golden was written by the engine
before these fields existed. It is rewritten (`-update`) only when a bill is meant to change, and
its diff is then the change to review; a new billable type adds a row to the fixture. The function,
the one type that is charged by its running intervals, is charged to a second profile whose bills follow the first's in
the golden: adding it added lines and changed none. The container registry's row is in the first profile.
`pricing/bill_legacy_test.go` keeps that engine's accrual as a test-only copy and compares it with
the engine over random pass sequences.

#### Functions

`FunctionProvider` (`internal/cloud/billingresource/function.go`) reads the `FUNCTION` row the
portal writes with every boundary of a running interval (`internal/platform/project`,
`functionRowData`; [managed-functions.md](managed-functions.md)) and hands the engine:

- the running or last interval with `chargeFrom` = `runningSince` and `variableRate`, at the
  running count, or once stopped at `billedInstances` with `deletedAt` = the minute of
  `runningSince` plus the runtime rounded up (a `stoppedAt` before `runningSince` is one minute);
- every ended interval the row still keeps (`endedIntervals`, ten minutes) ahead of it, oldest
  first, as an `earlierInterval` resource at the count and size it ran with. The row's own interval,
  once stopped, is the last of them and is returned once;
- `notEligibleForBilling` without `skipInterval` while it runs and `readyAt` is unset: a start
  nobody has seen serving is held, then billed from `runningSince` once it is stamped. A start that
  ends without `readyAt`, whatever stops it (the deploy sync, the reaper, a suspend, a delete), is
  void: the portal leaves no `runningSince` on the row, and nothing of it is billed. A stop asks the
  cluster first and stamps `readyAt` when an instance is ready, so a start that served is billed;
- nothing for an interval that ended before the bill's cycle began: a function that did not run in
  a month (idle, suspended) has no item on that month's bill.

The invoice line: one item per function per monthly bill. Its minutes are the wall minutes in which
at least one instance ran; its amount is the sum per minute pass at the count that pass saw, so
the minutes times the size shown does not always give the amount. A count that changes between two
passes is billed from the pass that sees it; a minute an ended interval shares with the next one is
charged once, at the first one's count and size. A deleted function's row is archived with
`stoppedAt` and charged to that end on the next pass, once; a project that has left `ENABLED` is
charged up to that moment and not after (*What is rated, and what is not*). At the seed's rule (vcpus 0.00142, ram_gb 0.00018 per minute) one instance of
250m and 256 MiB is 0.0004 a minute: a function item is not summed with others (`ScaleUpItems`
sums sandbox items only), so it is invoiced 0.00 at 12 minutes in a month or less and 0.01 from 13.
Without a `function` rule nothing is charged and no watermark moves (an item is opened at zero): a
rule added later bills a running function back to the cycle start or to its start, whichever is
later. `test/integration/function_billing_test.go` charges each of these cases through the charge
job on PostgreSQL, to the cent at the seed's rule; `function_test.go` carries the provider's own
cases through the engine pass by pass.

### Resources whose values change

A charge bills the units since the item's watermark at the values it finds. Mostly that is one unit. It is more when
charges were missed, and when a rule rated the resource to nothing, because such a charge does not move the watermark:
the first charge of a bucket that got data after nine empty days would bill the nine days too. The optional field `past`
of the billing resource (`billingapi.PastValues`, `{until, values}`, oldest first) holds the values from before each of
its last changes. A `minute` or `hour` charge (`pricing.ChargeResource`) first bills the units before each change that no
charge has closed yet at the values of that time, and moves the watermark there also when they rate to nothing. Then it
bills the rest at the values now. The minute or hour of the change counts at the new values. A `month` charge does not
read the field.

A bucket and a container registry set it. The portal keeps up to 96 changes on the bucket's row (`data.pastUsage`,
`client.KeepLastUsage`), one for each clock minute the used size, the quota or the number of objects changed in, with the
time the portal saw the change. When the list is full, older changes keep only the first of each clock hour, which is
all an `hour` rule needs; a `minute` charge later than that bills what lies between at the next size it still knows.
A registry's row keeps the changes of its billed size, in whole GB, for 7 days (`data.sizes`,
`billingresource.RegistrySizes`), each with the time the registry measured it. What that means:

- A minute or an hour is billed at the size its charge finds. Those nobody charged are billed at the size the portal knew
  in them, and a quota or a fee per bucket is owed for them as for any other.
- A registry's charge finds the size of the moment it closes, also when it runs late. Minutes and hours that end with nothing
  stored cost nothing whatever is priced (they are `unobserved`), and a month in which nothing was stored is not billed.
- A bucket or a registry is `variableRate`: one that shrank is billed on at its new size. Without it the item would stand
  still at a month of the smaller size, and bill those hours at the larger one after it grew again.
- A registry sets `skipInterval`: a charge that rates to nothing (a price of zero, or none) moves the watermark, so that
  time stays free when a price comes. For a bucket, as for every other resource, it stays, and the first price is charged
  for the time back to its last change too.
- A `month` rule charges the size it finds, up to the largest size of the month: a smaller size later in the month takes
  nothing off.
- A separate rating service (`PROXCLOUD_BILLING_PROVIDER=external`) must know `past` and `variableRate`, and for a
  registry `unobserved` and `skipInterval` on a resource that is billed. One that does not bills all hours since its last
  charge at the size it is sent, those with nothing stored or without a price included, and may stop at a month of that size.

### Month-end forecast

The cost-info reads (`GET /project/{id}/cost-info`, `GET /bill/{bp}/cost-info`,
`GET /admin/billing-profile/{id}/cost-info`) report `forecastedMonthEndCosts` =
`currentMonthCosts` + what the charge job will still add before the month closes for the
resources it bills right now (`billing/forecast.go`). It is an estimate, and it reuses the charge
job instead of pricing anything itself: `billingjob.Service.ForecastInput` resolves the profile's
billable resources exactly as a pass does (an `ACTIVE` profile, its `ENABLED` projects, the provider
registry with its eligibility rules, the price-plan rules `ChargeRules` selects) and rates each one
with the same `Engine`, read-only. `pricing.ProjectedAccrual` then follows the bill-item accrual
from each item's watermark to the month end: the per-unit `round16` amount × the units left, stopping
at the time-unit limit and the item's cap for that time unit.

- **The month is the billing cycle**: UTC calendar months, the same for every profile (there is no
  per-profile time zone). The units left are `ceil((month end − watermark) / unit)`: right after the
  hourly pass, the whole hours left; between passes it includes the hour in progress. A `month` rule
  adds its amount once if it has not been charged this month (normally it has, up front).
- A resource charged by its running intervals is projected from `chargeFrom` cut to the unit when
  that is after the watermark, and without the item cap on `minute` and `hour` rules when it is
  `variableRate` (`ForecastResource.ChargeFrom`, `.VariableRate`), like the charge. Its earlier
  intervals are not projected (the next pass charges them, and the running interval already holds
  a minute it shares with them). A running function the reaper takes to zero stops at the end of its
  idle time after its last activity (`lastActiveAt` plus its idle seconds, on the charge's minute
  rounding); one kept at a floor of one instance runs to the month end.
- A bucket or a container registry is projected from its last change (`past`), at its size now. Units before it that no
  pass has closed are left out until the next pass bills them. While a registry is empty its `minute` and `hour` rules add
  nothing, also one with a price on `existence`.
- **Only what keeps accruing** is projected: an ineligible resource (a server in `BUILD`/`ERROR`) and a
  deleted one add nothing more; an ended or timed sandbox stops at its end. A suspended profile or a
  disabled project projects nothing: forecast = current.
- `forecastedMonthEndCostsByType` is `currentMonthCostsByType` plus the projection per category, so
  the categories add up to the total; each `topResourcePrices` entry's `forecastedCost` is its own.
- **Not modeled**: tax, savings-contract discounts and price-adjustment rules (the current cost is the
  sum of bill-item nets, without them, so the forecast is too); future price or resource changes.

`forecastApproximate` is true, with `forecastApproximateReasons`, when part of it is held at its
current cost instead of projected: `unrated` (the rules fail on a resource; its types are in
`forecastUnratedTypes`), `usage` (a usage total such as traffic, an `OVERWRITE_TOTAL` rule, stays at
its month-to-date value), `stale` (the metering of a provider, or of a project on it, is stale; its resources are not billed
meanwhile and stay at their current cost), `unavailable` (no projection could be made: the
forecast is the current cost), `external_billing` (`PROXCLOUD_BILLING_PROVIDER=external`: the
projection uses this repository's price plans, which the external service may not follow). The
admin profile list keeps `forecastedMonthEnd` = current, flagged approximate: projecting every row
of a list is too costly.

**Cost of a read.** The resolution runs a charge pass's reads for the profile (projects, cloud
rows, archived rows, metering, rules), on the primary. The request path goes through
`billing.CachedForecaster`: the resolved input is cached 60 s per (profile, UTC billing month),
concurrent requests share one resolution (singleflight), and a resolution is bounded to 3 s,
detached from the caller's cancellation. A profile with more than 2000 billable resources is not
resolved (snapshots and protections that ended this month are not counted: they add nothing more). A timeout, the cap, an error or a panic all give `unavailable`, never a failed read.
A timeout or the cap is remembered for the same 60 s, so such a profile costs one bounded
resolution per minute rather than one per request; other errors are retried on the next request.
Only the resolution is cached: bills are read fresh and the projection uses the request's time.

### Metering staleness

The state sampler stamps `meterState.lastOkAt` per Proxmox provider: the last pass in which the
cluster answered and at least one project's VMs were proved (or no project is attached). While there
is none the cache keeps its last-known state and billing goes on from it. Past 30 minutes
(`cloud.MeterStaleAfter`) every resource of that provider is rated `NotEligibleForBilling` +
`SkipInterval`: nothing accrues and the watermark moves, so the blind interval is written off
instead of being back-billed on recovery. The same moment raises the alert: an `ERROR` log
line with `alert=pve_metering_stale` and a `METERING_STALE` audit event, once per outage,
closed by `METERING_RECOVERED`. When the 30 minutes pass between the last failed sample and a good one,
the good one writes both: a charge in between has written its unit off. So does the first sample after the
API, or its scheduler, was down for longer than that. If the hourly charge runs before that first sample, it writes
off every hour since the item's watermark, also one that closed within the 30 minutes.

A provider that is `DISABLED` is not sampled. Its resources stay as last known and go on being billed, so the
sampler keeps its heartbeat going: that time is not written off, raises no alert, and no project waits in it.

**One project that cannot be proved waits alone.** The cluster answers, but one of the project's VMs
is locked, sits on an offline node or cannot be read ([vm-inventory-safety.md](vm-inventory-safety.md)).
The other projects of the provider are metered and billed as always. The waiting project is kept in
`meterState.unproved` with the last pass that proved it (`lastOkAt`) and the cause, and the rule above
holds for it by itself:

- **For 30 minutes after `lastOkAt`** its rows stay as last known and are billed. When it is proved again
  within that time nothing is lost.
- **After that** every resource of the project on that provider is written off: a minute or hour pass that
  finds the project stale charges nothing for the unit it closes and moves the watermark over it. That time is
  never billed later, and never twice. An hourly rule loses each whole hour whose closing pass (at the
  full hour) finds the project stale; an hour in which it was only stale in between is billed in full. A pass
  goes by the state at its own full hour or minute, also when it runs late and the project is proved by then.
  Traffic is rated on the month's total, not on time, so it is counted at the first charge after.
- **The first pass that proves it** updates its rows, and the next charge counts from the watermark.

**Stale time that no pass moved the watermark over** is not billed later either. No charge runs while the API is down,
a failed charge can be repeated after a newer one, and a snapshot or a server's protection found only afterwards says
itself since when it exists. The sampler keeps each stale time that is over, of a project or of the whole provider, for
two months in `meterState.unobserved` (stale from, proved again at), and the charge hands it to the engine as
`unobserved` on the billing resource: every charge leaves out each minute or hour after the watermark that ended in such
a time, and counts those before and after it. A separate rating service (`PROXCLOUD_BILLING_PROVIDER=external`) that
does not know the field bills that time.

**The disks of a server that is gone** stop being billed with it. The sampler retires a VOLUME row when it has proved
that the disk's VM is gone, or that another VM has its number; the full sync does it too, but reads no project that has
a locked VM. A disk that was removed from a server that is still there waits for the full sync, so for the lock to go.

What was written off can be read back: `METERING_STALE` and `METERING_RECOVERED` are audited once each for the
project, on the provider, with `projectId`, `project` and `lastOkAt` in the metadata; the `ERROR` line with
`alert=pve_metering_stale` names the project; and the provider's page in the operator console, from
`meteringWaits` of `GET /api/v1/admin/service/{id}`, lists every project that waits, since when and why. When a
pass proves no project at all the provider itself is taken as not answering, with its one alert, which also covers
every project that the last good sample still proved. A project that waited already at that sample goes stale before
the provider does and is announced by itself, also when it is proved again, or was disabled, in the meantime.

A VM that only a backup or a snapshot has locked (`backup`, `snapshot`, `snapshot-delete`) does not make its
project wait: it runs on, the sampler proves it by the same identity, and it is billed.

**A project that stops** (disabled, suspended, scheduled for deletion) is not sampled any more, so nothing proves it
later. Its last unit is judged at the moment it stopped, whenever the pass that closes it runs: billed when the
project had been proved within 30 minutes before the stop, else written off, also when the provider answers again by then.

A sandbox provider's heartbeat is the function sync's (`functionDeploySync` stamps `lastOkAt` after
each good list of the provider's function Deployments). Past the same 30 minutes its `function`
resources, and only those, are rated `NotEligibleForBilling` + `SkipInterval`: a function recorded
running on a cluster nobody can see is billed at its last known count for 30 minutes at most, then
written off until the sync lists the cluster again. Its sandboxes are read by their own job and do
not depend on it. A provider the sync never stamped is not stale.

### Charge-time bill adjustments

After rating every resource, `billingjob.billAdjuster` applies (in place):

- **Savings-contract discounts** (`Engine.ApplySavingsContractDiscounts`) — for
  each `ACTIVE` contract whose target item usage ≥ its `monthlyCommittedAmount`, a
  negative `SAVINGS_CONTRACT` adjustment (a contract paid upfront → `-min(committed, usage)`,
  at any usage; else `-min(usage, committed) × discountRate ÷ 100`, an exact DECIMAL128 division:
  12.5% is 12.5%). **There is no shortfall charge**: a month whose target usage stays below the
  commitment gets no adjustment and is billed at list price, with neither the discount nor a charge
  for the part of the commitment not used.
- **Price-adjustment rules** (`Engine.ApplyPriceAdjustmentRules`) — the enabled
  rules of the service's plans add a tiered `PRICE_ADJUSTMENT_RULE` adjustment.

Adjustments are stored on `bill.Adjustments` and move the taxed gross too.

**A bill's net never goes below zero** (`pricing.ClampAdjustments`, after the adjustments on every
pass and again at the send, after the items are rounded). Each adjustment is computed against the
usage by itself, so a flat subtract larger than the month's usage, or two discounts on the same
items, can add up to more than the items: the excess is taken off the negative adjustments, the
last one first. `SettleBillAmount` refuses a negative amount (`ErrNegativeSettle`): settling one
used to add the difference to the customer's account credit.

---

## 5. Bills & invoices

### The bill aggregate

`pricing.Bill` (table **`bill`**) has a `status` (`OPEN` → `SENT` → `PAID`), a
`billingCycle` ([first-of-month, first-of-next-month)), `items[]`, the settlement
collections (`adjustments`, `appliedAccountCredits`, `appliedPromotionalCredits`,
`collectedAmounts`), and `dueAt` / `sentAt`. Rows older than this release may still carry a
`lockedAt`, which nothing reads.

Each `BillItem` carries the running `netAmount` (scale 16 during accrual), the
`appliedPricePlanRules` breakdown (per rule, per attribute), and `timeUnits`
watermarks.

### The bill lifecycle

```mermaid
stateDiagram-v2
    [*] --> OPEN: charge cron creates<br/>current-month bill (locked)
    OPEN --> OPEN: each cadence tick<br/>accrues item costs
    OPEN --> PAID: monthly send —<br/>fully covered by credits
    OPEN --> SENT: monthly send —<br/>remainder due (+dueAt = sent + 7d)
    OPEN --> [*]: send-time delete<br/>(zero-cost bill)
    SENT --> PAID: pay-by-credit /<br/>card collect settles it
    PAID --> [*]
```

**One bill per cycle.** `ChargeBillingResources` runs in one transaction under the profile lock
(see [Bill writers and the credit lock](#bill-writers-and-the-credit-lock)): find the cycle's
`OPEN` bill or create it, rate, save. `hourlyCharge` and `monthlyCharge` share a cron spec and
have different ShedLock names, so they meet in one process every hour; replicas, the fan-out and
the debug triggers can join them. The section does no cloud or gateway I/O, and the table has no
unique index, so the lock is the whole guarantee. A second bill costs real money: an item first
seen on it starts its watermark at the cycle start and charges the month to date again.

**The month's last interval.** A minute or hour pass bills the interval ending at its timestamp,
so the pass landing on the 1st at 00:00 belongs to the month that just ended
(`billingjob.chargeCycle`). It tops up that month's `OPEN` bill and rates usage from that month's
metrics doc; the new month's bill opens on its next pass and starts at 00:00. A month rule is paid
up front, so its pass at 00:00 opens the new bill. The closing pass never opens a bill, because a
fresh bill would start every item's watermark at the cycle start and charge the month again:
- If the month's bill was issued, or was deleted after a pass inside the month charged it, the
  closing pass fails with `ErrChargeReconciliation`. Its durable job retries and ends as a dead
  letter (`docs/durable-jobs.md`), and that interval stays unbilled until an operator reconciles it.
- If no pass inside the month ever charged (the scheduler's first pass is the closing one: switched
  on between about 23:59:30 and 00:00:30 UTC on the last day), the month never had a bill. The
  closing pass has nothing to close: it logs `closing charge: nothing was charged in this month`
  and succeeds, and the month is not billed, the same as switching on after 00:00:30. The
  billing charge receipts of the month's passes tell the two cases apart.

A rollover the charge job misses altogether loses the same interval.

### Finalizing bills (send)

`billing.BillSendService.SendAllBills` (the daily `monthlyBill` cron,
`0 30 0 * * *`, after the passes closing the month) finalizes **every `OPEN` bill of a profile whose
cycle has ended**, oldest first (`sendBill.go`), each under the profile lock. Normally that is last
month's bill. A bill that was not sent in the month after its cycle (its charge work was still
queued or dead at every send of that month, the job was off, a send failed) is sent by the next
run that finds it free; it used to stay `OPEN` for good. The running month's bill is never sent.
Per bill:

1. Held back, and tried again by the next run, while durable charge work for its cycle is pending,
   running or dead (`docs/durable-jobs.md`). Nothing else holds a bill.
2. **Delete-if-zero** — a bill with zero total and no positive item is deleted.
3. Skip `SKIP` profiles.
4. `ScaleUpItems` — re-round every item net from scale 16 to scale 2 — then `ClampAdjustments`.
5. Settle the gross against the profile's credit balance
   (`pricing.SettleBillAmount`, promos first then account credits). **A promotional credit pays
   for a cycle it was valid in at any point**: its expiry is judged at the start of the bill's
   cycle, not at the send, so a credit that expired during the month, or between the month's end
   and a late send, still pays for that month. One that expired before the cycle began does not.
   It is not prorated: the whole remaining amount counts.
6. Flip **`OPEN → PAID`** if nothing is left unpaid, else **`OPEN → SENT`** with
   `dueAt = sentAt + 7 days` and a "bill generated" email. A bill that goes to `PAID` here has no
   `dueAt`: one left from an earlier send, before an operator moved the bill back to `OPEN`, is dropped.
   Either way `sentAt` is the issue date: the PDF and the console's bill page show the UTC days of
   `sentAt` and, when there is one, `dueAt`. A stored `dueAt` before `sentAt` is not shown. An `OPEN`
   bill shows neither, also when an operator moved it back to `OPEN` and both are still stored.
   `createdAt` is only when the cycle's bill was opened.

This is the linchpin: without send, `OPEN` bills never become `SENT`, so nothing
downstream (collect, dunning) has anything to act on.

### Built-in PDF invoicing

`billing/billpdf.go` renders self-contained PDFs with `go-pdf/fpdf`:

- **`BillStatementPDF`** — a consumption statement (header, statement dates,
  statement-for block, an items table with subtotal + adjustments + total, and a
  payments table of applied credits). Filename `Bill-<dd.MM.yyyy>.pdf`.
  The open statement previews the invoice's rounded items, including short sandbox
  runs grouped by project (see `ScaleUpItems` above). It omits items that round to
  zero. The provisional total uses full-precision usage. The invoice uses the rounded
  items, so its total can change even if usage stays the same.
  On a `SENT` or `PAID` invoice the PDF and API round the net after adjustments to two
  decimal places before applying tax, as collection does. For example, 111.17 less a
  10% discount leaves 100.053. At 9% tax the open statement shows 109.06. The invoice
  taxes 100.05 and shows 109.05, including 9.00 tax. Payments reduce the outstanding
  amount without changing the invoice total.
  - **Open statement only:** **Usage so far minus the rounded items above: this statement only**
    shows the difference before the subtotal when it exceeds one cent in either direction.
    A $0.11 server and ten disks at $0.0049 each show $0.11 in items and a $0.05 difference.
    With no adjustments or tax, the total is $0.16 with no **Rounding** line. Running resources
    keep accruing usage on their own rows. If each disk reaches $0.10 and the server stays at
    $0.11, the invoice shows ten disk rows and a $1.11 total.
  - **Open statements and issued invoices (sent or paid):** **Total after adjustments minus the rounded lines above**
    shows any gap over one cent after adding the printed adjustments. For example, three discounts
    of −$1.0045 each print as −$1.00 each. The difference of −$0.0135 prints as −$0.01.
    On a $100.00 invoice with 9% GST, that −$0.01 contributes to the $105.72 total.
  - **Open statements and issued invoices (sent or paid):** **Rounding** appears
    just before the total only for a remaining difference after tax (at most
    one cent, plus up to half a unit for currencies charged in whole units).
- **`CollectReceiptPDF`** — a payment receipt for a collect transaction (the
  bill-history "Download" button). Filename `Receipt-<txnId>.pdf`.

The console saves and displays `invoiceGatewayId` and `mailGatewayId` in the billing configuration, but
neither selection routes invoices or billing email. ProxCloud generates invoices and receipts locally.
`ListInvoiceGateways` in `billing/gateway.go` returns empty metadata, so the receipt download uses the local PDF.

---

## 6. Transactions & balance

### Credit & transaction entities

| Entity | Table | What it is |
|---|---|---|
| `pricing.AccountCredit` | `accountCredit` | A **spendable** credit balance in base currency (`amount` = live balance, `initialAmount` = original, with `invoiceCurrency`/`invoiceExchangeRate` for the FX view). |
| `billing.AccountCreditTransaction` | `accountCreditTransaction` | The deposit/refund **log** — `status` (`PENDING`/`SUCCESS`/`FAILED`/`CANCELLED`/`REFUNDED`), `amount`/`grossAmount`/`exchangeRate`, `externalId` (gateway PI), link to the minted `accountCredit`. |
| `pricing.PromotionalCredit` | `promotionalCredit` | A promo balance (`remainingAmount`, `expirationDate`); consumed before account credits. |
| `pricing.CollectTransaction` | `collectTransaction` | A card **charge** — `status` (`PENDING`/`SUCCESS`/`FAILED`/`CANCELLED`), `billId`/`orderId`, `amount`/`grossAmount`/`exchangeRate`, `creditCardId`. |
| `billing.CreditCard` | `creditCard` | A stored card (`tokenId` = gateway PM, `panMasked`, `tokenExpirationDate`). Validity is by expiry, not a status. |
| `billing.CreditCardTransaction` | `creditCardTransaction` | The register-card transaction (SetupIntent). |
| bank transfer doc | `bankTransfer` | A manual transfer deposit (`status`, `referenceNumber`, `accountCreditTransactionId`). |

Applied credits are embedded on the bill as `AppliedAccountCredit` /
`AppliedPromotionalCredit` / `AppliedCollectedCredit` sub-docs.

### Balance and due

`billing.BalanceService`:

- **`CurrentBalance`** = `scaleTotal( accountCreditTotal + availablePromotionalTotal
  − Σ scaleTotal(unpaid) )` over the profile's `SENT`/`OPEN` bills. Positive =
  credit on hand; negative = owed.
- **`CurrentDue`** = `Σ scaleTotal(unpaid)` over the same `SENT`/`OPEN` bills — so
  `balance = credits − due` reconciles exactly.
- **`DueBills`** = the `dueAt` instants of `SENT` bills whose `dueAt` has passed
  (the dunning trigger inputs).

**`billing.PayableAmount`** is what is left to pay with tax on `SENT` bills only, in
the profile's currency: the sum of the `unpaidGrossAmount` of those bills
(`ToBillDto`). Each bill is converted, taxed and rounded as a card is charged for
it. It is for display: nothing is settled or suspended by it.

The project dashboard shows both for the whole billing profile. **Outstanding** is
`CurrentDue`, before tax, on open and issued bills; **Amount due** is
`PayableAmount`. A bill of 512.00 with 10% tax beside an open bill of 42.50 shows
554.50 outstanding and 563.20 due. A figure that the caller may not read, or that
could not be read, is a dash, and so are this month's costs. Every amount but the
amount due is in the base currency. When the profile is invoiced in another
currency and there is no exchange rate, the amount due is a dash and the card says
so. The fields are in [api.md](api.md#project-cost-overview).

Per bill, the **unpaid amount** (`GetUnpaidAmountBillProductCurrency`) is
`scaleHalfUp( (Σ item nets + Σ adjustments) − Σ applied account/promo/collected
amounts )`.

### Settling a bill from credits

`pricing.SettleBillAmount` applies **promotional credits first**, then account
credits for the remainder:

- `TakePromotionalCredits` — walks candidates, decrementing `remainingAmount`,
  appending `AppliedPromotionalCredit` sub-docs (all base-currency math).
- `SettleAccountCredits` — 1:1, converting each leg through the credit's invoice
  currency; builds `AppliedAccountCredit` sub-docs (`invoiceAmount =
  scaleHalfUp(invoiceExchangeRate × settled)`, `grossAmount = tax(invoiceAmount)`, rounded to
  what a charge in the invoice currency can carry).

A completed **card** payment is applied via `ApplyPaidCollectOnBill`, which appends
an `AppliedCollectedCredit` using the transaction's **own frozen** exchange rate
and flips the bill `PAID` when nothing is left unpaid.
When account credit and a card split a bill, each part's tax is rounded separately, so their gross amounts can add up
to a cent more or less than the invoice total.

An operator's recorded payment (`RecordManualPayment`) settles the bill at the unpaid amount
that the bill page shows and the bill mail asks for (`unpaidGross`), the one a card is charged.
In a currency without cents that is a whole amount: a JPY bill of net 100.05 with 9% tax asks
for 109, and recording 109, or no amount, closes it. A received amount is taken at the currency's
own decimals (109.05 JPY is recorded as 109). A rest of less than half a unit shows as 0: a
payment without an amount closes the bill, is recorded as 0 received and gives no credit. A
payment above that amount pays the bill and the rest becomes spendable account credit, net of tax
(`metadata.overpaymentCredited` on the transaction). The rest is counted from what the bill owes before it is
rounded to whole units: 1000 JPY for a bill of net 1.49 without tax, which shows 1, gives 998.51. A third decimal
received above the shown amount (KWD) is not credited.

Client pay-by-credit is `billing.PayService.PayBillWithCredits`: the bill must be
`SENT`, the credit balance must cover the **full** unpaid amount (no partial), then
it settles, persists the consumed credits, flips `PAID`, and re-reviews suspension.

---

## 7. Payments

The `payment` package orchestrates money-in. The gateway is an interface
(`payment.Gateway`) built per integration, so flows are unit-testable with a fake
and live-testable against a sandbox. `payment.NewGateway` picks the card gateway
for an integration: **Stripe** (`StripeGateway`, `stripe-go` v82, keyed by
`secret.privateKey`) or **Airwallex** (`AirwallexGateway`, REST, keyed by
`config.clientId` + `secret.apiKey`; `config.sandbox` selects the demo host). Card
data never reaches the platform for either: the console confirms the intent in the
browser (Stripe Elements, Airwallex Elements) and the confirm callback re-reads the
intent from the gateway. A callback claims the PENDING transaction atomically before
crediting, so a replayed or concurrent callback credits once. There is no webhook
endpoint. A **bank transfer** manual gateway is also supported: the customer reports
the transfer (date, bank reference, optional proof up to 2 MiB), finance is mailed,
and an operator approves or rejects it; an operator can also record an offline
payment against a SENT bill (`POST /admin/bill/{id}/record-payment`, MCP tool
`record_bill_payment`). Issued bills carry a sequential invoice number
(`INV-<year>-<seq>`); refunds produce a credit note.

Payment gateways are `thirdPartyIntegration` docs (`billing/gateway.go`);
`ListGateways` maps each enabled one to a `PaymentGatewayDTO`
(`addCard`/`addFunds`/`metadata.publicKey`/`minDeposit`).

### Add funds → payment intent → callback → credit

`payment.AddFundsService.AddFunds` (deposit):

1. KYC gate (all verifications must pass) + amount/gateway/min-deposit validation. The minimum
   does not apply to a bill, a savings contract or an order.
2. FX the requested amount to the profile currency, then tax to a **gross**
   amount. A bill or an order sets both itself.
3. Persist a **`PENDING`** `AccountCreditTransaction`.
4. For **Stripe**: get-or-create the customer, create a `PaymentIntent`
   (`setup_future_usage = off_session`), and return its **client secret** for the frontend to
   confirm. The amount goes to a gateway in the currency's own units (see *Amounts and currencies*).
5. For **BankTransfer**: mint a `PENDING` transfer with a reference number — no
   external call.

```mermaid
sequenceDiagram
    participant FE as Frontend
    participant AF as AddFundsService
    participant DB as PostgreSQL
    participant ST as Stripe
    FE->>AF: POST add-funds (amount, gatewayId)
    AF->>AF: KYC + min-deposit, FX → gross
    AF->>DB: save PENDING AccountCreditTransaction
    AF->>ST: GetOrCreateCustomer + CreatePaymentIntent
    ST-->>AF: PaymentIntent (client_secret)
    AF-->>FE: client_secret
    FE->>ST: confirm card (client-side)
    FE->>AF: callback ProcessAddFunds(txnId)
    AF->>ST: RetrievePaymentIntent
    ST-->>AF: status
    alt succeeded
        AF->>DB: create spendable AccountCredit
        AF->>DB: txn → SUCCESS
        AF->>AF: review suspension, settle targeted bill
    else failed / canceled
        AF->>DB: txn → FAILED / CANCELLED
    end
```

`ProcessAddFunds` (the redirect callback) maps the gateway status
(`succeeded`→SUCCESS, `failed`→FAILED, `canceled`→CANCELLED, else PENDING). On
**SUCCESS**, `settleSuccess` branches:

- `orderId` present → mark the order `PAID` (`order.Repo.BindPaid`), **if the order takes the
  payment**: it is the paying profile's, the gross covers what it owes, and nothing paid it before.
  Otherwise the money becomes spendable credit like any deposit, the transaction is stamped
  `metadata.orderNotBound` and an `ERROR` line with `alert=payment_order_not_bound` is logged: a
  payment is never taken for nothing. A card charge with an `orderId` does the same. That credit is
  the net of the order, but no more than a deposit of the same money gave when the payment was opened,
  as the order may hold less tax than the customer pays now (`orderPrice.charge`, kept on the
  transaction as `metadata.creditIfOrderNotBound`);
- `savingsContractId` present (stashed in metadata) → **activate** the savings
  contract;
- otherwise → create a **spendable `AccountCredit`** from the transaction amount
  (converted to base currency), linked on the transaction so a refund can void it.

It then marks the txn `SUCCESS` (idempotent — only a `PENDING` txn may be
processed, guarding against a duplicate credit, and the credit's id is the
transaction's, so a settle retried after a failure cannot mint a second one. The
scanner re-drives a deposit left `PROCESSING` for 20 minutes), sends a thank-you email, and best-
effort re-reviews suspension + settles the targeted bill.

Whichever path settles a payment (a deposit, an order or contract that no longer takes it, a card charge for a bill or
for credit), a stored amount that is not above zero (zero, below zero or missing) settles nothing: no credit, nothing
paid on a bill, and the transaction stays `PENDING`. The bank transfer approval and a deposit's re-check answer
`400 Amount is required and must be positive.`; a card charge's re-check answers `200` and records that message on the
charge, as the scanner does ([The stuck-transaction scanner](#the-stuck-transaction-scanner)).

`RefundFunds` (admin) full-refunds the `PaymentIntent`, voids the spendable credit and
marks the txn `REFUNDED`. The gateway refunds a charge in full, so a deposit whose credit is
partly spent is refused with the amount spent, and so is the deposit of a savings contract
that still runs: cancel the contract first.

**Credit concurrency.** Every read-check-write of a profile's credit (pay a bill from
credit, bill issue, refund, an operator's edit or delete of an account credit) runs in one
transaction under `Repo.WithProfileLock`, a per-profile advisory lock.

**Bank transfers** leave `PENDING` once: approve, reject and the customer's cancel race on
a conditional update, and the loser gets a 409 naming the state.

### Amounts and currencies

Above the gateways an amount is a decimal in major units (10.50 USD, 1000 JPY, 5.120 KWD). Each
gateway converts on its own wire, from one table (`payment/currency.go`): ISO 4217's minor-unit
exponent with what Stripe documents differently (<https://docs.stripe.com/currencies>).

| Currencies | Decimals of a charge | Stripe's integer | Airwallex's decimal |
|---|---|---|---|
| most (USD, EUR, SGD, HUF, TWD, …) | 2 | amount × 100 | 2 decimals |
| zero-decimal: BIF, CLP, DJF, GNF, JPY, KMF, KRW, MGA, PYG, RWF, UYI, VND, VUV, XAF, XOF, XPF | 0 | the amount | whole units |
| ISK, UGX (zero-decimal, kept as two decimals by Stripe) | 0 | amount × 100, ending in `00` | whole units |
| three-decimal: BHD, IQD, JOD, KWD, LYD, OMR, TND | 2 (the last digit must be 0) | amount × 1000, ending in `0` | 2 decimals |

Every amount used to go to Stripe times 100, whatever the currency: a profile in JPY, VND or KRW
was charged a hundred times its bill, one in KWD or BHD a tenth of it. The gross a deposit or a
charge stores is rounded to what the currency can carry before it is stored
(`ChargeableAmount`, HALF_UP), so the transaction shows the amount the gateway was asked for. An
amount that is nothing in its currency (0.4 JPY) is refused before the gateway. The card
verification hold is 1.00, or 100 units in a zero-decimal currency.

### Deposit / collect by card

`payment.CollectService` charges a **saved card** synchronously (Stripe
`confirm=true`, no redirect):

- **`CollectByCard`** — client deposit-by-card → a spendable `AccountCredit`
  (no `billId`).
- **`CollectAll` / `CollectBillingProfile`** — the `monthlyCollect` cron
  (`0 0 7 1,5,9,13,16 * *`): for each non-suspended profile with `SENT` bills and a
  current card, charge the unpaid amount and `ApplyPaidCollectOnBill` (→ bill
  `PAID`). No card → a "customer has no card" email.

`runCollect` persists a `PENDING` `CollectTransaction`, charges the card, then
`processCollect` retrieves the PI and settles on SUCCESS. An amount with more decimals than its
currency carries goes to the gateway rounded HALF_DOWN (`gatewayAmount`); the stored gross is
already at that precision. A deposit by card rounds its net to two decimals like `AddFunds`, so the
credit it mints holds no fraction of a cent the card was not charged for.

### Register card

`payment.RegisterCardService` stores a card via a Stripe **SetupIntent** (no
charge). `RegisterCard` creates a `PENDING` `CreditCardTransaction` + SetupIntent
and returns `metadata.client_secret`; `ProcessRegisterCard` (the confirm callback)
stores the resulting card PaymentMethod as a `CreditCard` on success (empty
`metadata` map preserved) and marks the txn `SUCCESS`.

### Bank transfers

`AddFundsService.ProcessBankTransfer` resolves a manual transfer: `APPROVED` →
`settleSuccess` (credit the account), `REJECTED` → txn `FAILED` with the transfer's
comments, else no-op. The admin approve/reject endpoints
(`admin/banktransfer.go`) flip the transfer doc and call through to this settle.
Before the flip, the approve refuses a pending deposit whose amount is not above zero (zero, below zero or missing) with
`400 Amount is required and must be positive.` and writes nothing. The record edit,
`PUT /admin/account-credit-transactions/{id}` (an API route; the console has none), accepts any amount and clears every
field it is not sent: correct the amount by sending the record's fields as stored with the amount changed, then approve
again.
A transfer already `APPROVED` whose deposit is still pending (a settle that failed after the flip) answers another
approve with that `400` while the amount is not above zero, then with `409` once it is corrected: re-check the deposit
instead (`GET /admin/account-credit-transactions/{id}/sync`).

### The stuck-transaction scanner

`payment.TransactionScanner.Scan` (the `paymentGatewayTransactionScanning` cron,
every 20 min) re-drives `PENDING` transactions in the window `(now−24h, now−20min)`
through the same idempotent `Process` paths the callbacks use — so a deposit whose
callback never landed, or a collect a pod died mid-processing, eventually resolves.
A stuck charge on an already-`PAID` bill never settles it again: if the gateway says it
succeeded it becomes spendable credit, otherwise it is `CANCELLED`.

A failed re-check says nothing about the payment. Only the gateway answering 404 (no such
intent) closes the transaction as `FAILED`. Any other error (network, 5xx, rate limit,
rejected credentials, a removed integration) leaves it `PENDING` with the reason in
`gatewayMessage` or `errorMessage`, and the next pass asks again. The 24 hour window is the bound.
Past it the scanner stops asking and logs an error on the way out, and the row stays `PENDING`,
because the money may have moved. A late gateway callback or the operator's
`GET /admin/account-credit-transactions/{id}/sync` can still settle a deposit, and
`GET /admin/collect-transactions/{id}/sync` (Re-check in the operator console) asks the gateway about a charge the same
way a scan does. A bill charge stays in the in-flight guard for as long as it is `PENDING`, however old, so a long gateway
outage cannot lead to a second charge for the bill; past the window a customer retry is told to contact support. The row's
`errorMessage` says why. A gateway answer of cancelled ends the charge as `CANCELLED` by itself.
A deposit or charge the gateway says succeeded but whose stored amount is not above zero stays `PENDING` with
`Amount is required and must be positive.` recorded and a warning logged, and each pass asks the gateway again until the
window ends. To settle it, correct the amount with the record edit (`PUT /admin/collect-transactions/{id}` for a charge,
`PUT /admin/account-credit-transactions/{id}` for a deposit, sending the record's fields as stored: see
[Bank transfers](#bank-transfers)), then re-check it. Close refuses it, since the gateway says it succeeded.

A succeeded charge that still needs to be recorded on a bill stays `PENDING` if its conversion details are incomplete:
`The charge could not be settled: the charge currency is required.` or
`A positive exchange rate is required for a cross-currency charge.` Correct the stored currency or rate with the same
charge edit, then re-check. A same-currency charge needs no exchange rate. If the message is
`The charge could not be settled: the billing base currency is unavailable.`, restore a readable billing base-currency
configuration, then re-check. These refusals leave the bill unchanged.

`POST /admin/collect-transactions/{id}/close` ends a charge by hand: one with a gateway reference only when the gateway,
asked again at that moment, says it did not succeed (declined or never confirmed). A charge that may still capture
(processing, waiting for authentication or capture) is refused: cancel it at the gateway, then re-check. A charge with no
gateway reference (the process stopped between creating the row and the gateway's answer) cannot be asked about: look for
its id as the reference at the gateway, then close it if nothing was charged.

A bill blocked by such a charge stays `SENT`, so it keeps counting for dunning and auto-suspension (`DueBills`, and the
balance). That is deliberate: see the C4 changelog entry of 2026-11-07.

### Bill writers and the credit lock

A bill is replaced whole, so everything that reads one and writes it holds the profile lock
(`pricing.ProfileLockKey`, through `billing.Repo.WithProfileLock` outside pricing): the charge,
pay with credits, issuing or deleting at send, a recorded manual payment, a card charge settling,
and the admin bill update and delete. A move between profiles takes both, in sorted order. Gateway
calls stay outside it, except a deposit refund, which holds it across the gateway call so the
credit cannot be spent meanwhile; a charge for that profile waits behind it. A charge succeeding on
a bill that was paid some other way meanwhile becomes spendable credit, and one the bill already
holds changes nothing.

### Duplicate bills from older releases

Before the charge took the profile lock, a site could get two bills for one profile and cycle.
Both are invoiced and both count in the balance and the amount due. Look for them on an installed
site, before the 1st if you can: an `OPEN` pair becomes two invoices at the next send.

<!-- duplicate-bills-list -->
```sql
SELECT doc->>'billingProfileId' AS profile, doc#>>'{billingCycle,startDate}' AS cycle, count(*) AS bills,
       jsonb_agg(jsonb_build_object('id', id, 'status', doc->>'status', 'net',
         (SELECT coalesce(sum((v #>> '{}')::numeric), 0) FROM jsonb_path_query(doc, '$.items[*].netAmount') v)) ORDER BY id) AS detail
FROM bill GROUP BY 1, 2 HAVING count(*) > 1;
```

A bill that holds no money can go. This removes `OPEN` duplicates with no item above zero and no
adjustment, keeps one bill in every group, and takes the same lock as the charge, so it is safe on a
running site:

<!-- duplicate-bills-delete -->
```sql
BEGIN;
SELECT pg_advisory_xact_lock(hashtext('billing-profile-credit:' || p))
FROM (SELECT DISTINCT doc->>'billingProfileId' AS p FROM bill WHERE doc->>'status' = 'OPEN'
      GROUP BY doc->>'billingProfileId', doc#>>'{billingCycle,startDate}' HAVING count(*) > 1) d;
DELETE FROM bill WHERE id IN (
  SELECT id FROM (
    SELECT id, has_money, row_number() OVER (PARTITION BY profile, cycle ORDER BY has_money DESC, id) AS n
    FROM (
      SELECT id, doc->>'billingProfileId' AS profile, doc#>>'{billingCycle,startDate}' AS cycle,
             jsonb_path_exists(doc, '$.adjustments[*] ? (@ != null)')
             OR EXISTS (SELECT 1 FROM jsonb_path_query(doc, '$.items[*].netAmount') v WHERE (v #>> '{}')::numeric <> 0) AS has_money
      FROM bill WHERE doc->>'status' = 'OPEN'
    ) o
  ) r WHERE n > 1 AND NOT has_money
) RETURNING id, doc->>'billingProfileId' AS profile;
COMMIT;
```

Run the first query again. What it still lists holds money on both sides, or was already issued, and
needs a person: a resource on both bills has been charged twice for the time they overlap, so compare
the lines, keep the correct total, and delete the other bill (`DELETE /api/v1/admin/bill/{id}`) or
refund it if it has been paid. Until then the charge keeps writing to the oldest `OPEN` bill of the
pair. An item only on the newer bill is re-billed on the oldest at the next pass, so clear such a pair
soon: waiting raises the amount to refund.

### Volume rows that hold another project's disk, from older releases

On the Proxmox provider a volume's id names its VM's number (`<storage>:vm-<vmid>-disk-<n>`), and
Proxmox gives a freed number to the next VM of any project. Until v0.14.1 a write made for the new
VM's project could land on the row the old VM's project still had under that id (#692): the old
project then reads, and is billed for, a volume with the new project's server name and size, and the
new project's disk has no row (not listed, not billed, not in its quota). The usual way there is a
Kubernetes worker scaled away in one project and a server created in another within the same 15
minutes.

From v0.14.1 no such row is written. A row written before is not repaired by the sync: it carries
the SMBIOS UUID of the other project's VM, so its own project's sync cannot prove the disk gone, logs
`VM exists outside the expected pool` for `VOLUME` at every run, and stops there, before that
project's networks, isolation and security group checks. It ends by itself only when the other
project's server is deleted. Look for such rows on a site that ran an older release with more than
one project on one Proxmox provider:

<!-- foreign-volume-rows-list -->
```sql
SELECT v.id, v.doc->>'externalId' AS volume, v.doc->>'projectId' AS billed_project,
       s.doc->>'projectId' AS server_project, s.doc->>'externalId' AS vmid
FROM "cloudResource" v JOIN "cloudResource" s
  ON s.doc->>'type' = 'SERVER' AND s.doc->>'serviceId' = v.doc->>'serviceId'
 AND s.doc->>'externalId' = v.doc#>>'{data,volume,vmid}'
 AND s.doc#>>'{data,pveUUID}' = v.doc#>>'{data,volume,pveUUID}'
WHERE v.doc->>'type' = 'VOLUME' AND s.doc->>'projectId' <> v.doc->>'projectId'
  AND v.doc#>>'{data,volume,pveUUID}' <> '';
```

Each line is a volume row of one project on the server of another: the disk is the server's
project's. Removing the row is safe on a running site. The next sync of `server_project` gives the
disk its row there, billed from then on, and the sync of `billed_project` runs to its end again:

<!-- foreign-volume-rows-delete -->
```sql
DELETE FROM "cloudResource" v USING "cloudResource" s
WHERE v.doc->>'type' = 'VOLUME' AND s.doc->>'type' = 'SERVER' AND s.doc->>'serviceId' = v.doc->>'serviceId'
  AND s.doc->>'externalId' = v.doc#>>'{data,volume,vmid}'
  AND s.doc#>>'{data,pveUUID}' = v.doc#>>'{data,volume,pveUUID}'
  AND s.doc->>'projectId' <> v.doc->>'projectId'
  AND v.doc#>>'{data,volume,pveUUID}' <> ''
RETURNING v.id, v.doc->>'externalId' AS volume, v.doc->>'projectId' AS billed_project;
```

Keep what it returns: `billed_project` paid for that volume, at the other disk's size, from the day
the server was created, and no history record says so; correct its bills by hand. The queries find a
server's or a worker's disk. A detached volume (its disk is on a holder VM, which has no server row)
that took a reused number is not found by them: there the sign is the sync's warning above for a
volume no one moved between pools by hand, and the row to delete is that project's row under that
volume id. A pair with no stored UUID (a row from before UUIDs were stored, or a row that holds an
empty value) is not matched either: an unknown UUID does not prove whose disk it is, and
[VM inventory safety](vm-inventory-safety.md) says how its owner is settled by hand.

From v0.14.1 a write that finds another project's row under the id it was about to write changes
nothing and logs `the id is held by a row of another project` with both projects, the id and the
row. The stale row is retired by its own project's sync (every 15 minutes, when it can prove the VM
gone), and the disk gets its row at the next sync of its project. A warning that comes back for the
same id for longer than that names a row its project's sync cannot retire: the lines above, or
[VM inventory safety](vm-inventory-safety.md).

---

## 8. Savings plans

A **savings plan** (`billing.SavingsPlan`, table **`savingsPlan`**) is an
admin-authored commitment offer: `savingSchedule[]` keyed by `durationMonths`,
each with **upfront** and **no-upfront** discount **tiers** (`startAmount` →
`discount`). `available` + `accessMode`/`billingProfiles` gate eligibility.

A **savings contract** (`billing.SavingsContract`, table **`savingsContract`**)
is a profile's accepted commitment. `CreateSavingsContract`:

1. Resolve the available plan; reject a duplicate contract for the same plan,
   **`ACTIVE`** or **`PENDING_PAYMENT`**. The commitment must be positive.
2. Match the schedule by `durationMonths`.
3. Pick the discount from the upfront-or-no-upfront tiers: the **max** discount
   among tiers whose `startAmount ≤ monthlyCommittedAmount`.
4. `startDate` = first of current or next month (`startDate` request =
   `CURRENT_MONTH` / `NEXT_MONTH`); `endDate = startDate + durationMonths`.
5. Persist the contract (`monthlyCommittedAmount`, `discountRate`, `paidUpfront`,
   `targets`): **`ACTIVE`** without upfront payment, **`PENDING_PAYMENT`** with it, plus
   `upfrontAmount` = commitment x months, less the discount.

Statuses: `PENDING_PAYMENT` → `ACTIVE` → `EXPIRED` (or `CANCELLED`). During charging,
only an `ACTIVE` contract covering the whole cycle discounts the bill: once target usage
reaches the committed amount, or from the first unit for one paid upfront, whose usage up to
the commitment is prepaid (see §4). Cancelling keeps what a bill already holds and stops
further discounts.

An upfront contract is paid with `POST /payment/deposit/{bp}` carrying
`savingsContractId`. `AddFunds` requires it to be the caller's own contract and
`PENDING_PAYMENT`, and takes its `upfrontAmount` as the amount, whatever the client sent.
When that deposit settles (card callback, or an operator approving the bank transfer)
`activateSavingsContract` activates the contract instead of minting credit. A term whose start
has passed restarts at the current month. If the contract no longer wants the money (cancelled
meanwhile, another amount) the deposit becomes spendable credit. A paid upfront contract cannot be
cancelled or extended by the customer; one awaiting payment can be cancelled. An operator
creating a contract in the admin console sets it `ACTIVE` directly and answers for the payment
(`paymentRecordedBy`, optional `paymentReference`), and
`POST /admin/savings-contracts/{id}/record-payment {reference}` does the same for a
`PENDING_PAYMENT` contract paid outside the portal.

An upfront contract with neither a paying deposit nor an operator on record never discounts,
whatever its status (`SavingsContract.UpfrontUnpaid`). Contracts from before payments were
enforced are in that state as `ACTIVE`: `HoldUnpaidUpfrontContracts` moves them to
`PENDING_PAYMENT`, priced, at every API start and logs their ids. It is idempotent, and leaves
alone what they already discounted and contracts past their `endDate`. An admin edit cannot set
one back to `ACTIVE`.

**Expiry** — `SavingsService.ExpireContracts` (daily `0 0 0 * * *`) flips every
`ACTIVE` contract past its `endDate` to `EXPIRED`, cancels its reminders, and sends
a contract-expired email.

**Expiry reminders** — a two-phase pipeline over `reminderNotification` docs
(`billing/reminder.go`):

- **Schedule** (daily) — `SendExpiryReminders` reads
  `savingsContractNotificationConfig.reminderDaysBeforeExpiry`, and for every active
  contract ending within `max(days)+1` days, creates one `IN_PROGRESS` reminder doc
  (idempotent).
- **Dispatch** (hourly) — `ProcessReminderNotifications` walks `IN_PROGRESS` docs,
  re-evaluates days-until-expiry, sends the single tightest due reminder (marking
  earlier missed windows as sent without emailing), and flips the doc `DONE` when
  all windows are sent.

That remains the default legacy best-effort mode. Opting in with
`PROXCLOUD_MAIL_REMINDER_OUTBOX_ENABLED=true` instead commits the ACTIVE contract /
canonical expiry generation / tightest window, frozen rendered encrypted outbox
and `deliveryQueuedAt`/`outboxIds`/skipped markers in one primary transaction.
It requires the strict >=32-byte key and does **not** enable SMTP dispatch: queued,
blocked, suppressed and no-recipient states are not delivered. Existing `sentAt`
means legacy processed/no-resend evidence only. Local cancel/extend/expire and
admin invalidating edits/delete atomically cancel pre-intent outbox work; no-op
admin edits preserve future windows. Any durable history prevents direct SMTP
fallback after disabling the producer. [Rollout/migration limits](mail-outbox-safety-limits.md).

In both modes, while `savingsContractNotificationConfig.sendExpiryNotification` is
stored `false`, both phases do nothing: no doc is created, and `IN_PROGRESS` docs are
left as they are and neither sent nor queued until it is on again. Reminders already
queued in the outbox stay queued. Absent or any value other than `false` counts as on.

---

## 9. Promotions & credits

### Promo codes and redemption

A **promotion code** (table **`promotionCode`**, admin-created) has a `code`,
`amount`, an optional validity window (`validFrom`/`validUntil`), a
`creditValidityDuration`, `targetOrganizationIds[]`, and a `status`.

`promotion.Handler.redeem` (`POST /promotion/{billingProfileId}/code?code=`)
redeems a code into a **promotional credit**:

1. Resolve the profile's org **with a membership check** on the caller.
2. Guard `promotionCodesEnabled` on `billingConfiguration`.
3. `validateRedeemable` — case-insensitive code lookup; reject blank/missing
   (`Invalid code. `), `DISABLED`, before-`validFrom`, after-`validUntil`, or an
   org not in `targetOrganizationIds`.
4. Reject if already redeemed by this org
   (`promotionCodeRedemption`, dedup key `promotionCodeId + organizationId`).
5. Mint a `PromotionalCredit` (`initialAmount` = `remainingAmount` = the code
   amount; expiry from `creditValidityDuration`, ISO-8601 duration parsed, else a
   far-future sentinel), and record the redemption.

### What activates a profile

`billingConfiguration.autoActivationFlow` holds the constraints (`billing/activation.go`), each `REQUIRED`,
`ALTERNATIVE` or `DISABLED`. With none set, the first save of the billing details activates a `NEW` profile. An operator
and the Admin API activate whatever the constraints say.

| Constraint | Met when |
|---|---|
| `paymentMethod` | a card is saved that expires after this month, or a deposit is made. `paymentMethodCard` and `paymentMethodDeposit` say which by the same rule; they have no effect while `paymentMethod` is `DISABLED`. A deposit counts from `minimumDepositAmount` on (base currency, without tax): the credits made from payments, summed, refunded ones left out. Never met while `autoActivationEnabled` is off |
| `billingProfileValidation` | an operator approved a `billingProfileValidation` of the profile. A save of the details that leaves the profile `NEW` queues one, unless one is `PENDING` or `APPROVED` (`Repo.requestValidation`) |

They are checked at the first save of the billing details, when a card is saved or a deposit settles
(`Repo.ActivateOnPayment`), and when a validation is approved. A change of the constraints activates nobody by itself.

### Sign-up & provisioning promotional credits

On activation (`billing/activationservice.go`). The `NEW → ACTIVE` write is conditional, so of
two activations that both read the profile `NEW` (a deposit callback and an operator) one mints
and the other stops:

- **Sign-up bonus** (`signUpBonus`) — an affiliate-referred profile
  (`affiliateId` set) gets a one-time 10-credit, 60-day promotional credit,
  stamped in `customInfo` so it never re-applies.
- **Provisioning credits** (`provisionPromotionalCredits`) — each entry of
  `billingConfiguration.provisioningSettings.promotionals[{amount, daysValidity}]`
  mints a promotional credit for the newly-activated profile.

---

## 10. Suspension lifecycle (dunning)

Automated suspension is decided by pure predicates in `pricing/suspension.go` and
orchestrated by `billing.SuspensionJob` (the `autoSuspensionJob` cron, every 30
min).

**Policy** — `BillingAutomaticSuspensionConfig` (global on
`billingConfiguration.suspensionConfiguration`, or the profile's own when
`overwriteSuspension`): `enabled`, a `type`, a `suspendedAt` limit, and
`notifications[]` (dunning warning limits). Two trigger types:

- **`BALANCE`** — eligible when `balance ≤ limit.balance`.
- **`DUE_DATE`** — eligible when any due bill is at least `limit.days` past its
  `dueAt`.

`StartAtSuspensionLimit` picks the notification "entry" limit (BALANCE → max
balance threshold; DUE_DATE → min days), falling back to `suspendedAt`.

A profile's own policy replaces the global one whether the global one is enabled or not. With the global policy off,
only `ACTIVE` profiles with `overwriteSuspension` are loaded for evaluation. A profile override requires a negative net
balance (including for `DUE_DATE` when credits cover a late bill). An explicit `enabled: false` exempts the profile;
clearing the override instead restores the platform default.

`PUT /api/v1/admin/billing-profile/automatic-suspension/{id}` rejects an enabled override with an absent, invalid or
ambiguous cut-off or incomplete warning row (400, no write). Use `suspendedAt.balance` below zero for `BALANCE` or
`suspendedAt.days` of at least one whole day for `DUE_DATE`. Warnings require a balance or nonnegative whole days
respectively; zero is valid for a warning. Older cards also sent zero for empty fields. A stored zero cut-off, even
one entered deliberately, cannot be distinguished from an empty field. The job logs and skips the entire invalid
override, including warnings and payment review, without falling back to the global policy or changing the stored
record. Correct it, disable it or clear it on the profile's **Suspend** tab. Check existing zero warnings too.

**Upgrade and rollback.** Review each override before upgrading: the first pass can warn and suspend in the same run.
No migration rewrites these settings. Before rolling back, correct or disable invalid overrides, especially zero
cut-offs: an older build can enforce them when the global policy is on and ignores overrides when it is off.
Disabling or clearing an override does not itself resume a profile. If no policy applies, use **Resume**.

**Per profile** (`executeBillingProfile`), for an `ACTIVE`, non-reseller profile
that has crossed its start limit:

1. Create (or reuse) an `IN_PROGRESS` `SuspensionProcess` (table
   **`suspension`**) with a notification slot per configured limit.
2. Mark + send each not-yet-sent notification whose limit is crossed
   (`MarkNotificationsToSend`) — a "before suspension" dunning email + audit.
3. If the **`suspendedAt`** limit is also crossed, **suspend**: process → `SUSPENDED`,
   profile → `SUSPENDED`, then best-effort cloud suspend, a suspend email and audit.

**Resume** — `ReviewBillingProfile` (called on every balance-clearing event: a
paid bill, a successful deposit/collect) re-evaluates a profile with an
open/suspended process; when it is no longer eligible it flips the profile back to
`ACTIVE` (best-effort cloud resume) and marks the process `RESOLVED`. This can include a suspension made by an operator
while a warning process was open (`SuspendProcessIfExists`). Without an open process an operator must use **Resume**.

A suspend, resume or activation applies to the projects the profile pays for: attached to it directly, or in an organization
that references it with no profile of their own. The project's status moves first, on a fresh read, with a retry when another
status change wins meanwhile. A loss that survives the retries is logged as an error.

**A suspension saves `SUSPENDED` before its cloud walk.** The walk disables each project and then pauses its VMs, which takes as
long as the VMs take, and a member opening a project during it must find the profile suspended. A walk that fails or stops halfway
never undoes the suspension: the profile stays `SUSPENDED`, and every `autoSuspensionJob` pass walks each `SUSPENDED` profile again,
whatever suspended it and whether or not automatic suspension is on. A project an operator enables under a suspended profile is
disabled again by that pass; to keep it up, resume the profile. The pass reads each profile again just before its walk, so one
resumed while an earlier one is being walked is left alone.

**A resume brings back what a suspension paused, and nothing else.** PVE keeps no record of why a VM is paused, so the walk writes
`pausedBySuspension` on the VM's `cloudResource` row before it pauses the VM, and the resume leg only touches marked rows: a VM
stopped by a tenant, or paused by someone else, stays as it is, including one a member stopped while the project was held. The
mark clears once a resume has read the VM as running or stopped on its node. A failed node read leaves the VM to the next pass,
marked or not, since `/cluster/resources` reads running for a paused VM. The resume walk runs on `context.WithoutCancel`, like the
suspend, and a resume that fails or stops halfway is retried: every `autoSuspensionJob` pass goes through the marked rows, resumes
those in an `ENABLED` project, and first enables a project a dead resume left `DISABLED`, if billing allows it and no operator
disabled it. A VM paused by a build older than the mark has none: its resume is **Start**, which a tenant or operator can press.

**A billing profile cannot be deleted by its owner** while it is `SUSPENDED`, has a negative balance, or still pays for a project
(409). Deleting it would free the project from the suspension, or leave it `ENABLED` with nothing to rate it. An operator's delete
keeps its own guards (any bill, any card) and refuses a profile that pays for a project on the same rule, directly or through its
organization (400).

**What `DISABLED` means** — metering, the sync and rating cover only `ENABLED` projects, so a `DISABLED` project refuses what
would add usage with a 409: every create, an object upload, new or rotated S3 keys, and every cloud action outside
`allowedWhileDisabled` (`internal/platform/project/cloud_writes.go`). That list is reads, stop, delete, detach, and removing
snapshots, backups and objects. S3 keys already issued keep working against the object store itself until the project is
deleted.

**A negative balance alone refuses no create.** No create reads the balance. Three requests do read it, and are refused below
zero with the profile `ACTIVE` and nothing suspended: the owner's delete of the profile (409, the paragraph on the delete above),
and the two that change who pays for a project, `POST /api/v1/project/{id}/billing/{billingProfileId}` and
`PUT /api/v1/project/{id}/organization` (400 "The billing profile is not valid for changing." when the profile the project
leaves or the one it would move to reads below zero; `profileValidForChanging`, `internal/platform/project/handler.go`). A
project cannot leave a profile in debt this way. What refuses a create is the project's status
(`refuseNewUsage`, on every cloud create: servers, Kubernetes clusters, managed databases, sandboxes and functions alike), and
billing holds a project `DISABLED` only while the profile that pays for it is not `ACTIVE`: suspended, or not active yet (a
project created under a `NEW` profile, or moved to one or to an organization with none, see below). Under an `ACTIVE` profile
the only way there is a suspension. The payment mode changes nothing here: a `PREPAID` profile whose usage has run past its
credit keeps creating, and keeps being charged, until the policy above suspends it. With automatic suspension off, which is
how an installation starts (no seed sets `suspensionConfiguration`), that is never for a profile without a policy of its own.
With it on, it is the first
`autoSuspensionJob` pass after the `suspendedAt` limit is crossed, so up to 30 minutes later, and it is a suspension: there is
no state that only refuses creates. The walk disables each project, deletes its running sandboxes
(`Handler.DeleteProjectSandboxes`) and pauses its running servers (`billingCloudSuspender.pauseProjectServers`, `cmd/api/main.go`);
a resume brings back the servers the walk paused and no sandbox. Paused sandboxes and sandbox snapshots are kept, and none is
resumed or woken while the project or the profile is held (`sandboxBillingGate`). The end of the suspension does not open that
resume: the saved lifecycle is held everywhere today (`SavedLifecycleAvailable`, `internal/cloud/sandbox/runtime_saved.go`), so
the resume of a paused sandbox is refused with or without a suspension. Functions are kept, and the reaper
(`ReapFunctions`) takes them to zero instances while the project cannot be billed.
A **platform** `BALANCE` policy can still have a `suspendedAt` balance of 0 (eligible at `balance ≤ 0`). This applies
only to profiles that inherit it; per-profile overrides cannot use a zero cut-off.
The comparison includes the limit. At 0 an `ACTIVE` profile with no credit and no bill is suspended at the first pass, and a
suspended profile that pays every bill lands on exactly 0 and stays suspended: it resumes only with a balance above the limit
(above the highest warning limit where the policy has warnings, `StartAtSuspensionLimit`). A `suspendedAt` just below zero
(-0.01) stops only a profile that owes. The policy does not read the
payment mode either: a global `BALANCE` limit also covers `POSTPAID` profiles, whose balance goes below zero as soon as their
open bill holds more than their credit. Sandboxes and functions also read the paying profile's status on the request itself
(`sandboxBillingGate`), so they are refused from the moment the profile is `SUSPENDED`, before the walk has disabled the project.

**A negative balance is not by itself a debt past due.** The balance counts the running month's `OPEN` bill
([Balance and due](#balance-and-due)), so a profile with no deposit, one that settles its bills by card or was activated by
validation, reads below zero as soon as that bill holds a charge. A rule that refused creates below zero would refuse every such
profile, which is why the limit is the operator's policy and not a fixed one. The customer page
`web/client/src/docs/content/concepts/billing-and-metering.md` says the same in the customer's words, and
[auth.md](auth.md#organization-roles-and-what-follows-them) says who in an organization reads the balance.

**What lifts `DISABLED`** — an operator's enable, a resume of the profile that paid for it, its activation, or opening the
project when nothing holds it any more: billing is unconfigured or the paying profile is `ACTIVE`. A project an operator disabled
(`disabledByOperator`) comes back only through an operator, whatever billing does. Disabling a project billing already holds
sets that flag, so the operator can keep it down past a resume.

Moving a project to a `NEW` profile, or to an organization with no profile or a deleted one, disables it. The move is refused with
a 409 while the project holds anything billing rates: a VM, volume, bucket, file share, public IP, image, Kubernetes cluster,
managed database, or images in the container registry (as last measured, so for up to about an hour after the last delete).
Storage counts because S3 keys already issued keep working while the project sits `DISABLED` and unrated. With
billing unconfigured profiles stay `NEW` for good and nothing is rated, so none of this applies and the project stays as it is.
A provider that has been removed has nothing left to ask, so only the project's rows count. A provider that is there and cannot
be read refuses the move with a 503, since what runs there is not known. An operator's move of an `ENABLED` or `DISABLED` project
(`PUT /admin/project/{id}`) follows the same hold, but not the refusals about leaving a suspended or indebted profile.

### Billing-profile status lifecycle

```mermaid
stateDiagram-v2
    [*] --> NEW: profile created for org
    NEW --> ACTIVE: activation constraint passed<br/>(deposit / card / KYC / admin / validation)
    NEW --> SKIP: invoices never sent
    ACTIVE --> SUSPENDED: dunning — suspendedAt limit crossed<br/>(BALANCE ≤ / DUE_DATE overdue)
    SUSPENDED --> ACTIVE: balance clears<br/>(deposit / collect / pay-bill → review)
    ACTIVE --> ACTIVE: charged every cadence<br/>while balance holds
    SUSPENDED --> [*]
    ACTIVE --> [*]
```

`SuspensionProcess.status` runs `IN_PROGRESS → SUSPENDED → RESOLVED`.

---

## 11. End-to-end money path

```mermaid
flowchart TD
    subgraph Metering
        CR["Cloud resource cache<br/>cloudResource + usageMetrics"] --> BR[BillingResource<br/>Values + type]
    end
    subgraph Rating[Charge cron — minutely / hourly / monthly]
        BR --> RULES[Applicable price-plan rules<br/>for profile + service]
        RULES --> ENG[Rating engine<br/>tiers + filters + modifiers]
        ENG --> ACC[Accrue onto current OPEN bill<br/>capped, cadence-accurate]
        ACC --> ADJ[Savings + price-adjustment<br/>bill adjustments]
    end
    ADJ --> BILL[(OPEN bill)]
    BILL --> SEND[Monthly send — scale up,<br/>tax, settle vs credits]
    SEND -->|fully covered| PAID[(PAID)]
    SEND -->|remainder| SENT[(SENT + dueAt = +7d)]
    subgraph Collection
        SENT --> COLLECT[monthlyCollect —<br/>charge current card]
        SENT --> PAYCRED[Client pay from<br/>account/promo credits]
        DEP[Add funds / deposit by card<br/>Stripe PI → callback] --> ACRED[Spendable<br/>AccountCredit]
        ACRED --> COLLECT
        ACRED --> PAYCRED
    end
    COLLECT -->|settled| PAID
    PAYCRED -->|settled| PAID
    SENT -->|unpaid past dueAt /<br/>balance ≤ limit| SUSP[Dunning → SUSPENDED<br/>+ VM suspend]
    SUSP -->|payment clears balance| RESUME[Review → ACTIVE<br/>+ cloud resume]
    RESUME --> BILL
```

---

## 12. Tables reference

| Table | Owned by | Contents |
|---|---|---|
| `billingProfile` | `billing` | The billed account. |
| `billingConfiguration` | `billing` | Base currency, promo toggle, suspension config, provisioning settings, time-unit limits. |
| `pricePlan` / `pricePlanRule` | `pricing` | Priced bundles + their rules. |
| `priceAdjustmentRule` | `pricing`/admin | Bill-level tiered adjustments. |
| `taxRate` | `pricing` | Tax rates (whole-percent levels, audience, window). |
| `bill` | `pricing`/`billing` | The accruing/sent/paid bill aggregate. |
| `accountCredit` | `billing` | Spendable credit balances. |
| `accountCreditTransaction` | `billing` | Deposit/refund transaction log. |
| `collectTransaction` | `pricing`/`billing` | Card-charge transactions. |
| `creditCard` / `creditCardTransaction` | `billing` | Stored cards + register-card transactions. |
| `bankTransfer` | `billing` | Manual bank-transfer deposits. |
| `promotionalCredit` | `pricing`/`billing` | Promo/sign-up/provisioning credits. |
| `promotionCode` / `promotionCodeRedemption` | admin/`billing` | Promo codes + per-org redemption records. |
| `savingsPlan` / `savingsContract` | `billing` | Commitment offers + accepted contracts. |
| `suspension` | `billing` | Dunning process records. |
| `reminderNotification` | `billing` | Savings-contract expiry reminders. |
| `thirdPartyIntegration` | `billing` | Payment/invoice gateway integrations. |

---

## 13. Admin surface

Admin handlers (`internal/platform/admin`) manage the config the client flows
consume. Permissions are noted per area.

- **Price plan** (`priceplan.go`, perms `admin:price_plan:*`) — CRUD + clone for
  plans and rules; `GET .../resource-types` serves the billing-resource catalog;
  rule validation rejects tiers where `to < from`, and a time unit or a resource type the charge does not know. A
  clone refuses such a stored rule with `400` too, before it writes anything; delete guards against a plan in
  use by external services or projects (cascade-deletes its rules).
- **Price adjustment rule** (`priceadjustmentrule.go`) — CRUD; `pricePlanId` is
  immutable on update; `.../usage` sums `OPEN`-bill adjustment amounts for the
  rule.
- **Savings plan / contract** (`savingsplan.go`, `savingscontract.go`, perms
  `admin:savings_plan:*`) — CRUD; contract create mirrors the client validation
  (available plan, no duplicate ACTIVE, schedule/discount-tier resolution).
- **Tax** (`tax.go`, perm `admin:tax:manage`) — create/update/delete; delete
  guards a rate that any profile is pinned to (`taxConfiguration`); update keeps the
  window fields and `rateLevels` that the body leaves out.
- **Transaction** (`transaction.go`, perm `admin:transaction:read`, read-only) —
  merged collect + account-credit transaction lists per profile and platform-wide;
  `.../download/{id}` streams a receipt PDF.
- **Bank transfer** (`banktransfer.go`, perm `admin:transaction:manage`) —
  approve/reject → settle via `ProcessBankTransfer`, the approve checking the deposit's amount first
  ([Bank transfers](#bank-transfers)).
- **Account credit** (`accountcredit.go`, perms `admin:account_credit:*`) — manual
  create/list/update/delete of spendable credits (cross-currency create is a
  configurable integration). A create refuses an amount of zero or below with
  `400 Invalid amount`, as the Admin API's `POST /account_credits` does; an
  update refuses an `amount` below zero with the same answer and accepts `0`,
  what is left of a used-up credit. A credit has at most 2 decimals: the create, the
  update, the Admin API's create and the edit of a deposit record refuse more with
  `400 Invalid amount: a credit can have at most 2 decimals.`, and a credit made from a
  payment has 2 as well. Credits stored with more before this rule stay as they are.
- **Promotional credit** (`promotionalcredit.go`) and **promotion code**
  (`promotioncode.go`, perm `admin:promotional_credit:manage`) — manual
  create/update/delete; code push to organizations.

---

## 14. Cron schedule

These producers are registered only when scheduler enablement is explicitly
configured. Under the native provider the charge rows enqueue durable work; a
successful enqueue is not completion of billing. External billing retains its
separate HTTP dispatch and owns its billing-only jobs.

| Job | Spec (`sec min hr dom mon dow`) | Effect |
|---|---|---|
| `minutelyCharge` | `30 * * * * *` | accrue `minute`-cadence rules |
| `hourlyCharge` | `0 0 * * * *` | accrue `hour`-cadence rules |
| `monthlyCharge` | `0 0 * * * *` | accrue `month`-cadence rules |
| `monthlyBill` | `0 30 0 * * *` | finalize every OPEN bill whose cycle has ended → SENT/PAID, after the passes closing the month |
| `monthlyCollect` | `0 0 7 1,5,9,13,16 * *` | collect SENT bills via card |
| `autoSuspensionJob` | `0 */30 * * * *` | dunning + auto-suspend |
| `paymentGatewayTransactionScanning` | `0 */20 * * * *` | re-drive stuck PENDING transactions |
| `savingsContractExpiration` | `0 0 0 * * *` | expire ended contracts |
| `savingsContractExpiryReminders` | `0 0 0 * * *` | schedule expiry reminders |
| `reminderNotifications` | `0 0 * * * *` | dispatch due reminders |

These are the billing crons; the jobs that feed them (cloud sync, the minutely
Proxmox and sandbox state reads, metrics) are in
[jobs-scheduling.md](jobs-scheduling.md#job-catalog). Sandbox minutes ride on
`minutelyCharge`: `sandboxStateSync` (`10 * * * * *`) reads every sandbox's state
twenty seconds before it, so each running sandbox has its row when the minute is
charged.

Jobs run under a distributed lock (`atMostFor` / `atLeastFor`) so only one pod
runs each tick.

## 15. Config flags

- **`PROXCLOUD_BILLING_PROVIDER`** (`proxcloud.billing.provider`, default `native`) —
  which engine charges bills. `native` is everything documented in this file,
  running in-process against PostgreSQL. `external` delegates only the rating step
  to a separate billing service (`PROXCLOUD_BILLING_URL` + `PROXCLOUD_BILLING_TOKEN`
  become required); proxcloud still resolves what to bill. See
  `internal/platform/billingprovider` and `docs/configuration.md`.
- **`PROXCLOUD_JOBS_SCHEDULER_ENABLED`** (default false) — allows new scheduled
  work. `PROXCLOUD_JOBS_DEBUG_TRIGGERS` alone gates the unauthenticated management
  triggers (`POST :8081/debug/run-charge` and the rest; development and lab only);
  the scheduler does not expose them. On a production install run a charge on demand
  with `POST /api/v1/admin/job/billing/rate?timeUnit=…` (admin credential). Neither
  flag pauses accepted PostgreSQL jobs.
- **`PROXCLOUD_JOBS_RABBIT_FANOUT`** (`proxcloud.jobs.rabbit-fanout`, default false)
  is retired; true fails startup with migration guidance. It must not be used to
  enable or switch native/external dispatch.
- **`billingConfiguration`** — a site normally has one. With several, the jobs and the API read the default one
  (`defaultConfiguration: true`, the one the operator console edits; the first by id when none is the default):
  `Repo.currentConfig`. The base currency is the exception: it stays the first configuration's, because stored prices,
  credits and bills are in it and nothing converts them.
- **`billingConfiguration.baseCurrency`** — the product/base currency all bills
  accrue in.
- **`billingConfiguration.settings.timeUnitLimits`** — the units of each cadence in a month: the
  charge's cap and the price display's multiplier (else the 30-day-month defaults; see *Time units
  and their divisors*). The operator's create and update (`POST` / `PUT
  /api/v1/admin/billing/configuration`) refuse with `400` any key but `minute`, `hour` and `month`, a
  value that is not a whole number, `month` other than 1, `hour` above 744 and `minute` above 44640 (a
  31-day month). Absent, `null` or 0 keeps the default. The charge reads the values as whole numbers:
  a fraction would fail every charge pass and the forecast, and a `month` of 2 would charge a month rule
  twice.
- **`billingConfiguration.suspensionConfiguration`** — the global dunning policy.
- **`billingConfiguration.provisioningSettings.promotionals`** — provisioning
  promotional credits minted on activation.
- Payment gateway integrations (`thirdPartyIntegration`) — the Stripe secret /
  public key + `minDeposit` live here.
