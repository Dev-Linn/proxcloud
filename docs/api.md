# API Overview & Conventions

This is an orientation and conventions doc for contributors — not an exhaustive
endpoint reference. The admin console's docs (`/docs/reference/overview`, and the MCP
tool reference at `/docs/reference/mcp-server`) are hand-written markdown pages
(`web/admin/src/docs/content`); the route source (`internal/server/server.go` and each
package's `Routes`) is the authority. `/openapi.json` serves the embedded OpenAPI 3.1
document of the customer API (`internal/server/openapi.json`, `internal/server/openapi.go`):
every route registered under `/api/v1` except the operator `/api/v1/admin/**` routes and
the provider callbacks under `/api/v1/internal/**`. Each operation currently carries its
method, path, path parameters and envelope-level answers; request and response shapes are
added per area. `TestOpenAPIParity` fails when a registered customer route is missing from
the document or the document names a route the router does not have (`go test
./internal/server -run TestOpenAPIParity -update` adds or drops operations). The E2B API
publishes its own document at `/e2b/openapi.json`.

ProxCloud exposes three HTTP surfaces, all mounted on the same router
(`internal/server/server.go`):

| Surface | Base path | Auth | Style | Envelope |
|---------|-----------|------|-------|----------|
| Customer API | `/api/v1` | OIDC JWT (`auth.main` or `auth.admin` realm) **or** a customer's `pk.sk` personal access token | camelCase | `CustomHttpResponse` (`{data,errors,paging,...}`) |
| Admin API | `/admin-api/v1` | SigV4 **or** admin-api-realm JWT | snake_case | `{data}` / `{data,next_marker}` / `{error}` |
| MCP | `/mcp` | OIDC JWT **or** a `pk.sk` key (personal access token or admin hmac key) | MCP tools | JSON tool results |
| E2B-compatible sandboxes | `/e2b` | a project's sandbox API key (`X-API-Key`) | E2B's camelCase | E2B's `{code, message}` errors; [e2b-compat.md](e2b-compat.md), document at `/e2b/openapi.json` |

All four are described in `docs/auth.md`. The management port (`:8081`, separate
from the API port `:8080`) additionally serves health probes and, only with
`PROXCLOUD_JOBS_DEBUG_TRIGGERS` on, the unauthenticated debug triggers — see
`docs/configuration.md`. On demand in production, use `/api/v1/admin/job/*`
([jobs-scheduling.md](jobs-scheduling.md#manual-triggers)).

## Customer API — `/api/v1`

Authenticated with a customer (`auth.main`) JWT or that customer's personal access
token; operator-console JWTs reach `/api/v1/admin/**`. Responses use the `CustomHttpResponse`
envelope (`pkg/httpx/response.go`):

```json
{ "data": { ... }, "errors": null, "paging": null, "redirectUrl": null, "authRedirect": null }
```

- **Null fields are omitted** on the wire (only non-null fields serialize). An
  empty/`null` data response is `{}`.
- Field names are **camelCase**.
- A single error is an object (not an array): `{ "errors": { "code": <int>, "message": "<key>" } }`.
- A few endpoints return a bare object/list with no envelope (e.g.
  `account/details`, some affiliate reads) via `Raw`.

### Project cost overview

`GET /api/v1/project/{id}/cost-info` returns the costs of the project and the
funds of the billing profile that pays for it. The MCP `get_project_cost` tool
passes through the same response.

**A field that is left out is unknown, not zero.** An amount that was read and is
zero is `0`; so is every amount of a project with no paying billing profile.

| Fields of `data` | Left out when |
|---|---|
| `balance`, `accountCredit`, `promotionalCredits`, `dueAmount` | the caller lacks `billing_profile:read`, the organization lookup for the paying profile fails, or that amount cannot be read (`balance` needs the credits and the bills) |
| `currentMonthCosts`, `lastMonthCosts`, `forecastedMonthEndCosts`, `proratedMonthEndCosts`, `forecastApproximate`, `forecastApproximateReasons`, `forecastUnratedTypes`, and the breakdowns `projects` and `billingProfileCostInfo` | as above, or the bills cannot be read |
| `payableAmount` | as above, or the profile or the tax rates cannot be read, or something is payable and there is no exchange rate from `currency` to `payableCurrency` |
| `payableCurrency` | as above, or the profile cannot be read; it is sent when only the exchange rate or the tax rates are missing |
| `currency` | the installation has no base currency, or it cannot be read; it needs no permission |

Two amounts say what is owed:

- `payableAmount` is what is left to pay **with tax** on issued (`SENT`) bills,
  in `payableCurrency`, the currency of the billing profile. It is the sum of the
  `unpaidGrossAmount` of those bills and what a card is charged for them. A bill
  paid past its total takes nothing off the others.
- `dueAmount` is the unpaid **net**, before tax, of issued and open bills. It is
  the figure that `balance` (credits minus due) uses.

`dueAmount` and every other amount except `payableAmount` are in `currency`, the
base currency.

### Project locations

`GET /api/v1/project/{id}/resource-types` lists the locations of the project's providers with the resource types each
offers. A location of an object store carries, for a caller who may read the project's API access:

- `s3Endpoint`: the address S3 clients use.
- `s3Region`: the region they sign with. It can differ from the location's `region`: a store installed by Managed
  services is signed with `us-east-1` and sits under the site's own region key.

Both are left out when the provider lists several regions and this location is not the signing one.

### Bucket usage

The `data` of a `BUCKET` resource holds the last usage that was read (`sizeInBytes`, `sizeInGb`, `objectCount`, and
`quotaBytes` with a quota) and, once one of them changed, `pastUsage`: up to 96 entries, oldest first and at most one a
minute, each with the numbers before a change and `until`, the time the portal saw it. The charge uses it for minutes or
hours it has not billed yet.

### Billing profile summary

`GET /api/v1/project/{id}/billing` (MCP `get_project_billing`), the billing profile reads
(`GET /api/v1/billing-profile` and `/billing-profile/{billingProfileId}`) and the operator's
`GET /api/v1/admin/billing-profile/{id}` answer the profile with four figures: `balance`,
`accountCredit`, `promotionalCredit` and `currentMonthUsage`. Each is left out when it could not
be read (`balance` needs the credits and the bills). A missing figure is unknown, not zero; an
amount that was read and is zero is `0`.

### Creating a resource once: `Idempotency-Key`

`POST /api/v1/project/{id}/cloud` (every resource type) takes an optional request header `Idempotency-Key`: 1 to
255 printable ASCII characters without spaces, chosen by the client, one per thing it wants created (a UUID). A
create is not safe to repeat blindly: a client whose connection dropped while a server was being built does not
know whether the server exists. With the header:

| The key was… | Answer |
|---|---|
| never seen in this project from this caller | the create runs |
| used by a request that still runs | `409`, `Retry-After: 10`; nothing is created |
| used by a create that succeeded, same body | the status of the first answer and the resource it created **as it is now**, with the response header `Idempotency-Replayed: true`; nothing is created |
| used with a different body | `422` |
| used by a create that failed | the create runs again (a failure frees the key, and so does a server whose build failed after its `202`) |
| used by a create whose resource was deleted since | `409` |

A key is the caller's: it is kept per project and per signed-in user (the token's issuer and subject), so another
member of the project who sends the same key and body gets a create of their own, never the first member's resource
(a keypair, which has no project, included). It is kept for 24 hours after a successful create, and for 30 minutes
when its request never finished (the API pod was restarted): until then a retry is answered `409`. What is stored is
a hash of the key, an HMAC-SHA256 of the body under a key derived from the platform's encryption key
(`proxcloud.encryption.default.key`, so a server's `adminPass` in the body cannot be tested against what is stored),
the status and the resource's id, never the body or the answer. A replay therefore answers the
resource's row: a secret that a create shows once (a generated private key) is not shown again. Without the header
a create behaves as before. A create body is at most 1 MiB (`413`).

The customer console sends a key with every server create: one per submission, reused while the form is unchanged
and replaced when the form changes or a create succeeds. On a `409` with `Retry-After` it goes to Servers and says the
server is still being created.

### A server create answers `202` (Proxmox)

`POST /api/v1/project/{id}/cloud` with `"type": "SERVER"` on a Proxmox provider checks the request, picks the node
and holds the project's quota, then answers **`202 Accepted`** with the server's row, before any VM exists. The
build (clone, configuration, disk, firewall, seed, start: about 40 s on the lab, up to 15 minutes for a full clone of
a large image) runs in a durable job (`pve.server.create/v1`, [durable-jobs.md](durable-jobs.md)). Every check the
create made before still answers at once: `400` for a request that cannot be built, `409` for the quota, the capacity
or a spread group, `503` for a cluster that cannot be read.

The row answered with keeps its `id`. Until the server exists:

- `data.server.status` is `BUILD` and `externalId` is `pc-build-<unix>-<nonce>`, not a vmid; `data.jobId` names the
  job. The row is not billed and does not count in the quota twice (the create's reservation holds it).
- Actions and a delete answer `409` "The server is still being created. Try again in a moment", with
  `Retry-After: 10`, as for a VM still being built. So does a volume create, an image or a volume attach that names
  the row's `id` as its `serverId`.
- Once built, the row takes the server's data: `externalId` is the vmid, `data.server.status` its state (`ACTIVE`;
  `SHUTOFF` for one that did not start: start it from its page). A server whose project was suspended or started its
  deletion while a stopped process's job resumed it is taken as it is and left stopped.
- A build that fails sets `data.server.status` to `ERROR` and `data.server.fault.message` to the reason. A refusal
  the build itself meets arrives this way, not as the create's status: a privilege the provider's token lacks (the
  seed's `Datastore.AllocateTemplate`), an image deleted while the create waited ("Image … is no longer available").
  Such a row may only be deleted (`DELETE` removes the row; there is no VM); an action on it answers `409` "The create
  of this server failed. Delete it and create it again". It is kept for 24 hours. One reason leaves a server that may
  be this create's: "The platform was updated while this server was created and cannot tell whether it was made. Look for
  a server of this name in the list before you create it again."
- The create's audit event (`CLOUD_RESOURCE_CREATE`) is written when the job ends, in the name of who asked:
  `SUCCESS` under the vmid, or `FAILURE` with the reason the row shows. A refusal of the request itself is audited at
  once, as for any create.

Read the row (`GET /api/v1/project/{id}/cloud/{resourceId}`) until its status is no longer `BUILD`; the console's
Servers page and server page refresh every 5 s while a server builds. A restart of the API during the build does not
lose it: another process resumes the job within about a minute (`PROXCLOUD_JOBS_LEASE_DURATION`). An install wired
without the job store (tools, tests) still builds in the request and answers `200`.

**Login user `root` (password create only).** `adminUser` is sent only with `adminPass`; there is no key-only create
with a login user. When `adminUser` is `root`, the seed sets `disable_root: false` and delivers
`/etc/ssh/sshd_config.d/00-proxcloud-root-login.conf` (`PermitRootLogin yes`) plus an sshd reload as a vendor-data
script part, so sshd offers root's password even when the tenant's `userData` has its own `write_files` or `runcmd`
(cloud-init merges those lists from user-data first). The `users` entry for `root` stays in vendor-data cloud-config: a
tenant `userData` with its own `users` list wins, as for every other login user. Root password login over SSH is
exposed to brute force: prefer a normal user (it gets `sudo`). The console shows a warning when the username is
`root`.

### A sandbox create that does not fit answers `409`

`POST /api/v1/project/{id}/cloud` with `"type": "SANDBOX"` checks the free capacity of the sandbox cluster before it
writes anything. A GPU, CPU or memory request that no eligible sandbox node can take right now is refused at once
with `409` and a message naming the shortfall, for example `not enough free capacity: 8 CPU and 16 GiB requested; the
most free on one sandbox node is 4 CPU and 8 GiB`, or `not enough free GPUs: …`. The check is advisory (concurrent
creates may all pass; the scheduler stays the authority) and is skipped when the cluster's Nodes or Pods cannot be
read, in which case the sandbox waits as `Pending` and the create answers `503` if it does not start in time. The
E2B-compatible create (`POST /e2b/sandboxes`) answers the same `409`; the node eligibility rules and details are in
[managed-sandbox.md](managed-sandbox.md#31-the-native-api).

From v0.17.0 there is one more answer where the operator lets the sandbox machines autoscale. A CPU or memory request
that would fit one machine more is not refused at once: the platform adds a machine, the create waits up to 120 s, and
then answers `503 sandbox startup scheduling: no sandbox machine has room yet; one more was asked for and can take up to
45 minutes to open. Try again later`. Send the create again after 25 to 45 minutes, not at once. At the maximum number
of machines, and for a GPU, the answer is the `409`.

### Pagination

Two paging shapes coexist under the `paging` field:

- **Offset list** — `paging: { limit, offset, total }` (`List` / `Page`). `?limit=` and `?offset=` choose the page
  and `total` counts every row. Without `limit`, or with `0`, a `List` route answers every row from `offset` on; its
  `paging.limit` is then 50, or the number of rows when there are more. A value that is not a number, or a negative
  `offset`, is a `400`.
- **Cursor list** — `paging: { limit, offset, total, nextMarker?, prevMarker? }`
  (`CursorList`); pass the returned `nextMarker` back to page forward.

### Route groups

Each domain registers its own `Routes()` under `/api/v1` (see `AppRouter` in
`internal/server/server.go`). Major groups:

| Group | Purpose |
|-------|---------|
| `account` | Authenticated user's account/profile |
| `organizations` | Organizations, custom roles, org audit log |
| `billing-profile` / `bill` | Billing summaries, bills, payments, cards |
| `project` | Projects and their cloud resources (servers, volumes, networks, security groups, keypairs, images (project templates), buckets, public-IP attach) |
| `platform-configuration` | Public platform config (login bootstrap) |
| `features` | Available feature set |
| `promotion` / `affiliate` | Deposit promos, affiliate program |
| `catalog` | Cloud catalog (flavor categories, image groups) |
| `order` / `project-invites` | Orders and project invitations |
| `admin/**` | Operator console surface (permission-gated) |
| `streaming` | SSE real-time event stream (`/events/{projectId}`) |
| `callbacks`, `payments`, `webhooks` | Inbound webhooks (public whitelist) |

The portal's version: `GET /api/v1/admin/me` always answers `version` to an operator, and `maintenanceOff: true` while the
[maintenance jobs](jobs-scheduling.md#maintenance-jobs) are switched off.
`GET /api/v1/init/{projectId}` answers it to the members who read the project's cloud resources, unless the
operator turned off `branding.showVersion` of the platform configuration (System → Platform); then the key is absent.
It is `X.Y.Z` or `X.Y.Z-rc.N` in a release image and in an image the installer builds from an unmodified checkout of
a release tag, `X.Y.Z-dev+<short commit>` in an image built from another commit, and `X.Y.Z-dev` in a build that was
not told its commit (`go run`, a plain `docker build`). No route that answers without a sign-in names it.

Deleting a project: `DELETE /api/v1/project/{id}/now` (and the operator's
`DELETE /api/v1/admin/project/{id}/now`) only flags the project; the deletion job
of the scheduler tears its cloud resources down and removes it. While the scheduler
is off (`PROXCLOUD_JOBS_SCHEDULER_ENABLED`, and no debug triggers) the call answers
`409` and changes nothing, instead of leaving the project `DELETE_IN_PROGRESS`.
A project scheduled for deletion, being deleted or deleted refuses a rename, a change
of its members, organization, billing profile, quotas or networks, and a new
invitation (`409` "This project is being deleted"); a scheduled one takes them again
once its deletion is cancelled. The teardown removes the project's invitations and
cancels their queued mail. A teardown that ends with resources it could not delete
leaves the project `DELETED` and on record, logged by the job at each run (`alert`
`project_deletion_incomplete`): `DELETE /admin-api/v1/projects/{id}` runs it again.

A customer's bills: `GET /api/v1/bill/{billingProfileId}` (list) and `GET /api/v1/bill/{billingProfileId}/{billId}`
answer `sentAt`, the instant the bill was issued, and `dueAt`, the instant it is due (RFC 3339), on a `SENT` or `PAID`
bill. A bill keeps its `dueAt` once paid; one that was fully covered when it was issued has none. An `OPEN` bill has
neither, also when an operator moved it back to `OPEN`. Both can be missing on a bill that an operator set to `SENT` or
`PAID` by hand: only the send job stores them.
`createdAt` is when the bill was opened, not its issue date.

For `SENT` and `PAID` bills, `grossAmount` includes tax on the adjusted net rounded to two decimal places before
tax, as for collection. It covers the full invoice before payments. `netAmount` retains its precision. An `OPEN`
bill's provisional gross uses the unrounded net.
An issued bill uses the tax rates it was issued with. One issued before version 0.17 uses the rates that were in effect
when it was issued, as they were stored when 0.18 first started. An `OPEN` bill uses the customer's current ones.

Price-plan rule usage: `GET /api/v1/admin/price-plan/rule/{id}/usage` (`admin:price_plan:read`; `404` for a rule
that does not exist) answers `{ruleId, ruleName, openBillsCount, totalAppliedAmount, currency}`. `openBillsCount` is
the number of bills in status `OPEN` on which the rule's applied amounts (its `appliedPricePlanRules` entries on the
bill's items) add up to more or less than zero; `SENT` and `PAID` bills do not count, nor a bill where the rule holds
0 (a rule that rates to 0 is recorded on an item only when another rule charges that item). `totalAppliedAmount` is
the sum of those entries' `appliedAmounts[].netAmount` over the open bills: what the rule's prices and modifiers
rated, unrounded, before the item's monthly cap, price adjustment rules, savings discounts and tax. It can be higher
than the bill's lines: an item stops at its monthly cap (a resource resized mid-month, say), while the rule's
amounts keep what each charge rated. `currency` is the base currency (`billingConfiguration.baseCurrency`) the
amounts are in, whatever a bill's invoice currency; it is empty when no billing configuration exists.
`GET /api/v1/admin/price-adjustment-rules/{id}/usage` answers the same `currency`. A rule that has not charged an open
bill answers `0` and `0`. Nothing else reads these numbers: deleting or changing a rule does not.

Networks on a Proxmox provider: `POST /api/v1/project/{id}/cloud` with
`{type: NETWORK, data: {name, cidr?, enableDhcp?, snat?}}`. `snat` defaults to
`true`, except in a `vlan` zone, where Proxmox does no DHCP and no SNAT: both
flags default to `false` there, the answer says `dhcp: false` and `snat: false`,
and `true` for either is a `400` (so are the actions `ADD_SUBNET` and `SET_SNAT`
with `snat: true`). The `gateway` of such a network is the address the site's
router holds.

`enableDhcp` follows the zone as Proxmox has it, read at the create: it defaults
to `true` only where the zone runs a DHCP server (a `simple` zone with
`dhcp: dnsmasq`, which is how ProxCloud creates one unless its config says
`"dhcp": false`). In every other zone (EVPN, VLAN, a `simple` zone without a
DHCP server) it defaults to `false`, no DHCP range is written on the subnet, and
`enableDhcp: true` is a `400` that says the zone has no DHCP server; servers
there get a fixed address the platform assigns. The `dhcp` a network answers, at
the create, after a subnet action and at every sync, is `true` only when its
subnet has a DHCP range and its zone runs a DHCP server. Up to v0.8.0 it
followed the zone's configured kind and the subnet alone, so a network in a
`simple` zone made without DHCP, or in an EVPN zone, answered `dhcp: true`; a
sync corrects such a row. The DHCP range those subnets still carry is left in
place: it does nothing without a DHCP server in the zone, and removing it would
take an SDN apply on a running site.

A create, a `DELETE` of a network and the actions `ADD_SUBNET`, `REMOVE_SUBNET` and
`SET_SNAT` answer one of two `409`s when the site cannot take a network change now:
`Another network change is being applied — retry in a moment`, and `Network changes
are paused on this site until its operator finishes a repair. Try again after that.`
The second has its reason on the provider (`config.networkChanges`, below). A
`SET_SNAT` to the value the subnet has already answers `200` and applies nothing.

Project public-network policy: `GET /api/v1/project/{id}/public-networks` lists
the external (public) networks the project is allowed to use, and
`PUT /api/v1/admin/project/{id}/public-networks` (operator console surface) sets
the per-project allow-list — a `null`/absent `publicNetworkIds` means all
public networks. There are no floating IPs on Proxmox: public reachability is the
server action `ATTACH_PUBLIC_NETWORK` / `DETACH_PUBLIC_NETWORK` on
`POST /api/v1/project/{id}/cloud/{resourceId}/action` (body data `networkId`). It
adds (or removes) a second NIC (`net1`) on the admin-designated bridge with one
address from that network's pool, pinned by the VM firewall's ipfilter
(`internal/platform/project/cloud_network_pve.go`). The network must be in the
project's allow-list. Attaching again while the NIC is plugged answers 409 and
leaves it alone; an address held by a NIC that never got plugged is plugged.

Security group rules on a Proxmox provider: actions on
`POST /api/v1/project/{id}/cloud/{resourceId}/action`, where the resource is a
`SECURITY_GROUP` (`internal/platform/project/cloud_writes_pve.go`). A group is an
allow list for inbound traffic. Nothing here is lab-verified on PVE 9.2 in this
form; the tests run against a fake Proxmox.

A project is limited in what it writes into the cluster's firewall configuration, which every project's rules are
read from: 10 security groups and 100 rules in them, unless the project's quota or the provider's default quota says
otherwise (`securityGroups`, `securityGroupRules`; each key by itself: the project's, else the provider default's,
else the built-in number; never unlimited). The count is read from Proxmox under a lock per project, held until the
write is done. The project's `default` group and a Kubernetes cluster's group are the platform's and are not counted,
nor are the rules the platform wrote into them; for a rule added to one of them, that group's rules count with the
project's own. So the rule limit bounds the project's own groups, and each platform-made group by itself: with
`default` alone a project can hold up to twice the limit (100 in its own groups and `default` filled to 100), and
up to the limit more for each cluster's group. Creating a group or adding a rule beyond the limit answers `409`
(`Quota exceeded for securityGroupRules: 100 in use, 1 requested, limit 100`) and nothing reaches Proxmox; `503`
when the count cannot be read. A project that already holds more keeps everything and is refused the next add. A
group's `name` (at most 64 characters) and a rule's `description` (at most 255) are one line without control
characters, or the answer is `400`.

Every write to that configuration goes to Proxmox one at a time per provider. When Proxmox answers that its own lock
of the file timed out (`500 cfs-lock 'firewall-cluster' error: got lock request timeout`), nothing was written and
the write is sent again, up to three times; after that a group create, `ADD_RULE`, `UPDATE_RULE`, `DELETE_RULE` and a
group delete answer `409` with `The firewall is busy with other changes. Try again in a moment`. After a rule add,
edit or delete the cache row of that group alone is read again.

`GET /api/v1/admin/service/{id}/firewall-size` (`admin:service:read`, a Proxmox provider; `400` for another kind,
`502` when Proxmox cannot be read) answers `{"lines": n, "warnAbove": 5000}`: the rules and IP set entries of the
cluster's firewall file, the cluster's own rules, every group's and every set's, whoever made them, read live with
one request per group and per set. The provider's Quota tab shows it, with a warning above `warnAbove`: the size at
which the growth measured on the lab's three nodes reaches 10 s to enforce a change (measured up to about 2,700; to
be measured again on a real cluster).

A group is created with `POST /api/v1/project/{id}/cloud`, type `SECURITY_GROUP`, data `name` and, optionally,
`description` (one line of at most 255 characters without control characters, or `400`). The description is kept on
the portal's row (`data.securityGroup.description`) and is not sent to Proxmox, whose one comment per group holds
the project and the name; every sync carries it over the fresh read. It is set at the create and there is no action
that changes it. A group made in Proxmox itself, or before v0.14.0, has an empty description.

- `LIST_RULES`: the rules, from the cache row. Each has `id`, `direction`
  (`ingress` or `egress`), `protocol`, `port_range` (`22` or `8000:8100`),
  `remote_ip_prefix` (the source of an ingress rule, the destination of an egress
  rule), `description` and `pos`. A rule that allows one ICMP type also has
  `icmp_type` (the number `ADD_RULE` took), `icmp_code` when the rule names a
  code, and `icmp_type_name` (the name Proxmox stores, such as `echo-request`);
  a rule without an ICMP type has none of the three. The `id` is
  `<group>-<position>-<fingerprint of the rule's content>`: it names that rule at
  that position and stops matching when the rule moves or changes. The
  fingerprint covers the ICMP type, so the `id` of a rule that has one (until
  v0.14.0 only a rule made in Proxmox could) is not the one v0.13.0 listed; the
  `id` of every other rule is unchanged.
  A rule made with `ADD_RULE` is an enabled allow rule and has those keys alone.
  A rule an operator made in Proxmox can be something else, and is listed with
  what makes it so, each key present only when it applies: `action` (`DROP` or
  `REJECT`; absent means allow), `enabled` (`false` for a rule switched off in
  Proxmox,
  which filters nothing; absent means in force), `macro` (a Proxmox macro such as
  `SSH`, which stands for the protocol and ports), `source_port`,
  `local_ip_prefix` (the address on the server's own side that the rule is
  limited to), `icmp_type_name` without `icmp_type` (an ICMP type `ADD_RULE`
  does not take: Proxmox's `any`, a name outside the six below, or a type on
  another protocol), and a `direction` that is Proxmox's own word when it is neither
  inbound nor outbound (`forward`). Such a rule can be deleted here and cannot be
  edited (`UPDATE_RULE` below). One rule the platform writes itself is listed
  this way too: in the group of a Kubernetes cluster, the rule for LoadBalancer
  Services carries `local_ip_prefix` with the cluster's MetalLB addresses (it
  admits traffic to those addresses alone). A client that shows rules must show
  `action` and `enabled`: without them a DROP reads as an opening. The client
  console shows them in an Action column and offers no edit for such a rule.
- `ADD_RULE`, data `direction` (`ingress`, the default, or `egress`), `protocol`
  (a string: `tcp`, `udp`, `sctp`, `icmp`, `gre`, `esp`, `ah`, `ipencap`, `ospf`
  or `udplite`, or the number of one of them as text, `"6"`, `"17"`, `"132"`,
  `"1"`, `"47"`, `"50"`, `"51"`, `"4"`, `"89"`, `"136"`; absent or empty for any;
  the rule is stored and listed under the name),
  `portRangeMin` and `portRangeMax` (whole numbers from 1 to 65535, destination
  ports; they need `tcp`, `udp` or `sctp`), `icmpType` and `icmpCode` (whole
  numbers; they need `icmp`; see below), `remoteIpPrefix` (an IPv4 CIDR without
  host bits, or one IPv4 address; absent for anywhere; an IPv6 value is a `400`
  that says so, because networks are IPv4 only), `remoteGroupId` (in place of
  `remoteIpPrefix`: the remote is the servers of a security group of the
  project; see "Rules by group" below), `description`. Every rule is an
  allow rule. Any other key is a `400` that names it (`action`,
  `log`, `priority` and the rest: the provider cannot honour them, and dropping
  one would store a wider rule than asked), and so is a value that fails the
  checks above. What only Proxmox refuses comes back as a `400` with its text.
  An egress rule is stored with the CIDR as its destination. It restricts a
  server's traffic only on a server whose outbound policy is `deny`
  (`SET_EGRESS_POLICY` below); on every other server outbound traffic is open.
  The answer of an egress `ADD_RULE` or `UPDATE_RULE` carries `result.warning`,
  which says on how many of the group's servers the rule is enforced ("Enforced
  on 1 of 3 servers that use this group. ..."): a server counts when it is
  `deny` and its last read found it filtered (`egressEnforced`).

  **Protocols.** The ten above are the ones written into a group on the lab
  (Proxmox VE 9.2) and read back as rules of the node firewall. Proxmox's own
  API takes every name and number of a node's `/etc/protocols`; the others are
  refused here with a `400` until a lab run shows what a node makes of them,
  because the rule lands in the one firewall file every project shares. Three
  refusals have a text of their own: `vrrp` and `112` (the adverts between a
  load balancer's two appliances are admitted by the platform's own rule),
  `icmpv6`, `ipv6-icmp` and `58` (networks are IPv4 only), and `ipip` (on
  Proxmox that name is protocol 94; IP in IP, protocol 4, is `ipencap`). GRE:
  the node firewall drops a protocol 47 packet whose header does not read as
  GRE version 0, whatever the rule says.

  **ICMP types.** With `protocol: "icmp"` and no `icmpType` the rule allows
  every ICMP message, as before. `icmpType` narrows it to one type with every
  code: `0` echo reply, `3` destination unreachable, `8` echo request, `11` time
  exceeded, `13` timestamp request. `icmpCode` is taken in one pair only:
  `icmpType: 3, icmpCode: 4` (fragmentation needed). So "allow ping and nothing
  else of ICMP" is `{"protocol": "icmp", "icmpType": 8}`. Proxmox stores an ICMP
  type by name, not by number, and has a name for a whole type or for one type
  and code; the six are the names written on the lab and read back as rendered
  rules (an echo-request rule let echo requests in and no other ICMP message).
  Any other type or pair is a `400` and is not written under the nearest name,
  which would allow more than was asked: `icmpType: 8, icmpCode: 0` is refused
  (the name stands for every code of type 8), and so is `icmpType: 3,
  icmpCode: 1`. `icmpType` or `icmpCode` with another protocol, or `icmpCode`
  without `icmpType`, is a `400`.
  **Rules by group.** `remoteGroupId` is the id of a security group of the same
  project (the group's own id or the id of its row; `remoteIpPrefix` with it is
  a `400`). An inbound rule then allows traffic from the servers that use that
  group, an outbound rule names them as the destination, and the rule stays
  right when a server joins or leaves the group or is replaced. A group of
  another project, or one that does not exist, is a `404`. `LIST_RULES` shows
  such a rule with `remote_group_id` and an empty `remote_ip_prefix`; send
  `remoteGroupId` again in an `UPDATE_RULE`, which replaces the whole rule.

  It works **only on networks whose addresses the platform assigns** (a network
  without DHCP: an EVPN or VLAN zone). There a server is a member by the one
  address the platform gave it, and its own filter keeps it from sending from
  any other. On a network with DHCP, which is the kind a site makes by default,
  Proxmox hands the address out and a neighbour on the network can send from
  it (lab: 40 of 40 tries), so nothing there can be let in by membership:
  - `ADD_RULE` and `UPDATE_RULE` with `remoteGroupId` answer `409` while a
    server that uses the named group is on a network with DHCP; the message
    names the server.
  - `ADD_SECURITY_GROUP`, and a server create that names the group, answer
    `409` for a server on a network with DHCP while a rule names that group.
    For a server created without a choice of groups this is the project's
    `default` group.
  A server's public address is never a member: a rule by group matches its
  private address alone. The group of a Kubernetes cluster can be named too;
  its members are the addresses reserved for the cluster's workers. A group
  cannot be deleted while a rule of another group names it (`409` that names
  the rule and its group). How it is kept: `docs/cloud-integration.md`,
  "Firewall". A new or removed member acts within one firewall cycle of the
  node (the lab measured at most 6 seconds for a set's entry). A connection
  that is already open is not expected to be cut when its member leaves: the
  lab measured that for a deleted rule (10 of 10 stayed), not for a set's
  entry.
- `DELETE_RULE`, data `ruleId` (the `id` from `LIST_RULES`). Without `ruleId` the
  answer is `400`; `pos` is no longer taken, because a position names whatever
  rule sits there now. When no rule of the group has that id any more (a rule was
  added or deleted since the list was read, or the id is of the shape
  `<group>-<position>` that v0.8.0 listed) the answer is `409`, nothing is
  deleted and the cache row is refreshed: list the rules again and repeat the
  delete with the current id. The delete also sends Proxmox the digest of the
  rule list it was checked against, so a change between the check and the delete
  is refused by Proxmox and answered `409` too.
- `UPDATE_RULE`, data `ruleId` (the `id` from `LIST_RULES`) and the fields of
  `ADD_RULE`: the edit of a rule, as a delete and an add in one action. The new
  rule passes the same checks as in `ADD_RULE`, so an edit cannot store what an
  add refuses. Proxmox has no call that swaps a group rule for another, so the
  API adds the new rule first and then deletes the old one: there is no moment
  without either, and a refused add leaves the old rule as it was. A `ruleId`
  that no rule has any more is a `409` and nothing is written. When the group
  changes between the add and the delete the answer is a `409` whose message
  says that the new rule was added and the old one is still there; the cache row
  is refreshed, so the list shows both. An edit that changes nothing writes
  nothing. The edit replaces the whole rule: a field that is left out is not
  kept, so an edit of a rule with an ICMP type that sends no `icmpType` stores
  a rule for every ICMP type. A rule with one of the six ICMP types above is
  edited like any other. A rule made in Proxmox that holds what `ADD_RULE` cannot express (an
  action other than ACCEPT, a source port, a port list, a macro, an ICMP type
  outside the six or on another protocol,
  a remote on the near side, or the rule switched off) is not edited: the answer
  is a `409` that says to delete it and add a new one, because the edit would
  drop those settings. Not
  verified on a lab. An edit takes the project's lock and is allowed at the rule
  limit (the group holds one rule more for a moment); above the limit it answers
  `409`, as an add does.

A group is put on a server and taken off it with the server actions
`ADD_SECURITY_GROUP` and `REMOVE_SECURITY_GROUP` (the resource is the `SERVER`;
data `securityGroup`: the group's id, cache id or name). Both answer `409` on a
worker node of a Kubernetes cluster (its one group is the cluster's) and on a
load balancer's server (its rules are the listeners'); the second refusal is
also made inside `pve.Service.AttachSecurityGroup`, for every caller.
`REMOVE_SECURITY_GROUP` deletes the server's rule that references the group, by
position, and sends Proxmox the digest of the rule list that position was read
from. When the server's rules changed in between (another group was attached)
the answer is `409` (`The security groups of this server have changed. Refresh
the list and try again`) and nothing is removed; before, the delete went to
whatever rule had moved to that position.

Deleting a group (`DELETE /project/{id}/cloud/{resourceId}` on its row) is
refused with `409` while any VM of the project references it, naming every one
(`This security group is in use by servers web, db. Detach it first`), and
while a VM of the project cannot be read. Proxmox would delete it all the same,
and the node of a server left naming it stops applying firewall changes. The
check and the delete hold the lock that `ADD_SECURITY_GROUP` and a server's
create take, so an attach and a delete at the same moment never both succeed.

**Server backup capability.** `GET /api/v1/init/{projectId}` returns project features by provider ID. On a
Proxmox provider, `serverBackups` means a backup store is configured, so clients can offer archive listing,
restore and delete. `serverBackupCreate` is present only when the configured store was last detected as shared,
accepting `backup` content and active on at least one node. `CREATE_BACKUP` checks live storage and may still answer
`409` if the store is ineligible, unavailable on the server's node, or has insufficient room there.

Deleting a server on a Proxmox provider (`DELETE /project/{id}/cloud/{resourceId}`
on its row) destroys the VM, its boot disk and its backups, and **keeps its data
volumes**, attached and detached alike: each stays in the project as a detached
volume (`available`, with a new `externalId`), still billed and still counted in
the disk quota until it is deleted itself. It keeps its resource id and the
name it was given. It gets a new resource id, as it always did before, and is
named after its disk (`vm-<vmid>-disk-N`, where `<vmid>` is the VM that holds
the project's detached volumes on that node, not the deleted server), when its
row cannot follow the disk: for example a type change or an attach of that
volume is under way, or the project's disks cannot be listed after the delete.
`?deleteVolumes=true` destroys the data volumes with the server. If a volume
cannot be kept the server is not deleted.

**Naming a server, with one Proxmox location or several.** Every Proxmox cluster numbers its VMs from 100, so
one project can have a server 101 in each of its locations. Where a request names a server in `serverId` (a volume
or image create, `ATTACH`, `DETACH`), send the `id` of its row:

- A volume or image create with it runs in that server's location, whatever `x-service-id` or `?serviceId=` says.
- `ATTACH` and `DETACH` run in the volume's location. A server of another location answers `409`
  (`Server db-1 is in another location (Singapore 2). Choose one in Singapore 1`). So does the row id of a network
  or security group of another location, where a server, load balancer, cluster or rule names one.
- `serverId` also takes the VM number as a string (`"101"`). In a project with several Proxmox locations the
  request must then name the location of the server with `x-service-id` or `?serviceId=`, for `ATTACH` and
  `DETACH` the volume's own. Without it the answer is `400`, or `503` while the project's other location cannot be
  read. With one Proxmox location nothing is asked.
- The members of a load balancer are VM numbers of the load balancer's own location. The `imageId` of one of the
  project's own images is a number too: of the location a new server is made in, or of the server that is rebuilt.

**Reading one resource.** `GET /api/v1/project/{id}/cloud/{resourceId}` (the MCP tool
`get_cloud_resource`) refreshes four types from their provider before it answers: a server
(Proxmox), a bucket, a Kubernetes cluster and a managed database (`DATABASE_CLUSTER`). For
these the answer has what the provider has now: for a database its status, endpoint and
settings, as a list of the project's databases answers them. The refresh is best effort: when
the provider cannot be read, the answer is the cached row, with `200`. A Kubernetes cluster or
a database that is gone from its cluster is archived by that read and answers `404`
(`Resource not found`), once its row is two minutes old. Every other type answers the cached
row. A resource of another project answers `404` before any provider is asked.

**Deleting a resource of one type (`?type=`).**
`DELETE /api/v1/project/{id}/cloud/{resourceId}` deletes whatever resource the id
names. With the optional query parameter `type` (a resource type, such as `SERVER`
or `DNS_ZONE`) it deletes only a row of that type: a row of another type answers
`409` (`This resource is a DATABASE_CLUSTER, not a SERVER. Nothing was deleted`)
before anything is deleted. A `type` that is empty or not a type name in capitals
answers `400`. Without the parameter the route is unchanged.

**Outbound filter of a server (`egressPolicy`).** A server is `allow` (outbound
traffic open, what every server is unless set otherwise) or `deny`: only what
the outbound rules of its security groups name leaves it, plus DNS.

- The server action `SET_EGRESS_POLICY`, data `egressPolicy`: `allow` or `deny`
  (anything else is a `400`). A server create takes the same key (absent =
  `allow`). The answer is the server's row.
- `deny` writes, in this order: a record of what was asked (who, when, the VM's
  uuid), the platform's DNS rules on the VM (comment `proxcloud:egress`), then
  the VM firewall's `policy_out DROP`, with the firewall on and every NIC
  filtered. A step that fails answers an error and keeps the record, and the next
  sync finishes the tighter state. `allow` writes `policy_out ACCEPT` first (a
  failure changes nothing), then removes the record and the platform's rules.
- DNS: the platform opens UDP and TCP 53 to the resolver the server was given,
  and nothing else: the vnet's gateway on a network with DHCP, the server's own
  cloud-init `nameserver` or else the node's DNS on a network without DHCP.
  Port 53 to any other address stays closed. **DNS answers every name**, so data
  can still leave a filtered server inside DNS lookups: the switch is not proof
  against that. IPv4 only: no IPv6 leaves a server the platform makes.
- `409`: `deny` while the site's firewall is not enforcing
  (`firewallEnforced.ok: false` on the service); either value on a worker node
  of a Kubernetes cluster or on a load balancer's server. Opening a server is
  never refused.
- Server rows carry `server.egressPolicy` (`allow` or `deny`, what was asked)
  and, on a `deny` server, `server.egressEnforced`: `false` when the last check
  found the server not filtered. The provider sync checks every `deny` server on
  each pass (firewall on, `policy_out DROP`, every NIC filtered, the DNS rule
  against the resolver it has now), and one that does not read so (a restore of
  a backup taken before the flip, a hand edit in Proxmox) is written back in the
  same pass and shows `egressEnforced: false` until the next pass reads it
  filtered. A snapshot rollback does not change the filter (a snapshot holds the
  VM's config, not its firewall file). A server set to `allow` is never read or
  written by the check. The check is skipped for a project whose server
  inventory is not trusted in that pass, which is the case while one of its
  servers holds a VM id with an unknown seed record
  ([server-seed-safety.md](server-seed-safety.md#operator-status-and-recovery)):
  its filtered servers are then neither read nor repaired, and keep the
  `egressEnforced` of their last check.
- A flip is an audit row `SERVER_EGRESS_POLICY` (verb `deny` or `allow`); the
  sync's repair is `SERVER_EGRESS_NOT_ENFORCED`, a rewritten DNS rule
  `SERVER_EGRESS_DNS_RULE_REWRITTEN`.

Load balancer readiness: `POST /api/v1/project/{id}/cloud/action` with
`{"action":"LIST_LOAD_BALANCER_WARNINGS"}` on a Proxmox service answers
`result`: a list of sentences, one for each thing the site lacks for a load
balancer and only the operator can change: no public network available to the
project, no public address left in the project's quota (`floatingIps`), the
appliance image (`config.lbImage`, default `debian-13`) not in the image
catalog. An empty list means the create is not refused for one of these. A
catalog that cannot be read is not reported as a missing image. The console
shows the list on the load balancers page and disables Create while it is not
empty. `LIST_SHARE_WARNINGS` on a TrueNAS service is the same question for file
shares; the console shows its answer on the file shares page and in the create
dialog, and leaves Create enabled.

Load balancers on a Proxmox service (`type: LOAD_BALANCER`; [cloud-integration.md](cloud-integration.md#load-balancers-haproxy-appliance)):

- **Create** `POST /api/v1/project/{id}/cloud`, data `name`, `networkId`, `publicNetworkId`, `flavorId`, `ha`
  (boolean, **default true**: two appliances sharing the address; `false`: one VM, as before v0.11.0). With `ha`
  the public network must not be an SDN vnet (`400`), and the quota is checked for two servers of the flavor and
  one public address before anything is built.
- **Row** `data.loadbalancer`: as before, plus for a pair `ha: true`, `vips` (its public addresses; `publicIp` is
  the first), `appliances` (each `serverId`, `node`, `privateIp`, `role` as keepalived last said it, `holdsVip`,
  `state`: `up`, `down`, `building` or `gone`, and `reason` when not up) and `replacing` (when a replace started,
  absent when none runs). `status` is `BUILD`, `ACTIVE`, `DEGRADED` (one appliance answers, or both hold the
  address; `statusMessage` says which), `DOWN` or `ERROR`. `left` is the VM of a failed build that could not be
  removed; a delete of the balancer answers `409` until the platform can see that VM or knows that it is gone.
- **`UPDATE_CONFIG`** takes `listeners` and `pools`, whole: what the body leaves out is removed. Both kinds of
  balancer take every field below; a field left out or `0` is the balancer's own value, and a body from before
  v0.11.1 (the protocol on the pool only) is read as it was.
  - A **listener**: `port`; `protocol`, what clients are spoken to in, `tcp`, `tls`, `http`, `https` or `udp`
    (absent: its pool's); `certificates`, for `tls` and `https` (below); `pool`;
    `sourceRanges`, IPv4 networks or addresses, at most 512 characters together (`400` past that), absent or empty
    for any address; `connectionLimit`, 1 to 20000 connections open at a time (absent: no limit of its own; 20000
    is what the load balancer holds in all); `timeoutClientData`, milliseconds a client's connection may stay idle,
    1000 to 86400000 (absent: 60 s). One port holds one listener.
  - A **pool**: `name`; `protocol`, what its servers are spoken to in, `tcp`, `http` or `udp` (absent: what its first
    listener needs, `http` when none says); `algorithm` `roundrobin`, `leastconn` or `source`; `members`
    (`serverId`, `port`, `weight` 1 to 256); `healthCheck`; `proxyProtocol` (boolean) with `proxyVersion` `1` or
    `2` (absent: 2), the PROXY header sent to the servers (a health check on the server's own port carries the
    header too; one with `healthCheck.port` carries none, the same port number included, so that port must answer
    a plain connection); `sessionPersistence` `{type: "source_ip", timeout}`,
    which keeps a client address on the server it first reached until `timeout` seconds pass without a new
    connection from it (1 to 86400, absent: 10800); `timeoutMemberConnect` and `timeoutMemberData`, milliseconds
    a server may take to accept a connection (absent: 2 s) and a connection to it may stay idle (absent: 60 s),
    1000 to 86400000 each.
  - A **health check**: `type` `tcp` (a connection; also what an absent `healthCheck` means), `http` or `https`
    (a `GET` of `path`, healthy on any 2xx or 3xx; `https` speaks TLS and verifies no certificate), `tls-hello`
    (a TLS hello: healthy when the server answers with TLS, down when it answers in clear) or `none` (no check:
    every server always gets traffic, and `GET_HEALTH` reads `no check`; it takes no other field); `port` 1 to
    65535 or absent for the member's port; `path` for `http` and `https`, starting with `/` and with no space;
    `interval` and `timeout` in seconds, 1 to 300 (absent: every 3 s, connection and answer due within the
    interval); `rise` and `fall`, 1 to 10 checks (absent: 2 and 2). `timeout` is the time the answer may take once
    the check is connected: with it set, the connection must come within `timeoutMemberConnect` (2 s when absent)
    or the interval, whichever is shorter, so on a `tcp` check, which waits for no answer, it only shortens that
    wait.
  - **The protocol of a listener decides the protocol of its pool**: a `tcp` listener needs a `tcp` pool, an `http`
    listener an `http` pool, a `udp` listener a `udp` pool (`400` otherwise, naming both), so a pool serves
    listeners of one protocol. One port holds one listener of each transport: a `tcp` (or `http`) listener and a
    `udp` listener may share a port number. A `tls` listener needs a `tcp` pool and an `https` listener an `http`
    pool: both end TLS on the load balancer and speak plain to the servers. `sctp` and any other value are a `400`.
  - **TLS** (`protocol: "tls"` or `"https"`, on one VM and on a pair). `certificates` is a list of 1 to 10 ids of
    the project's certificates (below); a `tls` or `https` listener without one, any other listener with one, an
    id twice and an id that is not a certificate of this project are a `400`. A client gets the certificate whose
    names hold the server name it asks for (SNI), and the **first** one when none does or it asks for none. The
    policy is fixed: TLS 1.2 and 1.3, suites with forward secrecy and an AEAD cipher only (ECDHE with AES-GCM or
    ChaCha20-Poly1305; no RSA key exchange, no CBC, no DHE). An `https` listener offers HTTP/2 and HTTP/1.1 (ALPN),
    speaks HTTP/1.1 to the servers, adds the client's address to `X-Forwarded-For` and sets
    `X-Forwarded-Proto: https` (replacing what the client sent). `X-Forwarded-For` is **appended**, on an `http`
    listener too: the last value is the one the balancer wrote; earlier values come from the client and prove
    nothing. A server reads the last value only; the PROXY protocol (`proxyProtocol` on the pool) is the way to
    get an address a client cannot forge. A `tls` listener passes the bytes on as TCP; the client's address
    reaches the servers with `proxyProtocol`. TLS to the servers is not offered. The row's listeners also carry `certFiles`,
    which the platform sets and a request cannot. `503` when the portal has no encryption key (below).
  - **UDP** (`protocol: "udp"` on a listener and its pool) is served by a load balancer on two appliances only:
    on one VM it answers `400` "UDP needs a high-availability load balancer". The servers see the address of the
    appliance, not the client's; a UDP pool takes no `proxyProtocol` and no member timeouts, a UDP listener no
    `timeoutClientData`, and its `connectionLimit` counts **per server**. `algorithm` and `sessionPersistence`
    work as for TCP. Its `healthCheck` is `udp-connect` (also what an absent one means), `tcp`, `http` or `none`,
    with `port`, `path` (http), `interval`, `timeout` and `fall` (absent: every 5 s, 5 s, 3 checks; `fall` is 2 to 10, and `rise`
    is refused: a server is back at its first good check). `udp-connect` sends a datagram to the port and pings the
    server: a server that is down leaves in about 10 s, one that runs with the port closed is seen only by the
    ICMP error it sends, which a server under traffic rate-limits. It takes `payload` (the datagram as 2 to 256
    hexadecimal digits; random bytes when absent) and `requireReply` (boolean: up only while the server answers
    the datagram). A UDP listener whose servers are all down answers ICMP port unreachable. A datagram for a UDP port
    without a listener, or for a listener whose pool has no server at all, is dropped without an answer.
- **Certificates** of a project, for its `tls` and `https` listeners (`project:cloud_resource:read` to read,
  `project:cloud_resource:manage` to change):
  - `GET /api/v1/project/{id}/certificates` and `GET .../certificates/{certId}`: `id`, `name`, `subject`, `issuer`,
    `dnsNames` (the subject alternative names, IP addresses among them), `notBefore`, `notAfter`, `fingerprint`
    (SHA-256 of the server's certificate, hexadecimal), `keyType` (`RSA 2048`, `ECDSA P-256`), `chainLength`,
    `file` (the name of its file on an appliance: the SHA-256 of the chain), `createdAt`, `usedBy` (the names of
    the load balancers with a listener that names it), `status` (`ACTIVE`; `ISSUING` and `WAITING` are kept for
    certificates the portal gets by itself, which nothing makes yet), `generation` (1 after the upload, one more with
    each new content), `updatedAt` (of the last new content) and `places`. **No route returns the private key.**
  - `places` says for each of those load balancers what was **seen** there: `kind` (`load-balancer`), `ref` (the id of
    its cloud resource), `name`, `state` and `reason`. `CURRENT`: every appliance is up and was seen to serve the
    configuration with the certificate as it is now, since its last new content. `PARTIAL`: some of them were; `reason`
    says how many, and whether the one that holds the address is behind. `UPDATING`: a change of the last minutes is on
    its way. `BEHIND`: no appliance was seen so, with the reason; also in a project that is not active, whatever was seen
    before. `WAITING`: the certificate has no content yet. It is the whole configuration that is compared: another change
    of the load balancer that waits there gives `PARTIAL` or `BEHIND` too, and `reason` says what it is.
  - `POST /api/v1/project/{id}/certificates` with `name` (as a load balancer's), `certificate` (PEM: the server's
    certificate first, then each intermediate that signed the one before it; at most 5) and `privateKey` (PEM,
    PKCS #8, PKCS #1 or SEC 1, **without a passphrase**). Checked: the key belongs to the first certificate; the
    chain is in order; no certificate of it is signed over SHA-1, MD5, MD2 or RIPEMD-160, unless it signed itself (a root); RSA
    of 2048 to 8192 bits or ECDSA on P-256 or P-384; 16 KiB at most together. `400` with the reason otherwise,
    `409` for a name the project has or past 50 certificates. An expired certificate, one not valid yet and one
    that names no host are taken, and the answer carries `warnings`. The answer is the certificate as `GET` gives
    it.
  - `DELETE .../certificates/{certId}`: `409` naming the load balancer while a listener names it.
  - `PUT .../certificates/{certId}` with `certificate` and `privateKey`: new content under the same id. No listener is
    edited: each load balancer that names the certificate gets it in the background, in one reload per appliance that
    closes no open connection, the standby first; `places` says how far it is. Checked as an upload is, and more
    strictly: an expired certificate, one not valid yet and a certificate authority's own are a `400`. A name the
    certificate had and the new one has not is a `409` with `errors.details.lostNames` and `errors.details.generation`,
    until the request says `acceptLostNames: true` and that `generation`: when the certificate got other content
    meanwhile, the `409` comes again with the names of now. A wildcard covers the names below it. `409` too in a suspended
    project. A push that an appliance cannot take, a reload that fails and an appliance that had to be started are tried
    again for two minutes. The same content again changes nothing on the certificate (`generation` stays) and asks its
    load balancers once more: one that is not `CURRENT` is tried for another two minutes, also on a site without the
    scheduled services sync. A saved change of the load balancer (`UPDATE_CONFIG`) does the same.
  - A listener may name a certificate that is still being issued: it is left out until it has content, the other
    listeners are served, and `GET_HEALTH` lists a listener with no other certificate as `waitingForCertificate`.
    `UPDATE_CONFIG` answers `409` when such a certificate would take the place of one that is served, come before the
    listener's first certificate that is served (its default), or turn a listener without TLS into one with it.
  - The chain and the key are stored as one blob encrypted with the portal's encryption key (AES-256-GCM, bound to
    the project and the certificate id). `POST` answers `503` on a portal whose encryption key is missing or
    shorter than 32 characters, and nothing is stored. A project's certificates are deleted with the project.
- **DNS tokens** of a project: a token with which the portal may write records of a domain at Cloudflare.
  Reading needs `project:cloud_resource:read`. Storing, changing, checking and deleting one needs
  `project:cloud_resource:api_access`, not `manage`: the project then acts with somebody's credential at another
  company. **No route returns the token.**
  - `GET /api/v1/project/{id}/certificate-options`: `providers`, each with `id`, `name` and the `fields` of its form.
    Today `cloudflare` alone.
  - `GET /api/v1/project/{id}/dns-credentials`: a list of `id`, `name`, `provider`, `createdAt`, `checkedAt`, `problem`
    (why Cloudflare refused the token at the last check), `pending` and `leftover` (below) and `zones`: every domain the token
    **sees**, with `name`, `zoneId`, `active` (Cloudflare serves the domain) and `editable` with `checkedAt`: a record
    was **written there and removed again** with this token. Seeing a domain proves no right to change it.
  - `POST .../dns-credentials` with `name` (lowercase letters, digits, dashes, at most 32), `provider` and `token`. The
    token is checked at Cloudflare before it is stored. `400` when Cloudflare refuses it or it sees no domain, and for a
    Global API Key, which is never taken; `409` for a name the project has, past 10 tokens, and in a suspended project;
    `502` when Cloudflare does not answer; `503` on a portal without an encryption key. The token needs *Zone, DNS, Edit*
    and *Zone, Zone, Read*; make it for one domain.
  - `PUT .../dns-credentials/{credId}` with `name`, `token` or both. After a new token nothing counts as proved.
  - `POST .../dns-credentials/{credId}/check`: reads the domains again. With `{"name": "shop.example.org"}` (or
    `*.example.org`) it also writes a random TXT value at `_acme-challenge.<name>` and removes it; other values at that
    name stay. The answer is the token as in the list, with `check`: `{ok, zone, record, message}`. `ok` is `true` only
    when the value was written **and** removed. A token that may not is a `200` with `ok: false`, and so is a value that
    was written and is not removed yet (then it is in `pending`, and an outage leaves `editable` as it was). `409` while
    another check or change of the same token runs. `502` when Cloudflare does not answer; when that was the write itself,
    the message says that it is not known whether the value was written, and it is in `pending`.
  - `DELETE .../dns-credentials/{credId}` tries to remove what is pending and answers as `leftover` what may be left.
  - `pending` names test records (`name`, `value`) the portal wrote, or may have written, and still tries to remove: a
    [maintenance job](jobs-scheduling.md#maintenance-jobs) does so every minute. A write whose answer was lost is looked
    for during five minutes. After five refusals, for example of a withdrawn token, the record moves to `leftover`. Such a
    record does no harm; delete it at Cloudflare.
  - The token is stored encrypted like a certificate's key, bound to the project and the row, and deleted with the project. The
    deletion first removes what is `pending` and waits for it, for a day at most; what is left then is in the API's log.
    There is no MCP tool for DNS tokens: what is given to a tool stays in a conversation.
  - The site has tokens of its own on the same routes below `/api/v1/admin` (`admin:service:manage`). No project sees them.
- **`REPLACE_APPLIANCES`** (a pair only; `409` on a single VM, while it is still being created, or while a replace
  runs): answers the row with `replacing` set and rebuilds the appliances one at a time, the standby first. A
  delete answers `409` while it runs. Refused while the project is suspended, like any change.
- **`GET_HEALTH`** answers `result` (each member's state as HAProxy sees it, and for a UDP pool as the kernel's
  IPVS table holds it: `UP` in the table, `DOWN` taken out by its check; for a pair, the appliance holding the
  address) and, for a pair, `appliances` as just read. A member the stored configuration holds and the running
  HAProxy does not has `status` `NOT LOADED`; the answer then also has `notLoaded` (the listeners HAProxy does not
  run, each as `port` or `address:port`) and `message`; a listener that waits for its certificate is in
  `waitingForCertificate` instead. A member whose server left has `status` `""`.

Project invitations (`/api/v1/project-invites`, customer realm):

| Call | Who | Answer |
|---|---|---|
| `POST /invite` `{email, projectId}` | `project:manage_members` on the project; in an organization that requires SSO, also `organization:manage_members` for an address outside its verified domains (`403` otherwise) | `202` with the invitation: `id`, `email` (trimmed, ASCII letters in lower case), `projectId`, `expiresAt` (24 hours), `mailConfigured`, `inviteUrl` |
| `GET /project/{projectId}` | a project admin sees every pending invitation of the project; another member of the project sees the ones they sent | `{mailConfigured, invites: [...]}`, each invitation as above |
| `DELETE /project/{projectId}/{inviteId}` | the same rule as the list | `200`; the link stops working and a queued mail is cancelled. An id the caller may not see is a `404`, as an id that does not exist |
| `GET /mine` | the invitee | the pending invitations of the caller's verified email |
| `GET /{token}`, `POST /accept/{token}`, `POST /decline/{token}` | the invitee | an account whose email the identity provider has verified as the invited one; otherwise `403` (the invited address masked, `k***@example.com`, when the account holds another one). No such pending invitation: `GET` `{}`, accept `404`, decline `202`. 30 lookups a minute per account, then `429`. Accept is `403` when the sender can no longer send it (the rule of `POST /invite`; not for an invitation of the operator console), and adds the organization and the project membership together or neither |

A caller who is neither a project admin nor a member of the project gets the
`404` of a project that does not exist on the list and the revoke.
`mailConfigured` is true when the invitation mail is handed to a mail gateway: a
gateway is set (the SMTP integration or `PROXCLOUD_MAIL_SMTP_HOST` with
`PROXCLOUD_MAIL_FROM`) and the durable invite outbox is off (it queues, and no
dispatcher sends from it). When it is false no mail was sent, and `inviteUrl` is
how the invitation reaches the invitee: the inviter copies it. `inviteUrl` is in
every answer, also when `mailConfigured` is true: the send is best effort, so a
set gateway does not mean the mail arrived (a wrong password, a disabled
template, an invitation made before the gateway was set). The link alone
does not let anyone join: accept matches the caller's verified email to the
invited one. An invitee can also sign in with the invited address without the
link; the console then shows the invitation on its start page (`GET /mine`). On
a site without mail the identity provider cannot send a verification mail
either: the operator makes the account with the operator console's Create user,
whose address counts as verified ([auth.md](auth.md), "Accounts made by an operator").
An invitation made before v0.9.0 has no inviter stored: only a project admin
sees it. Both kinds of invitation compare addresses in one form (trimmed, ASCII
letters in lower case, every other byte as it is: no dot or plus rewriting, no
Unicode case folding); [auth.md](auth.md), "Invitation binding".

Organization invitations (customer realm):

| Call | Who | Answer |
|---|---|---|
| `POST /organizations/{id}/member` `{email, role, projectIds}` | `organization:manage_members`; for a role other than `MEMBER` also `organization:manage_roles` and a role within the caller's own (`OWNER` from an `OWNER` only) | `202` with the invitation: `id`, `email`, `role`, `expiresAt` (7 days), `mailConfigured`, `inviteUrl`. The same answer whether or not an account has the address. `projectIds` omitted: every project of the organization; listed: those, each a project of the organization (`400` otherwise) |
| `GET /organizations/{id}/invites` | `organization:manage_members` (`400` for a caller outside the organization) | the organization's pending invitations, oldest first: `id`, `email`, `role`, `projectIds` (`null`: every project), `invitedBy`, `expiresAt`, `mailConfigured`, `inviteUrl`; `Cache-Control: no-store` |
| `DELETE /organizations/{id}/invites/{inviteId}` | `organization:manage_members` and a role within the caller's own for the invitation's role (`OWNER` from an `OWNER` only), the rule of removing a member | `200 {}`; the token then admits nobody (accept `404`). `404` for an id that is not a pending invitation of this organization. Audit `REVOKE_INVITE` |
| `GET /organization-invites/mine` | the invitee | the pending invitations of the caller's verified email: `token`, `organizationId`, `organizationName`, `role`, `expiresAt` |
| `GET /organization-invites/{token}`, `POST /organization-invites/accept/{token}`, `POST /organization-invites/decline/{token}` | the invitee | an account whose email the identity provider has verified as the invited one; otherwise `403`, as for project invitations (masked address, `{}` / `404` / `202` when there is none, `429` past 30 lookups a minute). Accept is `403` when the sender can no longer give the role, and keeps the role of someone who is already a member |

A new invitation to the same address replaces the organization's earlier one. Nobody is a
member before they accept, so the member list shows only people who did. A member who came in
by accepting an invitation of either kind carries `joined` in `GET /organizations/{id}/members`:
`invitation` (`organization` or `project`), `method` (how the account signed in to accept: a
provider's alias, `local` for its password, `token` for a personal access token), `invitedBy`
(the sender's `sub`, absent for an invitation of the operator console) and `at`. The operator
console (`POST /api/v1/admin/organizations/{id}/member`) and the Admin API still add an
account directly.

Server power actions: `START`, `STOP`, `REBOOT` (asks the guest to restart) and
`HARDREBOOT` (resets the VM without the guest's help, for a guest that hangs;
the console offers it under More actions). `SHOW_CONSOLE_OUTPUT` answers an
empty string on Proxmox: the Proxmox API has no call that returns a VM's past
serial output, so there is no console log tail. Use the serial console.

**Server power actions answer at acceptance (Proxmox).** `POST
/api/v1/project/{id}/cloud/{resourceId}/action` with `START`, `STOP`, `REBOOT`
or `HARDREBOOT` answers **`200`** with the server's row as soon as Proxmox
accepts the task (its UPID exists), not when the power change is over: a soft
`STOP` gives the guest up to 60 seconds to shut down and then powers it off, and
a soft `REBOOT` waits for the guest to react, both in the background. A change
Proxmox refuses at once keeps its error at the call: `409` for a server that is
not running (`REBOOT`, `HARDREBOOT`) or whose host is down, `409` "The server is
busy with another operation" for a lock timeout, `502` for a provider error. A
power action on a server already in the state asked for (`START` of a running
server, `STOP` of a stopped one) is a no-op `200`.

- When the task ends, the row takes the live state (for a Protected server,
  after its HA stack has moved it, up to a minute). The next state sample (about
  a minute) or a full sync does so as well.
- A task that ends failed sets `data.server.fault.message` on the row, with the
  reason: the former 409 words ("Server … did not respond in time…") when
  Proxmox ended the task on a timeout, a busy message for a lock timeout, or a
  general "The power action on server … did not complete" otherwise. Only the
  latest accepted power action of a server reports its outcome: a later
  accepted action supersedes an earlier one, so the earlier task's failure is
  not written on the row and its outcome is ignored (its late state refresh is
  skipped too). A sync or a refresh carries the fault over (so a later read
  still shows it), and the next power action that Proxmox takes (including a
  no-op) clears it.
- If the API process that accepted the task stops, another process follows it
  (the durable job `pve.server.power/v1`, [durable-jobs.md](durable-jobs.md));
  when the outcome could not be read for 20 minutes the row says the outcome is
  not known, and the next sync puts the row in the state the server really is
  in.
- On a server without the job store wired (tools, tests) the request waits for
  the task itself, as it did before: a task ended on a timeout answers `409`
  "Server … did not respond in time…".

Proxmox connection test: `POST /api/v1/admin/service/proxmox/auth`
(`admin:service:read`) tests a connection and stores nothing. The body takes
`apiUrl`, `apiUrls` (other nodes or a VIP to fail over to), `tokenId`,
`tokenSecret`, `caCert`, `fingerprint` and `insecureTls`. With
`?externalServiceId=<id>` and a blank `tokenSecret` it tests the stored provider
with its stored secret. For a caller with `admin:service:manage`, the fields the
body does carry then replace the stored ones for this test (an empty string
clears one), so an edited form can be tested before it is saved. A caller with
read access only always gets the stored connection: the stored secret is never
sent to an address such a caller chose. The route is a read and is not in the
admin audit log, except for this: a test that sends the stored secret with an
`apiUrl`, `apiUrls`, `caCert`, `fingerprint` or `insecureTls` other than the
stored one writes a `CONNECTION_TEST` event on the provider (`EXTERNAL_SERVICE`),
whatever the outcome, with the actor, the fields that differ and the addresses
tested. The secret itself is not in the event.

By default the first failed check is a `400` with the reason, and a pass is
`200 {version, nodes, storages, sdnZones, pciMappings, warnings}`. The installer
depends on this. With `?checks=all` a failed check is not an error: the answer
is `200` and also has `checks`, one row per check that could still run:

```json
{"data": {"version": "9.2.1", "warnings": [], "checks": [
  {"id": "connect", "status": "ok", "message": "Reached Proxmox VE 9.2.1."},
  {"id": "firewall-datacenter", "status": "fail", "message": "Proxmox preflight failed: the datacenter firewall is disabled, …"},
  {"id": "privileges:/pool", "status": "warn", "message": "Token lacks VM.Audit on /pool (see docs/proxmox-permissions.md)"}]}}
```

`status` is `ok`, `warn` (it works, but wants attention) or `fail`. A check with
several findings puts one on each line of `message`. Rows after `connect` or
`token` are missing when that one failed, because nothing else can run.

| `id` | Checks | Worst status |
|------|--------|--------------|
| `connect` | The address answers and its certificate is trusted | `fail` |
| `token` | Proxmox accepts the token; `warn` for a `root@pam` token | `fail` |
| `firewall-datacenter` | The datacenter firewall is on | `fail` |
| `firewall-nodes` | Every online node runs the nftables firewall | `fail` |
| `public-networks` | Stored provider: no public network on a management bridge | `fail` |
| `privileges:<path>` | The token holds the `ProxCloudPlatform` privileges on that ACL path (`/`, `/nodes`, `/pool`, `/sdn`, `/sdn/zones`, `/storage`, `/mapping/pci`). One row `privileges` when they cannot be read | `warn` |
| `mint-scope` | Only when it applies: the token holds `User.Modify` or `Permissions.Modify` on `/`, `/access` or `/access/groups` (it could create an API token for any user, `root@pam` included) or `Permissions.Modify` on `/pool` (it could write any role on every pool). The message says what to run | `warn` |
| `store-reach` | Stored provider: tenant networks cannot reach the network stores | `warn` |
| `boot-iso` | Stored provider: the Kubernetes bootstrap ISO store is usable | `warn` |
| `csi-vmid` | No guest has VM id 9999, the id proxmox-csi names its volumes after (`vm-9999-pvc-<uuid>`). In use: the message says never to destroy that VM with "Destroy unreferenced disks owned by guest", and it is in `warnings` too. An id that could not be read is a `warn` row only | `warn` |
| `gpu-mappings` | Stored provider with `config.gpus`: the token sees at least one of the PCI mappings named there. Seeing none, it is in `warnings` too: every create of a GPU server is refused. The message names the mappings and the right to grant | `warn` |
| `version` | Proxmox VE 9.2 or later | `fail` |
| `template-pool` | The pool `pc-templates` exists. When it does not, the first template import creates it (`Pool.Allocate` on `/pool`); `pveum pool add pc-templates` is only for a token without that privilege | `warn` |
| `import-store` | Some storage takes `import` content (an attached ESXi host, storage type `esxi`, does not count: it is read-only). Stored provider with `importStorage`: that storage exists, takes it, and the token can delete files there | `warn` |
| `zone` | Stored provider: a default tenant network zone is configured, and Proxmox has no zone of that id with another type | `fail` |
| `cidr-pool` | Stored provider: `cidrPool` is an IPv4 range of /24 or larger; `warn` when it overlaps a management network of the nodes, or when a node's networks could not be read (that node was not compared) | `fail` |
| `storage-profile` | Stored provider: a default storage profile is configured and exists | `fail` |
| `frr` | Stored provider with an EVPN zone: `frr-pythontools` is installed on every online node | `warn` |
| `tenant-dns` | Stored provider whose tenant networks have no DHCP (absent otherwise): no DNS server of an online node, which servers and load balancers there are given when neither they nor their OS template have a `nameserver`, is in a management network of the nodes, `blockedCidrs`, `sandboxCidrs` or `cidrPool`, or is a loopback address, which makes a server ask itself. The message names the DNS server, the node and the network. `warn` too when a node has no IPv4 DNS server, or when its DNS servers or a node's networks could not be read. `ok` does not mean that the DNS servers answer: nothing is asked. On a VLAN zone the site's router decides whether a management network is reached, so the row can warn where names resolve. A `nameserver` set on a server or an OS template is not read: the row can warn where every template has one that is reached, and be `ok` where a template has one that is not ([DNS servers of customer servers](cloud-integration.md#dns-servers-of-customer-servers)) | `warn` |
| `other-clusters` | Only with another Proxmox provider: this cluster is not registered twice. Stored provider: also its region, address ranges, VLAN tags and ASN are its own, the ASN as Proxmox has it ([Several Proxmox clusters](cloud-integration.md#several-proxmox-clusters)). It is in `warnings` too | `warn` |

The rows from `version` to `tenant-dns` exist only in `checks`: they never turn the default
call into a `400` and never add to `warnings`.

**After the save, the same two reads run on every services sync.** A site passes `firewall-datacenter` and
`firewall-nodes` once, at Test connection; the switch can be turned off, or a node added on the legacy firewall,
later. Each sync cycle (15 minutes) reads both again for every enabled Proxmox provider and stores the answer on the
provider as `config.firewallEnforced`:

```json
{"ok": false, "reason": "the datacenter firewall is switched off (Datacenter > Firewall > Options): no security group, address filter or tenant isolation rule is enforced", "at": "2026-11-30T10:00:00Z"}
```

| Field | Meaning |
|-------|---------|
| `ok` | `false`: Proxmox enforces no rule on this site, or not on every online node |
| `reason` | Why, for the operator; it names nodes, and VMs when a VM names a group that is gone. Absent when `ok` is `true` |
| `warning` | The product's rules that Proxmox skips because they name an IP set the cluster does not hold, for the operator. Absent when there is none; it never makes `ok` false |
| `at` | When the sync last read the site. A site that cannot be asked keeps its last state and its last `at`. With the switch read as off, a node that cannot be asked does not hold the answer back |

The key is absent until a sync has read the site. The sync is its only writer. A change of `ok` or of `reason` is
one `ERROR` log line with `alert=pve_firewall_not_enforced` and one audit event `FIREWALL_NOT_ENFORCED` on the provider
(the reason is its error message); the pass that reads an enforcing site again writes one `FIREWALL_ENFORCED`. A pass
that reads what the last one read writes only `at`.

Besides the two options the check reads every VM's rule list (every VM the token can see, whoever made it) and the
rules of the product's groups (tenant groups, comment `st:...`; sandbox generations, comment `proxcloud:...`):

- A VM whose rule list names a security group the cluster does not hold makes `ok` false, with the node and the VM
  in `reason`. Proxmox then applies no firewall change on that node at all, keeps the node's last rule set and still
  answers every write with `200` (measured in the v0.14.0 firewall spike).
- A rule of the product's groups that names an IP set the cluster does not hold is the `warning`: Proxmox skips that
  rule alone, and as every such rule is an ACCEPT it allows nothing until the set is there again. A change of the
  warning is one `WARN` log line; it writes no audit event.
- A rule that is not the product's, also one that names an IP set that is gone, changes nothing.

A group or set missing from the first list is looked up once more in a list read after the rules: one made while the
check reads (a group made and then attached, a set made and then named) is not reported.

A VM or group that cannot be read is an unanswered read, as a node is: without anything found the stored state
stays. Nothing is refused and nothing is repaired: servers and groups can still be created on such a site.

A project's console gets the flag without the reason: each Proxmox entry of `GET /api/v1/project/{id}/service`
carries `firewallEnforced: {"ok": bool, "at": time}` once a sync has read the site, and no such key before.
Each Kubernetes entry of the same list carries `kubernetesBlockVolumes: {"available": bool, "existing": bool, "message": string}`
(from v0.17.0): whether a cluster this project makes there gets StorageClasses for block volumes, as far as the settings say
(Proxmox is not asked). `available` is true when a cluster of every offered version gets one, by the stores of the node
the version's image names first, and false when no version is offered. `message` is there when it does not, and tells
the customer what follows and to ask the operator, with the versions when others do get them; the reason is the
operator's (`…/block-volumes` below). `existing` is true when any Proxmox provider of the project has them and a storage
profile that can be a class, whatever chart new clusters get: a cluster without block volumes may then get them with
`ENABLE_BLOCK_VOLUMES`, which looks at the provider and the chart the cluster runs on. It is always false where the
Kubernetes provider runs shared workers: that action is refused there.
It also carries `kubernetesHA: {"available": bool, "message": string}` (from v0.17.0): whether a cluster there may have
three control plane replicas. `message` says why not: the shared etcd does not have three members in service, or
all of them are on one machine. Beside `available: true` it says that the portal cannot tell how many members there are, or that they are on fewer than
three physical nodes. Each database entry carries `databasePlacementNote` (from v0.17.0) where several
instances of one database can share a physical node: one sentence for the customer. Elsewhere the key is absent.
`databaseMaxNewReplicas` (from v0.17.0) is the most instances a *new* database can have there, when that is less than its
engine offers. An existing one is not held to it: `SCALE_REPLICAS` moves a postgresql or ferretdb database to the provider's chart where that is needed.
`databaseAutoscaleRefusal` (from v0.17.1) is one sentence for the customer where autoscale cannot be turned on, as on a
managed-services platform: `SET_AUTOSCALE` with `enabled: true` answers `400` with the same sentence there, and `enabled: false` still
turns it off. Elsewhere the key is absent.

**Whether network changes are paused.** A network change ends in an SDN apply, which reloads the network of every
node and commits every staged SDN edit. The portal refuses it, before it stages anything and once more right before
the apply, while one of these is true (`pve.Service.BeforeApply`):

- A node holds a leg that was added by hand on the bridge of a managed-services installation: Proxmox reports
  `error <bridge>` for it, and the reload would remove it and cut every tenant cluster and managed database off the
  platform. Asked only where a node may need a leg, by the same condition as the node leg command: the bridge is a vnet
  of a VLAN zone, and the default zone of the installation's provider is no VLAN zone (or a tenant's network is left in
  a zone of another kind). The installation may be another provider's: two providers can be the same cluster, so each of
  them is paused, and `applyGuard` counts for the provider that makes the change. An IPv6 address that a node took from
  a router advertisement on that bridge, and a connected address that was added with `ip addr add`, read the same and
  pause too; [managed-services.md](managed-services.md#the-path-from-tenants-to-the-platform) says how to end each.
  An installation is one that the console made: for a services cluster that the installer built no leg is looked for.
- On such a bridge a node has not loaded the running SDN configuration (`pending`, "too old"): Proxmox then does not
  compare, and a leg would not show. A node with no SDN file yet has no such bridge and pauses nothing.
- A node has a network edit that was saved and not applied (`changes` in `GET /nodes/{node}/network`): the apply would
  activate it.
- The SDN configuration has an edit that is not ProxCloud's: a zone or vnet in state `changed` (ProxCloud makes and
  deletes them and never changes one), or a vnet in state `deleted` that has no ProxCloud alias. A new zone or vnet
  pauses nothing. Staged edits of subnets, controllers and fabrics are not seen.
- A node cannot be read. Every node is asked except one that Proxmox calls `offline`, which no apply reaches; the
  error is in the log of the API.

If the second check refuses, a network that was being created is taken out again; a delete or a subnet change stays
staged, and the next change that goes through applies it. A list of nodes or an SDN configuration that cannot be read
fails the change with a `502`. An apply that is not known to have ended (it takes more than 10 minutes, or Proxmox
stops answering) is not followed by a second one.

The sync asks the same on every cycle, unless a network change is in progress, and stores the answer as
`config.networkChanges`, absent until it has read the site:

```json
{"ok": false, "reason": "Proxmox reports \"error plat140\" on node pve1: ... Run the node leg command on that node (Managed services, step 3) before anything else applies the network", "at": "2026-12-22T10:00:00Z"}
```

A change of the answer is one `ERROR` log line with `alert=network_changes_paused` and one audit event
`NETWORK_CHANGES_PAUSED` on the provider (the reason is its error message), then one `NETWORK_CHANGES_RESUMED`. A site
whose list of nodes or SDN configuration cannot be read keeps its last state. The provider's page shows it, and `GET /admin/setup/status` has it as the
item `networkChanges` of the step `network` while it is paused. The stored state decides nothing: every change reads
the site itself, so the first one after the repair goes through. `config.network.applyGuard: "off"` (default `on`,
anything else is a `400`) switches the refusals off, and `config.networkChanges` then reads `ok`; an installer run
writes `config.network` anew and so switches them on again. The check sees neither a
leg that is already gone, nor one that a file of the node adds, nor one made by hand on a bridge that has any other
`iface` stanza on the node, wherever it is written: Proxmox shows the state of one stanza only, and then not of the one with the fault
([managed-services.md](managed-services.md#the-path-from-tenants-to-the-platform)), and an apply on Proxmox's own pages
does not ask it. The installer asks before its own applies (`installer/playbooks/tasks/sdn-apply-check.yml`), for a leg on
`services.network.bridge` only.

After each apply of its own ProxCloud looks whether tenants still reach the platform. Right before the apply it writes
`config.networkApplied` (`{"since", "at"}`: the last apply, and the first one of the 10 minutes before it, or
the start of those minutes when applies go on for longer). The job `pveStateSync` then reads the workers of the tenant clusters every minute, for 12 minutes
after `at` and for as long as the path is lost, and stores `config.tenantPath`, absent until the first look:

```json
{"ok": false, "nodes": ["pve1"], "reason": "after the network change of 2026-12-24 10:00 UTC the workers of tenant clusters on node pve1 stopped reporting to their API servers, ...", "at": "2026-12-24T10:02:15Z"}
```

`nodes` are the Proxmox nodes on which not one worker reports to its API server although its server runs, and at least one
stopped after the apply. A node stays there until a worker on it reports, or until no worker is left on it: one whose
server is stopped, or is not found, or whose node is down does not clear it, nor does a Kubernetes provider that cannot be
read. The machines of the separate sandbox cluster do not count: they do not use this path. A node that is new in `nodes` is one
`ERROR` log line with `alert=tenant_path_lost` and one audit event `TENANT_PATH_LOST` on the provider; when the last one is
gone there is one `TENANT_PATH_RESTORED`. A save of the provider keeps both keys as they are stored. The provider's page shows it, and
`GET /admin/setup/status` has it as the item `tenantPath` of the step `network` while there are any. It refuses and repairs
nothing. What it does not see:
[managed-services.md](managed-services.md#after-a-network-change-the-test-of-the-path).

With `?checks=all` a caller with `admin:service:manage` also gets `bridges`,
the bridges of every node as `{node, iface, type, cidr, management}`
(`management`: the bridge carries the node's own address or a default gateway,
so it cannot be a public network), and, when the connection was refused over the
certificate, `presentedFingerprint`: the SHA-256 of the certificate the server
presented, in the form `fingerprint` takes. Pinning it without comparing it to
`pvenode cert info` on the node is trust on first use.

Proxmox setup script: `GET /api/v1/admin/setup/proxmox-script`
(`admin:service:read`) answers, as `text/plain`, the shell script an operator
runs as root on a Proxmox node to create the portal token's role, pools, user,
token and ACLs. Query: `tokenId` (default `proxcloud@pve!platform`), `gpu`
(`true` adds the `/mapping/pci` ACL; default `false`) and `importStorage` (adds
`PVEDatastoreAdmin` on that store). `managedServices=true` adds the identities
of managed services: the CAPI and CSI users and tokens, pool `proxcloud-seed`,
their roles and ACLs, with `bootStorage` (required) and `isoStorage` (default
`local`), and with `importStorage` the mint role on that store too; either store
without `managedServices=true` is a `400`. `installation=<id>` answers the root
command of that managed-services installation instead: the stores are the
installation's, `tokenId` defaults to its provider's, and the command marks the
two platform tokens with the comment `proxcloud:<id>`, stops before any change
on one that exists without that comment and whose secret the portal does not
hold (a stored secret counts only when one read with it succeeds: a `401` from
Proxmox means not held, and a Proxmox that does not answer is a `502` with no
command), prints no secret, and ends with one line `PC-ENROLL:…` that carries the
secrets of the tokens it made (see the credentials route). It goes without
`managedServices` and the three storage parameters (`400`); an unknown id is a
`404`. `installation=<id>&leg=<address or empty>` answers only the node leg command of
that installation: `leg` is the node's own address on the platform network, empty to
keep the one the node has. It goes with `installation` alone. It is a `400` with the
reason where the command does not belong (mode `routed`, a VLAN tag, a platform bridge
that is no vnet of a VLAN zone, a default zone of kind `vlan` while no tenant network is
left in a zone of another kind) and for an address
outside the network or used by the installation, and a `502` when Proxmox cannot be
read ([managed-services.md](managed-services.md#the-path-from-tenants-to-the-platform)). A value that is not a plain id is a
`400`. The script and what it does are in
[proxmox-permissions.md](proxmox-permissions.md#portal-token-script) and
[Managed services](proxmox-permissions.md#managed-services).

Quota usage: `GET /api/v1/project/{id}/quota-usage` answers the limits that apply to the project (`limits`) and,
for a Proxmox project, what is in use against them: `compute` (`instances`, `cores`, `ramMb`), `storage`
(`gigabytes`) and `network`. Each figure is `{used, reserved, limit}`, with a negative `limit` for none. `reserved`
(from v0.17.0, 0 before) is the room between the workers and the maximum of clusters that autoscale: the quota check
counts it as in use.
`network.floatingIps` is the count the quota check itself uses (the project's public address allocations, not the
`FLOATING_IP` rows, which the metering derives from them a sample later), and `network.addresses` lists those
addresses, so the list is always as long as `used`: each has `ip`, `networkId`, `since`, a `kind` and what holds
it. `server`: a server's public NIC (`name`, `resourceId` = the server). `loadBalancer`: a load balancer's own
address (`name`, `resourceId` = the balancer). `service`: a Service of a Kubernetes cluster (`name` =
`namespace/name`, `cluster`, `clusterName`, `resourceId` = the cluster's balancer). `kept`: an address a cluster
keeps after its Service went. `releasing`: a Service's address on its way back to the pool, which counts until the
appliances have let go of it. A refusal such as `Quota exceeded for floatingIps: 5 in use, 1 requested, limit 5`
names the same five. `network.networks` is the networks figure. When the allocations cannot be read the answer
carries no `network` and a line in `warnings`.

On a sandbox service the answer also carries `functions: {limits: {functions, vcpus, ramMb}, usage: {functions,
vcpus, ramMb}}`: the project's function quota in force there and what its functions hold of it. The usage is
reserved, not measured: `cpuMillis` and `memoryMi` times `maxInstances` of every function, running or not
([managed-functions.md](managed-functions.md#quota)). Absent where the service offers no functions and holds none
of the project.

Functions: `/api/v1/project/{id}/functions` (list, create), `/functions/{fn}` (get, `PATCH`, `DELETE`),
`/functions/{fn}/deployments`, `/functions/{fn}/rollback` (`{deploymentId, registryAuth?}`),
`/functions/{fn}/action` (`{action: suspend|resume}`), `/functions/{fn}/logs?tail=` and `POST
/functions/{fn}/token` (mints the caller token of a public endpoint, `{token, tokenSetAt}`, shown once); reads need
`project:cloud_resource:read`, everything else `project:cloud_resource:manage`. Functions are off by default.
Operators can [switch them on](managed-functions.md#switching-functions-on) on a managed platform with shared
sandbox placement and a capable BOM. Where the provider does not offer functions, `GET` and `DELETE` still work
for existing records; all other routes answer `403 functions are not offered here`. Without a function service,
every route answers `503 functions are not configured`. Operations that start usage answer `503` if a provider
release gate fails or the job scheduler is off. The bodies, the statuses, what is refused as not offered (`gpu`, `source`, `domains`: `400`; `exposure: public`
and `publicRateLimit` where the provider's `config.sandbox.functions.public` block is off or does not name the
project: `400`; the managed sandbox chart pinned by the platform BOM does not deploy a public proxy), the public endpoint (`exposure`,
`auth`, `publicRateLimit`, the mark on the Deployment), the outbound rules (`network {allowInternet, allowOut,
denyOut}`: rules that keep anything out are refused with the reason where the cluster cannot take the function's
policy, `400`, and `allowInternet: false` also unless the cluster's site-wide internet allow for functions reads as
gone, `400` or `503` (the managed sandbox chart pinned by the platform BOM does not grant that read); a change of the
rules of a function that has its policy is refused, `400`, where the cluster no longer takes it; a rollback that widens them answers a `warning`), a key the route does not take and a number written
as `0` (`400` both), the
write-only `secrets` and `registryAuth` (`503` and nothing stored without the portal's encryption key), the tag a function
follows (`imageFollow {tag, paused}` or `null`, on `PATCH` only: `400` for an image outside `docker.io`, `ghcr.io` and `quay.io`,
with registry credentials, or when following starts together with a change that deploys; `409` during a deployment and before one has worked), the quota (`429`) and the off states are in
[managed-functions.md](managed-functions.md). The operator sets a project's function quota with
`PUT /api/v1/admin/project/{id}/function-quota` (`{functions, vcpus, ramMb}`, each a non-negative integer and
optional, at most 10000, 100000 and 1073741824 (`400` above); an empty body removes it; `ADMIN_PROJECT_UPDATE`). It is a document of its own:
`PUT /api/v1/admin/project/{id}/quota` refuses the keys `functions`, `functionVcpus`, `functionRamMb` and
`functionQuota` (`400`), because a key there that is not a sandbox key turns the project's quota into a Proxmox
quota in which every absent key is unlimited. A save of a sandbox provider with
`config.sandbox.functions.enabled: true` is accepted only through the functions gate, whatever its status: the
job scheduler on, a sealing key, a `sandbox-proxy` of the provider that reported to this portal in the last 90
seconds (asked at the save that switches the block on), billing not the external provider; otherwise `409`
naming the row. `POST /api/v1/admin/service/{id}/sandbox/release-check` lists the rows (`function-scheduler`,
`function-sealing-key`, `function-proxy`, `function-billing`, and the warning `function-price`) after the
provider's release gates, where the provider holds a function wake token or has the block on
([managed-functions.md](managed-functions.md#switching-functions-on)).

`sandbox-proxy` calls two routes with the provider's function wake token (`secret.functionWakeToken`, a bearer;
no user credential): `POST /api/v1/internal/functions/{functionID}/wake` (`200 {functionID, instances}`, `401`,
`404`, `403`, `409`, `429`, `503`) and `POST /api/v1/internal/functions/activity` (`{ids, every, replica,
partial, load}`, `204`). They are not for tenants or operators
([managed-functions.md](managed-functions.md#the-two-routes-sandbox-proxy-calls)). Only a platform run stores that
token: `POST /api/v1/admin/service` and `PUT /api/v1/admin/service/{id}` answer `400` to a body whose `secret`
carries `functionWakeToken`, with any value, and store nothing; an apply started with `rotateFunctionWakeToken`
replaces it. The same holds for `functionPublicWakeToken`, the public `sandbox-proxy`'s bearer on both routes,
which they take for functions served on the public address only (`403` "the function is not public" otherwise,
also for a report that names another function). A provider save with a `config.sandbox.functions.public` block
that names `*`, `all` or a blank project, or a negative rate limit or one above 100000 (0 is the default), answers
`400`, with the block on or off; a save that takes a public endpoint away strips the mark of the functions concerned
at once.

Container registry tokens: `GET` and `POST {name, push, expiresAt?}` on `/api/v1/project/{id}/registry/tokens`, and
`DELETE /api/v1/project/{id}/registry/tokens/{tokenId}`, all with `project:cloud_resource:api_access`. A token is the
password of `docker login`; the user name can be anything. `POST` answers `{id, token, projectId, kind, name, hint, push,
sub, createdAt, expiresAt}` and is the only answer with the token in it: a `pcr_` token is stored as its SHA-256 (`id`,
which `DELETE` takes, never the token). `sub` is the member who made it. `expiresAt` is absent when the token has no end.
It needs a `name` of 1 to 100 characters, refuses a key it does not know and an `expiresAt` that is over (`400`), a
suspended project, one that is being deleted and a registry the operator disabled (`409`), and a project without a
container registry (`404`). `GET` lists the same fields without `token`, and `lastUsedAt`; it works without a registry
too, and leaves out the logins of the platform's own builds. `DELETE` of an unknown id is a `404`. **No release can
build the registry yet**: until a provider of the kind `registry` exists and the project is attached to it, no token can
be made and the token service refuses every login.

Use in cluster: `POST /api/v1/project/{id}/registry/cluster-access` `{clusterId, namespace}`, with
`project:cloud_resource:manage`, gives one namespace of the project's Kubernetes cluster a pull login. `clusterId` is the `id`
of the cluster's cloud resource. The portal makes a pull-only token of the kind `cluster` and writes it into the cluster as the
Secret `proxcloud-registry` (`kubernetes.io/dockerconfigjson`, for `<registry host>/<project id>` only), which a pod names in
`imagePullSecrets`. The answer is `{namespace, secretName, tokenId, tokenName}`, never the token. The token is in the list
above as `<cluster name> / <namespace>`, with the cluster's external id as `refId`, its provider as `serviceId` and the
`namespace`; `DELETE` ends it. Two clusters can have one name: `refId` tells them apart. It hangs on no member and ends with
the cluster.

- A second call for the namespace puts a new token into the Secret and revokes the old one. Labels and annotations somebody
  added to the Secret stay. A copy of the Secret in another namespace ends with the old token.
- One request per cluster at a time: a second one is refused with `409` while the first runs. Give several namespaces their
  login one after the other.
- `404`: a cluster that is not the project's, or a project without a container registry. `400`: not the name of a namespace.
- `409`, with the reason: the namespace does not exist (the portal makes none), a Secret of that name is there that the portal
  did not make (it is left as it is), the cluster refused the Secret or does not answer the portal, the Secret was changed at
  the same moment, the cluster was deleted or the new token revoked meanwhile, a suspended project, a disabled registry. No
  new token is left behind, with one exception: when the cluster's answer to the write was lost, the new and the old token
  both work until the next call for the namespace.
- `503`, with what was done and what was not: a token that should have ended could not be deleted, after three tries. Either
  the Secret has the new login and the one before still works, or the cluster refused the Secret and the login made for it is
  still in the list. The next call for the namespace that succeeds ends it, and so does `DELETE`.

What a project has in the registry. Every route is a `404` with "This project has no container registry" for a project that
is attached to none, and answers `503` while the registry does not answer (`GET .../registry` says so in `state`):

| Route on `/api/v1/project/{id}` | Right | Answer |
|---|---|---|
| `GET /registry` | `project:cloud_resource:read` | `{host, prefix, state, usedBytes, measuredAt?, quotaGiB}`. An image is `<host>/<prefix>/<repository>:<tag>`. `state` is `READY` or `UNAVAILABLE`, asked at each call. `usedBytes` is the last measurement, at most about 10 minutes old while the registry answers; a project that has stored nothing yet has `0` and no `measuredAt` |
| `GET /registry/repositories?after=&limit=` | the same | The names without the prefix, sorted; `limit` 50, 200 at most. `paging.nextMarker` is the `after` of the next page and `paging.total` counts all |
| `GET /registry/tags?repository=` | the same | Every tag of one repository: `{name, digest, sizeBytes, createdAt, usedBy?}`. `sizeBytes` adds up the configuration and layers of every platform, a shared layer once; `createdAt` is the date in the image, not that of the push. Either is `null` when the image does not say. `usedBy` names the project's functions that need the image |
| `DELETE /registry/tags?repository=&tag=` | `project:cloud_resource:manage` | `{imageDeleted, cleanupPending}`, below. Deletes the tag, and the image with everything inside it when no other tag names it. `409` with the name of a function that needs the image (`usedBy`), also when another tag names it too. `403` for what the platform writes: `functions/` and tags that begin with `proxcloud-`. `404` for a repository or a tag that is not there |

What the answer of the `DELETE` says, once the tag is gone:

| `imageDeleted` | `cleanupPending` | Meaning |
|---|---|---|
| `true` | `false` | The image is deleted |
| `false` | `false` | The image stays: another tag names it, it is a part of another multi-platform image, or a function came to need it meanwhile |
| `false` | `true` | The registry failed after the tag was deleted. The image can still be pulled by its digest. The portal goes on every 5 minutes until it is deleted, unless it has a tag again or a function needs it by then |
| `true` | `true` | The image is deleted, and the registry failed on one that was inside it. The portal goes on with it in the same way |

- A function needs the image of every deployment it keeps, the last 10: what it runs, and what it can be rolled back to. A
  tag of such an image can be deleted once the function was deployed until the image left the last 10, or once the function
  is deleted. An image with more than 100 images inside it is a `409` as long as a function names any image of that repository by
  its digest: the portal does not look through more.
- An image inside a multi-platform image goes with it, unless it has a tag of its own or belongs to another image too.
- The space comes back with the registry's clean-up, within about an hour.
- A push to the repository during a delete may have to be repeated. A multi-platform push that shares an image with the
  deleted one can also succeed and lack that image: `docker` does not send what it found in the registry a moment before.
  With `cleanupPending` this holds until the portal has ended the delete. Pushing again brings the image back.
- The portal does not know which clusters or servers use an image. The list of access tokens names the clusters that got a
  login from the portal, not what they pull with it.

The bill is in [billing.md](billing.md#resource-types--billable-attributes) (`registry`).

The registry's token service is `GET /api/v1/internal/registry/token?service=<registry host>&scope=repository:<project
id>/<name>:pull,push`, the token authentication of the distribution project, called by the registry's clients and not by
tenants or operators. The login is in the Basic header; no session is needed. It answers `{token, access_token,
expires_in, issued_at}`, or `{errors: [{code, message}]}`, whose message `docker` prints (the `405` has the shape of the
other routes):

| Status | When |
|---|---|
| `200` | The part of the scopes that is granted. A refused pull beside a granted push is left out. Without a scope (`docker login`) nothing is granted and the login is proved |
| `400` | `service` is not the host of a registry of this platform |
| `401` | No login, or an unknown, revoked or expired one, or one of a deleted function |
| `403` | A push that was asked for is refused, or nothing is granted: a pull-only token, another project's repository, a push to `<project id>/functions` or below it, where only the platform's builds write, a push to a suspended project or a disabled registry, a member who lost access to the project, a project that is being deleted or is not attached to the registry |
| `405` | A `POST`, which containerd sends first before it falls back to `GET`, and every other method except `OPTIONS` (a CORS preflight, answered with `204` like on every route) |
| `503` | The database or the provider's keys cannot be read, or two providers have the same host. The client may try again |

[auth.md](auth.md#container-registry-logins) says what the answer holds and how long.

Cloud service selection: the project cloud routes (`/project/{id}/cloud`, its
actions and deletes, `quota-usage`, `gpu-capacity`, `public-networks`, the S3
key routes) run against the service named by the `x-service-id` header (with
`x-region-id`), else `?serviceId=`. A named service the project is not attached
to is refused with `400 Project is not attached to service <id>` before any
provider is called. A provider registered after a project was created is not
attached to it until an operator attaches it (admin project page → Cloud
services → Attach provider). Without a named service the call goes to the
project's Proxmox service, else its first attached one. A `serviceId` parameter
that is sent without a value is not "no named service": it is refused with
`400 serviceId must not be empty`, a DNS zone's create, delete and actions
included. Two groups of routes pick their service themselves: the S3 key routes
still take an empty `serviceId` for none and use the project's object store, and
the `dns-ownership` routes, which always need a named service, answer
`404 DNS service not found on this project`.

`GET /api/v1/project/{id}/resource-types` lists the project's locations, one per service and region, each with the
`resourceTypes` it can create. The location of a managed Kubernetes service also has `computeServiceId` (from v0.18.0): the
Proxmox service that gets the workers of a new cluster, whose flavors, quota and networks the create uses. It is absent when a
create of a `KUBERNETES_CLUSTER` is refused: with `400` when the project has no Proxmox service for the workers (also when the
Kubernetes service holds an address of a Proxmox that the project does not have), with `409` when
it has several and nothing says which one ([managed-k8s.md](managed-k8s.md#which-proxmox-a-cluster-is-on)).

On a Kubernetes provider (from v0.18.0) `POST /api/v1/admin/service` and `PUT /api/v1/admin/service/{id}` answer `400` when
`config.cluster.proxmoxServiceId` is anything but `""` or the id of a Proxmox provider. A `PUT` that leaves the key out or sends the
stored value keeps what is stored, unless it changes `config.cluster.pveApiUrl`: then the key becomes the Proxmox provider that has the
new address, or `""` when that cannot be told, and the answer has it. `configNotes` of `GET /api/v1/admin/service/{id}` says when
another Proxmox provider than the named one has the address, or none of several has it.

Opening a project: `POST /api/v1/project/{id}/init` provisions an ENABLED
project on its services, and enables a DISABLED one nothing holds any more.
It answers `200 {}` only when the project is up. A project it leaves as it is
answers `409` with the reason in `errors.details`. A create, and most actions
that change something, in a DISABLED project answer `409` without that reason.
Reads, stop, detaching a volume or a public network, and deleting a resource, a
snapshot, a backup, an object or a tag in the container registry still work;
deleting a DNS record or a security group rule does not. Call this route to enable the project if nothing holds it,
or to read why it stays down:

```json
{"errors": {"code": 409, "message": "This project is not active yet: …",
  "details": {"status": "DISABLED", "reason": "billing_profile_inactive", "billingProfileStatus": "NEW"}}}
```

| `reason` | Cause |
|----------|-------|
| `billing_profile_inactive` | The paying billing profile (the project's own, else the organization's) is not ACTIVE yet (NEW: billing details or a payment method missing). `billingProfileStatus` gives its status. |
| `billing_profile_suspended` | The paying billing profile is SUSPENDED (unpaid balance). |
| `billing_profile_missing` | No paying billing profile can be found. |
| `disabled_by_operator` | An operator disabled the project; only an operator enables it. |
| `scheduled_for_deletion` / `deletion_in_progress` / `deleted` | The project is on its way out. |
| `not_enabled` | Any other case where the project is not ENABLED. |

Managed Kubernetes status: a `KUBERNETES_CLUSTER` resource's `data.cluster` carries, next to `status`, two optional
fields that say why a cluster is not there yet. Both are absent on a settled cluster, and on an install whose
management-cluster RBAC predates them.

```json
{"cluster": {"status": "PROGRESSING",
  "attention": {"code": "control_plane_stalled", "since": "2026-11-17T09:12:00Z"},
  "node_groups": [{"name": "workers", "count": 2, "ready_replicas": 1, "phase": "ScalingUp",
    "progress": {"code": "not_joined", "since": "2026-11-17T09:20:00Z", "machines": 1, "attention": true,
      "machineNames": ["pc-c-1-workers-pve2-x7k2p-9d4tq"]}}]}}
```

`progress.machineNames` lists at most five machines of the group that need attention, by the name `REPLACE_MACHINE`
takes; it is absent when none does or none is made yet.

`progress.code` is one of `provider_access_refused`, `no_capacity`, `vm_create_failed`, `vm_create_retrying`,
`waiting_control_plane`, `creating_vm`, `starting_vm`, `not_joined`, `node_not_ready`, `provisioning`;
`attention.code` is `control_plane_stalled` or `provider_access_refused`. `attention: true` means no progress for a
bounded time or an error that is not retried; it clears by itself. `status` is unchanged by either.
`cluster.attention` carries control-plane and provider codes only. A worker that stalls is reported on
`node_groups[].progress.attention` and leaves `cluster.attention` absent, so a client that asks "does this cluster
need attention" reads both: `cluster.attention` is present, or any `node_groups[].progress.attention` is true.
Both are evaluated at a provider sync, which a list of the project's clusters and a read of one cluster also run:
with neither, and the default 15-minute sync, a flag can show up to one interval after its bound has passed. The
codes, their texts and the bounds: [managed-k8s.md](managed-k8s.md#provisioning-status-reason-and-needs-attention).

Managed Kubernetes placement: on a cluster whose chart is 0.1.13 or later, `node_groups[i].placement` (`{"pve1": 2,
"pve3": 1}`) says how many replicas of the group each Proxmox node runs. It is decided by the server at create,
`SET_NODE_GROUPS` and `UPGRADE`, and is never read from a request; neither is a node group's `imageId`, which is
ignored from v0.8.0 (the image comes from the provider's version matrix and the group's `imageVariant`). From v0.17.1
`SET_NODE_GROUPS` leaves a group whose `imageVariant` does not change on the image it runs, also when the provider names
another one for the version by then; added nodes and the repair of an image that never ran are the exceptions
([managed-k8s.md](managed-k8s.md#a-node-group-keeps-its-image)). The node
names are the ones `image_id` already carried. Create, `SET_NODE_GROUPS` and `UPGRADE` can answer `409` when the new
workers do not fit or the cluster's storage is on no node that holds the image, and `503` when Proxmox cannot be read:
[managed-k8s.md](managed-k8s.md#9-how-a-cluster-lands-on-proxmox).
A node group of `SET_NODE_GROUPS` has the shape of a node group at create: `rootVolumeGiB` may be left out when the
Kubernetes provider has a default root disk size (`config.cluster.rootVolumeGiB`), and a new group then gets the
larger of that default and the flavor's disk. A group that already runs keeps the root disk size it has when the
field is left out. Without a provider default a group without it answers `400`, at create too.
A group that `SET_NODE_GROUPS` leaves out is removed: from v0.14.1 the portal deletes its MachineDeployments after
the values change. The delete runs before the answer and does not change it: the answer is the same when the delete
fails. The MachineDeployment of a node that an edit or an `UPGRADE` takes out of a kept group's image is deleted
once the group has its `count` of ready workers on its other nodes: with the answer when it has them already, else
at a later services sync or read of the cluster, with no further request. Until then the old workers stay and serve, with no time limit. A worker is a server
of the project, and billed, until its VM is gone ([managed-k8s.md](managed-k8s.md#a-node-group-that-is-removed)).
From v0.15.0 a `SET_NODE_GROUPS` under a quota also reads the cluster's MachineDeployments: the workers of a group
that neither the cluster's row nor the request names count as the project's while the group's object stands, and
the edit answers `503 Quota usage is temporarily unavailable` when the management cluster cannot be read
([managed-k8s.md](managed-k8s.md#9-how-a-cluster-lands-on-proxmox), row Quota).
From v0.17.0 a cluster create and `SET_NODE_GROUPS` count what the sibling clusters of the same project on the same
Proxmox provider have asked for and no worker row holds yet (#1043): both read the sibling clusters' live values,
take the provider's place lock before their check and hold it until their values are written, so the next request
reads what the previous one asked for. While another change of a cluster of the provider holds that lock, the request
waits up to 30 s and then answers `409 Another change is being placed on this provider. Try again in a
moment.` Other writes under the same limits, and `quota-usage`, do not count this gap; the room an autoscaled cluster
may still grow into they do count, see below.
From v0.17.0 a node group autoscales with `{"name", "flavorId", "autoscale": true, "min": 1, "max": 5}`, at create and
in `SET_NODE_GROUPS`; `count` is then ignored, and `min` and `max` are ignored without `autoscale: true`. A group sent
without it gets the fixed size `count`. The row's `node_groups[]` answers `autoscale`, `min` and `max` for such a
group, `count` is its minimum, and `replicas` and `ready_replicas` are the live size: send `replicas` as `count` to
switch autoscaling off without removing a node. Every check of the group (15 workers per cluster, quota) counts it at
`max`, and the room between its workers and `max` counts as used for the project's other writes (servers, resizes,
volumes, images, restores, snapshots, block volumes of clusters) and is `reserved` in `quota-usage`. A `max` lowered
below the live size removes no node, so both checks count the nodes that still run above it, and the row names that
number as `most` until they are gone. The room for `max` is also held on the hosts, against every other server and
cluster: a create or an edit whose `max` does not fit is refused, and so is a server that would need the held room
(`409 No capacity available for this flavor ...`). Answers
([managed-k8s.md](managed-k8s.md#autoscaling-a-node-group)):

| HTTP | Text |
|---|---|
| 400 | `node group "x": min must be 1 or more` |
| 400 | `node group "x": max must be min or more` |
| 400 | `node group "x": autoscaling is not available on this provider` (its workers run on one shared placement) |
| 400 | `A cluster holds at most 15 workers, with each autoscaled group counted at its maximum` |
| 400 | `A cluster holds at most 15 workers, and this change would make it up to 29: a lower maximum removes no node at once. Wait until the nodes above it have left, or ask for fewer.` |
| 409 | `Autoscaling needs a newer platform version of this cluster. Apply the platform update on the cluster page, then turn it on.` |
| 409 | `Autoscaling needs a newer platform version than this provider offers. Contact the operator.` |
| 409 | `Node group "x": only 1 of 3 new workers fit for its maximum of 5 (flavor f: 2 vCPU, 4096 MB, 30 GiB disk). The room for the maximum is held from the start. Lower the maximum, choose a smaller flavor, or contact the operator.` |
| 409 | `Node group "x": this version's image is not on the Proxmox nodes of 10 of its workers. Moving them needs 10 free worker addresses and the cluster has 6. Every group counts at its maximum, and so do the nodes the workers leave. Reduce the groups and their maxima first, wait until a move that is under way has ended, or ask the operator to put the image on those nodes.` (`UPGRADE` too) |
| 409 | `A node group of this cluster autoscales, which needs platform version 0.2.0 or later. Give the group a fixed size first.` (`APPLY_PLATFORM_UPDATE`, where the operator went back to an older chart) |
| 503 | `proxmox cluster unavailable` (`max` is raised and the free room cannot be read) |
| 409 | `Another change is being placed on this provider. Try again in a moment.` (a cluster create or edit, a server create or `ENABLE_PROTECTION`: one placement at a time on a Proxmox provider, and this one waited 30 s) |
| 503 | `Free capacity cannot be checked right now. Try again in a moment.` (a server create on a site where a node group was ever set to autoscale, while the management cluster does not answer) |

From v0.17.0 `{"action": "SET_HA", "data": {"ha": true}}` gives an existing cluster three control plane replicas. It
answers `{"result": "UPDATING"}`, with a `warning` when the portal does not know how many members the shared etcd has.
There is no way back ([managed-k8s.md](managed-k8s.md#high-availability-of-the-control-plane)). Answers:

| HTTP | Text |
|---|---|
| 400 | `ha must be true: high availability cannot be turned off again` |
| 409 | `This cluster's control plane has three replicas already` |
| 409 | `High availability is not offered at this location yet: the store that its Kubernetes clusters share (etcd) does not have three members, so the API would still stop with one machine. Ask your platform operator.` (a create with `ha: true` too) |

From v0.18.0 `{"action": "SET_FIXED_NODES_ANNOUNCE", "data": {"enabled": true}}` lets only nodes of fixed node groups answer
for the addresses of the cluster's own MetalLB, `false` all nodes again. It is off until it is set
([managed-k8s.md](managed-k8s.md#autoscaling-a-node-group)). It answers `{"result": "UPDATING"}`. While it is on the
row has `fixed_nodes_announce: true` and `announcing_groups`, the groups whose nodes answer, empty while all do. Refusals:

| HTTP | Text |
|---|---|
| 400 | `enabled must be true or false` |
| 409 | `This choice needs a newer platform version of this cluster. Apply the platform update on the cluster page, then turn it on. Without one on offer, contact the operator.` (a cluster chart below 0.3.0) |

From v0.17.0 some actions of a managed database answer `409` and change nothing
([managed-dbaas.md](managed-dbaas.md#actions-a-database-does-not-take-now)):

| Action | When |
|---|---|
| `UPGRADE`, `SET_PARAMETERS` | an earlier change of the database is not applied yet; `SET_PARAMETERS` still takes the parameters that were applied last, which the refusal names (not on the MariaDB databases of the next row) |
| `RESTART`, `RESIZE`, `SET_PARAMETERS` | a MariaDB database with several instances on which database chart 0.6.2 or later is not fully applied |
| `SET_BACKUP` (v0.18.0) | another schedule for a MariaDB database on a chart older than 0.6.4; the refusal names the one it has, with which the retention can change. Any change of its backups after the provider was given another store ([managed-dbaas.md](managed-dbaas.md#the-backups-of-a-mariadb-database)) |
| `CREATE_BACKUP` (v0.18.0) | a MariaDB database on the platform's store with three backups that began in the last 24 hours, or while the backup asked for last is not completed (for an hour at most) |
| any change (v0.18.0 on every provider, before only with the platform's backup store) | the database changed while this one ran, by another request or, rarely, by ArgoCD writing its state; read the database again and repeat it |
| `SCALE_REPLICAS` | more instances than the location has database machines, on a database that stays on a chart older than 0.6.2 ([managed-dbaas.md](managed-dbaas.md#several-instances-on-a-small-site)) |
| `RESIZE_STORAGE` (v0.18.0) | the disk of a postgresql or ferretdb database is full, and its volumes cannot grow (the storage class, or the location's access rules), cannot all be read, or are at the size asked for already |
| `RESIZE_STORAGE` (v0.18.0) | a mysql database on a database chart older than 0.6.4, whose volumes would not grow ([managed-dbaas.md](managed-dbaas.md#a-larger-disk-for-mysql)) |
| `RESIZE_STORAGE`, `SCALE_REPLICAS`, `SET_BACKUP` that turns backups on (v0.18.0) | a new version of a postgresql or ferretdb database with several instances is not applied yet (`errors.details.reason` = `version_waits`) |
| `REBUILD_INSTANCE` (v0.18.0) | the instance is the primary, is not there, or nothing says that it cannot follow; the primary changes or is not ready; the location's access rules do not allow it yet |

From v0.18.0 a MariaDB database answers `400` to `SCALE_REPLICAS`, `UPGRADE`, `MANAGE_ACCESS` with `backupFirst: true`, and on the
platform's store to a schedule that can run more than once a day and a retention over 7 days
([managed-dbaas.md](managed-dbaas.md#what-a-mariadb-database-does-not-take)). `CREATE_BACKUP` answers `503` while that store
does not answer or has no bucket for the project. A refused backup request has `errors.details.reason` = `mariadb_backup`. In the service list an entry of `databaseEngines`
with `closed: true` takes no new empty database (`400`), and `retiredVersions` lists every version that a new database cannot have
and an existing one is still backed up and restored on.

From v0.18.0 `{"action": "REBUILD_INSTANCE", "data": {"instance": "pc-d-1a2b3c4d-1"}}` deletes one instance of a
postgresql or ferretdb database that cannot follow its primary, with its volume, and the operator makes a new one from the
primary. It answers `{"result": "REBUILDING"}`. The database's row names such instances:
`database.stuck_instances: [{"name", "since", "reason", "rebuild"}]`, absent when there is none; the action is for the ones
with `rebuild: true`
([managed-dbaas.md](managed-dbaas.md#an-instance-that-does-not-follow-its-primary)).

From v0.18.0 the backups of a MariaDB database are read from the store. `LIST_BACKUPS` answers one entry for each file, with
`sizeBytes`, and before them the last run while that left none (`phase` `running`, `pending` or `failed`, with `error`). It
answers `503` when the store does not. The database's row has `database.last_backup` (`{phase, started_at, completed_at,
error}`) and, on a restored one, `database.restored_from` (`{id, backup_at}`, without `backup_at` on one made before). A create with `restoreFrom` takes the
`name` of a file as `backupName`, or a `targetTime`, not both, and refuses one that is not text (`400`). It answers `409` when there is no such backup and
`503` when the store does not answer, and then nothing was created
([managed-dbaas.md](managed-dbaas.md#the-backups-of-a-mariadb-database)).

From v0.18.0 the row of a postgresql or ferretdb database whose disk is full has `database.disk_full: true`, absent
otherwise, and `database.status_message` says what to do. `RESIZE_STORAGE {"storageGiB"}` then enlarges the volumes of all
its instances, and also takes the size the database has already, when an earlier growth did not reach them; at any other time that is a `400`
([managed-dbaas.md](managed-dbaas.md#when-the-disk-is-full)). One `409` of it does change something, and says so: "The new size of
40 GiB is stored, and not every volume of this database was enlarged to it yet. If the disk is still full in a few
minutes, send 40 GiB again".

From v0.15.0 the changes of one cluster (`UPGRADE`, `SET_NODE_GROUPS`, `SET_HA` (v0.17.0), `SET_FIXED_NODES_ANNOUNCE` (v0.18.0), `SET_OIDC`, `SET_ADDONS`, `APPLY_PLATFORM_UPDATE`
and the operator's) run one at a time: a change waits up to 30 s for another change of the same cluster, then answers
`409 Another change of this cluster is running. Try again in a moment.` and changes nothing (the load balancer
controller enable, the CSI gateway switch and the block volumes action below take the lock before their first write).

From v0.17.0 each of them is a `404` for a cluster that is gone or being deleted, also when the delete lands while the
change runs; before, such a change could make the deleted cluster again. Turning on block
volumes is an error, not a success, when the management cluster took it and does not answer the read after it: look at
the cluster, or send it again.
From v0.18.0 one cluster of a provider at a time moves to another cluster chart whose control planes request CPU (0.2.2 or later). While
another one is doing so, `APPLY_PLATFORM_UPDATE`, the operator's bump of one cluster, the load balancer
controller enable and the CSI gateway switch answer
`409 Another cluster at this location is replacing its API servers for the same update. That goes one cluster at a time, so that the APIs of the others keep answering. Nothing was changed. Try again in a few minutes.`
It ends when Kamaji has gone through the other control plane's new settings and reports it `Ready`, or after 15 minutes. A change
that keeps the cluster's chart waits for nobody, nor does the clean-up after a CSI gateway switch. The operator's bump of all
clusters (`POST /api/v1/admin/service/{id}/k8s-clusters/bump-chart`) answers `{"chartVersion", "bumped", "waiting", "errors"}`: `waiting` counts
the clusters whose turn has not come. Send it again, every 15 seconds for example, until it is 0. Send the version with it,
`{"chartVersion": "0.3.1"}`: when the provider's is another one by then the answer is a `409` and no cluster is moved. Without a
body it moves them to whatever the provider pins at that moment
([managed-k8s.md](managed-k8s.md#cpu-of-a-hosted-control-plane)).
`APPLY_PLATFORM_UPDATE` and the operator's bump answer a `409` that names the chart version needed when the provider's
chart lacks a controller the cluster runs: block volumes through the gateway (0.1.7), NGINX Gateway Fabric (0.1.10), the
load balancer controller (0.1.17).

`/api/v1/admin/service/{id}/k8s-clusters/{clusterId}/worker-firewall` is the Proxmox VM firewall of one cluster's
workers ([managed-k8s.md](managed-k8s.md#worker-firewall); Protect verified on one worker only). `GET` (`admin:service:read`) reports
and writes nothing; `POST` protects the workers and answers after it has watched the nodes, up to a minute, or `409`
with the reason when it refused or took the firewall off again; `DELETE` removes the firewall and the cluster's
security group, or answers `409` and changes nothing when a worker is on a node that is down or another server uses
the group (both need the provider manage permission). A `POST` cut short by a proxy timeout goes on to its end: read
the state with `GET`. `verified` is true only in the answer of the `POST` that put the firewall on and watched the
nodes; it is false on every `GET` and on a `POST` to a cluster that was already protected.

```json
{"clusterId": "pc-c-0a1b2c3d", "protected": true, "group": "g1a2b3c4", "groupName": "k8s-pc-c-0a1b2c3d", "enforced": true,
 "verified": true, "workers": [{"vmid": 141, "name": "pc-c-0a1b2c3d-workers-pve1-abcde-1", "node": "pve1", "status": "running", "secured": true}]}
```

`GET /api/v1/admin/service/{id}/block-volumes` (`admin:service:read`, from v0.17.0; not verified on a lab) says whether
tenant clusters get block volumes and why not, for a Proxmox provider or for a Kubernetes provider (`400` for another
kind). A Kubernetes provider answers for the Proxmox provider in its `config.cluster.proxmoxServiceId` and every
enabled one that lists its `config.cluster.pveApiUrl`, or without the key for every enabled one, and is `available` when one of them is. It asks Proxmox for the gateway token's rights, at most 10 s per
provider. It does not look at which PVE nodes the stores are on: `kubernetesBlockVolumes` on the project's list does.

```json
{"available": true, "code": "", "message": "Block volumes are on: one StorageClass per storage profile that holds boot disks (std). Default: std.",
 "url": "https://192.0.2.7:8444",
 "providers": [{"id": "6a5f…", "name": "lab", "tokenId": "csi@pve!gateway-0a1b2c3d", "available": true, "code": "", "message": "…"}]}
```

`code` is `""`, `gateway_off`, `gateway_certificate`, `no_token`, `token_refused`, `rights_missing`, `unknown`,
`chart_too_old`, `class_names`, `shared_workers` or `not_called`; the last two are available. What each means:
[managed-k8s.md](managed-k8s.md#9-how-a-cluster-lands-on-proxmox), "Turning block volumes on".

`POST` on the same path (`admin:service:manage`, a Proxmox provider, else `400`), body none or `{"rotate": true}`, makes the
gateway's Proxmox token work: a new one when there is none, when Proxmox does not accept it, or with `rotate`; otherwise
only the rows it lacks are written. It answers the shape above plus `leftToken`: `""`, or the id of a replaced token
the portal did not make, or whose user's tokens it may not list, and left on Proxmox. The new secret is in no answer. `409` with the text of `gateway_off` or
`gateway_certificate`, or `Proxmox refused the gateway token: <reason>. Run the managed-services script again as root on
a node, then try again.`; the provider then keeps the token it had, and none is left behind. `502` when Proxmox or the
database does not answer; when the save's outcome is not known, the text names the new token and both stay on Proxmox.

`POST /api/v1/admin/service/{id}/k8s-clusters/{clusterId}/block-volumes` (`admin:service:manage`, from v0.17.0; not verified
on a lab) gives one existing cluster without block volumes its StorageClasses, one per storage profile
whose id can be the name of one. `?dryRun=true` only reports;
`?makeDefault=true` accepts that the cluster's default class changes; `?skipClusterCheck=true` goes on when the cluster's
API does not answer the portal.

```json
{"clusterId": "pc-c-0a1b2c3d", "dryRun": false, "chartVersion": "0.1.21",
 "storageClasses": ["std"], "defaultClass": "std", "previousDefault": "shared-file", "clusterChecked": true}
```

It is a `409` with the reason, in a dry run too, when the cluster has block volumes, runs the older tenant-side
controller (`…/csi-gateway`), has a StorageClass or CSI driver of the same name, has another default class and
`makeDefault` is not sent, runs a cluster chart before 0.1.7 (apply the platform update first), or cannot be read; when
its project is being deleted or its workers are not in the project's pool; and with the text of any `code` above that is
not available. The customer has it as the cluster action `ENABLE_BLOCK_VOLUMES` with `{"makeDefault": bool}` as `data`
on `POST /api/v1/project/{pid}/cloud/{id}/action`: `{"result": {"storageClasses": ["std"], "defaultClass": "std"}}`, or
a `409` that names what the customer can change and otherwise sends them to the operator, or a `404` when the cluster is
gone or being deleted. The cluster list (`GET /api/v1/admin/service/{id}/k8s-clusters`) says per cluster `blockVolumes`
(`gateway`, `tenant` for the older controller, `shared` for the operator's own controller where the provider runs shared
workers, or `""`), `storageClasses` and `rwx`. From v0.18.0 the answer also has `spreadClusters`, `{"<clusterId>": ["pve1",
"pve3"]}`: the clusters whose workers are on several Proxmox nodes that a `simple` zone does not connect
([managed-k8s.md](managed-k8s.md#one-proxmox-node-in-a-simple-zone)), and `spreadError`, a text, when not every worker could
be looked up and a cluster may be missing.

`POST /api/v1/admin/service/{id}/k8s-clusters/{clusterId}/load-balancer` (`admin:service:manage`) is "Enable load
balancer controller" for one existing cluster ([managed-k8s.md](managed-k8s.md); not verified on a lab): class-only
mode (Services of class `proxcloud.io/lb`), the chart pinned to the provider's version (0.1.17 or later), a credential
minted and its Secret written. Again on the same cluster it rotates the credential and sets the portal's controller
image, keeping the mode. A gate that does not hold answers `409` and names it (no gateway URL or controller image,
`sharedWorkers`, a chart too old, no `config.cluster.loadBalancer`, a public network the project may not use, workers
outside the project's pool, a network that is not the project's); a cluster that is not found or is being deleted
answers `404`.

```json
{"clusterId": "pc-c-0a1b2c3d", "chartVersion": "0.1.17", "image": "ghcr.io/mutex-solutions/proxcloud-api:v0.11.0"}
```

`GET` on the same path (`admin:service:read`) reads the cluster's load balancer: when its controller's credential
was minted and last used, the protocol of the gateway its controller named at that call (`controllerProtocol`, absent
before its first call) next to the portal's own (`protocol`), and the cluster's balancer row (`balancerId`, and in
`balancer` its status, appliances, each Service's address and state, and the listeners with their protocol; absent
before the first Service). A `controllerProtocol` below `protocol` is the controller of an earlier release: it gets
no UDP port served and none of its annotations but `proxcloud.io/lb-proxy-protocol` read, until the cluster is moved
to the provider's chart. `certificates` (absent without one) are the certificates the cluster's Services end TLS
with: `id` is what a listener's `certificates` names, `secret` the Secret as `namespace/name`, then `subject`,
`dnsNames`, `notBefore`, `notAfter` and the public `fingerprint`; never a key. `data` is `null` when the cluster has no
controller, or when it is a cluster of another Kubernetes provider. The tenant has the same as the cluster action
`GET_LOAD_BALANCER` on `POST /api/v1/project/{pid}/cloud/{id}/action` (`{"result": ...}`, `null` without a
controller). `balancer.cluster.kept` lists the addresses the cluster keeps: the ones Services left behind with
`proxcloud.io/lb-keep-address: "true"`, billed and in the floating IP quota, on no Service. The tenant gives one back
with the cluster action `RELEASE_LOAD_BALANCER_ADDRESS` and `{"address": "203.0.113.30"}` as `data` on the same
route: `{"result": "RELEASING"}`, and the address returns to the pool once no appliance holds it; `404` for an
address the cluster does not keep (one a Service is on, another cluster's, any other) and `409` while the balancer
is being changed. There is no operator route for it. The cluster's mode is in the list: `loadBalancer` (`default`, `class-only`, absent without a controller)
per cluster of `GET /api/v1/admin/service/{id}/k8s-clusters`, and `load_balancer` in the tenant's cluster row.

```json
{"controllerSince": "2026-11-20T08:00:00Z", "controllerLastSeen": "2026-11-21T09:41:00Z", "controllerProtocol": 2, "protocol": 2,
 "balancerId": "6a5f…",
 "certificates": [{"id": "3c1e…", "secret": "shop/shop-tls", "subject": "CN=shop.example.com", "dnsNames": ["shop.example.com"],
  "notBefore": "2026-09-01T00:00:00Z", "notAfter": "2027-03-02T00:00:00Z", "fingerprint": "9f2a…"}],
 "balancer": {"status": "ACTIVE", "ha": true, "appliances": [{"serverId": "311", "node": "pve2", "holdsVip": true, "state": "up"}],
  "cluster": {"id": "pc-c-0a1b2c3d", "services": [{"uid": "…", "namespace": "shop", "name": "web", "vip": "203.0.113.21", "state": "ready"}]}}}
```

`GET /api/v1/admin/service/{id}/k8s-clusters/{clusterId}/machines` (`admin:service:read`) is the operator's detail,
read live from the management cluster:

```json
{"proxmoxCluster": {"conditions": [{"type": "ProxmoxAvailable", "status": "True"}]},
 "machines": [{"name": "pc-c-1-workers-pve2-x7k2p-9d4tq", "nodeGroup": "workers", "phase": "Provisioned",
   "lastUpdated": "2026-11-17T09:20:00Z", "nodeRef": "", "vmid": 142, "proxmoxNode": "pve2",
   "addresses": ["10.20.0.12"], "code": "not_joined", "attention": true, "ready": false, "failureMessage": "",
   "conditions": [{"type": "NodeHealthy", "status": "Unknown", "reason": "NodeDoesNotExist",
     "message": "Waiting for a Node with spec.providerID proxmox://142 to exist", "lastTransitionTime": "2026-11-17T09:20:00Z"}],
   "joinError": {"errors": ["('scripts_user', RuntimeError('Runparts: 1 failures (runcmd) in 1 attempted'))"],
     "logTail": "+ kubeadm join 192.168.140.101:6443 --token [MASKED] ...\ndial tcp 192.168.140.101:6443: i/o timeout"}}],
 "healthChecks": [{"nodeGroup": "workers", "nodeStartupTimeoutSeconds": 1800, "maxUnhealthy": 1,
   "expectedMachines": 2, "currentHealthy": 1, "remediationsAllowed": 0}]}
```

`conditions` joins the Machine's and its ProxmoxMachine's. Messages have credentials cut out and are clipped to 400
characters. `404` for a cluster that is not this provider's; `502` with "re-apply deploy/mgmt-cluster/rbac.yaml" when
the service account may not read Machines.

`joinError` is present only for a machine with `code` `not_joined` and `attention` true, on at most five machines
of one answer: what cloud-init in the worker says, read at this request through the Proxmox guest agent
(`errors` of `/run/cloud-init/result.json`; `logTail` an excerpt of `/var/log/cloud-init-output.log`: from the last
`kubeadm join` to the end, without the SSH host key output, at most 6000 bytes, with `[... N lines left out ...]`
where a long join was shortened) and never stored. kubeadm bootstrap tokens, CA hashes, certificate keys and other credentials are replaced by
`[MASKED]` or `[REDACTED]`. The read permission is enough for it: a caller with `admin:service:read` makes the portal
read these two files in the worker. `readError` instead says in general words why nothing could be read. `healthChecks` are
the node groups' MachineHealthChecks (cluster chart 0.1.14 and later), `[]` when there is none or the service
account may not read them. No tenant route carries either field.

`POST /api/v1/admin/service/{id}/k8s-clusters/{clusterId}/machines/{machine}/replace` (`admin:service:manage`),
body none or `{"confirm": true}`: deletes that worker Machine, so that Cluster API makes a new one on the same
Proxmox node; the node group's count, placement and the project's quota are not touched. `200`
`{"result": "REPLACING"}`. `409` with `details.reason` `last_ready_node` when the machine is the only Ready node of
its node group and `confirm` is not true; `409` when it is already being removed; `404` for a machine that is not a
worker of this cluster; `502` when the service account may not delete Machines, with what to apply
(`deploy/mgmt-cluster/rbac.yaml`, or platform chart 0.1.3). A tenant has the same as the
cluster action `REPLACE_MACHINE` with `{"machine": "<name>", "confirm": false}` on
`POST /api/v1/project/{pid}/cloud/{id}/action`, with the same answers (`{"result": "REPLACING"}`; the `502` there says to contact the operator); the machine's
name is the name of its server in the project, and `node_groups[].progress.machineNames` has the names of the
machines that need attention. [managed-k8s.md](managed-k8s.md#a-worker-that-does-not-join) has the
limits.

Uploading a catalog on an air-gapped site: `POST /api/v1/admin/template-updates/catalog/upload`
(`admin:service:manage`, audited `template_catalog.uploaded` with the actor and the before/after marks)
with `{"catalog": "<base64 catalog.json>", "manifest": "<base64 manifest.json>", "bundle": "<base64 bundle.json>"}`
— the artifact's three exact files, `manifest.json` being what `oras manifest fetch …@<digest>` prints —
each field bounded after decoding (256 KiB, 64 KiB, 64 KiB; the JSON body is bounded to the three
fields as base64 plus 32 KiB for the rest, and the serial reset with the same fields shares that bound). The three files are bound together before
verification exactly as the registry fetch path binds its responses (the manifest's sha256 is the
accepted digest, its `catalog.json` layer must name the uploaded document, the bundle's statement
subject must be that manifest digest) and the bytes are verified offline with the embedded Sigstore
trusted root — no TUF refresh, no registry request — with the same identity policy, serial rules and
acceptance path as a fetched catalog, in one transaction under the catalog lock. `200`
`{"serial": "20261212100000", "digest": "sha256:…"}`. `GET /api/v1/admin/template-updates/catalog`
then reports the source as `uploaded` (with `lastUpload`, naming the actor of the acceptance
that produced the stored last-good) while that upload is its origin — an accepted registry read
clears it — and `registry` when a mirror host is configured; an uploaded serial reset re-marks
the proof on its own actor and a fetched one clears it. A refusal carries the same fixed codes as a fetched candidate in `errors.details.code`
(`catalog_wrong_identity`, `catalog_downgrade`, `catalog_below_floor`, `catalog_serial_future`,
`catalog_serial_stale`, `catalog_revoked_locally`, `catalog_equivocation`, `catalog_invalid_document`), `400` for a malformed
or unbounded body/upload field (`catalog_invalid_upload`, `catalog_invalid_size`,
`catalog_invalid_manifest`), `409` for any policy or verification refusal of the candidate (the
serial reset's own `catalog_state_changed` and `catalog_invalid_recovery_target` layer on top at
`409`; its request checks before anything is fetched answer `400`), `503` `catalog_check_failed`
only when the site cannot answer (database, registry or verifier unavailable) — one mapping both
routes share — and `409` `catalog_disabled` when the catalog mode is `off`. A refused upload is audited as one FAILURE `template_catalog.uploaded` operator event, and a
refused serial reset as one FAILURE `template_catalog.serial_reset` operator event
(`resourceMetadata.source` `uploaded` or `registry` by where the target came from): the real actor,
the fixed refusal code, the candidate's manifest digest once the manifest was read and its serial
once the document verified — never the uploaded bytes; a refusal of a malformed body records no
candidate. The request checks before any candidate is read (a malformed HTTP body, the
confirmation, a stale state, the pin) and a site whose database cannot be reached write no event. A refusal as
`catalog_downgrade` (an upload in `follow` mode; a serial reset accepts an older target) or `catalog_equivocation`
(an upload or a reset target with the stored serial and other contents) also carries `resourceMetadata.alert`, and `GET …/catalog` then reports
that code as `alert` with `refusedCandidate` `{code, serial, digest, actor, at}` until an upload or a serial reset is
accepted or the registry serves a newer catalog. The same `catalog`/`manifest`/`bundle` fields
on `POST …/catalog/serial/reset` supply an uploaded serial-reset target for a site that cannot reach
the registry. [template-updates.md](template-updates.md#air-gapped-upload-and-the-mirror-v0153).

Deleting a withdrawn template: `DELETE /api/v1/admin/template-updates/templates/{importId}` (`admin:service:manage`,
no body) destroys the template VM of that import with the disks its config names and frees the import receipt. It
answers `{"action":"delete","changed":[<vmid>],"complete":true}`, or `"unchanged": true` when the template was already
gone. A 409 carries `errors.details.code`: `not_withdrawn`, `template_published`, `template_mismatch`,
`template_present`, `job_running`, `smoke_running`, `linked_clones` (`details.vmids`) or `template_in_use`
(`details.users`: the clusters' node groups and provider versions that still name it); the message says the same in
plain words. `GET …/templates` offers it per row as `actions.delete` and gives the VM's name as `templateName`.
[template-updates.md](template-updates.md#delete-a-withdrawn-template).

Publishing a node image on every node: `GET /api/v1/admin/template-updates/publish-all?serviceId=…&digest=sha256:…`
(`admin:service:read`) reports one artifact's state on every node of a Proxmox provider, and
`POST /api/v1/admin/template-updates/publish-all` with `{"serviceId","package","digest","confirmDigest"}`
(`admin:service:manage`) advances it one step: it publishes what passed its smoke test and starts at most one import
or smoke test.

```json
{"digest": "sha256:…", "kubernetesVersion": "1.35.10",
 "nodes": [{"node": "pve1", "state": "published", "vmid": 9210},
           {"node": "pve2", "state": "smoke_queued", "vmid": 9211},
           {"node": "pve3", "state": "missing"},
           {"node": "pve4", "state": "skipped", "code": "node_down", "message": "The node is not online"}],
 "versionsLine": "\"1.35.10\": \"pve1=9210\"", "complete": false, "nodesMissing": [], "next": "wait",
 "actions": ["published pve1/9210", "smoke test queued pve2/9211"]}
```

`complete` is false while a node is down (`code` `node_down`): its copy cannot be read and is not in `versionsLine`.
`next` is `advance` (post again), `wait` (a job of the provider runs), `blocked` or `done`. `blocked` means a step
failed on a node: the node's `message` says what to do. An advance never repeats a smoke test or an import
(`smoke_failed`, `smoke_not_started`, `import_failed`), so posting again changes nothing until that is done. A
`publish_failed` is this post's own refused publish, and the next post tries that publish again.

Errors, each with a `code` in `details`: `409` `busy` (another advance of that provider runs), `digest_withdrawn`, `digest_withdrawn_upstream`,
`vm_updates_disabled`, `provider_missing`, `provider_disabled` or `provider_incomplete`; `400` `confirm_digest` (the
POST without a `serviceId` or a package or with a `confirmDigest` that is not the digest; the GET without `serviceId`
or `digest`, whose message names what is missing; a malformed digest); `502` `pve_unreadable` (the provider's nodes,
VMs or storage could not be read; nothing was changed); `503` `pve_unwired`. An advance that has to start an import
can also answer what the import does, without a `code`: `429` (GitHub rate limit), `502` (GitHub), `409` (the
integration is not configured) or `400` (the artifact is refused).

When an advance has already published a node and then cannot start its next job, it answers `200` with the report,
`actions`, and `"error": {"code", "message"}` (`rate_limited`, a lifecycle code, or `next_step_failed`), so what it
did is shown and audited; `next` is then `advance`. The states and the rules:
[template-updates.md](template-updates.md#publish-on-all-nodes).

### Projects whose metering waits — `GET /api/v1/admin/service/{id}`

A Proxmox provider's answer has `meteringWaits` while the per-minute sampler cannot prove the VMs of one or more
projects. It is read at each request, and absent when no project waits:

```json
"meteringWaits": [{"projectId": "p1", "project": "Shop", "lastOkAt": "2026-12-22T10:40:00Z", "billingStopped": true,
  "reason": "VM 101 is locked (migrate)"}]
```

`lastOkAt` is the last sample that proved the project. `billingStopped` is true once that is more than 30 minutes ago:
its resources on this provider are not billed until it is proved again, and that time is not billed later
([billing.md](billing.md#metering-staleness)). `reason` names VMs and nodes, for the operator.

### Provider region — `/api/v1/admin/service`

When `config.regions` names more than one region, set `config.region` to the one the provider should use.
`POST /api/v1/admin/service` returns `400` if that choice is missing or blank. `PUT /api/v1/admin/service/{id}` checks
the merged configuration when the request includes `config.region` or `config.regions`. An unrelated edit to an
older provider still works. To resolve the ambiguity, set `config.region` or reduce `config.regions` to one entry.
Until then, changing `config.services` can change the effective region. The first region by name with the sync
service enabled wins: `compute` for Proxmox, `kubernetes` for Kamaji, `database` for managed databases,
`object-store` for Ceph S3 and RustFS, `shares` for TrueNAS and `dns` for PowerDNS. Sandbox accepts any enabled
service. If none qualifies, the provider uses the first region by name.

**A Proxmox provider** has one region, set once, and is compared with the other Proxmox providers at a save
([the rules](cloud-integration.md#several-proxmox-clusters)). `POST /api/v1/admin/service` and
`PUT /api/v1/admin/service/{id}` (also `/{id}/update`) answer:

| Status | `errors.details.reason` | When | Send the same save with |
|---|---|---|---|
| `400` | none | a region another Proxmox provider has, `regions` or `services` with another key than `region`; a public address (offered, or still on a server) or a part of `cidrPool` that another one has; `apiUrl` and `apiUrls` that lead to two clusters; an update of `config.provider` to or from `proxmox` | - |
| `409` | `region` | the save changes the region, or adds one to `regions` or to a switch in `services` | - |
| `409` | `overlap` | VLAN tags, EVPN ASN or private public-network addresses that another one has | `"acknowledgeOverlap": true` |
| `409` | `same_cluster` | the cluster is registered already, or, at a create, a cluster did not answer | `"differentCluster": true` |
| `409` | none | a provider was added or got other addresses during the save | the same save |

The two answers stand beside `config` in the body. They are not stored, and each is an `UPDATE` event of the provider in
the audit log with `resourceMetadata.operation`. A Proxmox provider stored while another exists gets
`config.attachToNewProjects: false` when the body does not say.

`config.proxmoxServiceId` of a `dbaas`, `ceph-s3`, `rustfs` or `truenas` provider names the Proxmox provider it belongs
to; an id that is no Proxmox provider is a `400`.

`config.platformInstallationId` is set by managed-services runs: a create with it is a `400`, an update ignores it.
`DELETE /api/v1/admin/service/{id}` of a Proxmox provider that another provider names is a `400`.

### Platform setup — `/api/v1/admin/setup`

Operator console surface for bringing a new install to its first tenant.

**Defaults.** `GET /api/v1/admin/setup/defaults?serviceId=` previews, and
`POST /api/v1/admin/setup/defaults` applies, the documents an install needs
before tenants can use a Proxmox provider. They are the files in `deploy/seed`,
compiled into the API (`deploy/seed/seed.go`), so no checkout and no
`seed-operator.py` run is needed. `seed-operator.py` is unchanged and still
works; unlike it, this route never updates a document that exists.

| Item | What an apply adds | Permission to apply |
|------|--------------------|---------------------|
| `flavors` | The default flavors whose slug is not in the catalog | `admin:service:manage` |
| `pricePlan` | The public rate card, enabled, when no enabled PUBLIC plan exists | `admin:price_plan:manage` + `admin:billing_config:read` |
| `quota` | The default project quota limits the provider does not set yet | `admin:service:manage` |
| `region` | The provider's region row in the platform configuration | `admin:platform_config:update` |

`flavors` and `pricePlan` need no provider. `quota` and `region` need
`serviceId` (a Proxmox provider) and answer `blocked` without one.

The preview needs all four reads (`admin:service:read`,
`admin:price_plan:read`, `admin:platform_config:read`,
`admin:billing_config:read`) and changes nothing:

```json
{"data": {"currency": "USD", "items": [
  {"id": "flavors", "state": "todo", "message": "3 of the 3 default flavors are missing", "preview": [{"slug": "s1-small", "vcpus": 1, "ramMb": 1024, "diskGb": 10}]},
  {"id": "pricePlan", "state": "todo", "message": "…", "preview": {"currency": "USD", "plan": {"name": "Public rate card", "enabled": true, "accessMode": "PUBLIC"}, "rules": []}},
  {"id": "quota", "state": "blocked", "message": "Needs a Proxmox provider (serviceId)"},
  {"id": "region", "state": "blocked", "message": "Needs a Proxmox provider (serviceId)"}
]}}
```

`state` is `todo` (an apply would write `preview`), `done` (nothing to add) or
`blocked` (the message says what is missing). `preview` is exactly what an
apply would write for the item.

The apply body is `{"serviceId": "…", "items": ["flavors", "pricePlan", "quota", "region"], "confirmRates": true}`.
`items` is required. Unknown fields and unknown items are refused with `400`.
It answers one result per requested item, with `state` `created`, `skipped`
(nothing was missing) or `blocked`.

- **Create-only.** An apply adds what is missing and never changes or deletes a
  document that exists. Applying twice leaves the same documents. One
  transaction under one advisory lock does the whole apply, so two operators
  applying at once get one price plan, and an apply that fails writes nothing.
- **Rates need a confirmation.** The plan is created enabled, so its rates are
  billed from the next charge run. `pricePlan` is refused with `400` unless the
  body carries `"confirmRates": true`. Show the previewed rules to the operator
  before sending it. The rates are amounts in the billing configuration's base
  currency; the preview says so when that is not the currency they were written
  in (USD), and refuses (`blocked`) when no base currency is set.
- **One public plan.** Every enabled PUBLIC plan is billed, so the default plan
  is skipped when one exists, whatever its name. With `serviceId`, only a plan
  that applies to that provider (no `serviceProviders`, or one naming it) counts:
  when every enabled PUBLIC plan is scoped to other providers the item is
  `blocked`, because the unscoped default would bill those a second time. Add
  the provider to one of those plans, or add a plan scoped to it. A plan with the
  default's name that is disabled or not public blocks the item instead of
  getting a twin.
- **Rules.** The plan gets the rules for `instance`, `instance_traffic`,
  `volume`, `floating_ip`, `image`, `server_snapshot` and `server_protection`.
  GPU rules are added only when a Proxmox provider maps GPUs (`config.gpus`),
  the `share` rule only when a TrueNAS provider exists, the `bucket` rule only
  when an object-store provider exists, the `registry` rule only when a
  container registry provider exists. The Kubernetes, database and sandbox
  rules of the file are not applied here. Rules are not added later to a plan
  that exists: after adding GPUs or a share provider, add those rules under
  System → Price plans, and check `GET /api/v1/admin/service/{id}/unpriced-flavors`.
- **Quota.** The stored default quota wins: only limits it does not set are
  added (a limit stored under a legacy key such as `instances`, or set to `-1`,
  counts as set), and the per-model `gpu` limits are kept.

**Status.** `GET /api/v1/admin/setup/status?serviceId=&live=1` says how far
the install is from its first tenant, for the Dashboard card and the setup
page. It needs the same four reads as the defaults preview and changes nothing.
`serviceId` names a Proxmox provider (`404` when there is none, `400` for
another type); without it the first Proxmox provider by name is used, and with
none saved every step that needs one is `blocked`.

```json
{"data": {"serviceId": "svc-1", "live": false, "seedUrl": "https://api.example.com", "steps": [
  {"id": "connect", "state": "done", "summary": "Provider lab is saved", "items": [{"id": "provider", "state": "done", "message": "Provider lab is saved"}]},
  {"id": "catalog", "state": "todo", "summary": "No flavor in the catalog: tenants cannot create a server", "items": []}
], "unpricedDatabaseEngines": ["mariadb"]}}
```

`unpricedDatabaseEngines` (v0.18.0) lists the engines that managed services can sell (today `mariadb`) and that no rule of an
enabled public price plan prices for the databases provider: their databases would be billed as zero. The rule of the autoscale
fee alone does not count. Before that provider exists, only plans for every provider count. `[]`: each has a rule. `null`: not
checked. It is in no step and changes no state.

The steps, in order: `connect`, `network`, `storage`, `templates`, `catalog`,
`golive`, `managed`. `managed` is optional and read from the database only: the
phase of the provider's managed-services installation (`todo` with the switch
off, without an installation, for a draft or a removed one; `attention` during
a run and after a failed one; `done` when ready). It is computed after `golive`
and is not one of its inputs. An item's `state` is `done`, `attention` (works, but look at it),
`todo`, `blocked` (needs another step first) or `unknown` (could not be read).
The worst item decides the step's state and its `summary`; a `blocked` item
makes the step `todo`, and a step is `blocked` only when it cannot start.

The `storage` step includes `backupStore` when `config.backupStorage` is set. It reports `attention` if the last
detection does not show a shared store that accepts backup content and is active on at least one node. This warning
does not block go-live.

- **Public prices.** `catalog` includes one `attention` item (`unpriced:<serviceId>`) per Kubernetes, database,
  object storage or container registry provider without a price rule for `kubernetes_cluster`, `database_cluster`,
  `bucket` or `registry` respectively. This includes PRIVATE providers and standalone stores, even without a saved Proxmox provider.
  Only DISABLED providers are skipped. An enabled PUBLIC plan must cover that service ID or be unscoped. Any time
  unit counts. The rule must price `existence` or a numeric resource attribute with at least one tier. A price of
  zero counts. Filters on `service_id` and `region` must match the provider. Other filters, such as `engine`, do
  not exclude a rule. A single rule clears the warning even if some variants still run free. Adding a paid rule
  later also charges matching earlier usage in the open billing cycle, except for `registry`, where the time without a
  price stays free. The warning does not affect `golive`.
- **Without `live`** only the database is read: the provider, its
  `cidrPool` and default zone, storage detection, profiles and the default
  profile, flavors and the flavors no rule prices, the enabled PUBLIC plans
  that apply to the provider and their `instance` rules, the default quota
  (`done` only when it sets every limit the defaults item would add, so a quota
  with only per-model `gpu` limits is `todo`), the region row, the business name, address and country of the billing
  configuration, and the attach policy. Rows are not counted: the Compose seed
  writes the billing and platform configuration, and a fresh install shows no
  step done. `templates` is `unknown` unless the provider configuration pins a
  template.
- **With `live=1`** the cluster is asked too: the connection test, run as
  `POST /admin/service/proxmox/auth?checks=all&externalServiceId=` runs it for
  a read-only caller, every row as an item with the row's id (`ok` is `done`,
  `warn` is `attention`, `fail` is `todo`); the nodes with an active `import`
  store; the published OS images; and the imported templates by lifecycle
  state. `zone`, `cidr-pool`, `frr`, `public-networks`, `store-reach`, `other-clusters` and `tenant-dns` go to
  `network`, `storage-profile`, `import-store`, `boot-iso` and `csi-vmid` to `storage`,
  every other row to `connect`. A row that asks what a database item asks
  takes that item's place and id: `zone` the item `zone`, `cidr-pool` the item `cidrPool`,
  `storage-profile` the item `defaultProfile`. A cluster that does not answer
  is a failed `connect` item, not a failed request, and the database items stay.
- **Go live** waits for `connect`, `network`, `storage` and `templates`
  (`blocked` until none is `todo`). While one of them is `unknown` (without
  `live`, `templates` is unless a template is pinned) go live is `unknown` too,
  not `todo`: ask again with `live=1` before turning on the attach policy.
  Without `live`, `connect` is `done` once the provider is saved; only `live=1`
  runs the connection checks. An open catalog and a job scheduler that is
  off (`PROXCLOUD_JOBS_SCHEDULER_ENABLED`) are `attention` items: they block
  nothing. An attach policy that is on while steps are open is `attention`.
- **Server seeds.** `network` has the item `seeds`: `done` once the operator
  chose how servers get their seed, that is `config.metadata.forceIso` is
  `true`, or is `false` with a seed URL, or `config.metadata.url` is set;
  `attention` otherwise, saying that servers on a DHCP network fetch their seed
  from the API base URL unless ISO seeds are on, and must reach it and trust its
  certificate. With no seed URL at all it stays `attention`, `forceIso: false`
  included, and says every seed goes on an ISO. It never
  holds go live back, and nothing is probed: only the operator knows what tenant
  servers reach. `seedUrl` is where a URL seed is fetched from:
  `config.metadata.url`, else the API's own base URL
  (`PROXCLOUD_SELF_API_BASE_URL`); `""` means none, so every seed goes on an ISO
  ([Server seeds](cloud-integration.md#server-seeds)).

### Managed-services platform — `/api/v1/admin/platform`

**BOM.** `GET /api/v1/admin/platform/bom` answers the platform bill of
materials this release carries (`deploy/platform/platform-bom.yaml`, compiled
into the API; [ADR 0009](adr/0009-managed-services-platform-lifecycle.md)):
`release`, the Kubernetes version and node image, the seed image and k3s
release with their sha256, the Cluster API providers, the tenant charts, and
every component with its cluster, wave, namespace, node group and chart
(`repo`, `name`, `version`, `digest`). `sha256` is the hash of the file, the
key a run records it by. It needs `admin:service:read` and changes nothing.
With `?sha256=<hash>` it answers the BOM with that hash that the release
carries, its own or the one of an earlier release from 0.8.0 on
(`deploy/platform/previous/`), which a platform that release installed stays
on; `404 bom_unsupported` when the release carries none with that hash.

The file pins exact versions only. A digest is the chart's OCI manifest
digest, or for an `https://` repository the `digest` of that version in its
`index.yaml`. A `-dev` release (main) may carry `pending` digests for
the project's own packages and for a chart at a moving `0.0.0+` version
(today none: the third-party charts come from
`ghcr.io/mutex-solutions/charts-mirror` at exact versions, and a chart of
that mirror may never be `pending`); the validation refuses `pending` and
`0.0.0+` in any other release. A run imports the BOM's two images and builds the
seed from it; nothing else installs from the BOM yet.

**Installations.** With `PROXCLOUD_PLATFORM_ENABLED=true` (default off; off,
these routes answer `404` with `errors.details.code` `platform_disabled`) an
installation records what "Enable managed services" builds on one Proxmox
provider (`internal/platformlife`, collection `platformInstallation`, one per
`serviceId`). Reads need `admin:service:read`, everything else
`admin:service:manage`. Refusals carry `errors.details.code` and, where there
are several, `errors.details.problems`.

- `GET|POST /installations`: list; create `{name, serviceId, provisionedBy?,
  layout?, preset?, spec}` in phase `draft`. `preset` (`homelab`, `standard` or `custom`; also on the PUT of an
  installation that is not installed yet) fills what
  `spec` leaves out before the checks and is not stored: sizes, counts, the three node groups, the control plane's
  node (the seed's) and its count (`standard`: 3 where the installation's release builds three, else 1), and for
  `homelab` with every machine of the spec on one node and no bridge named a `routed` network on the vnet
  `pcplat0` ([the table](managed-services.md#presets-and-the-control-plane-count)). An unknown preset is a
  `400 invalid_installation`. On an installed platform a preset other than `custom` is a `409 fixed_fields`
  (below). `spec` has `pveApiUrl`, `storage {boot,
  iso, import}` (import defaults to the provider's `importStorage`), `network
  {mode, bridge, vlan, prefix, gateway, dns[], mtu}` (`mode`: `bridge`, also what a spec without it means, or
  `routed`, where `bridge` names a vnet the install makes and every machine is on one node; `vlan`: 1 to 4094, mode
  `bridge` only, and only with a BOM whose cluster chart is 0.1.14 or newer), `seed {mode, pool, node, address,
  cores, memoryMiB, diskGiB, sshKeys[], apiSources[]}`, one cluster `{name,
  roles, endpoint, nodeRange, metallbRange, controlPlane, nodeGroups[], etcdMembers?}` with
  exactly the groups `system`, `kamaji` and `dbaas` (each `{name, nodes[], count, cores, memoryMiB, diskGiB,
  autoscale}`), `nodeImage {mode,
  templates}`, and from v0.9.0 the optional `tenants {attach}`: who gets the two providers, `all` (the projects that
  exist and every new one), `new` (new projects only) or `none`. A spec without it means `none`, as before v0.9.0,
  and stays valid. Stage 10 of a run applies a choice once, when it differs from `status.tenantsAttach` (the one
  applied last): the attach policy of both providers, and for `all` one bulk attach of every project per provider.
  The object storage provider follows the same choice with a record of its own, `status.objectStoreAttach`.
  A create or a PUT whose spec says `all` also needs `admin:project:update` (`403` otherwise), as the bulk attach
  does. `status.kubernetesOffered` lists the Kubernetes versions that were offered on the Kubernetes provider: a run
  offers a version once.
  From v0.17.0 `autoscale {enabled, min, max}` on a node group, on `spec.sandbox` and on `spec.sandbox.system` lets the
  group run between two numbers of machines ([managed-services.md](managed-services.md#node-autoscaling)). `count` is
  not read while `enabled` is true. A PUT that leaves the object out keeps the stored one; off is `{"enabled": false}`.
  `min` is at least the number of the group's `nodes`, and the address ranges must hold every group at `max` with one
  spare per group and node. It needs cluster chart 0.2.0 or newer in the installation's BOM. Each is a `400
  invalid_installation` otherwise. A run records what it built: `status.clusters[].autoscale` and
  `status.sandbox.autoscale` (separate sandbox cluster) map a group to `{min, max, nodes, memoryMiB, cores, ready}` (a group switched off
  again stays, with its count as both; `nodes` are the nodes the two were split over, comma-separated; `ready`, on `kamaji` only: every hosted control plane states the memory it needs, so
  the group may shrink), and `autoscaler: true` beside each once the cluster has had such a group.
  `status.clusters[].announcers` are the node groups whose machines answer for the load balancer addresses, as the last
  run named them; absent: every machine. A plan has one row
  `autoscale/<group>` per change, with `blocking` when the site does not allow it (more machines run on a node than its
  share of the new maximum, customer clusters on an older chart, a `kamaji` group too small for its control planes).
  From v0.17.0 `etcdMembers` (`3`, also when it is left out of a new installation, or `1`) is the number of members of the etcd that holds the
  state of the tenant clusters ([managed-services.md](managed-services.md#three-members-of-etcd)). A PUT that leaves it
  out keeps the stored value. `1` is a `409 fixed_fields` once the store has more. `status.etcd` is what runs built:
  `{members, machines, nodes, existing, critical, clusterId, memberIds[], snapshot {takenAt, revision, hash}, paused[], certsEnd}`. `members` is what a run asked for, written before
  they are there; `machines` and `nodes` are on how many machines and Proxmox nodes three members ran when a run last ended the step, and are absent before that. `critical`: a
  run stands between two voting members and three. `paused` are the tenant control planes (`<namespace>/<name>`) that a
  stopped run left unchangeable until a Retry, and the one it was at, whose settings can be corrected. `certsEnd` is when etcd's certificates end.
  `status.tenantsBaselineAt` is when an upgrade noted the tenants that were down before it: one made later does not
  hold it.
  The optional `access {argocd {address, sources[]}}` gives the platform cluster's ArgoCD (never the seed's) an
  address: `address` is one IPv4 inside the cluster's `metallbRange`, `sources` 1 to 16 IPv4 CIDRs, none `/0`; both or
  neither (`400 invalid_installation` names the field). It is not a fixed field: a PUT may set, change or leave it
  out on an installed platform (a spec without it clears it), and the next apply renders it: the Service
  `argocd/argocd-server` as a MetalLB `LoadBalancer` with that address and those source ranges, served over HTTPS
  with ArgoCD's self-signed certificate. Stage 9 writes `status.argocdUrl` (`https://<address>`) and
  `status.argocdSources` once the Service holds the address, and clears both when the block is gone;
  `argocdSources` without `argocdUrl` means a run rendered the block and MetalLB did not give the address
  (`argocd_address_unavailable`). No route returns an ArgoCD credential
  ([managed-services.md](managed-services.md#an-address-for-the-platform-clusters-argocd)).
  An installation is answered with `schedulerNote` while the job scheduler is off: the text of the Check row
  `scheduler`. A spec that breaks a rule, or overlaps the provider's
  `cidrPool`, `sandboxCidrs` or public networks, or puts the MetalLB range in
  `blockedCidrs`, is a `400 invalid_installation`; so is a `storage.import`
  equal to `storage.boot` (the portal token's role on the import store would
  reach the platform's disks), also when the empty `import` took that store
  from the provider. `layout: separate`, `provisionedBy: installer`
  and `seed.mode: existing` are refused until a later release. `controlPlane` is `{node, replicas, cores, memoryMiB,
  diskGiB}`: `replicas` is 1 or 3 (a spec without it means 1, and the answer names it), all machines on `node`; 3
  need a BOM whose cluster chart is 0.1.14 or newer (the preflight's `spec` row). `controlPlane.nodes` (machines on
  several nodes) is refused unless it is `[node]`, and `spec.sandbox` (`{placement: shared|separate|off, nodes, count, cores, memoryMiB, diskGiB, nodeRange, dns,
  proxyAddress, domain, tls: {mode}, system}`: [managed-services.md](managed-services.md#presets-and-the-control-plane-count))
  is taken from v0.12.0 on and refused while the installation's BOM names no sandbox chart: a platform that an
  earlier release installed, until its upgrade (`400 invalid_installation`, "has no sandbox chart", with the release
  to upgrade to); `placement: off` and no block are always taken.
  `tls.mode: secret` (an operator's own certificate) is refused at the save (`400 invalid_installation`) until a
  certificate for `*.<domain>` is stored (`PUT …/certificates/sandbox` below), and while the stored one has expired or
  names another domain. On an installed platform a PUT without the block keeps the stored one. `nodeRange` is one aligned IPv4 CIDR inside the
  platform network, apart from every other range, `cidrPool`, the blocked, management and public networks. Once a run
  built sandboxes (`status.sandbox {placement, nodeRange, proxyAddress, count, nodes, systemCount, systemNodes, chartVersion, certificate,
  builtAt}`; the two counts are the maximum of a group that autoscales), `placement` changes only to `off` and `nodeRange` and `proxyAddress` not at all (`409 fixed_fields`).
  `placement: off` (or an emptied placement) on a platform with built sandboxes is refused while the sandbox provider
  a run registered (`status.providers.sandbox`) is not DISABLED: `409 sandbox_provider_live`, problems
  `["spec.sandbox.placement"]`.
  `spec.sandbox.functions` (`{enabled, portalURL, portalCA}`: [managed-services.md](managed-services.md#functions-on-the-sandbox-machines))
  asks a run for the function side of the sandboxes. `enabled: true` is refused while the installation's BOM pins a
  sandbox chart older than 0.2.0 (`400 invalid_installation`, "pins sandbox chart 0.1.0, which has no functions"):
  under every BOM before 0.13.0-rc.1, whose own pins 0.2.1 (0.13.0's pins 0.2.2); a platform is moved there by an
  upgrade, which builds nothing of functions. `portalURL` is the portal's API as sandbox-proxy reaches it, `https`
  only; left empty, the save stores the API's own base URL (`PROXCLOUD_SELF_API_BASE_URL`), and with neither the block is
  refused. `enabled: true` with `placement: separate` is refused (`400 invalid_installation`): this release offers
  functions with placement `shared` only. `portalCA` is PEM certificates only, at most 64 KiB. `enabled: true` is also
  refused while the certificate the portal serves at `portalURL` does not verify for the URL's host with the system's
  roots and `portalCA` (the save opens one TLS connection there; the Check's row `functions-portal` says the same);
  a portal that does not answer the API is not refused for it. A PUT whose `spec.sandbox` names no
  `functions` keeps the stored block. Once a run built functions (`status.sandbox.functions {portalURL, portalCA,
  tokenVersion}`, `portalCA` as its sha256; the token itself is in no answer), `enabled: false` with sandboxes
  that stay is refused while the
  sandbox provider's own functions block (`config.sandbox.functions.enabled`) is on: `409 functions_block_on`; and
  while the sandbox provider holds a function record, or while this build has no read of those records:
  `409 functions_exist`; problems `["spec.sandbox.functions.enabled"]` for both. A provider that already holds a `config.sandbox` of another owner (the installer's
  sandbox cluster, or another installation) or another `sandboxCidrs` entry refuses the save (`400
  invalid_installation`). A run registers the sandbox provider in stage `register`, DISABLED, records its id in
  `status.providers.sandbox` and the attach choice applied to it in `status.sandboxAttach`; it writes on the
  installation's Proxmox provider `config.network.sandboxCidrs` (`[nodeRange]`), `config.sandbox` (`pool`, `nodes`,
  `dns`, `unsecuredMinAgeMinutes`, and for the platform network `platformInstallationId`, `mode`, `bridge`, `vlan`,
  `deny`; `maxMachines` while the sandbox group autoscales; `shared`: `peers`, `kubeletSources`; `separate`:
  `loadBalancers`, `proxy`) and `secret.sandboxKubeconfig`,
  and takes them away when sandboxes are switched off or the platform is removed
  ([managed-services.md](managed-services.md#the-sandbox-provider)). A run of a platform with a group that autoscales also
  writes `config.reservedPlatformMemory` there (Proxmox node → MiB, what the groups may add above their minimum): the
  portal keeps that memory free when it places servers, clusters and failover copies. A sandbox provider with
  `config.platformInstallationId` is refused a status other than DISABLED while the job scheduler is off (`409`), on
  top of its release gates; `config.sandbox.mode: shared` on a sandbox provider tells the portal that its identity
  holds namespaced rights only where it bound them.
- `spec.databases {engines[]}` names the database engines beyond PostgreSQL the platform runs an operator for: today
  `mariadb`. An unknown engine, `postgresql` or one listed twice is `400 invalid_installation`, and so is an engine the
  installed release's BOM has no operator for (the message names the release to upgrade to). A PUT of an installed
  platform without the block keeps the stored one; `{}` empties it. `status.databaseEngines` lists the engines a run
  took on; a save that drops one of them is `409 fixed_fields`. The databases provider still offers PostgreSQL only
  ([managed-services.md](managed-services.md#database-engines-beyond-postgresql)).
- `spec.registry {enabled, host, address, sizeGiB, defaultQuotaGiB, portalURL, portalCA, tls {mode, acmeEmail}}` asks for the
  platform's container registry ([managed-services.md](managed-services.md#container-registry)). It is `400
  invalid_installation` while the installed release's BOM has no registry, which is every release so far. `tls.mode` is
  `acme-dns-cloudflare` (also when absent) or `upload`; an empty `portalURL` is filled in with `PROXCLOUD_SELF_API_BASE_URL`.
  A PUT of an installed platform without the block keeps the stored one. `status.registry {host, address, sizeGiB, storage,
  diskMBps, diskIOPS, tlsMode, defaultQuotaGiB, portalURL, portalCA, applied, sandboxes}` is what a run built or began to
  (`portalCA` as its sha256; `sandboxes`: the firewall of every sandbox machine opens it; `defaultQuotaGiB`: what its provider
  was given, 0 before it is registered). While it is there a save that switches the registry off is `409 fixed_fields`. So is
  another `sizeGiB` once the volume is recorded, and another `host` or `address` once the provider is registered. A `host`
  that the registry provider of another installation has is `400 invalid_installation`, also when that provider is disabled. `status.registryAttach` is the attach choice applied to its provider.
- `spec.objectStore` is reserved for the paired tenant and internal stores. Optional `adminSources` (CIDRs that may
  reach the gateway admin ports 9443/9444, default `spec.seed.apiSources`; refused when a CIDR is malformed or
  overlaps the tenant pool, a sandbox or a public network) and `caCert` (PEM bundle for the gateway certificate when
  it is not from a public CA). The host that runs the API must resolve `host` (`s3.<site>`) to `gatewayIP` and
  reach it on TCP 443, 9443 and 9444 from an address in `adminSources`; without it stage 10 stays waiting with
  `component_unhealthy` and `object-store-admin` stays a warning
  ([managed-object-storage.md](managed-object-storage.md#network-and-dns)).
  `tlsSecretRef` is optional: empty uses the fixed gateway Secret name `s3-gateway-tls`; when set it must be a
  separate Secret name (never a store's `-root` Secret). `tls` picks the gateway's certificate source (the only field
  a save may change once a run built the stores; any other diff is then `409 object_store_preserved`):
  - `{"mode": "internal"}` (default; absent or empty `mode` means internal): the chart mints a self-signed CA and a
    serving certificate for `s3.<site>`; `acmeEmail` must be absent.
  - `{"mode": "upload"}`: the operator's stored certificate for use `s3-gateway` (`PUT …/certificates/s3-gateway`),
    which must name the exact host `s3.<site>` (or a wildcard `*.<site>` that covers it); a save or preflight is
    refused while none is stored or it cannot serve the host.
  - `{"mode": "acme-dns-cloudflare", "acmeEmail": "ops@example.org"}`: Let's Encrypt by DNS-01 with the Cloudflare
    API token stored through `PUT …/store-acme-token`; the save and preflight refuse it while no token is stored or
    the email is not valid.
  - `acme-http` is refused (`400 invalid_installation`): the gateway address is inside the site's private load
    balancer pool, the chart has no port 80 listener and a LAN site has no public route. Other modes and an email
    outside `acme-dns-cloudflare` are refused. No other DNS provider exists yet: a future one adds an
    `acme-dns-<provider>` mode and one chart branch. `gatewayIP` must not be the
  address of `access.argocd` or `sandbox.proxyAddress` (`400 invalid_installation`, whichever of them the save changes),
  nor, when it is new, one a run last gave to either. While no run built a store, the
  saved block is free: leaving it out of a PUT or sending `null` takes it back, `{"enabled": false}` switches it off
  without `deleteData`, and it can be changed and enabled again. Once anything shows that a run built one, or may have,
  the answer of `GET /installations/{id}` lists it in `objectStoreHeldBy` (strings; absent otherwise): the claim journal,
  a store component or volume in the status, `status.storeBootstrapDone`, `status.objectStore`, the object storage
  provider, or the root credentials a run seals in stage `workload-platform`. From then on a PUT without the block,
  one that enables or disables it and any diff but `tls` is refused with `409 object_store_preserved`, whose message
  names what holds the block; it is never a `200` that keeps the block. Send the block as you read it. A disabled block
  keeps the stored settings while disabled; if none exist only `enabled: false` is saved. A TLS reference is a Secret name, not its contents. Never send keys here.
  If the pair is not enabled and either store has a recorded component or volume or the claim journal is present, or
  the journal of an enabled pair is incomplete, preflight fails, the plan is blocked and an apply returns
  `409 object_store_preserved` before enqueue. A Remove returns it whenever anything is recorded of a store (the claim
  journal, a component, a volume, `status.storeBootstrapDone` or `status.objectStore`), an enabled and completed pair
  included, even with the typed Remove confirmation (`confirm: "remove <name>"`). Both go on when the request carries
  the delete-data approval: `deleteData: "delete the data"` (any other value is `400 invalid_delete_data`). On a
  PUT `deleteData` lets an enabled store block be turned off to a bare `{"enabled": false}` block and nothing
  else; on `POST …/runs` it lets a Remove, or an apply whose settings no longer enable the pair, go past the
  refusal, and that run deletes the recorded store volumes, the store Applications (with ArgoCD's resources
  finalizer) and the store records at stage `cluster` ([managed-services.md](managed-services.md#optional-stateful-components-feature-selection-and-the-delete-data-approval)).
  The approval changes nothing for an apply whose settings keep the pair enabled; a Remove with the
  approval deletes the data. `part: "seed"` does not take it. A
  queued run resumed by this build without the approval stops before provisioning or deleting resources. Use a
  build that supports the full lifecycle; do not clear the stored settings or volume inventory to retry.
- `GET|PUT /installations/{id}`: the PUT replaces `name` and `spec`, names
  the `rev` it read (`409 rev_conflict` otherwise), and may carry `deleteData: "delete the data"`
  (`400 invalid_delete_data` for any other value) to turn the block of a built store off. A PUT without
  `spec.objectStore` takes a block no run built back, and is `409 object_store_preserved` for any other. It is refused during a run
  (`409 run_active`) and for a fixed field (`409 fixed_fields`): `serviceId`
  always; once a run succeeded also `provisionedBy` (but a stored `installer`
  may become `portal`), `layout`, `name`,
  `spec.network`, the seed's mode, pool, node and address, and the cluster's
  name, endpoint, `controlPlane.node` and node groups (their names: a group's `nodes`, count and size can change).
  Once a run succeeded a `preset` other than `custom` is the same `409 fixed_fields` (`problems`: `preset`), with
  every spec, and nothing is stored: a preset fills a draft. On such a platform a spec that leaves out
  `clusters`, a cluster's `controlPlane` or its `nodeGroups` keeps the stored ones (missing means keep, never
  a default); a `controlPlane` or a group that is sent is taken as sent and checked whole.
  A control plane count below the one a run built (`status.clusters[].controlPlaneReplicas`,
  written by stage 7 before it hands a count above one to the cluster; absent means one) is the same
  `409 fixed_fields`, with the reason as its message: 3 to 1. From 1 to 3 is saved, and a 3 no run built goes back to
  1. A count above one on an installation whose BOM names a cluster chart older than 0.1.14 is a
  `400 invalid_installation`; `controlPlane.nodes` equal to `[node]` is accepted and not stored. A draft can be corrected; no route deletes
  one. The answer of a POST or PUT may carry `siteChanges`: what the save wrote
  into the provider's `config.network`, so that nobody has to. `blockedCidrs`
  are the CIDRs added to the provider's `blockedCidrs` (the seed's address, the
  API address and the node range, as far as no entry covered them; never the
  MetalLB range). They are recorded in `config.network.platformBlockedCidrs`,
  and `blockedCidrsRemoved` are the recorded entries a later save took off
  because the settings no longer need them; an entry the operator wrote is
  never removed, and a Remove takes nothing off. `zoneWithoutDhcp` names the default
  tenant zone whose config now says `"dhcp": false`: a `simple` zone whose
  config said nothing about DHCP and that Proxmox does not have yet (a zone
  that exists is never changed). `problem` says what could not be done. The
  audit event of the save carries both under `providerNetwork`.
- `PUT /installations/{id}/credentials`: `{capi: {tokenId, secret}, csi:
  {tokenId, secret}}`, either or both, write-only. The ids must be
  `capmox@pve!capi` and `csi@pve!csi` (the managed-services script's), the
  secrets UUIDs. They are sealed with the data key in `platformSecret`; without
  `PROXCLOUD_ENCRYPTION_DEFAULT_KEY` the route answers `409 no_encryption_key`.
  No route returns a secret: an installation shows `credentials.{capi,csi}.tokenId`.
  The other body is `{enroll: "PC-ENROLL:…"}`, alone: the line the root command
  printed, base64 of `1:<installation id>:<unix time>:<capi secret>:<csi secret>`
  (a token the command kept has an empty field). A line that is not one, or of
  another installation, is a `400 invalid_enrollment`; a line whose time is more
  than five minutes ahead of the portal's clock is a `400
  enrollment_clock_ahead`; a line stored before, or
  printed no later than the one stored last, is a `409 enrollment_replayed` and
  changes nothing. No answer quotes the line.
- `PUT /installations/{id}/certificates/sandbox`: `{certificate, privateKey}`, PEM text: the server's certificate
  for `*.<spec.sandbox.domain>` first, then its intermediates, and its key without a passphrase. Checked as a load
  balancer certificate is (size, chain order and signatures, an RSA 2048 to 8192 or ECDSA P-256 or P-384 key that
  belongs to the first certificate), and refused too when it has expired or is not valid yet, when the first
  certificate is a certificate authority's, or when it does not name the hosts under the domain: `400
  invalid_certificate` with the reason, and the stored certificate stays. The installation must have saved sandbox
  settings with a placement and a domain (`409 no_sandbox_domain`). Taken, it replaces the stored one, sealed with the
  data key (`409 no_encryption_key` when `PROXCLOUD_ENCRYPTION_DEFAULT_KEY` is missing or shorter than 32
  characters); the answer is the installation, whose `certificates.sandbox` says what it holds (`subject`, `issuer`,
  `dnsNames`, `notBefore`, `notAfter`, `fingerprint`, `keyType`, `chainLength`). No route returns the key; the audit
  entry holds the fingerprints. With `tls.mode: secret` the next apply writes it into sandbox-proxy's Secret. The
  other uses are `s3-gateway` and `registry` below; any other use is a `404`.
- `PUT /installations/{id}/certificates/s3-gateway`: the same body and checks, for the services gateway's host: the
  first certificate must name exactly `spec.objectStore.host` (`400 invalid_certificate` otherwise), and the
  installation must have an object store block with a host (`409 no_store_host`). With `spec.objectStore.tls.mode:
  upload` the next apply writes it into the gateway's TLS Secret; the answer's `certificates.s3-gateway` says what it
  holds. No route returns the key.
- `PUT /installations/{id}/certificates/registry`: the same for the container registry: the first certificate names exactly
  `spec.registry.host` (`409 no_registry_host` without a valid one; a block saved with `enabled: false` has one too, and
  that is the way to a first certificate: the save that enables `tls.mode: upload` needs it stored), and it has to be publicly trusted, with its intermediates:
  one of a private CA is `400 invalid_certificate`. With `spec.registry.tls.mode: upload` the next apply writes it.
- `PUT /installations/{id}/store-acme-token`: `{provider: "cloudflare", token, use?}`, write-only: the Cloudflare API token
  the `acme-dns-cloudflare` mode's DNS-01 solver uses, sealed with the data key and never returned (the installation
  answers `storeAcme.stored`); `400 invalid_token` for a missing or too short token, `404` for another provider or use,
  `409 no_encryption_key` as above. `use` is `s3-gateway` (also when absent) or `registry`: a token of the container
  registry's own (`registryAcme.stored`), for a name in a zone the gateway's token does not reach. Without one the registry
  uses the gateway's.
- `GET /installations/{id}/object-store-ca`: `{ca, sum}`, the public certificate of the gateway's internal CA
  (`status.objectStore.tlsCa`) and its sha256, for the clients of `https://s3.<site>` to trust in `internal` mode;
  `404` until a run recorded it.
- `POST /installations/{id}/preflight`: read-only, not audited; `{ok, checks}`
  with rows `flags`, `scheduler` (a `warn` that says what tenants miss and the command that turns the job scheduler
  on; `ok` while it runs), `spec`, `network`, `bridge`, `isolation`, `tenant-network`, `tenant-path`, `csi-vmid`, `sandbox` (present while `spec.sandbox` asks for sandboxes: whether the portal token can make pool `proxcloud-sbx` and open it for the sandbox machines, and whether the pool is free; a warning when the ACL row of a built shared group is gone), `functions-portal` (present while `spec.sandbox.functions` is enabled: `fail` while the certificate the portal serves at `portalURL` does not verify for the URL's host with the system's roots and `portalCA`, as sandbox-proxy would verify it, as on a compose portal in TLS mode `internal` that still serves Traefik's default certificate; `warn` when the API got no certificate from there; the route opens that one TLS connection), `credentials`, `machines`, `kamaji-cpu`, `nodes`, `certificates`, `capacity`,
  `privileges:capi`, `privileges:csi`, `privileges:kubemint`, `mint-scope`, `pool-fence`,
  `token-scope`, `iso-store-visibility`, `boot-iso-grant`, `boot-iso`, `placement`, `boot-store`,
  `pve-api-rule`, `seed-backup`, `argocd-access`, `images`, `block-volumes` (always there, `ok` or `warn`: whether tenant
  clusters get block volumes, with the text of `GET /api/v1/admin/service/{id}/block-volumes`), and while `spec.objectStore` is enabled with the platform
  cluster readable: `object-store-copy` (always a `warn`: no copy outside the host), `object-store-address` (`fail`
  when a LoadBalancer Service other than the store gateway's own has `gatewayIP` or asks for it, `warn` when the
  Services cannot be read or the next apply takes the address away there), `object-store-claims` (until a run sent the
  stores' claims, so absent once `status.storeClaims` exists: `fail` with the names when a claim or volume is in a store
  namespace, a volume was released by one, or a `std` volume has no owner, by the rule the apply refuses by, and when
  the `std` StorageClass does not match the boot storage. Volumes that cannot be read, also because the platform cluster
  could not be opened, are `fail` on an installed platform, and `warn` before the first install finished), `object-store-ready` (both RustFS
  stores have a Ready pod), `object-store-admin-sources` (`fail` when an admin source CIDR overlaps the tenant pool,
  a sandbox or a public network), `object-store-admin` (the internal store's root Secret is present and the run
  recorded that the portal reached the internal store's admin frontend with the root credential
  (`client.CheckRustFS`, `status.storeBootstrapDone`); `warn` before it), `object-store-space` (the pair fits each system
  node's boot store with headroom; `fail` when not; omitted once the run recorded store inventory),
  `object-store-tls` (the certificate source and its state: `internal` reads the gateway `Certificate s3-gateway`
  and the CA secret `s3-ca` and prints the CA sha256 short sum; `upload` reads the stored `s3-gateway` certificate
  and warns within 30 days of expiry or once expired; `acme-dns-cloudflare` prints the certificate's state; a read
  failure warns, never fails), and in `acme-dns-cloudflare` mode `object-store-tls-acme` (`warn` with the
  Certificate's Ready reason and message verbatim, pointing at `kubectl describe challenge` when empty). While
  `spec.registry` is enabled: `registry-copy`, `registry-namespace`, `registry-address`, `registry-dns`,
  `registry-space`, `registry-tls`, `registry-ready` and `registry-volume`
  ([managed-services.md](managed-services.md#container-registry)); only the namespace, the address and the space can be
  `fail`, and only before the registry is built. `argocd-access` is present while the spec has
  `access.argocd`: `fail` on an address or sources the spec check refuses, `warn` when a source range contains the
  address of a Proxmox node (where tenant traffic leaves under that address, tenants then reach the ArgoCD login
  page), the nodes' networks could not be read or a stored source has host bits (a save refuses a new one: Kubernetes
  1.36 does), `ok` otherwise. `seed-backup` is present once the installation has a seed VM and never
  fails: `ok` with the archive's time and store when the portal sees a `vzdump` archive of the seed VM younger than
  24 hours. Proxmox lists a VM's backups only to a token with `VM.Backup` on that VM or `Datastore.Allocate` on the
  store (a `200` without them otherwise), and the portal token is fenced off the seed VM, so the portal sees them on the
  provider's import store (portal token) and on the platform's ISO store (`capmox@pve!capi`) alone. For any other
  backup store of the seed's node the message says that the portal cannot see backups of the seed VM there and what
  to check in Proxmox; the row is then `ok`, and `warn` while an upgrade that replaces the seed's k3s waits to be
  started. `warn` also when every backup store was read and none holds an archive younger than 24 hours. `boot-store` fails when Proxmox has no storage of
  the boot store's name or it takes no disk images, and warns when the store also
  holds disks of VMs that are not the platform's (listed with the CSI token, once both tokens are stored; of the
  pool `pc-templates` only the templates are left out, a VM of that pool that is no template is listed).
  `pve-api-rule` never fails: `ok` before the first install and when the cluster
  firewall holds the installation's rule (comment `proxcloud:pve-api:<id>`), `warn`
  when an installed platform's rule is missing. It reads the rule, not the traffic: the rule's sources are the
  platform machines' addresses as the node sees them, and the message says that a site whose router translates
  them needs a rule for the translated address. A row's `status` is `ok`, `fail` or `warn`; `ok` in the answer is
  false only when a row failed. `csi-vmid` never fails: it warns when a guest has VM id 9999
  (see the connection test's row of that id). `tenant-network` never fails. It reads the provider's default
  zone in Proxmox: `warn` when that zone has DHCP, when it does not exist yet and is
  configured as a `simple` zone without `"dhcp": false` (ProxCloud then creates it with DHCP), or when the zones
  could not be read; a tenant Kubernetes cluster create on a network of such a zone is
  refused with a `400`, except on a Kubernetes provider with shared workers
  (`cluster.shared`), which uses no tenant network. It is `ok` for a zone without
  DHCP, and absent when the provider names no zone.
  `capacity` counts the sandbox machines of `spec.sandbox` too, and fails, also on an installed platform, for sandbox
  machines no run has built on a node without the room (as for a control plane that grows).
  `capacity` is absent while the CAPI token is not stored. It fails before the first install when a node's memory,
  less the configured memory of the other VMs and containers on it as the CAPI token lists them, is smaller than what
  the settings place there with one spare machine for the control plane. It is `warn` when that fits and one spare
  machine per group and node on top does not, on an installed platform, and when the nodes could not be read.
  On an installed platform it fails in one case: the settings ask for more control plane machines than a run built
  (`status.clusters[].controlPlaneReplicas`, absent means one) and their node has no room for them. The message
  names the node, the memory the settings place there, what can be reserved, and both counts.
  `control-plane-memory` is a `warn` and is present only while the settings give a control plane machine less than 6144 MiB.
  `kamaji-cpu` never fails: `warn` when a running machine of the group `kamaji` used more than half of its cores in the last hour, by
  the record Proxmox keeps of the VM (`rrddata`, with `capmox@pve!capi`), and when that cannot be read; `ok` with the numbers otherwise.
  It is absent until such a machine has 30 minutes of that hour on record.
  `bridge` fails when a node the settings use has no bridge or vnet of that name, or (mode `routed`) when a vnet of
  that name exists and is not the installation's; on an installed platform the same finding is `warn`.
  `tenant-path` never fails either and is absent in the same case. It reads the layout (the default zone's kind,
  the nodes it translates tenant traffic on, the nodes of the platform machines, and whether such a node holds the
  platform gateway on the platform bridge) and is `warn` when a node that translates also hosts a platform machine
  without routing the platform network, or when Proxmox could not be read; `ok` for mode `routed`. Where the platform
  bridge is a vnet of a VLAN zone it names the node leg command (and, for a node with a connected address there and a
  direct route for tenant traffic, the one SNAT rule), and says so when a node has a leg that was added by hand, which
  the next network reload removes. It cannot see whether either is in place, so it stays `warn`. It opens no
  connection, so `ok` does not prove that tenants reach the platform; `…/tenant-path-probe` below does, and for a VLAN default
  zone, where that probe is refused, the row names the check from a tenant's server ([managed-services.md](managed-services.md#the-path-from-tenants-to-the-platform)).
  `nodes` never fails: `ok` when every node of the platform cluster is Ready, `warn` with one line per node that
  is not, and for a Node that no Machine owns (Cluster API removed its machine and left the Node object) the line
  says that the next apply deletes it. Absent while the seed or the platform cluster cannot be read.
  `certificates` never fails either and is absent in the same case: `ok` when the Deployments `cert-manager`,
  `cert-manager-cainjector` and `cert-manager-webhook` in namespace `cert-manager` are available on the seed and on
  the platform cluster and every `certificates.cert-manager.io` there has condition `Ready=True`; `warn` with one line
  per Deployment or Certificate that is not (the Certificate's reason and message). It is the view before and after an
  upgrade that moves cert-manager: no run waits on it, so a Certificate that was not Ready before the upgrade does not
  hold it, and a Certificate that is not Ready keeps the certificate its Secret holds until a new one is issued.
  `machines` never fails either, and is absent while the installation has no VM. It reads, with the CAPI
  token, the VMs of the pools `proxcloud-seed` and `proxcloud-system` that carry the installation's tag:
  `warn` with one line per VM that is stopped (start it in Proxmox, `qm start <vmid>`) or that has no
  `onboot` (the next apply sets it, or `qm set <vmid> --onboot 1`) or that the token could not read (the
  other VMs are still listed), or when the pools could not be read.
  `isolation` is a warning, never a failure, when the rules in place differ from the provider's settings only in
  what names the installation's own sandbox range: a run writes those itself where it adds or removes the range.
  `isolation` fails, naming the CIDRs missing from `blockedCidrs` (a save of
  the installation adds them), when
  the seed, the API VIP or the node range is outside the blocked and management
  networks, and when the cluster firewall's isolation rules are not the ones the
  sync writes (a provider sync writes them without a project only for a provider
  that has an installation, in any phase, so `POST /installations` comes before
  the sync and the sync before this check; it writes none for
  a `cidrPool` over a management network, for rules in place for another pool
  for rules in place that drop something the provider's set does not or accept
  other sandbox endpoints, and for rules that are not the provider's set while
  a project's rules for the pool are in place, which the message names; and
  none for a provider with status `DISABLED`, which the message says); with no
  tenant network on the whole Proxmox cluster yet it passes. `mint-scope` fails
  when the portal token holds `User.Modify` or `Permissions.Modify` on `/`,
  `/access` or `/access/groups`, where it could create an API token for any user
  (`root@pam` included), or `Permissions.Modify` on `/pool`, and says to run the
  identities script again; and when `capmox@pve` or `csi@pve` is not in the group
  `proxcloud-kube`, with the `pveum user modify` line that puts it there. `token-scope` fails
  when `capmox@pve!capi` or `csi@pve!csi` holds a privilege on `/pool`, `/storage`
  or `/vms`, and names the `pveum acl delete` command, or which row of
  `pveum acl list` is the one to remove. A row that cannot be read fails.
- `POST /installations/{id}/tenant-path-probe` `{node?}`: starts the tenant path test and answers `202` with the
  probe in state `running`; `GET` on the same path (`admin:service:read`) answers the installation's last probe
  (`404 no_probe` before the first). The one check that writes to Proxmox, so it is audited like every installation
  write and never part of the preflight: a throwaway network in the provider's default tenant zone (a free /28 from
  the end of `cidrPool`, with SNAT), a throwaway VM `pc-probe-<id>` cloned from an Ubuntu or Debian image
  on `node` (default: the control plane's node; it must host a platform machine) into `pc-templates`, with a fixed
  address in every zone. The image is resolved in the provider's catalog as a tenant's server create resolves one, and
  only one of this portal's own is taken: a template that Template updates imported for this provider (a finished import whose
  template at that node and VM id still has the import's name and source digest), or one that
  `config.templates` names with its VM id; the clone's disk goes to the store of the provider's default storage
  profile on that node. TCP connections
  through the guest agent, then both removed, on every path, with an 8 minute limit. A probe still `running` 12 minutes
  after its start was cut off by an API restart: `GET` answers it as `error` with what it may have left, and a new
  start is taken. Refused with `409` and a code
  before anything is created: `not_installed`, `no_tenant_zone`, `vlan_zone` (the default zone is a VLAN zone: no node translates there),
  `invalid_node`, `probe_running`, `run_active`, `tenant_leg` (network changes are paused, `config.networkChanges`: the
  test applies SDN twice and could cut the path it tests, or activate an edit nobody applied; the message has the reason),
  `no_os_template` (no such image on that node; the message names the published templates that are not this portal's), `no_target` (from the ProxCloud host nothing answers on port 6443 or 5432 of
  the first 32 addresses of the load balancer range; when a 6443 answers, 5432 listeners are not targets). The probe: `{id, state, node, image, template, storage, requestedBy,
  startedAt, finishedAt, step, vmid, vnet, source, targets[], message, left[], notes[]}`. `image` is the catalog
  image the VM is cloned from, `template` its template on `node`, `storage` the store the clone's disk goes to
  (absent: the template's own); the `202` answer carries them already. `notes[]` is what Proxmox may keep by itself
  and the cleanup cannot remove: the DHCP mapping of the test VM's NIC in a zone with a DHCP server. `state` is `running`, `passed`
  (every target opened or was refused, and the platform's own API address did not answer), `failed` (a target the
  host opens gave no answer from the tenant network, or the platform's API address answered) or `error` (the test
  could not be done: nothing is known). `targets[]` are `{address, port, expect: open|closed, result:
  open|refused|none}`; `left[]` names what the cleanup could not remove, with the command. One probe tests one node
  ([managed-services.md](managed-services.md#the-path-from-tenants-to-the-platform)). Not verified on a lab.
- `GET /installations/{id}/plan[?target=<sha256>]`: what an apply does
  (`installed`, `target`, `newer`, `changes`, `blocking`, `upgrade`). `upgrade.effects` holds
  `{service, interrupts, what}` for each service customers use: `what` is what they notice of the upgrade, `interrupts`
  says to tell them first. It is absent when the upgrade replaces machines: the rows `roll/...` say it then. With the row `announcers` in
  `upgrade.changes` it has a line for the addresses of clusters and databases. While the row `kamaji-cpu` of the Check warns of busy machines, the line
  `Kubernetes clusters` of an upgrade that restarts something on the platform cluster says so, with `interrupts` true; that blocks nothing. `target` is
  the BOM an apply without `targetBom` runs with: this release's for a new
  installation (`changes` then lists every component), the installed one for an
  installed platform, and the target of an upgrade that has started. On an
  installed platform `changes` is empty unless the saved settings ask for more
  control plane machines than a run built: then it holds
  `{cluster: "pc-platform", name: "controlPlane.replicas", from: "1", to: "3", stage: "cluster", impact}`,
  and when the node has no room for them `blocking` holds the message of the
  Check row `capacity`, with the numbers. The route reads the nodes with the CAPI
  token for that case alone; when they cannot be read nothing is added, and stage
  1 of the apply, which runs the same row, decides (`preflight_failed`). `blocking` also holds `record_outdated: ...`
  when the platform runs newer charts than the record's release has (a restored portal database): an apply without a
  target ends with that code and writes nothing, and `upgrade` is the way out. `unexpected_rollout: ...` blocks an upgrade
  whose settings have fewer machines than serve now, as those of a restored record can
  ([managed-services.md](managed-services.md#when-the-record-is-older-than-the-platform)), or change the size, boot store, node
  image, sandbox DNS or nodes of a node group without an apply that has done it. `changes`, or `upgrade.changes`
  when only the upgrade does it, holds `{cluster: "pc-platform", name: "etcd.members", from: "1", to: "3", class: "chart",
  stage: "workload-platform", impact, blocking}` while the run would give the tenants' etcd more members; what stands against it
  (no room, a certificate, a volume left over) is in `blocking` beside it as `etcd.members: ...`. `upgrade.changes` holds
  `{cluster: "pc-platform", name: "etcd.cpu", to: "50m", class: "chart", stage: "workload-platform", impact}` when the move replaces the
  members for a CPU request alone, which no BOM of a release does. `upgrade.changes` holds `{cluster: "pc-platform", name: "controlPlane.memory", from: "4 GiB",
  to: "6 GiB or more", class: "refused", blocking}` while a control plane machine, in the settings or as it runs, has less than an
  upgrade needs; the same text is in `upgrade.blocking` as `controlPlane.memory: ...` and is the reason of the
  `409 upgrade_refused` of a run with `targetBom` ([managed-services.md](managed-services.md#memory-of-the-control-plane)). `changes` holds
  `{cluster: "pc-platform", name: "access.argocd", from, to, class: "chart", stage: "workload-platform", impact}`
  when `spec.access.argocd` differs from what a run built (`status.argocdUrl`, `status.argocdSources`): `from` and
  `to` are the URLs (`to` empty: the address is removed; both equal: only the sources change), and `impact` says
  whether ArgoCD restarts, the address MetalLB announces and the networks let in. It holds
  `{cluster: "pc-platform", name: "announcers", from, to, class: "chart", stage, impact}` when the
  next run names other groups to answer for the load balancer addresses (`from` "the machines of every group", `to` "the
  machines of system"), or changes machines of a group that answers (both the same). `stage` is `cluster` when it changes
  machines, else `workload-platform`. `from` is what answers on the platform now, which can differ from
  `status.clusters[].announcers` after a run that was cancelled or on a restored database. The row is in `upgrade.changes` when the upgrade does it; an upgrade alone has none. It holds
  `{cluster, name: "object-store", to, class: "added", stage: "workload-platform", impact}` while the settings enable
  the store pair, the BOM has it and no apply has finished with it yet. It also holds
  `{cluster, name: "sandbox", from, to, class: "machines", stage: "cluster", impact}` with
  `{name: "sandbox-pool", class: "site"}` and `{name: "sandbox-access", class: "site"}` while `spec.sandbox` differs
  from what a run built (adding lists the machines per node, the pool and the ACL row or token; `to: "off"` lists what
  is deleted; another placement than the built one is `class: "refused"` with `blocking`),
  `{cluster, name: "sandbox-certificate", from, to, stage: "workload-platform", impact}` (no `class`) while the
  certificate a run made for sandbox-proxy (`status.sandbox.certificate`) is one the next apply replaces: marked as
  a certificate authority (made by 0.12.0-rc.1 or rc.2), for another domain than `spec.sandbox.domain`, or within 30
  days of its end; `impact` gives the reason and says that clients must fetch the new certificate,
  `{cluster, name: "sandbox-functions", from, to, class: "chart", stage: "workload-platform", impact}` while the
  settings switch functions on or off or name another `portalURL` or `portalCA` (`to: "on (portalCA <first 12 hex of
  its sha256>)"` for the CA alone; both replace sandbox-proxy's replicas; `to: "on (<portalURL>)"` lists what is rendered,
  the wake token and, with `separate`, the address the fence opens; functions that stay as they are have no row, since
  an apply keeps the wake token and does not replace sandbox-proxy's replicas; `to: "off"` says what is deleted and
  that it is refused while a function exists; the `sandbox` row to `off` then also says that every running interval
  of the functions is ended first), and
  `{name: "pve-api-rule", to, class: "site", stage: "seed-vm", impact}` while the cluster firewall of
  Proxmox does not hold the rule `proxcloud:pve-api:<installation>` as the settings name it (a platform
  installed by 0.8.x, or a rule deleted or changed by hand): the run writes that one rule in stage 3.
  The route reads the cluster firewall rules with the portal token for it; when they cannot be read the
  entry is left out, and it never blocks. The same entry is added to `upgrade.changes` and
  `replacement.changes`. `newer` is this release's own BOM (`release`, `sha256`) when the
  installed platform is on another one. An installed BOM this release does not
  carry (its own and those of earlier releases from 0.8.0 on; not one of a build
  of `main`) blocks with `bom_unsupported`.
  `upgrade` is the plan of the move to this release's BOM; it is absent when the
  platform is on it. `?target=` names the BOM to plan for and takes the same
  values as `targetBom` below (`400 invalid_target` otherwise).
  While an upgrade toward the BOM of an earlier release is in progress,
  `upgrade` is that move and `replacement`, of the same shape, is the move to
  this release's BOM in its place (with its own `allowed`, `blocking` and
  `confirm`); it is absent otherwise.
  `upgrade` is `{from, to, allowed, inProgress, confirm, changes, blocking, seedBackup}`:
  - `changes[]` lists every difference of the two BOMs:
    `{cluster, name, from, to, class, stage, wave, impact, blocking}`. `class` is
    `chart` (the run syncs a new chart version in `stage`, at `wave`),
    `added` (a component the target BOM adds that an upgrade may add: a
    chart marked `feature` that is rendered only for settings that ask for
    its feature (of ours, `objectstore`, or a third-party chart on the move
    allow-list), the `services-gateway` with `objectstore`, and the
    `barman-cloud` plugin; every other added component is `refused`),
    `record only` (nothing of the platform is synced for it), `refused`, `seed` (the entry `seed.k3s`, from and to a
    k3s version: stage `seed-k3s` replaces k3s on the running seed VM), or `site` (a write on the site outside the
    platform's clusters: the entry `pve-api-rule` above, which is no difference of the BOMs, and next to a `seed`
    entry the four things that stage writes on the seed: `seed-k3s-job`, `seed-etcd-snapshot`, `seed-k3s-config`
    (the k3s config drop-in without leader election), `seed-k3s-binary` (its `impact` gives the way back by hand),
    each with what and where in `to`).
    `impact` says what the change restarts or rolls; a refused change has
    `blocking`, its reason, instead.
  - `allowed` is false when one change is refused or the target is a `-dev` BOM,
    with each reason in `blocking`. This release moves a platform only when the
    BOMs differ in `release`, `tenantCharts`, the versions of the product's
    own charts (`proxcloud-platform` as `capi`, `capi-tenant` and `platform`;
    `proxmox-kamaji-cluster` as `pc-platform`) and an allow-listed third-party
    chart (`thirdPartyMoves`: cert-manager on the seed and the platform cluster;
    on the platform cluster `cilium`, `cnpg`, `barman-cloud`, `kamaji-crds`,
    `kamaji`, `kamaji-etcd`, `proxmox-csi` and `mariadb-operator`), each new
    version listing the old one in `upgradeFrom`, its values changed only by the pair's sanctioned delta
    (`thirdPartyDeltas`), and in `seed.k3s` when the target's version is newer by
    a patch, by a k3s build (`+k3sN`) or by exactly one minor. An allow-listed
    third-party chart moves only in a pair with no `seed.k3s` or machines row;
    the tenant charts are record only. An added component is class `added`
    when it is `barman-cloud`, a chart marked `feature` of ours, with
    `objectstore`, or on the allow-list, or the `services-gateway` with an
    `objectstore` component in the BOM. `seed.k3s` is
    refused when the target is older ("k3s never goes back"), more than one minor
    ahead ("one minor at a time: go through 1.<n+1> first"), or the same version
    with another sha256 or URL. Everything else is refused: `kubernetes.version`,
    `kubernetes.nodeImage`, `seed.image`, `images.kubeVip`,
    every `capi.*` provider (`images.capmox` and `images.clusterctl` are `provider
    image` rows, allowed), every other third-party chart, and a
    component that is added, removed or changed in anything but its chart
    version.
  - `confirm` is the phrase a run that starts the upgrade must carry, present
    when it is allowed and not started. `inProgress` is true once a run toward
    `to` has started and none has succeeded (`status.targetBom`). `carried` (`release`, `sha256`) is present with
    `inProgress` when `to` is this release's BOM and took the place of the unfinished target of an earlier
    release, which it names: while the platform cluster's machines are being replaced, a later release whose BOM
    names the same Kubernetes version, node image, kube-vip and k3s continues the upgrade by itself, and the next
    apply records `to` as `status.targetBom`
    ([managed-services.md](managed-services.md#failure-retry-cancel-and-remove)).
  - `parts`, on a move that replaces the platform cluster's machines (entries of kind `machines`): its two actions,
    `[{id: "seed"|"platform", done, allowed, confirm, blocking[]}]`. `allowed`, `confirm` and `blocking` of the
    upgrade are then those of the platform part, the apply without a `part`. The seed part's phrase is `upgrade
    <name> to <release>`; the platform part's is `upgrade <name> to <release> and replace its machines`, present
    until the roll has begun (`status.clusters[0].roll`), also while `inProgress`. For such a move the route reads
    the site and adds to the platform part's `blocking` every pre-check that fails, each `<code>: <message with its
    fix>`: `node_image_missing`, `capacity_short`, `drain_blocked`, `platform_unhealthy`; `seed_not_upgraded` needs
    no read. `changes` then begin with the entry `roll` (there is no way back), and carry one entry `roll/<unit>` per
    unit (kind `machines`: what stops while it is replaced) and one `roll-vm/<unit>` (kind `site`: the VM cloned and
    the VM deleted), with the decision "one more machine first" or "deleted first" of this read.
  - `seedBackup` is the preflight row `seed-backup`, read for this request, on a move that has a `seed` entry and
    has not started: `ok` when an archive was seen, `warn` otherwise (also where the portal cannot see the seed's
    backups, which is most sites). While it is not `ok`, `blocking` also carries `seed_backup_missing: the portal
    saw no backup of seed VM <id> younger than 24 hours, and on most stores it cannot see one (the seed-backup row
    says where). Check in Proxmox that there is an archive of this seed VM, made after the seed VM was created and
    younger than 24 hours (vzdump <id> makes one), then confirm it (seedBackupTaken).` This one line leaves `allowed` and `confirm` as they are: the run answers it with `seedBackupTaken`.

- `GET /installations/{id}?live=1`: the installation with `live`
  (`phase`, `components[] {name, cluster, sync, health}`, `groups`, `error`, `code`),
  read from the seed's ArgoCD for this request and never stored. `live.phase`
  is `degraded` when the stored phase is `ready` and the seed does not answer,
  lists no Application, or one is not Synced and Healthy. When the seed could
  not be read, `live.code` is `seed_api_unreachable` and `live.error` says
  whether its API does not answer or refuses the stored credential, with the
  seed's address, VMID and node. The stored phase stays `ready`: a seed that
  went down shows only here. `live.groups` (from v0.17.0) is how many machines
  each node group has now, by group, on a platform with an autoscaler; it is
  absent on any other and when it could not be read.
- `POST /installations/{id}/runs` `{kind: apply|remove, confirm, targetBom, seedBackupTaken, part, rotateFunctionWakeToken, deleteData}`: `202 {runId}`. A run
  and its durable job (`platform.run/v1`, key `platform-run-<runId>`) are
  written in one transaction; `409 run_active` while another run of the
  installation is not finished, `409 bom_unsupported` when the installed BOM is
  not one this release carries. An apply on an installed platform runs with
  the installed BOM (the run's `bom`), also when this release's own is another.
  `targetBom` makes an apply an upgrade. It is the sha256 of this release's own
  BOM (`400 invalid_target` for any other value, and on a remove; `409
  bom_installed` when it is the BOM the platform is on and no upgrade is in
  progress: there is nothing to upgrade, whatever `confirm` says), and `confirm`
  must then be the plan's `upgrade.confirm`, `upgrade <installation name> to
  <release>` (`400 invalid_confirmation`). A move the plan does not allow is
  `409 upgrade_refused` with `details.reasons`, the plan's `upgrade.blocking`.
  A move that replaces the seed's k3s (a `seed` entry in the plan) starts only with a backup of the seed VM: the
  route reads the `seed-backup` row, and unless it is `ok` the answer is `409 seed_backup_missing` with the plan's
  sentence. `seedBackupTaken: true` says the operator checked in Proxmox that an archive of this seed VM exists, made after
  the seed VM was created and younger than 24 hours (the usual answer: the portal cannot see the seed's backups on
  most stores): the run starts without
  the read, and records it (`seedBackupTaken` on the run, and a change line in the audit entry of the request). It
  is ignored on every other run; a Retry of a started upgrade needs neither.
  `rotateFunctionWakeToken: true` makes an apply mint a new wake token of functions in place of the one every apply
  keeps: the run writes it, sandbox-proxy's replicas are replaced one at a time to read it, and the provider takes it
  in stage `register`. A Retry of that run keeps the token it minted. Only an apply of an installation whose
  functions a run built and whose settings keep them takes it (`409 no_function_wake_token` otherwise, also on a
  remove and on `part: "seed"`, which ends before the token is made); it is recorded on the run
  (`rotateFunctionWakeToken`) and as a change line in the audit entry.
  `deleteData: "delete the data"` is the operator's approval to delete the data of a stateful feature this run
  removes or switches off (without it `409 object_store_preserved` answers a Remove while anything is recorded of a
  store, and an apply whose settings no longer enable a recorded pair; `409 registry_preserved`, with the names of the
  functions that run its images, a Remove while a container registry is recorded);
  recorded on the run (`deleteData`) and as a change line in the audit entry. It changes nothing for an apply whose
  settings keep the store pair enabled; a Remove with the approval deletes the data.
  `part: "seed"` makes the apply the first of the two actions of an upgrade that replaces machines (the plan's
  `parts`): its run has the stages `validate` to `seed-platform` only, ends succeeded with `status.targetBom` still
  set, and has `part: "seed"`. Any other value, and `seed` on an apply that is no such upgrade, is `400 bad_part`.
  Without `part` such an apply is the platform part. While its roll has not begun the route makes the plan's read
  again and answers `409` with the first failed pre-check's code (`node_image_missing`, `capacity_short`,
  `drain_blocked`, `platform_unhealthy`) and all of them in `details.reasons`, before it looks at `confirm`; a
  reason of the plan itself (`seed_not_upgraded`) is `409 upgrade_refused`. `confirm` must then be the platform
  part's phrase, whether the apply starts the upgrade (`targetBom`) or continues it (none). The run carries the
  units replaced delete-first as `deleteFirst`. Once the roll has begun an apply takes neither.
  The run's `bom` is the target and `fromBom` the installed BOM; the installation
  records the target as `status.targetBom`. It goes away when that run ends in stage `validate`, which changes nothing. Else, until a run succeeds,
  every apply (Retry) continues to that target without `targetBom` or `confirm`,
  and the installed BOM as `targetBom` is `409 upgrade_refused`: nothing goes
  back. `status.bom` names the BOM the platform left until the last stage of a
  run has passed; `status.components` say per component what has moved. A later
  release may replace a target that was not reached: its own BOM as `targetBom`
  is accepted when both the installed BOM and the unfinished target may move to
  it. Without the runner (it starts only when
  `PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED=true` too) the route answers
  `409 platform_disabled`; the reads below still work. A plain remove is
  `{"kind":"remove"}`. `confirm` is optional, belongs to a remove only and asks
  for more: when it is sent it must be `remove <installation name>`
  (`400 invalid_confirmation` otherwise, also on an apply without `targetBom`). With it, a remove whose seed VM is gone deletes the VMs of pool
  `proxcloud-system` tagged `pc-platform-<id>` and the recorded volumes, and a
  remove whose workload cluster does not answer goes on without checking for
  tenants. Without it the first fails `seed_lost` and the second is retried,
  then fails `workload_api_unreachable`. A remove started again after an
  earlier one finished the cluster part and deleted the seed VM needs no
  confirmation.
- `GET /installations/{id}/runs[/{runId}]`: the newest runs, or one, with
  their stages (`state`, `retries`, `refused`, `deadline`, `items`, `code`,
  `message`, `receipt`). A run whose job ran out of attempts reads `failed` with code
  `job_dead`; a cancel not honoured yet reads `cancelling`. A run that fails
  before its stages run again (`portal_changed`, a provider that is gone) sets
  the stage it stood at `failed` with the run's code. `items` are
  `{id, state, message}`: the checks of stage 1, the Applications of stages 6
  and 9, the node templates (`template-<vmid>`: `ok` or `not checked`) and
  machines of stage 7, and in a remove what was deleted, left or not checked
  (`tenants`, one item per machine, `cluster`, `volume-<name>`, `volumes`,
  `vm-<vmid>`, `cds`, `token-capi`, `token-csi`, `secrets`). A stage keeps its items when it is done.
  A remove deletes the two platform tokens `capmox@pve!capi` and `csi@pve!csi` the root command of
  step 2 made for the installation, when each carries its comment `proxcloud:<installation id>`, with
  the ACL rows the portal token may modify (its `ProxCloudKubeToken` `User.Modify` on the group
  `proxcloud-kube` lets it list and delete the two users' tokens; the rows on `/`, `/pool/proxcloud-system`
  and `/pool/proxcloud-seed` are not listed to it and stay in Proxmox's `user.cfg` until its next write,
  harmless lines Proxmox warns about; the next install's root command makes that write); a token with
  another comment is left and its item says so; a token already gone is `gone`; a portal token that
  may not list them is `not checked`. Any other failure is `platform_token_delete_failed` at
  `remove-seed`.
  On a run that replaces machines stage 7 has `progress` `step n of m`, one item per machine with its unit and
  where it stands, and the receipt field `rollChecked` (the last step whose comparison was read). A Node object
  the run deleted because no Machine owned it is the item `node/<name>` with state `deleted`, kept until the run
  ends; the audit log has an entry for it.
  Stage 9 fails with `argocd_address_unavailable` when the spec names an ArgoCD address and MetalLB did not give it
  to the platform cluster's `argocd-server` Service before the wave's deadline; the message names the Service that
  holds it when one does.
  A run fails with `sandbox_refused` when the settings ask for another placement than the one a run built, the
  run's BOM has no sandbox chart, the settings ask for functions under a sandbox chart without them, or the settings
  switch sandboxes off while their provider is live. It is refused at stage 1, before anything is written, and the
  installation keeps the phase it had (`ready` stays `ready`); a provider set live while the run was on its way is
  refused at stage 7, and the installation reads `failed` like after any other failed run. Stage 7 also fails with
  `sandbox_refused` when functions are switched off while the sandbox provider holds a function, or a run must end
  the functions' running intervals and this build has no way to, and with `sandbox_access_failed` when Proxmox
  refuses the pool, the ACL row or the token of the sandbox machines; nothing of the cluster was changed in either
  case.
  An upgrade run has `fromBom`; its codes `unexpected_rollout`, `capacity_short` and `rollout_stalled` (stage 7) and
  `tenants_unhealthy` (stage 9, and stage 7 between two units of a replacement of machines), and `etcd_stopped` of any apply (stage 9), are in
  [managed-services.md](managed-services.md#upgrade-between-boms).
  A Kubernetes `401` or `403` from the seed or the platform cluster is counted
  in `retries` and tried again, because an API server answers so while it
  starts; `refused` is how many looks on end ended so (absent when none), and
  the fifth fails the stage with its code and the server's text.
- `POST /installations/{id}/runs/{runId}/cancel`: the runner stops at its next
  claim or write; the run ends `cancelled` and the installation `failed`.
  Nothing is deleted. In stage 9 it waits a minute or two while etcd stands between two voting members and three, and while the API servers
  of a tenant cluster are being replaced (stage 11 too).

- `GET /installations/{id}/seed-kubeconfig` (`admin:service:manage`, although
  a GET): `{kubeconfig, expiresAt}`, a kubeconfig of the seed with a one-hour
  token of its `proxcloud-portal` service account (cluster-admin). Nothing
  stores it. The audit entry (`BREAK_GLASS`) has the actor, the installation
  and the expiry, never the token, and is written before the answer; `409
  no_seed` without a ready seed, `502` when the seed issues no token, `503`
  when the API has no audit service (no token is asked for). The answer
  carries `Cache-Control: no-store`. The entry's `operation` is
  `seed-kubeconfig`.
- `GET /installations/{id}/platform-kubeconfig` (`admin:service:manage`,
  although a GET): `{kubeconfig, expiresAt}`, a kubeconfig of the platform
  cluster with a one-hour token of its service account
  `kube-system/proxcloud-break-glass`. The route reads the cluster's admin
  kubeconfig and CA from the seed, writes that account, a ClusterRole and a
  Role in `argocd` with their bindings on the cluster (all named
  `proxcloud-break-glass`; written again by each call), and asks the cluster
  for the token. The admin kubeconfig is never returned. The token reads the
  cluster without its Secrets and may forward a port in `argocd` and read
  `argocd-initial-admin-secret` there; it changes nothing
  ([managed-services.md](managed-services.md#8-credentials-and-the-seed-backup)
  has the rules and what they do not limit). Nothing stores it. Audit entry,
  order, `no-store` and `503` as for `seed-kubeconfig`, with `operation:
  platform-kubeconfig`. `409 no_seed` without a ready seed; `409 no_cluster`
  when the seed holds no admin kubeconfig or CA of the cluster yet; `502
  seed_api_unreachable` when the seed does not answer; `502
  workload_api_unreachable` when the cluster refuses a write or the token, or
  grants the token for longer than the hour.
- `POST /installations/{id}/seed-credential/rotate`: creates the service
  account's next token Secret (`proxcloud-portal-token-g<n+1>`), checks that
  its token is cluster-admin, stores it, then deletes the older token Secrets,
  which revokes their tokens. `409 run_active` during a run, `409 no_seed`
  without a ready seed. A rotation that stops before the new token is stored
  deletes the Secret it created. A `502` means the rotation did not finish:
  `status.seed.tokenSecret` names the stored credential, and a second call,
  or stage 6 of the next apply, deletes every other token Secret. A rotation
  that finished writes one audit entry of its own, action `ROTATE_CREDENTIAL`
  on the installation, with `fromSecret` and `toSecret` (the two Secret
  names) and never a token; the generic `CREATE` entry of an admin `POST` is
  not written for this route. A rotation that answered `502` after the new
  credential was stored writes the same entry with `outcome: FAILURE` and both
  names (older token Secrets may still be on the seed); a `502` that stored
  nothing, and every refusal, writes none.
- `POST /installations/{id}/kubernetes-version` (v0.9.0; no body): offers the Kubernetes version of the installed BOM
  on the installation's Kubernetes provider. It reads the templates of the Proxmox cluster, publishes nothing and
  overwrites nothing. When a node image of that version is published on every node the platform cluster uses, the
  answer is `{version, line, offered, serviceId, versions}`: `line` is the value written to
  `config.cluster.versions[version]` (the newest published copy per node, `pve1=9212,pve2=9213`), `offered` is false
  when the provider already names that version (its line is kept, whatever it is), `versions` is the provider's map
  afterwards. `409 node_image_unpublished` with `details.version` and `details.missingNodes` when a node lacks a
  published copy; `409 no_provider` before the first install; `409 bom_unsupported` when this release does not carry
  the installed BOM; `502 pve_unreadable` when Proxmox did not list its templates. An answered call records the
  version in `status.kubernetesOffered`. Stage 10 of an apply does the same for a version not recorded there, so a
  version removed from the provider afterwards is offered again by this route only. A change is in the audit log with the provider's versions before and after. Not verified on a lab
  ([managed-services.md](managed-services.md#what-a-tenant-can-use-after-the-install)).

An apply runs `validate`, `images`, `seed-vm`, `seed-api`, `seed-identity`,
`seed-platform`, `cluster`, `workload-access`, `workload-platform`, `register`
and `done`; a remove runs `remove-cluster`, `remove-seed` and
`remove-secrets`, and fails `tenants_exist` while tenant clusters or databases
run on the platform. Stage 10 (`register`) creates the Kubernetes and Databases
providers, or adopts the rows that carry `config.platformInstallationId`; on
an adopted row it rewrites `config.argocd`, `config.namespacePlacement`,
`config.cluster.pveApiUrl`, `config.cluster.proxmoxServiceId` (from v0.18.0: the installation's own Proxmox provider),
`config.cluster.controlPlaneRequests` (true while the `kamaji` group autoscales: new
control planes state the CPU and memory they need; a `PUT /api/v1/admin/service/{id}` does not change it, nor
`config.reservedPlatformMemory` and `config.sandbox.maxMachines` of the Proxmox provider),
`config.database.{egressFence,backup,lbAddressPool,storageClasses}`,
`config.database.engines.postgresql.replicas` (`[1, 3]`; before v0.17.0 `[1]` when the dbaas group
spans fewer than three PVE nodes), `config.database.scheduling.{zoneKey,antiAffinity,machines}` (from v0.17.0, by the
Proxmox nodes and machines of that group; the block's other keys stay), the kubeconfig, the object store's
`secret.adminAccessKey` and `secret.adminSecretKey` and the database row's
`secret.backupAccessKey` and `secret.backupSecretKey` when the body carries them
(sealed; a re-apply after a Remove mints new keys), and leaves the name,
the status and every other key. With `spec.objectStore` enabled the database
body carries `config.database.backup` (`platformManaged: true`, endpoint the
internal store's in-cluster Service in the BOM's store namespace, bucket
`cnpg-backups` as the base name each project's own bucket is derived from, no
prefix, `storeNamespace`, path-style) and the
internal store's admin credential in the row secret (`secret.backupAdminAccessKey`
/ `secret.backupAdminSecretKey`); without object storage it carries no backup
block and adoption clears a stored one, with its secret keys. Each project's
backups use its own bucket (`cnpg-backups-<projectId>`) and limited user on the
internal store, created when its first database needs one. A provider row's `config.database.backup.platformManaged`
counts only beside `config.platformInstallationId`; an operator row's JSON cannot opt in,
and an egress fence beside an operator-configured backup store is named in `configNotes` on the row
(`Validate` still refuses that provider when built). A body the provider validation refuses fails
`provider_conflict`; an object-store row refused by its live connection check
is `ErrObjectStoreUnavailable`, and stage 10 waits and retries it instead. A
remove sets both providers `DISABLED` and does not delete them; a later apply
adopts them and leaves them `DISABLED`. A seed of `mode: existing` is refused when
the installation is saved and by the `spec` check. A run's job is never replayed through
`/admin/durable-jobs` (`409`): a new run is the retry. None of the stages after
`seed-identity` has run against a real cluster yet.

## Admin API — `/admin-api/v1`

A machine-to-machine surface (`internal/platform/adminapi`). Authenticated with an
`hmac_keys` SigV4 signature or an admin-api-realm JWT (see the gate in
`docs/auth.md`). Distinct conventions from the customer API:

- **snake_case** field names, non-null fields only.
- **Entity** responses: `{ "data": { ... } }` (`200`, or `201` on create).
- **List** responses: `{ "data": [ ... ], "next_marker": "<id>" }` (`next_marker`
  omitted on the last page).
- **Error** responses: `{ "error": { "code": "<CODE>", "message": "<text>" } }`.

### Keyset pagination

Lists are keyset-paged by `_id` (`adminapi.go`):

- Query params: `marker` (the `_id` to start at, inclusive) and `limit`
  (`1..500`, default `50`).
- The server fetches `limit + 1` rows; if an extra row exists, its `_id` is
  returned as `next_marker` and the extra row is trimmed.
- To page: issue the request, then repeat with `marker=<next_marker>` until the
  response omits `next_marker`.

```
GET /admin-api/v1/users?limit=50
  -> { "data": [ ...50 users... ], "next_marker": "665f...e21" }
GET /admin-api/v1/users?limit=50&marker=665f...e21
  -> { "data": [ ...next page... ] }        # no next_marker => last page
```

A non-numeric `limit` is `400`; `limit > 500` is `400`.

### Route groups

Registered in `Handler.Routes` (`adminapi.go`):

| Resource | Routes |
|----------|--------|
| `users` | list, create, get, delete |
| `organizations` | list, create, get, update, delete; members list/add/remove/set-role |
| `billing_profiles` | list, create, get, update; activate / suspend / resume |
| `projects` | list, create, get, delete; provision |
| `bills` | list, get |
| `account_credits` | list, create, get, delete |
| `service_providers` | list, get |

A user delete (`DELETE /admin-api/v1/users/{id}`, and the operator console's `DELETE /api/v1/admin/user/{id}`) removes
the login first, outside any transaction, then the user's memberships of every organization and project and the row in
one transaction, and refuses an organization's only owner (Admin API `409`, console `400` naming the organization). A
refusal changes nothing, except when the user became an organization's only owner while the delete ran: then the login
is already gone; give the organization another owner and send the delete again. How to get past a refusal, and what a
retry after a `502` or a failed database part does:
[reference/users.md](../web/admin/src/docs/content/reference/users.md#delete-admin-apiv1usersid). The console also keeps
refusing a user still named a project's owner (`400 User is in use for projects`).

A project delete (`DELETE /admin-api/v1/projects/{id}`) answers `202` and flags the project for the deletion job, as the
console's delete-now does; a repeat is the same `202` with no write and no second audit event, and `GET` answers `404`
once the job is done. `409 PROJECT_DELETION_UNAVAILABLE` while the scheduler is off. An organization delete (`DELETE
/admin-api/v1/organizations/{id}`) answers `204` and takes the memberships, pending invitations and custom roles with it;
it refuses with `409 ORGANIZATION_HAS_PROJECTS` while any project is in it and `409 ORGANIZATION_HAS_SSO` while it has a
configured identity provider or a domain claim. The operator console and the customer API run the same organization
delete and keep their `400` for both refusals. Semantics, what is kept and the locks:
[admin-api-delete-organization-project.md](admin-api-delete-organization-project.md).

## MCP — `/mcp`

A stateless streamable-HTTP Model Context Protocol endpoint
(`internal/platform/mcp`). The principal's realm (or an admin API key) selects a
toolset:

- **client tools** (`clients` realm, or a client personal access token) — read/act
  on the caller's own projects and billing: resources and costs, servers (create,
  power actions, backups, snapshots, protection, delete), volumes, Kubernetes clusters,
  databases, DNS records, S3 keys, load balancers (list), floating IPs, sandboxes, invites.
  See `tools_client.go`. `list_s3_keys` reads `GET /api/v1/project/{id}/s3-keys?secrets=false`: with that parameter
  the route leaves `secretKey` out of each key.
- **admin tools** (`master` realm or an Admin API `pk.sk` key) — the operator
  toolset. See the `tools_admin*.go` files.

Each tool maps to a real REST endpoint and is dispatched in-process through the
full router, so authorization, DTO shapes, and audit are identical to a direct
API call; `TestMCPToolRoutesExist` (`internal/server`) checks every tool's route
against the router. The write rate limit counts that dispatched request and not the
call of `/mcp`, so a tool call is limited as the same request sent to the API would
be (`TestMCPToolCallsPassTheWriteLimit`). The tool catalog is documented at
`/docs/reference/mcp-server` in the admin console.

A request to `/mcp` is answered with one `application/json` body, which no proxy
can hold back as it can an event stream; only `subscriptions/listen` answers
`text/event-stream`. A client that sends `Accept-Encoding: gzip` gets each
`application/json` answer to an accepted credential gzip-compressed (the tool list: about 60 KB, about 12 KB
compressed); the event stream is never compressed, because a compressor would hold
its events back (`TestMCPToolListIsCompressedNotTheStream`). Every answer of the MCP handler
(not the `204` to an `OPTIONS` request, nor the `413` to a body over the limit)
carries `X-Accel-Buffering: no`, `Cache-Control: no-cache, no-transform` and, once
the credential is accepted, `Vary: Accept-Encoding`. A client of protocol version 2026-07-28
may open a `subscriptions/listen` stream: it gets one event at once and then
stays open and silent, so a proxy that buffered the answer would hold that event
until the client gives up waiting (`TestMCPAnswersAreNotHeldByAProxy`). No
keep-alive is sent on the stream, so an edge with an idle timeout ends it.

`GET /api/v1/admin/update-check` (`admin:platform_config:read`) answers the state of the daily
[update check](update-check.md): `state` (`on`, `off`, or, set by the deployment or the build, `env_off`, `log`, `no_key`),
`endpoint` and `headers` (the exact request, with a new time, request id and token on each read), `nextAt`, `lastAt`,
`lastResult` (`ok`, `unreachable`, `http_<status>`, `bad_answer`; missing while there is no result of the check at `lastAt`), `noticeDismissed`, and, when a newer stable release is
known, `newerVersion` and `newerUrl`. `PUT` on the same path (`admin:platform_config:update`) takes
`{"enabled": bool, "noticeDismissed": bool}`, each optional but not both missing, and answers the new state. In the states
`env_off`, `log` and `no_key` it answers `409` with what sets them. A `PUT` waits for a request that is on its way, about 10
seconds at most. Both answer `503` until the API has read the state of the check, which it does right after its start. The audit event holds the two switches, not the
installation's id.

`GET /api/v1/admin/mcp/reach` (`admin:hmac_key:manage`; the console's API keys
page, "MCP endpoint") checks whether `/mcp` is usable from outside. The API asks
its own public URL (`PROXCLOUD_SELF_API_BASE_URL`) as a client does, so every
request passes the edge in front of it, and answers `{ok, checks}` with one row
`{id, status, message}` (`ok`, `warn` or `fail`) per request: `resource-metadata`
(the RFC 9728 document and the identity provider it names), one row per
metadata URL of that identity provider (id = the URL; the four a discovering
client tries; any answer passes, silence fails), `mcp-401` (`POST /mcp` without a
credential answers `401` with the `resource_metadata` pointer) and `mcp-stream`
(the time to the first byte of a `subscriptions/listen` stream, opened with the
caller's own bearer token, which goes only to that URL; a hop that buffers the
stream, or ends it before a byte, fails it). Each request waits at most 5 s; an answer slower than 1 s is a
warning. A caller without a bearer token (a signed request) gets `mcp-stream` as
a warning, not measured. No redirect is followed, and no key is tried. It runs
from the API's network, not from the agent's machine (`TestMCPReach`,
`TestMCPReachAnswers`, `TestMCPReachThroughTheAppRouter`).

The tools `delete_server`, `delete_volume`, `delete_kubernetes_cluster`,
`delete_database`, `delete_dns_zone` and `delete_sandbox` send `?type=` with their
delete, so a wrong id cannot delete a resource of another type (see "Deleting a
resource of one type" under [Route groups](#route-groups)).

## Error model

| Status | Meaning |
|--------|---------|
| `400` | Bad request — malformed body, invalid query param, or a rejected argument. |
| `401` | Not authenticated — missing/invalid token (empty body, `WWW-Authenticate: Bearer`). On `/mcp` a refused credential gets the reason in `errors.message`, and only a request without one gets the RFC 9728 challenge ([auth.md](auth.md#rfc-9728-discovery-mcp-oauth)). |
| `403` | Authenticated but not authorized — e.g. wrong realm at the Admin API gate, or an MCP principal whose realm has no toolset. |
| `404` | Resource not found. Also the answer, with or without a credential, for a path no route serves under any method (`not_found`; `NOT_FOUND` under `/admin-api/v1`); a path a route serves answers `401` without a credential, whatever the method. |
| `409` | Conflict — e.g. creating a resource that already exists, or a project `/init` cannot bring up. An operation on a server still being built answers `The server is still being created. Try again in a moment`. During control plane creation, `GET_KUBECONFIG` and `ROTATE_KUBECONFIG` answer `The control plane is still being created. Try again in a moment.` if the control plane or its Secret is missing. Both answers include `Retry-After: 10`: repeat the request after 10 seconds while that header is present. See [when to stop retrying a kubeconfig download or rotation](managed-k8s.md#downloading-the-kubeconfig). Missing or foreign projects, servers and clusters answer `404`. |
| `413` | The request body is larger than the route accepts (1 MiB unless the route has its own bound, see [configuration.md](configuration.md#server)). |
| `422` | An `Idempotency-Key` was sent again with a different request body. |
| `429` | Too many mutating requests from this principal; `Retry-After` and the message say how many seconds to wait. The resource list (`POST /api/v1/project/{id}/resource`) and a call of `/mcp` itself are not counted; an MCP tool call is counted as the request it runs, and its `429` is the tool's error text ([configuration.md](configuration.md#server)). |
| `501` | The endpoint exists but the capability is **not enabled / not configured in this deployment** — the code path drives a subsystem (cloud orchestration, an external provider) that this deployment has not wired up. It is a deliberate "not implemented here" response, not a runtime error. |

The customer API error envelope is `{"errors": {"code", "message"}}`; an error a
client can act on may also carry `errors.details` (an object, e.g. the project
`/init` 409 above). Clients must ignore details they do not know.

Unmatched routes and disallowed methods on the customer API still return the
`CustomHttpResponse` error envelope via `NotFoundHandler` / `MethodNotAllowedHandler`.
On the Admin API, errors use the `{ "error": { code, message } }` shape, an unmatched path
(`404 NOT_FOUND`) and a method its path does not serve (`405 METHOD_NOT_ALLOWED`, with `Allow`) included; that
holds for the methods the router knows (`GET`, `HEAD`, `POST`, `PUT`, `PATCH`, `DELETE`, `TRACE`, `CONNECT`,
`QUERY`), while any other method (one in lower case, say) still gets the customer API's `405`.
