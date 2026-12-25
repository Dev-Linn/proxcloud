# Managed functions

A function is a customer's container image behind a stable internal HTTPS URL, run as gVisor pods on the
sandbox provider's cluster. This page says what the portal does for a function, what it stores, and what it
does not do yet.

**State of this page: functions can be switched on from 0.13.0, on a managed platform with a shared sandbox
group, and they are off until an operator switches them on. Run on a lab through the product on v0.13.0-rc.1 and
v0.13.0-rc.2, with `shared`; what ran and what did not is in the
[release notes of v0.13.0](releases/v0.13.0.md).** Three steps, each the
operator's: the platform is on the BOM of 0.13.0, which pins the sandbox chart with the function objects (0.2.2;
an upgrade from 0.12.0 or 0.13.0-rc.1 moves the chart and builds nothing of functions); the install settings tick
**Functions** (`spec.sandbox.functions.enabled`), and the apply builds the function side
([managed-services.md](managed-services.md#functions-on-the-sandbox-machines)); the sandbox provider's functions
block is switched on through [its gate](#switching-functions-on), one row of which asks for a `sandbox-proxy` that
reports to this portal with the provider's function wake token. While the provider does not offer functions,
reads and deletes still work on existing records, and other routes answer `403`. What this release does not offer is listed
under [What is not built yet](#what-is-not-built-yet). Beside the lab drills, every statement about the cluster
is tested against an in-memory one (`internal/platform/project/cloud_function_*_integration_test.go`), every
statement about records against a real PostgreSQL. Scaling on load has never run on a cluster anywhere.

**On the managed platform** functions are offered with placement `shared` only in this release, and only for a
portal whose certificate `sandbox-proxy` can verify: the platform's save and its Check (row `functions-portal`)
refuse them while the portal's certificate at `portalURL` does not verify with the system's roots and
`portalCA` (a compose portal in TLS mode `internal` passes with its site CA `portal-ca.crt` as `portalCA`;
[managed-services.md](managed-services.md#functions-on-the-sandbox-machines)).

## What a function is

- One `apps/v1` Deployment `fn-<16 hex>` in the namespace `fn-<project>` of the sandbox provider's cluster.
  The cluster side (the pod, the namespace, its quota, the two Secrets) is
  [`internal/cloud/function`](../internal/cloud/function).
- Reached at `https://<name>-<6 hex>.<the provider's sandbox domain>`. The host is given once and never again:
  the first label of every host ever issued (`<name>-<6 hex>`) stays in `function_hosts` with its date and nothing
  else, also after its function is deleted, so a URL never reaches another project's function, under the sandbox
  domain or under the public zone, whatever domain the label was issued under.
- From an image the customer names, in a registry the sandbox machines reach. The registry's host must be a DNS
  name (the pull is made by the machine itself, outside every pod network policy). Every start asks the
  registry, for a tag and for a digest.
- **Not offered**, and refused by name with `400` rather than taken and ignored: a GPU (`gpu`), a build from a
  repository (`source`), a hostname of its own (`domains`). Their routes do not exist. A public endpoint
  (`exposure: public`, `publicRateLimit`) is refused the same way while the provider's public block is off by
  default or does not name the project ([Public endpoints](#public-endpoints)).
  Any other top-level key a create, an update or a rollback does
  not take is refused too (`400` "`<key>`: unknown field"; a key that is no short identifier is not repeated). Keys
  are matched in their exact letter case: `hostname` and `repository` are refused, and so are `Port` and `Image`. A
  key written twice is refused as well ("`<key>`: field written twice"). Two keys are still taken and dropped,
  `secretNames` and `secretsVersion` (the platform sets them), and a key inside `registryAuth` that the route does
  not read is still ignored.

## Who can call a function, and what it gets

This is the request path as it is built in `sandbox-proxy` (its function mode, off until the chart sets
`FUNCTION_DOMAIN`); nothing of it has run.

- **An endpoint is internal, and has no caller authentication.** The host resolves to the sandbox proxy's
  address, which is an address of the platform network. Whoever can open TCP 443 there and knows the host name
  can call the function. The six hex digits of the host are not a secret. A function that needs to know its
  caller checks a header itself.
- **Function hosts can be kept to a list of source ranges.** `sandbox-proxy` reads `FUNCTION_INTERNAL_SOURCES` at
  start: CIDR ranges separated by commas. Empty, the default, serves every caller as before. With a list, a caller
  from outside it gets the answer of a host nobody has, and nothing is woken. The source is the address the
  connection came from (the Service keeps it with `externalTrafficPolicy: Local`), never a header the client sends;
  a router in front that rewrites the source address makes every caller look like the router. A list that does not
  parse turns function hosts off. Sandbox hosts are not affected. The sandbox chart does not set it yet.
- **Every tenant's functions are under one parent domain.** A function must not set a cookie for that parent
  domain: another project's function would be sent it.
- **Each instance gets 1 GiB of its own disk** (`ephemeral-storage`, request and limit) beside its CPU and
  memory; one that writes more is evicted.
- **What an instance may reach on the network** is set by the cluster's policies for function namespaces. A
  function namespace carries the tenant label of a sandbox namespace, so the sandbox chart's pod policy and egress
  guardrail select it. Since sandbox chart 0.2.0 the chart also opens the internet for function pods
  (CiliumClusterwideNetworkPolicy `function-tenant-egress-internet`, `templates/runtime.yaml`): `0.0.0.0/0` on
  every port and protocol, under the guardrail's denies, which win (TCP 25, the private, CGNAT and link-local
  ranges, `guardrail.extraDeny`). A CIDR rule matches no endpoint of the cluster, so other pods, the nodes and the
  API server stay closed.
- **Each function has an egress policy of its own where the cluster lets the portal write one**: a
  CiliumNetworkPolicy `<function id>-egress` in `fn-<project>`, owned by the function's Deployment, selecting
  `proxcloud.io/function-id`, with DNS and the internet, the same as the site-wide allow gives (the two add up,
  nothing is cut; the guardrail's denies hold over both), or with the function's outbound rules where it has any
  (the next point). It is written before the Deployment, at every create and every deploy, and for the functions
  made before by the deploy sync; the function record then holds `egressPolicyAt`. The sync reads the function again
  and writes under its record's lock, which a deployment waits for: it never puts older rules over the ones a
  deployment brought. A write the cluster refuses fails the create or the update. The function role of sandbox chart
  0.2.x has no right on policies: there the cluster answers 403, functions are created and updated without a policy
  as before, `egressPolicyAt` stays empty, and the portal asks again a minute later. A function that has
  `egressPolicyAt` keeps its policy on a cluster that stops taking policies: an update that leaves its outbound
  rules alone goes on without the write, and one that changes them is refused (the next point). On a cluster of the
  provider's own the portal's identity holds that right already (the sandbox rules), so there the policies are
  written from this release on.
- **A function's outbound rules** are `network {allowInternet, allowOut, denyOut}`, the rules of a sandbox
  ([managed-sandbox.md](managed-sandbox.md)) with their checks (`dnsServers` too): `allowInternet: false` lets out
  only `allowOut` (CIDRs, IPv4 addresses, domains such as `*.example.com`), `denyOut` blocks CIDRs on the open
  internet, and a key the rules do not know is refused. Absent, the function reaches the internet; `null` in an
  update removes the rules. They are the function's own policy, part of its deployment: a change is a new
  deployment (the same rules written another way are no change: `{}` for none, an empty `allowOut` or `denyOut`,
  another order, a repeat, an address for its `/32`, an unmasked prefix, a name in capitals, `dnsServers` where no
  allow list names a domain), and a rollback brings back the rules of the deployment it goes to. Rules that keep
  anything out need the function's own policy: a create, an update or a rollback that brings them is refused (`400`,
  no function is written) where the cluster refused a policy within the minute or refuses this one. So is any change
  of the rules of a function that has its policy (`egressPolicyAt`) where the cluster refuses the write, a change to
  rules that keep nothing out or to none too: without the write the old policy, an old deny with it, would stay in
  force under a function that says otherwise. An update or a rollback refused at the write itself shows as a failed
  deployment (`lastError`); the function goes on running what it ran, under the rules it had. A deployment built on
  a function that another deployment has changed since is refused (`409`) and can be sent again: its rules were
  checked against the ones that served before. A deny holds over every allow,
  the site-wide one too, as the guardrail's denies do, so `denyOut` rules are taken wherever the policy can be
  written. The allow-list mode (`allowInternet: false`) holds only where the site-wide allow no longer selects the
  function's pods, for Cilium allows add up. So it is taken only when the portal reads that allow by name on that
  cluster and the API server answers `404`; otherwise it is refused with the reason: `400` where the allow is there
  and where the portal may not read it (`403`); `503` where the read fails, takes more than 10 seconds or answers
  anything but that policy or a `404`. The portal checks the policy and its permissions at runtime. The managed
  sandbox chart pinned by the platform BOM does not grant that read or permission to write function network
  policies, so both `allowInternet: false` and `denyOut` are refused on that deployment. A rollback whose rules
  let the function reach more than
  its current ones says so in its answer (`warning`), and every change of the rules is audited as `SET_NETWORK` with
  the rules, and `widened: true` when they let out more than before. Whether they do is read from the CIDRs and names
  alone: a name may resolve anywhere, so where that cannot be shown the rules count as widened.

## The API

All under `/api/v1/project/{id}`, with the project's own permissions: `project:cloud_resource:read` for the
reads, `project:cloud_resource:manage` for everything else. No new permission.

| Route | What it does |
|---|---|
| `GET /functions` | The project's functions, with the live number of ready instances |
| `POST /functions` | Create and deploy |
| `GET /functions/{fn}` | One, with what an unfinished rollout or start is waiting for (`reason`) |
| `PATCH /functions/{fn}` | Change it. `image`, `port`, `cpuMillis`, `memoryMi`, `env`, `command`, `args`, `network`, `secrets`, `registryAuth`: a new deployment. `minInstances`, `maxInstances`, `idleSeconds`, `concurrency`, `exposure`, `auth`, `publicRateLimit`: no deployment. `imageFollow` `{tag, paused}` or `null`: no deployment by itself, the job starts one soon after the choice and whenever the tag moves ([Functions that follow a tag](#functions-that-follow-a-tag)) |
| `DELETE /functions/{fn}` | Stop it and remove it (`202`) |
| `GET /functions/{fn}/deployments` | Its deployments, newest first. Ten are kept, and the one that serves |
| `POST /functions/{fn}/rollback` | `{deploymentId, registryAuth?}`: roll back to a deployment that once served |
| `POST /functions/{fn}/action` | `{action: "suspend" \| "resume"}`. While it is suspended, a `PATCH` that makes a new deployment and a rollback answer `409` "the function is suspended: resume it first" (at zero instances a rollout would finish without running and serve); the scale settings may still change |
| `GET /functions/{fn}/logs?tail=` | The newest log lines of its instances (200 by default, 5000 at most) |
| `POST /functions/{fn}/token` | Mint the caller token of its public endpoint: `{token, tokenSetAt}`, shown in this answer only ([Public endpoints](#public-endpoints)) |

A function's `status` is derived: `DEPLOYING` (a rollout is in progress), `READY` (an instance is ready),
`IDLE` (none is), `SUSPENDED`, `FAILED` (nothing healthy was ever deployed). A later deployment that fails
leaves the function on the one that served, with `lastError` set.

**While a rollout is in progress the function shows what serves.** The answer of an update or a rollback, and
every read while the status is `DEPLOYING`, carry the image and configuration of the deployment that serves; the
one being rolled out is the newest of `GET /functions/{fn}/deployments`. A function that has never served has no
such deployment: it shows the configuration its create asked for. The portal looks at a rollout every 2 seconds,
so a read every few seconds follows it, and a deployment whose instance is not ready within 120 seconds fails. A
suspended function shows `instances: 0` from the moment its record says they are stopped, also while the cluster
still counts the instances it is stopping. A suspend that answers an error before that has stopped nothing: the
function shows the instances that still run, and are billed, until the reaper's next run stops them.

**Defaults of a create:** port 8080, 250m CPU, 256 MiB, `maxInstances` 1, `minInstances` 0, the provider's idle
time (300 s), `concurrency` 50. `maxInstances` is 1 unless the customer raises it, on purpose: whoever reaches a
function's address keeps it awake, and with more instances allowed drives it to that many, and the project pays.
A default is taken for a number that is left out or `null`, on a create; an update keeps what is stored. A `0`
that is written is neither: `port`, `cpuMillis`, `memoryMi`, `idleSeconds`, `maxInstances` and `concurrency`
answer `400` with their range (`minInstances` takes `0`).

**A rollback runs the bits that ran.** A deployment records the digest its instances ran when it became active
(`imageDigest`). A rollback to a deployment that named a tag deploys `<repository>@<that digest>`, whatever the
tag points at since. Its outbound rules (`network`) are that deployment's too. Its secrets and registry
credentials are the ones the function has now: they are not versioned. Like an update, it is held to the
provider's per-function limits of today: one to a deployment whose
`cpuMillis` or `memoryMi` is above them answers `400`. A LATER instance of the CURRENT deployment under a tag may still pull a tag that moved: name a digest
where that matters.

**A failed start is explained in one of nine fixed sentences** (`reason`, `lastError`, a deployment's
`message`): for example "image pull failed: check the image reference and that the registry allows anonymous
pulls". What the cluster itself said (the kubelet's message of a failed pull, the scheduler's of a pod without a
machine) names machines and internal addresses; it goes to the portal's log for the operator (`function: rollout
failed`, with `detail`) and into no answer, record or audit event.

### Where functions are off

| State | Answer |
|---|---|
| The portal has no function service | `503` "functions are not configured", on every route |
| The provider's `functions` block is off or not valid, the provider is `DISABLED`, billing is the external provider (`PROXCLOUD_BILLING_PROVIDER=external`), or the project has no sandbox provider | `GET` routes and `DELETE` are answered, everything else is `403` "functions are not offered here" |
| A release gate of the provider does not hold | create, a deployment, a rollback and a resume answer `503`; the reason stays the operator's |
| The job scheduler is off (`PROXCLOUD_JOBS_SCHEDULER_ENABLED`) | the same four answer `503`: nothing would stop an idle function or charge a running one |
| The project cannot be billed (disabled, in deletion, its billing profile suspended) | the same four are refused (`403` or `409`) |

An update that raises `minInstances` or `maxInstances` passes the same two checks as a deployment; one that
lowers them, or changes only `idleSeconds` or `concurrency`, does not.

Where functions are off (the second row) every function of the provider is stopped by the next run of the
reaper, within 15 seconds, whatever its traffic and its `minInstances`, and nothing of it is billed from then
on. The functions, their deployments and their addresses are kept; they run again when functions are offered
again (one with a floor at once, the others on their next request).

Reads and the delete stay open so that what is left where functions were switched off can be seen and removed.
A provider whose sandboxes were switched off on a managed-services platform has no placement (its kubeconfig is
gone and `config.sandbox.offSince` is set): no cluster is asked for it and no error is logged. Its functions are
read from their records with no instance, a delete removes the records and archives the row, and a wake is `403`.
The service a project's console reads (`GET /project/{id}/service`) carries a `functions` block, with the limits
the create form checks against, only where functions are offered (neither of the first two rows applies): the
menu entry and the routes hide together.

## Public endpoints

**State: unavailable on the managed sandbox chart pinned by the platform BOM.** The portal's side and the proxy's
public mode are built, but the managed chart does not deploy the public `sandbox-proxy`, and the platform does not
configure its address, zone or certificate. The provider's public block is off by default. The API refuses requests
for public exposure with `400` unless the block is enabled and names the project. Enabling the block through the
API can mark a function public, but does not deploy a public address that serves it.

A function is served on the location's public address, from the internet, at `https://<name>-<6 hex>.<public
zone>` (the label of its internal host under the public zone), only while two switches both hold:

- **The operator's**: the sandbox provider's block `config.sandbox.functions.public`
  `{enabled, allowedProjects, rateLimit: {rps, burst}}`. `allowedProjects` names project ids one by one; there is no
  entry for every project, and a save with `*`, `all` or a blank entry is refused (`400`), as is a negative `rps` or
  `burst` or one above 100000, with the block on or off. `rateLimit` is the limit of every public function of the
  provider; a number that is 0 or absent is the default (20 requests a second, a burst of 40).
- **The member's**, per function: `exposure: "public"` (default `"private"`), `auth: "token"` (default) or
  `"none"`, and `publicRateLimit: {rps, burst}`, which lowers the provider's limit and cannot raise it (`400`
  above it). A request that asks for `exposure: "public"` or a `publicRateLimit` where the provider's block is off
  or does not name the project is refused with `400` "... a public endpoint is not offered here", as before public
  endpoints existed. Any exposure but `private` and `public` and any auth but `token` and `none` is refused.

**The stored choice alone serves nothing.** What serves is the mark on the function's Deployment: the label
`proxcloud.io/function-exposure=public` and the annotations `proxcloud.io/function-rate-limit: "<rps>/<burst>"` and
`proxcloud.io/function-auth-sha256` (the hex SHA-256 of the token, `none` for `auth: "none"`, absent while a token
function has no token, which the public proxy refuses every request of). The same label is on the pod template:
it is what the public proxy reaches at the network layer. The portal writes the mark only while the member chose
`public`, the location offers functions, its public block is on and names the project, the function is not
suspended and its project can be billed, and takes it away when one of them stops holding:

| What takes it away | When the mark goes |
|---|---|
| The member's `PATCH` to `private` | in the same request |
| A suspend | in the same request; a resume writes it again |
| The provider's save: the block off, the project off the list, the provider `DISABLED` | at the save, while the cluster can be reached |
| The project cannot be billed | at the next run of the deploy sync (every minute) |

The deploy sync also repeats a strip the cluster did not take, and writes the mark back once everything holds
again. Anything but `public`, exactly, in a record is private: such a function is never marked.

**A flip is one rolling update of the function, and nothing else.** The marks on the Deployment are written by
one merge patch, which decides serving at once. The label on the pod template rolls the function's instances one
at a time (one surge instance, none unavailable), as every update does; nothing rolls at zero instances, and no
deployment is recorded.

**The caller token** is minted by `POST /functions/{fn}/token`: 32 random bytes from the server, base64url
(43 characters), never taken from a request. The answer `{token, tokenSetAt}` is the only place it is ever shown
(`Cache-Control: no-store`); the record keeps its SHA-256 and the time, a function shows `tokenSetAt`, and the
token is in no other answer, record, cloud row, audit event, log line or MCP result. A new mint replaces the
token at once. A caller sends it in the header `Proxcloud-Function-Token`. The route is answered where the
provider offers a public endpoint to the project, whatever the function's exposure, so a token can be ready
before the function is made public. With `auth: "none"` anyone on the internet can call the function, and every
call keeps it running at its owner's cost.

**Audit**: a change of exposure, auth or limit is the event `CLOUD_RESOURCE_ACTION` with the verb `SET_EXPOSURE`,
a mint the verb `SET_TOKEN`; both carry the exposure and the auth mode, never the token nor its hash.

### The public proxy

`sandbox-proxy` started with `FUNCTION_PUBLIC_DOMAIN` (the public zone) is the public proxy: a second Deployment
that ends TLS itself and serves `<name>-<6 hex>.<public zone>` for the functions with the mark, and nothing else. A
function without the mark, a host nobody has and a sandbox host all get the same `404`, and nothing is woken.

- **It never starts as anything else.** `FUNCTION_PUBLIC_DOMAIN` together with `SANDBOX_DOMAIN`, `FUNCTION_DOMAIN`,
  `FUNCTION_INTERNAL_SOURCES`, the sandbox wake settings or the private proxy's `PROXCLOUD_FUNCTION_WAKE_TOKEN`, or
  without a certificate in `SANDBOX_TLS_DIR`, `PROXCLOUD_FUNCTION_WAKE_URL` or `PROXCLOUD_FUNCTION_PUBLIC_WAKE_TOKEN`,
  ends the process at start, and the log names the setting. Function mode does the opposite: it stays off and the
  proxy serves sandboxes.
- **The host is the request's `Host` alone**, in lower case, without its port and a trailing dot; `X-Forwarded-Host`
  is never read. Hosts come from one list of the Deployments with the mark, read at most every 2 s. While the list
  cannot be read again, requests get `502`.
- **Before anything is woken or counted**, in this order: the host, the mark, the token, the rate limit. The token
  is checked by the SHA-256 of `Proxcloud-Function-Token` against the hash on the Deployment, in constant time; a
  function with the mark and no hash answers `401` to everyone. The header never reaches the instance. The rate
  limit is a token bucket per function at the limit on the Deployment, never above the provider's
  (`FUNCTION_PUBLIC_RATE_LIMIT`, default `20/40`); none or a malformed one is the provider's. Each replica allows
  its share (`FUNCTION_PUBLIC_REPLICAS`), so requests spread unevenly over the replicas get fewer through. A request
  that fails the token takes from a second bucket of the same size: requests without the token cannot keep the
  function's callers at `429`.
- **Limits.** A body above `FUNCTION_PUBLIC_MAX_BODY_BYTES` (default 32 MiB) answers `413`, before the instance sees
  it when the request gives its length; a body without a length is cut at the cap. The headers of an HTTP/1
  request must arrive within 10 s. An instance that has not started its answer 60 s after the request reached it
  gives `504`. An idle connection is closed after 120 s, and so is an HTTP/2 connection with no request open, which
  has no bound of its own on the headers. A replica takes at most `FUNCTION_PUBLIC_MAX_CONNECTIONS` (default 1000)
  connections at once; the next ones wait, not accepted. A cold start is held up to 50 s, as on the private proxy.
- **A served request ends within about 5 s of its function losing the mark**, a stream or a WebSocket too; one still
  held for an instance, or waiting for the portal to start one, then answers `404`. While the cluster cannot be
  read, an open request goes on.
- **What an instance is told of the client**: `X-Forwarded-For` is the peer's address and `X-Forwarded-Proto` is
  `https`; every forwarded header the client sent is dropped.
- **Its bearer to the portal** is `PROXCLOUD_FUNCTION_PUBLIC_WAKE_TOKEN`, on the same two routes as the private
  proxy's ([below](#the-two-routes-sandbox-proxy-calls)). The portal refuses a whole report that names a function
  that lost its mark under a request; the proxy then sends the report again in halves until only the refused
  functions are left out, so the others keep their stamp. They keep their load too, unless one more function loses
  its mark between its half and the request that ends the report: that request is then refused, and the load of
  that period (5 s) is not recorded. A refused function costs about 2*log2(n) more requests in a report of n
  functions.

## Secrets and registry passwords

- A function's `secrets` are environment variables the API takes and never gives back. `PATCH` merges them (a
  string sets a name, `null` removes it, a name not given stays); `env` is replaced as a whole.
- `registryAuth {server, username, password}` is one thing: an object sets or replaces the credentials (with the
  password, every time), `null` removes them, absent keeps them. Credentials for another registry than the
  image's are refused.
- **At rest** each value is sealed with the portal's encryption key (`pkg/textcrypt`, the key behind the
  portal's `encryption.defaultKey` setting), bound to its project, its function and its name: a blob copied to
  another function's record, to another name, or into the place of the registry password does not open, and a
  function whose stored values do not open is not deployed (`503`), with nothing sent to the cluster.
- **Without a key** every write that carries a secret or a registry password answers `503` and stores nothing.
  A function without secrets needs no key.
- **Nowhere else.** No route returns a value. An answer shows the names (`secretNames`), when each was set
  (`secretsSetAt`) and, of the credentials, the server, the user and when the password was set. Deployment
  records, the cloud row, audit events (which carry the function's id, name, image, deployment number and the
  NAMES of its secrets) and log lines hold no value. A request body that does not decode is answered "invalid
  request body" and never quoted. Two things are said without quoting it: an empty body is answered "the request
  body is empty: send a JSON object", and a value of the wrong type names the route's own key that holds it, as
  the route spells it ("`env`: invalid value"), never the value or the name of a variable or secret. `env` values
  are shown to those who may change the function; others see the names.
- **On the cluster** the values are in two plain Secrets per function (`<id>` and `<id>-registry`), owned by the
  Deployment. A Secret is not encrypted at rest by anything this product configures, and in a platform with its
  own sandbox cluster that cluster's datastore is on the platform cluster. A kubelet reads the Secrets of the pods
  on its machine: code that escapes gVisor on a sandbox machine reads the secrets and registry passwords of every
  function with an instance there, other projects' too.
- **Whoever may read the project's resources may read a function's logs.** A function that prints its secrets
  shows them to every member.

## Quota

A project's function quota is three numbers: `functions`, `vcpus`, `ramMb`. Each is the project's own
(`functionQuota`, set by the operator), else the provider's `config.sandbox.functions.projectQuota`, else the
built-in 20 functions, 8 vCPUs and 16384 MiB. Never unlimited: an absent key falls back. The number of
functions is also held to the provider's `maxFunctions`. Each number is at most 10000 functions, 100000 vCPUs and
1073741824 MiB: the operator's route answers `400` above that, and a provider `projectQuota` above it makes the
functions block not valid (functions are off there, as for any other bad value of the block).

- **What a function holds is reserved, not measured:** `cpuMillis` and `memoryMi` times its `maxInstances`,
  whether it runs or sleeps, and the larger of its two sizes while a deployment rolls out. So a request the
  portal lets wake a function is never refused by the namespace's own quota.
- Checked at a create, at an update or rollback that raises what the function holds, and at a resume (`429`).
  A change that does not raise it is never refused, so a project over a quota that was lowered can still make
  its functions smaller or delete them. A suspended function is made smaller only after its resume, and the resume
  is held to the quota: one that does not fit until it is smaller waits for the operator to raise the quota, or is
  deleted. Of several creates at the limit only as many as fit succeed.
- The namespace's ResourceQuota `proxcloud-function` is written from the same three numbers before anything
  may start an instance (a create, a deployment, a change of the scale settings, a resume). It is the backstop:
  at the limit a rollout's one extra instance does not fit, the new deployment fails with "the instance could
  not be created (project quota or cluster admission)" and the old one keeps serving. It is never written under
  what the project's functions already hold: a quota an operator lowers under that refuses what is new in the
  portal, the instances of what was admitted before still start, and the namespace follows down as the
  functions get smaller.
- `GET /api/v1/project/{id}/quota-usage` on the sandbox service answers `functions: {limits, usage}`.
- The operator sets a project's numbers with `PUT /api/v1/admin/project/{id}/function-quota`
  (`{functions, vcpus, ramMb}`, each optional; an empty body removes them). They are **not** part of the
  project's quota document, and `PUT /api/v1/admin/project/{id}/quota` refuses `functions`, `functionVcpus`,
  `functionRamMb` and `functionQuota`: a key in that document that is not a sandbox key makes it a Proxmox
  quota, in which every absent key is unlimited.

## Scale to zero and wake

A function runs between its floor and its `maxInstances`. The portal alone writes the count: the tenant's API,
the proxy's wake, the load and the two jobs all go through one function (`scale` in
`internal/platform/project/cloud_function_scale.go`), so the billing check, suspension and the row that is billed
have one writer.

- **Idle.** `lastActiveAt` on the function's record is the only source. Each `sandbox-proxy` replica reports
  every 5 seconds which functions had a request or hold one. A function idle for its `idleSeconds` (default 300,
  held to the provider's `minIdleSeconds` and `maxIdleSeconds` at the moment of the check) goes down to its
  floor: `minInstances`, at most the provider's `maxMinInstances`, at least the provider's `minInstances`, and
  zero for a function that never had a deployment become ready.
- **Wake.** A request for a function without a ready instance is held by the proxy, which asks the portal to
  start one and waits up to 50 seconds for it. The portal sets the count to one and answers at once. It does not
  wait for the provider's release gates either when its last verdict on them held: that verdict is reused for a
  minute, and once it is older the wake still goes through on it while the gates are checked again beside it, one
  check per provider at a time and for at most 30 seconds; the next wakes get the new verdict (v0.13.0-rc.1 checked
  them on the wake itself after every idle minute, 1.85 s of the drill's 6.9 s cold start, the drill's F2-a). A
  wake waits for a check of its own when there was no verdict yet (a portal that just started), when the last one
  was a refusal, and when the check beside a wake has not answered within the 30 seconds. Why this may let a wake
  through on a stale verdict: the gates vouch for the sandbox cluster's isolation, a warm function keeps serving
  there whatever they say now (only a start asks them), and a wake starts one instance of a deployment that passed
  them; what it adds to the minute a verdict is reused anyway is the time of one check after the first stale wake.
  The scheduler, the project's billing and a provider that is disabled or no longer offers functions are not
  cached and stop a wake at once. A create, a deployment, a rollback, a resume and every sandbox use still wait for
  a fresh verdict.
- **An instance that refuses.** A request whose dial to an instance is refused was not sent, so it goes on:
  to another listed instance at once (a rollout or a scale-down stopped the cached one), once; otherwise it is
  held as for a wake, in a place within the same bounds (100 per function and 1000 per replica, then `503` with
  `Retry-After` at once) and within the same 50 seconds, and the instance is dialed again every 100 ms. That is
  the case of a function whose only instance's process exited: the kubelet restarts the container in its pod,
  and for about a second the cluster still lists the pod as ready (v0.13.0-rc.1 answered every request of that
  second `502`, the drill's F3-a). Past the 50 seconds the answer is `502` "The function instance is not
  reachable". A request that had a connection is never sent again: its instance may have acted on it. Only the
  first refusal of a request reads the pod list again; a held request re-reads it when the cached one expires
  (2 seconds), so the dials of held requests cost the cluster no read each.
- **Load.** With `maxInstances` above 1 a function runs `ceil(requests in flight / concurrency)` instances, the
  requests in flight being the sum over the replicas heard from within two of their report periods. Up at once,
  down one instance per 60 seconds and only while no report asked for every instance. One API replica decides
  per provider at a time (a PostgreSQL advisory lock, tried and not waited for). `concurrency` is a target for
  this sum and no limit per instance: the proxy picks an instance at random.
- **A stop that meets activity yields.** The reaper decides on a fresh read; when a wake or a report stamped
  the function between that read and the write, nothing is stopped and the cluster is put back to the recorded
  count.

### The two routes `sandbox-proxy` calls

Both are in the main router beside the sandbox wake route, reachable without a user credential, and answer in
the portal's envelope. The bearer is the provider's **function wake token** (`secret.functionWakeToken`), a
token of its own: `secret.proxyWakeToken`, the bearer of the sandbox wake route, is never compared here, and the
function token is refused there. The token is checked before anything is looked up. Bodies are read up to
64 KiB. The providers' tokens are kept in memory for 3 seconds, so a replaced token is still taken for that
long on each API replica.

`POST /api/v1/internal/functions/{functionID}/wake`

| Answer | When |
|---|---|
| `200` `{functionID, instances}` | the function is at one instance or more (a second wake changes nothing) |
| `401` | no bearer in the `Bearer` form, or one that is no provider's function wake token; the same answer whatever was asked for |
| `404` | no such function for this token: an unknown id, or the function of another provider |
| `403` | functions are off where it lives, it is suspended, or its project cannot be billed |
| `409` | nothing to run: no deployment ever became ready and none is in progress |
| `429` | the cluster refuses the instance for the namespace's quota (`Retry-After`) |
| `503` | the job scheduler is off, a release gate does not hold, or a read or the cluster failed (`Retry-After`) |

`POST /api/v1/internal/functions/activity` with `{ids, every, replica, partial, load: {id: {peak, requests}}}`
answers `204`. It stamps `lastActiveAt` of the named functions **of the token's provider only**, keeps the
replica's report (unless `partial`) and then scales that provider's functions to the load. At most 1000 ids and
1000 loads; `replica` is a pod name. A provider keeps the reports of at most 64 replicas: the oldest is dropped
first.

What the token can do: keep every function of its provider awake, and through the load at its `maxInstances`,
which its owner pays for; and write the report the gate below reads. It reads nothing and changes no function's
configuration. Rotating it is an apply of the installation.

The public `sandbox-proxy` has a token of its own (`secret.functionPublicWakeToken`), which only a platform run
stores, and the same two routes take it **for functions served on the public address only** (the member chose
`public` and the provider's public block names the project): a wake of any other function answers `403` "the
function is not public", and so does a report that names one, which then stamps nothing. A compromise of the
internet-facing pod cannot wake or keep awake a private function. A bearer that is a provider's private token is
always taken as that.

## The jobs that keep record, row and cluster equal

They run on the job scheduler ([jobs-scheduling.md](jobs-scheduling.md)), under a lock, once across the API
replicas. Run twice on the same state, the second run changes nothing. A third job, `functionFollow`, serves
[functions that follow a tag](#functions-that-follow-a-tag).

**`functionReaper`**, every 15 seconds. Beside the idle rule it stops every function of a provider that no longer
offers functions and of a project that cannot be billed, and raises a function below its floor.

- An idle function is ended **at the moment its idle time ran out** (`lastActiveAt` plus the idle time, never
  before the interval's start), not at the moment the reaper got to it. A reaper that was away, because the
  scheduler was off or the portal down, does not make the owner pay for the time nobody looked.
- A function its floor held is ended **no earlier than the moment the floor was lowered** (`floorLoweredAt` on its
  record): it ran until then because of the floor, idle or not. The tenant's update that lowers `minInstances`
  stamps the moment, and so does the operator's save of the provider that lowers its `minInstances` or
  `maxMinInstances`, on each running function whose floor it lowers. v0.13.0-rc.1 dated that stop back to the last
  activity plus the idle time (on the lab 40 minutes before the instance stopped, the drill's F2-b): the minutes
  already charged stayed charged, but a charge pass missed during the hold would have left them unbilled.
- The first run after a gap of 45 seconds or more stops nothing for being idle: the reports that keep serving
  functions awake were away as long. They arrive every 5 seconds, so the next run decides on fresh stamps.
  A run that finds no function keeps no record of itself (a site without functions is read, never written), so
  the first run that finds one counts as a run after a gap too.
- A stop is recorded whatever the cluster answers; see below.

**`functionDeploySync`**, every minute at second 20, before the charge at second 30:

- settles a rollout whose API process ended (looked at once the function has held its claim for 3 minutes; one still
  in progress gets 3 minutes per instance). Only the state of that deployment counts: its id is on the Deployment
  (annotation `proxcloud.io/function-deployment`, not on the pods) and at least one instance is asked for. When the
  API process ended before that, the sync starts the rollout again, once; if it is still not on the cluster 3 minutes
  per instance later, the deployment is `FAILED` and the function goes on with the one that served. Where functions are
  off, or the project cannot be billed, it is not started again and is `FAILED` at once;
- writes a cloud row again that no longer says what its record says, and ends and archives one whose record is
  gone;
- scales a Deployment to the recorded count, either way. This is also what repeats a stop the cluster did not
  take;
- deletes a Deployment without a record, and applies again, from the record and at the recorded count, a
  Deployment that is missing (with its Secrets and, when it is gone too, the namespace and its quota): a sandbox
  cluster that was rebuilt gets its functions back. Not where functions are off;
- deletes a function namespace whose project is gone, and one that holds no function record and is older than
  10 minutes. It decides and deletes under the project's function lock, which a create holds from making the
  namespace to writing its record, so it never takes the namespace of a create in progress; a create that comes
  while the namespace is still being deleted waits until it is gone (30 seconds at most) and makes it again;
- settles whether a running interval serves (next section), and takes instances the cluster cannot place beside
  a ready one off the count;
- forgets `sandbox-proxy` replicas not heard from for 90 seconds;
- stamps the provider's meter heartbeat after each good list of its Deployments, and not otherwise.

### Functions that follow a tag

A member chooses the tag with `PATCH /functions/{fn}` `{"imageFollow": {"tag": "main"}}`, or with the switch in the
console (Details and deployments, tab Deployments). `"paused": true` with the tag pauses it, `null` ends it, and a key
that is left out changes nothing. The function shows `imageFollow {tag, paused}`. No function follows a tag until
somebody chooses one, and while none does a run is one query to the database: no registry is asked.

- **For the image that serves.** A create does not take the key (`400`). Choosing a tag answers `409` while a deployment
  is in progress and before a first deployment has worked, and `400` in an update that also deploys something: following
  starts in a request of its own. `image` may come with it to say which image is meant: another one than the function has
  now is refused (`400`), which is how the console makes sure that nobody changed it meanwhile.
- **Pausing and ending, in a request with nothing else, are taken at any time**, also during a deployment, while the
  function is suspended and with the usage gate shut. They deploy nothing, also where the first deployment failed. A
  deployment that has begun goes on. Together with other changes they are refused with them, for example with `409` during a
  deployment: nothing is stored, and the tag is still followed. An error does not always mean that they
  were refused: when it came after the change was recorded, for example because the deployment could not be started (it is
  in the function's deployments, `FAILED`), they stay in force. The status code does not tell this: the cluster's refusal
  can be a `400`, `429` or `503` as well. To stop a tag at once, send the
  pause or `null` alone, then the other change.
- **The registry has to be named**: `docker.io`, `ghcr.io` or `quay.io`, in small letters, as the first part of the image
  (`docker.io/library/nginx`, not `nginx`), else `400`. The tag itself is not read when it is chosen: one that does not
  exist, or cannot be read without a login, changes nothing and says nothing.
- **While a tag is followed, it alone decides the image.** An update with another `image` answers `400` unless it pauses
  or ends the following in the same request, and so does one that gives the function `registryAuth`. Once the job has
  deployed, the image is `<repository>@sha256:...`, so the `repository:tag` the function was created with is another
  image too: a script that updates such a function leaves `image` out. Everything else changes as before.
- **Whoever can push to the repository decides what runs**, with the function's secrets. The console says so at the
  switch.
- **Audit**: each choice that is stored is the event `CLOUD_RESOURCE_ACTION` with the verb `SET_IMAGE_FOLLOW` and the choice. The job's
  own deployments have no member and write no audit event; they are in the function's deployments and in the portal's log.

**`functionFollow`**, every 30 seconds, reads the tag of each function that follows one. When the function's image is
not the digest the tag points at, the function is rolled out to `<repository>@<digest>` as a normal deployment: the old
one serves until the new one is ready, and a function at zero instances is warmed with one.

- **A function deployed by tag is deployed once more after the choice**, by digest, also when the image is the same. Until
  then each start pulls the tag it was deployed by, which need not be the followed one; from then on only the followed
  tag decides.
- **Where it connects.** To `registry-1.docker.io` and `auth.docker.io`, `ghcr.io`, and `quay.io`, over HTTPS on port
  443, from the API replicas, directly: `HTTPS_PROXY` is not used. Nothing else: a redirect is not followed and the
  token server a registry names in a challenge is not asked. An image on any other host is not followed.
- **Without credentials.** Tags are read with the anonymous token anybody gets, so only public images can be
  followed. A function with `registryAuth` never is, and its password is not used for it.
- **The digest is the tag's own.** For a multi-platform image that is the index, and each machine pulls its platform
  from it. The digest the instances report is the platform's; it is not compared with.
- **A read that fails changes nothing**: a registry that is down, a tag that is gone, an answer that is too slow (10
  seconds), too large or not an image manifest. The next run reads again.
- **Bounds.** A run looks at 100 functions and reads 20 images per registry, for 20 seconds, and the next run goes on
  where it stopped. An image that several functions follow is read once. A registry that answers `429` or `5xx`, or
  does not answer, is left alone for a minute, doubling up to 30 minutes until it answers a read again, or for as long
  as its `Retry-After` says (an hour at most). The other registries are not held up by it.
- **How often a function is deployed.** Not within 5 minutes of its newest deployment, whoever made that. An image
  whose rollout fails is tried again after 10, 20 and 40 minutes, then no more, until the tag moves or the function
  is deployed otherwise.
- A successful rollback pauses following, so the tag does not undo it.

### A start that never serves

A wake, a resume or a first deployment starts an instance and a running interval. Whether it serves is not
known then: the machines may have no room, the namespace's quota or admission may refuse the pod, the image may
not pull, the container may keep exiting. A held request counts as activity, so the idle rule alone would keep
such a function "running" for as long as its callers retry.

Where the sandbox machines of a managed platform autoscale, instances that find no room make the autoscaler ask for a
machine more within seconds, below the group's maximum. That machine takes instances only after 25 to 45 minutes. Until
then the rules below hold as they are: an instance that is not placed is taken off the bill after about a minute, and the
load asks for it again after the hold. When a machine is no longer needed its instances are stopped and started on
another one, so a function with one instance is away for a moment; the proxy holds the requests. Nothing of this was
run on a lab yet.

- The record carries `readyAt` per running interval: stamped when a rollout finishes with instances running,
  and by the deploy sync when it sees a ready instance. A start removes it.
- The deploy sync notes a running interval without a ready instance on one run (`unreadyAt`) and **ends it on
  the next**, a minute later: within two minutes of the start.
- **Except while its instance still pulls its image**: the cluster tells of an instance on a machine with no
  container yet and no failure (`pulling the image and starting the container`). It is left until 130 seconds
  (`functionRolloutBound`, what a rollout gives one instance) after the instance was made, and ended at the first
  run past that if it still does not serve: within about three minutes. A deployment fails when its instance is
  not ready within 120 seconds, so an image that deployed was pulled within the bound on its machine, and a wake
  onto a machine without the image is not cut mid-pull and started over (the #518 review's finding 1: before, it was ended 60 to 120 seconds after the wake, while a pull
  of the lab's `base` took 127 seconds). A failure the cluster tells meanwhile (a pull refused, a crash, nothing on
  the port) ends it at that run, as above. The bound is measured from the pod's creation, so time an instance
  waited for a machine counts against it. A start that then serves is billed from its start, its pull included,
  as every start that serves.
- An interval that never had a ready instance is ended as **void**: it joins no ended interval, and the record
  and the row keep no bound of it. Nothing of it is ever billed. So is the start of a first deployment that
  fails.
- **This holds whatever stops the interval**, not only the deploy sync: the reaper's idle rule (a single caller
  held and given up idles out before the sync's second look when its wake came just after the sync's run, the
  rc.1 drill's F4-a), a suspend, a delete, a project's deletion, a stop because functions are off where it runs
  or its project cannot be billed. Every stop goes through `scale`, and `writeInstances` ends an interval whose
  record has no `readyAt` as void. A stop that comes before anyone has stamped `readyAt` first asks the cluster
  (`stampIfServing`, before the instances are taken down): a ready instance stamps `readyAt` there and then, so a
  start that served is billed exactly as if the sync had seen it; none, or a cluster that cannot say, proves
  nothing and the interval is void. The stop of a first deployment that failed asks nothing: it is void whatever
  ran. A delete asks the same before it removes the Deployment, a project's deletion
  before it removes the namespace. `EndFunctions` (a platform run that deletes the cluster) makes no cluster call:
  an interval nobody has stamped yet, at most the minute or two before the sync looks, ends there as void.
- An interval that had a ready instance and lost it is ended like any other, and billed to that moment.
- The next request starts the function again; while nothing becomes ready that start is ended the same way. A
  function with a floor of one is started again by the reaper: one attempt every two minutes (about every three
  while its image keeps pulling past the bound), none billed.

### A cluster that is gone or does not answer

- **A stop is recorded even when the cluster call fails**, and the cluster's error is returned after that. The
  record and the row say zero from that moment; the deploy sync repeats the call until the Deployment is at
  zero. For the time between, instances may run that nothing bills.
- **The meter heartbeat** of the provider (`meterState.lastOkAt`) moves only when the deploy sync listed the
  provider's Deployments. The charge reads it: once it is 30 minutes old (`cloud.MeterStaleAfter`) the provider's
  function time is written off until the sync lists the cluster again, so a function recorded running on a cluster
  nobody sees is billed for 30 minutes at its last count at most. Its sandboxes do not depend on it.
- **A platform run that deletes the cluster** ends the intervals first: `EndFunctions` ends every running
  interval of a provider in the records without any cluster call, and `FunctionsExist` tells whether a provider
  holds a function record. A platform run calls them (the function side of a platform's sandboxes, #512).

### Machine rotation

Read in the code, not run. With a sandbox cluster of its own (`separate`), the rotation of sandbox machines waits
for every pod on the machines it replaces: a running function instance holds a rotation back, under a message
that names sandboxes. With the shared node group the rotation looks at sandbox namespaces only and does not wait
for function instances: they end with their machine and the Deployment starts them on another.

## Switching functions on

`config.sandbox.functions.enabled: true` is accepted by the provider save only while these hold. A save that
fails one answers `409` and names it; `POST /api/v1/admin/service/{id}/sandbox/release-check` lists the rows
after the provider's release gates wherever the provider holds a function wake token or has the block on.

| Row | Holds when |
|---|---|
| `function-scheduler` | the job scheduler is on: the reaper, the deploy sync and the minute charge are scheduler jobs |
| `function-sealing-key` | the portal has an encryption key: secrets and registry passwords are stored sealed |
| `function-proxy` | a `sandbox-proxy` replica of this provider sent this portal an activity report in the last 90 seconds |
| `function-billing` | billing is not the external provider (`PROXCLOUD_BILLING_PROVIDER=external`): it is not sent a function's running intervals and would bill its idle time |
| `function-price` (a warning, refuses nothing) | an enabled price plan has a rule for resource type `function` |

- **`function-proxy` is the evidence that the wake path works at this site.** A report is taken only with the
  provider's own token, so one on record means the proxy runs the function mode, holds the token, reaches the
  portal, and the portal's routes answer it. An empty report counts: a proxy reports before any function
  exists. The records are kept exactly as long as the row counts them.
- **It is asked at the save that switches the block on**, also for a provider that is `DISABLED`. A later save
  of a provider whose functions are on is not refused because its proxies were restarting at that moment: the
  only answer to that refusal would be to switch functions off, which stops them all. The other three rows are
  asked at every save that leaves the block on.
- **A new provider is never created with functions on**: no proxy can have reported for an id that did not
  exist.
- **Without a price rule functions run and bill nothing.** A rule added later bills a running function back to
  the start of the billing cycle or to its start, whichever is later.
- **Off is always accepted**, and stops every function of the provider within 15 seconds.
- **A portal started with the external billing provider offers functions nowhere**, also where a provider's block
  is still on from before: every function is stopped within 15 seconds, a wake answers `403`, and the routes and
  the console's menu entry are off as in the second row of "Where functions are off". Nothing waits for the
  provider's next save, which the `function-billing` row then refuses until the block is switched off.

## MCP tools

Nine tools of the tenant toolset reach the nine routes above: `list_functions`, `get_function`,
`create_function`, `update_function`, `delete_function`, `list_function_deployments`, `rollback_function`,
`function_action` (suspend, resume) and `get_function_logs`. They go through the same routes with the caller's
own credential, so the same permissions, gates and quota apply. No tool takes a GPU, a source to build from or a
hostname. `create_function` and `update_function` take `exposure`, `auth`, `publicRateLimit` and `network`, and
`update_function` takes `imageFollow`: it can pause following a tag, not end it, because a tool cannot send `null`. While
public endpoints are not offered (the default), the route refuses `exposure: "public"` and a non-null
`publicRateLimit`; no tool mints a caller token, so none can return one. A secret value and a registry password given to a tool land in the agent's
conversation. The tool dispatch writes no log line of a call; the request it makes is logged like any API
request (method and path), never its body.

The three tools with a body (`create_function`, `update_function`, `rollback_function`) refuse an argument they
do not declare, by name and before any request is made: `create_function` with a `gpu` or a `hostname` argument
is an error, not a plain function. Every other tool drops such an argument, as the tool dispatch always did.

A rollout is followed with `get_function` every few seconds. `update_function` called with nothing to change
sends no body and is answered `400` "the request body is empty: send a JSON object": the tool dispatch sends a
body only when a body argument is given, for every tool. A `PATCH` with `{}` through REST, which is what the
console sends when nothing changed, answers `200` and changes nothing.

## The record, the cloud row, and what billing reads

- `functions`: one record per function (configuration, host, the sealed values, the deployment that serves and
  the one in progress, the instance count, the running intervals). `function_deployments`: one per rollout.
  `function_hosts`: every host ever issued. `function_proxies`: the last complete report of each `sandbox-proxy`
  replica per provider (kept 90 seconds, at most 64 per provider), and the reaper's own last run (written only
  while a function exists).
- Each function has one cloud resource row of type `FUNCTION`, a projection of its record: `name`, `host`,
  `url`, `image`, `cpuMillis`, `memoryMi`, `instances`, `billedInstances`, `status`
  (`RUNNING`, `IDLE`, `SUSPENDED`, `DELETED`), `runningSince`, `readyAt`, `stoppedAt`, `endedIntervals
  [{from, to, instances, cpuMillis, memoryMi}]` (kept ten minutes).
- **`readyAt` is what the meter waits for.** A running interval without it is one nobody has seen serve: it
  is charged from `runningSince` once `readyAt` is stamped. One that ends without it, by any path, is void (the
  stop stamps it first when the cluster shows a ready instance then): it leaves no `runningSince` and no
  `stoppedAt` on the row, and no entry in `endedIntervals`.
- **The record and its row change in one transaction**, at every boundary of a running interval, at every
  change of the size that is billed, and when `readyAt` is stamped. One function (`scale`) writes the instance
  count, under the record's lock: of two writers of the same start or stop exactly one makes a boundary.
- **A delete archives the row at once**, marked `DELETED` with `stoppedAt` set when the function was running a
  start that served; a running start nobody saw serve leaves no `runningSince` and no `stoppedAt` there (void, as
  at any stop). No row lingers among the live ones. A create that could not be started leaves an archived row with no running
  interval at all. A project's deletion does the same for every function, after deleting
  the project's function namespace on each sandbox provider that has a placement (one with no placement holds no
  namespace and is not asked); where a namespace cannot be deleted nothing is
  dropped, the project stays in deletion and the deletion job tries again.
- **The meter** is `internal/cloud/billingresource/function.go`, billing resource type `function`, priced with
  `minute` rules on `vcpus` and `ram_gb` (one instance's size times the count). One item per function per bill:
  its minutes are the wall minutes with at least one instance, and the amount is added up per minute pass at the
  count that pass saw, so the minutes times the size shown does not always give the amount. Each interval is
  charged from the minute it started to its end rounded up to whole minutes, at least one; an interval that ended
  is charged at the count and size it ran with, also when no pass saw it stopped (`endedIntervals`); a minute two
  intervals share is charged once, at the first one's count and size. A deleted function's archived row is charged
  to the end of its last interval, once; nothing is charged once its project has left `ENABLED`. A function that
  did not run in a month has no item on that month's bill. Without a `function` price rule nothing is charged. The
  seed's rule is the sandbox price (`docs/pricing-rate-card.md`); an item below 0.005 stays its own line. The
  rules for the charge engine: `docs/billing.md`, "Resources charged by their running intervals".

## What is not built yet

What a platform needs for functions is in this release: the cluster's side (the role
`proxcloud-function-namespace`, the policies and the proxy's function mode, in sandbox chart 0.2.2 behind
`functions.enabled`, which the BOM pins from 0.13.0), the platform run that sets them up, mints the function wake
token and ends the functions before it deletes a cluster, and the operator's forms. Not offered:

- **Placement `separate`**: the install settings refuse the Functions tick there
  ([managed-services.md](managed-services.md#functions-on-the-sandbox-machines)).
- **A sandbox provider the installer built** (`deploy/sandbox-cluster`): its `sandbox-proxy` has no function mode,
  and only a platform run stores a function wake token, so the gate's `function-proxy` row never holds there.
- **Builds from source, hostnames of the tenant's own and GPUs**: refused by the API as not offered
  ([The API](#the-api)).
- **Public endpoints**: the pinned managed sandbox chart does not deploy the public proxy
  ([Public endpoints](#public-endpoints)).
- **Outbound rules that restrict egress** (`allowInternet: false` or `denyOut`): the pinned managed sandbox chart
  does not grant the portal the policy read for allow-list mode or permission to write function policies
  ([Who can call a function](#who-can-call-a-function-and-what-it-gets)).

Known limits of what is built (the two stops below were measured on a lab, the others were not):

- Scaling on load has not run on a cluster, and `concurrency` is not enforced per instance.
- Record and cluster can differ for up to a minute after two writers raced in opposite directions, until the
  deploy sync runs.
- Instances the cluster cannot place **beside a ready one** are billed for one to two minutes, until the deploy
  sync takes them off the count.
- A deployment, a scale-down or a delete stops an instance 3 s after it is told to (`DrainSeconds`, a `preStop`
  sleep), and the process then gets SIGTERM and 10 s more. A request still running at the SIGTERM is cut unless the
  process finishes it within those 10 s; a server that exits at once on SIGTERM cuts it at once. On a lab
  (v0.13.0-rc.2) each rollout of a single-instance function cut one request of 3 s.
- A `sandbox-proxy` replica that stops ends the requests it still holds about 125 s after its pod's delete (5 s of
  `preStop`, then `DRAIN_TIMEOUT` 120 s; [managed-sandbox.md §4.1](managed-sandbox.md#41-sandbox-proxy)).
- A proxy replica that is killed loses up to one report period of activity.
- After a gap, a replica whose first report takes longer than one reaper period to arrive can lose a serving
  function to the idle rule: it is woken again by the next request.

## Upgrading and rolling back

Nothing changes for an installation that upgrades: four empty collections (`functions`,
`function_deployments`, `function_hosts`, `function_proxies`) and their indexes are created at start, and two
scheduler jobs run that find nothing to do. From 0.15.0 a host record of an earlier release (the whole host, its
function and its project) becomes its first label and its date at start; the label stays taken. A managed platform's move to the BOM of 0.13.0 brings the sandbox
chart with the function objects and switches nothing on
([managed-services.md](managed-services.md#functions-on-the-sandbox-machines), "The upgrade that brings the
chart"). No `FUNCTION` row exists until an operator has ticked Functions in the install settings, applied, and
switched the provider's block on.

**Before a portal is rolled back to a release without functions, once functions exist:** switch the functions
block of every sandbox provider off and wait until no function runs (one run of the reaper, 15 seconds; `GET`
of a function shows `instances: 0`). For a suspended function that `0` is its record, not the cluster's count:
read its Deployment in the namespace `fn-<project>`, which is at 0 replicas when nothing runs. The older portal
has no reaper and no deploy sync: an instance left running would run without end, unbilled and unstopped, and a
project that holds a `FUNCTION` row could not finish its deletion there. Roll forward again, switch the block on,
and the functions run as before.
