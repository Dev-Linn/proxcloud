# Managed object storage

Object storage for tenants, on the managed platform: a bucket and S3 access keys per project, served over S3 at
`s3.<site domain>` through the platform's services gateway. This page says what an operator switches on, what
tenants get, the admin path, the store the platform keeps for itself, its capacity, its limits, how a site moves to
it from a release without it, and what the research read at the pinned RustFS.

**State of this page.** The store block, the certificate modes and the run path are in this build
(`internal/platformlife/objectstore_run.go`, `objectstore_tls.go`), and the shipped bill of materials declares the
store components: `objectstore` and `objectstore-internal` (the `rustfs` chart 1.0.7, pinned to its upstream
repository and index digest and listed in `deploy/platform/charts-mirror.yaml`, with the RustFS server image
`ghcr.io/rustfs/rustfs:1.0.7@sha256:69bd3c4d8d79b74723bfd68c9fbd9085155d4d4b44a5a136d87502f3075cc68c` pinned by
`images.rustfs`) and `services-gateway` (the `proxcloud-services-gateway` chart;
`deploy/platform/platform-bom.yaml` has its version). They belong to the `objectstore` feature, so a platform whose settings do not enable `spec.objectStore` renders none of them. Nothing here has run
on a lab yet; what was verified is unit, render and runner tests only.

## What an operator enables

One block of the installation settings, `spec.objectStore`, off by default. The admin page's form sends the fields
below; `adminSources`, `caCert` and `host` exist for the API (`docs/api.md`).

| Field | Meaning |
|---|---|
| `enabled` | Switches the pair on. Both RustFS stores and the services gateway render only while it is true. |
| `tenantSizeGiB` | Size of the tenant store's data claim, 1 to 65536 GiB. Holds the customers' buckets and objects; not a place for backups. |
| `internalCapacityGiB` | Size of the internal store's data claim, 1 to 65536 GiB, explicit (no default). Holds the platform's own buckets. |
| `storageProfile` | `std` only. The claims are on the platform cluster's `std` StorageClass, checked against the boot storage (ext4, WaitForFirstConsumer, Delete, expansion). |
| `gatewayIP` | The IPv4 address of the gateway, from the platform's MetalLB pool, held by nothing else: it cannot be changed once a run built the stores. A save refuses ArgoCD's and sandbox-proxy's address. The Check row `object-store-address` fails while another LoadBalancer Service of the platform cluster has it, and a run stops before it creates the stores. The tenant frontend (443) and the admin frontend (9443, 9444) share it. |
| `tlsSecretRef` | Optional name of the gateway's TLS Secret; empty uses the fixed `s3-gateway-tls`. Never a store's `-root` Secret. |
| `host` | `s3.<site domain>`, path-style. DNS must point it at `gatewayIP`, both for tenants and for the portal: the portal calls the admin ports by this name (`https://s3.<site>:9443` and `:9444`), so the resolver of the host that runs the ProxCloud API must answer it too. |
| `pathStyle` | Must be `true` in this release. |
| `adminSources` | CIDRs that may reach the admin ports 9443 and 9444; empty = `spec.seed.apiSources`. Refused when malformed or when they overlap the tenant pool, a sandbox network or a public network. |
| `caCert` | Optional PEM bundle the portal verifies the gateway certificate against when it is not from a public CA (written to the `rustfs` provider row as `config.caCert`). |
| `tls` | The gateway's certificate source: `mode`, and `acmeEmail` for the ACME mode (below). |

Installation saves reject newly enabled settings with invalid claim sizes or a storage profile other than `std`,
also when a save enables a block on an installation that had none. An otherwise valid API `PUT` that edits other
fields or only `tls` can retain invalid claim settings from an earlier release. The console may block submission
when editing TLS on such a block. New applies stop at validation ([Upgrade](#upgrade)).

**Before a run built the stores** the saved block is only a setting: a save may change every field, switch it off with
`{"enabled": false}`, or take it back by leaving `spec.objectStore` out, without an approval, and enable it again
later. It counts as built once anything shows that a run built a store, or may have: a claim journal (even an empty
one), a store component or volume in the status, `status.storeBootstrapDone`, `status.objectStore`, the object storage
provider, or the stores' root credentials, which a run seals when it reaches the stage that creates the stores
(`workload-platform`). The installation then answers what holds the block in `objectStoreHeldBy`. Only a Remove takes
the root credentials away, so a run that was refused at the claims also keeps the block: repair the cause and apply.

**A built block keeps its settings**: a save may change only `tls`, and every other diff answers `409
object_store_preserved` with what holds it. So does a save that leaves the block out: send the block as you read it.
Sizes cannot be changed or shrunk on a built pair. Switching the block off is a
separate, approved step, and so is a Remove of the installation: the API takes `deleteData: "delete the data"` after the operator's own backup
([managed-services.md](managed-services.md#optional-stateful-components-feature-selection-and-the-delete-data-approval)).

## The gateway certificate

The gateway serves TLS for the exact host `s3.<site domain>`, also as SNI; a certificate must cover that host,
not a bare site domain. `spec.objectStore.tls.mode` picks where it comes from:

- **`internal`** (default; absent or empty mode is internal): the platform mints its own CA (`s3-ca`, ten years) and
  a serving certificate for `s3.<site>`; the CA certificate is exposed in `status.objectStore.tlsCa`/`tlsCaSum`
  and downloadable at `GET /api/v1/admin/platform/installations/{id}/object-store-ca`. Every client of
  `https://s3.<site>` must trust that CA in this mode: tenants' SDKs from the downloaded file, and the portal's
  own admin calls from `spec.objectStore.caCert` (or the installation's CA, which the portal holds). Returning
  to `internal` after another mode mints a new CA, and clients that pinned the old one must import the new one.
- **`upload`**: the operator uploads a certificate and key under Certificates (`PUT
  …/installations/{id}/certificates/s3-gateway`). The first certificate must name `s3.<site>` itself (or a
  wildcard `*.<site>` that covers it), be in date, and not be a CA. Leaving `upload` keeps the stored certificate;
  it is re-checked at every apply and an expired one stops the run. A trusted certificate needs a chain a client
  verifies against its own roots (or an explicitly trusted intermediate); the gateway does not serve a root of
  its own in this mode.
- **`acme-dns-cloudflare`**: Let's Encrypt by DNS-01 through the platform's cert-manager. The operator gives the
  ACME account's contact email (`tls.acmeEmail`) and a Cloudflare API token through `PUT …/store-acme-token`
  (write-only, sealed). The site's public DNS must carry the Cloudflare zone and `s3.<site>` must point at
  `gatewayIP`; DNS-01 works on a private address with no port 80, because Let's Encrypt only reads the TXT record
  through the token. A trusted certificate here needs a public DNS name inside a Cloudflare zone the token may
  edit; `acme-http` is refused.

Changing only `tls` on an enabled block is allowed; the run reloads the gateway's certificate in place. Two Check
rows report it, warn-only: `object-store-tls` (mode and state) and `object-store-tls-acme` (a DNS-01 failure's
reason) ([managed-services.md](managed-services.md#optional-stateful-components-feature-selection-and-the-delete-data-approval)).

## What tenants get

The run registers a `rustfs` object-store provider named `<installation> Object Storage`, with `s3Endpoint`
`https://s3.<site>` and `adminApiUrl` `https://s3.<site>:9443`, and attaches it to projects per
`spec.tenants.attach`, also when object storage is enabled on a platform that already runs. The choice is applied to
this provider once and recorded apart (`status.objectStoreAttach`), so the other providers are not attached again. The provider's
`config.region` is `us-east-1`, the region S3 requests are signed with. Its place, and the switch `object-store` on the
Services tab, are under the region key of the Proxmox provider (`config.regions`, `config.services`).

- **Endpoint**: `https://s3.<site>` (or `<gatewayIP>` where DNS is local). **Path-style only** in this release:
  `https://s3.<site>/<bucket>/<key>`. Working settings for the AWS CLI, boto3 and rclone are in the customer guide
  (`web/client/src/docs/content/guides/object-storage.md`); [Clients](#clients) says what was tested. Virtual-host
  style (`<bucket>.s3.<site>`) is not offered: it needs a wildcard DNS record and certificate for `*.s3.<site>`, which research left for later.
- **Buckets**: created and deleted on the console's page or through the API and MCP
  (`list_buckets`, `create_bucket`, `delete_bucket`); each belongs to one project's policy. The project policy
  denies `s3:CreateBucket` and `s3:DeleteBucket`.
- **Keys**: per project an IAM user with a generated key pair; extra keys are users with no identity policy,
  granted only by a bucket policy; rotation gives a new secret with the access key unchanged (`create_s3_key`
  makes a key, `list_s3_keys` lists the extra keys without their secrets, `delete_s3_key` deletes one). The tenant store's root key is never given to a tenant.
- **Quotas**: a project quota (sum of bucket quotas, enforced by the API) and a per-bucket HARD quota, bytes only
  (objects are not counted). The store enforces a bucket quota fail-open for a few seconds after a bucket is
  created and it is never a billing guarantee; see `docs/cloud-integration.md`.
- **Usage and billing**: the services sync runs every 15 minutes and reads the size of every bucket. A run can fail or
  end at its time limit, and the store's usage scanner is delayed; until a size is read the last one stays. The sync
  does not write to the store: the name of a bucket deleted past the portal stays in the project's policy until a bucket
  of that name is created through the portal. One made by hand with the root key before that is open to this project. A bucket
  bills on `size_gb` (used, rounded up to whole GB) at 0.0000274 per GB-hour (0.02 per GB-month), storage only.

### Clients

From gateway chart 0.3.2 the current AWS CLIs and SDKs upload with their default settings. They send a PUT chunked, with
a checksum after the data and no `Content-Length`. **Up to chart 0.3.1 (ProxCloud `v0.16.0` and `v0.16.1`) the gateway
refuses these uploads with an HTML 400**, which the AWS CLI prints as `An error occurred () when calling the PutObject
operation`. Until the platform has the new chart, customers switch the extra checksum off, which brings the
length back:

- AWS CLI and SDKs: the environment variable `AWS_REQUEST_CHECKSUM_CALCULATION=when_required`, or
  `request_checksum_calculation = when_required` in the profile of `~/.aws/config`;
- boto3 also: `Config(request_checksum_calculation="when_required")`.

The setting does no harm on the new chart, so nobody has to remove it. The chart reaches a site with the platform's BOM:
upgrading the portal alone changes nothing ([Upgrade](#upgrade)).

Tried by hand on 2026-12-22 against chart 0.3.2 and RustFS 1.0.7, with files of 0 bytes, 6 bytes, 20 MiB and 150 MiB:

| Client | Result |
|---|---|
| AWS CLI 2.36.26 and 2.44.6 | Works with default settings: `s3 cp` of files and of a pipe, `s3 sync`, `s3api put-object`, `upload-part`. On chart 0.3.1 `s3api put-object` fails in both, `upload-part` and `s3 cp -` in 2.44.6 (not tried in 2.36.26), and `s3 cp` of a file in 2.36.26 |
| boto3 1.45.6 | Works with default settings; CI runs it |
| rclone 1.76.1 | Works with `provider = Other` and `upload_cutoff = 50M`. Without the second, a file between 64 and 200 MiB goes in one request and gets 413; `provider = AWS` uses virtual-host names, which do not resolve |
| s3cmd 2.4.0 | Works with `host_bucket` set to the plain host name |
| MinIO client (`mc`, built from source) | `cp` and `put` work; `mc pipe` needs `--part-size 16MiB`, its default part is larger than a request may be |

The store checks each upload: RustFS 1.0.7 compares the checksum a client sends with the data and answers 400
`BadDigest` when they differ, and `IncompleteBody` when the size is not the declared one. Neither stores an object.

**`aws:SourceIp`.** RustFS reads the client address from the rightmost `X-Forwarded-For` entry, which the gateway
sets to the TCP peer it saw: the tenant's address when nothing translates it, the Proxmox node's or the site
router's NAT address when something does (as with database `allowedCidrs`, [managed-dbaas.md](managed-dbaas.md)).
A bucket policy with an `aws:SourceIp` condition therefore sees that address, not the tenant's VM. Do not rely on
it as identity; the project keys and bucket policies are the boundary.

## The admin path

The same gateway carries the RustFS admin API (`/rustfs/admin/v3`, an S3 route, also on the S3 listener's port
9000 in-cluster) on two TLS ports: **9443** to the tenant store and **9444** to the internal store, both requiring
the same certificate and SNI as `s3.<site>`. They are restricted to `adminSources` (default the seed's API
sources) at two layers: the admin Service's `loadBalancerSourceRanges` (MetalLB shares `gatewayIP` with the tenant
frontend) and HAProxy's source ACL. Tenants never reach them; the tenant frontend (443) refuses the admin paths.
The portal uses 9443 for the `rustfs` provider row's admin calls and 9444 for the internal store's bootstrap, with
the root keys it generated and sealed.

The two store namespaces each carry an ingress fence (Cilium), admitting port 9000 only from the admin sources,
the host (readiness probes) and the gateway namespace; the internal store additionally admits namespaces labelled
`proxcloud.io/platform-role: dbaas`. This fence is load-bearing: RustFS trusts any internal peer's forwarded
address, so a store reached directly in-cluster would accept a caller's own client IP.

## Network and DNS

The gateway is one IPv4 address (`gatewayIP`) from the platform network's load balancer range, answering on
three TLS ports for the exact name `s3.<site>`: 443 to the tenant store, 9443 to the tenant store's admin API
and 9444 to the internal store's admin API. All three require the same certificate and SNI `s3.<site>`; the
Host header is `s3.<site>` (or `s3.<site>:443`) on 443 and `s3.<site>:9443` or `s3.<site>:9444` on the admin
ports. A request by the bare address, or with another name, fails.

**The DNS record.** One `A` record `s3.<site>` pointing at `gatewayIP`; no wildcard is needed (`*.s3.<site>` is
not offered, path-style only). Two kinds of clients must get an answer:

- customers' clients, from tenant networks; and
- the resolver of the host or pod that runs the ProxCloud API: the portal calls the gateway by this name on
  all three ports and verifies the certificate for it.

**From the portal to the gateway.** Allow outbound TCP from the API host to `gatewayIP`:

| Port | Path | What the portal uses it for |
|---|---|---|
| 443 | Tenant S3, `https://s3.<site>` | The S3 leg of the `rustfs` provider row's live connection check when the row is created (a `ListBuckets` with the store's root key), and the console's object reads and writes with a project's keys. |
| 9443 | Tenant store admin, `https://s3.<site>:9443` (`/rustfs/admin/v3`) | The row check's admin leg; root-keyed bucket create, delete and versioning, quotas, IAM users, keys and bucket policies, and the usage read the bucket sync uses (the provider row's `adminApiUrl`). |
| 9444 | Internal store admin, `https://s3.<site>:9444` (`/rustfs/admin/v3`) | The register stage's bootstrap check (`client.CheckRustFS`, recorded as `status.storeBootstrapDone`), and each project's backup bucket and limited user when a project's first database needs a backup. |

The source address the gateway sees must be in `spec.objectStore.adminSources` (one to 16 IPv4 CIDRs narrower
than `/0`; empty uses `spec.seed.apiSources`, which already has to include the address the portal reaches the
seed from). If something translates the portal's address on the way to the platform network, list the
translated address; on Compose the container usually leaves with the host's address. The admin Service's
`loadBalancerSourceRanges` drops other sources, and HAProxy's `src` ACL answers them `403`. `adminSources` may
overlap no tenant pool, sandbox network or public network; the Check row `object-store-admin-sources` fails when
one does. The route is the same one the API host already needs to the platform network (the seed and the
cluster's API on 6443); only the name and the ports 443, 9443 and 9444 are new.

**From customers' clients.** A customer's S3 client needs the DNS record for `s3.<site>` and TCP 443 only, from
a tenant network (which may reach the load balancer range). It never needs 9443 or 9444: tenants are not in the
admin sources, and the 443 frontend refuses the admin paths and the reserved first path components. In
`internal` mode the client trusts the downloaded CA; in the other modes the certificate must cover `s3.<site>`
([the gateway certificate](#the-gateway-certificate)).

**What the Check rows show.** `object-store-admin` and `object-store-tls` are warnings, never failures: a
missing path does not fail a check, and none of the object-store rows opens a connection to the gateway.

- `object-store-admin` is `warn` with "The admin frontend has not answered yet: the portal has not reached it
  with the root credential at s3.<site>." until a run recorded `status.storeBootstrapDone` from a successful
  9444 check; it also warns when the internal store's root-credential Secret is missing. It reads the cluster
  and the recorded status only, so a warning that stays after an install points at the DNS record, the route or
  `adminSources`.
- `object-store-tls` is warn-only, like `certificates`, and reads the gateway's certificate state in the
  platform cluster: in `internal` mode the `Certificate s3-gateway` and CA Secret `s3-ca` in the gateway
  namespace, with the CA sha256 sum and a warning within 30 days of the serving certificate's expiry; in
  `upload` mode the stored uploaded certificate (none stored, expiring or expired); in `acme-dns-cloudflare`
  mode it states the mode, while `object-store-tls-acme` reads the ACME `Certificate s3-gateway` and prints a
  solver failure's reason verbatim (pointing at `kubectl describe challenge -n <gateway namespace>` when
  empty). That solver failure is about the DNS-01 challenge and the Cloudflare token, not the `s3.<site>` `A`
  record. A blocked admin path leaves the row as it was, possibly `ok`.
- `object-store-admin-sources` is `fail` when an `adminSources` CIDR overlaps a tenant pool, a sandbox network
  or a public network.

**The error when the admin ports are blocked.** In stage 10 (`register`, 5-minute limit), the run first proves
the internal store's admin path on `https://s3.<site>:9444` with the root key (until
`status.storeBootstrapDone` is recorded), then creates or adopts the `rustfs` provider; creating the row runs
its live check against `https://s3.<site>` (443) and `https://s3.<site>:9443`. A call that fails
does not end the run at once: the stage stays waiting with code `component_unhealthy` and one of these messages,
which carries the client error:

- "The internal store's admin frontend is not reachable with the root credential: …" for the 9444 check, which
  signs an S3 `ListBuckets` with the root key on `https://s3.<site>:9444` and then reads the admin API there.
  The client error is, for example, `Admin API https://s3.<site>:9444/rustfs/admin/v3: object store admin GET
  /list-canned-policies: 403 …` (a source the admin Service or HAProxy refused), an `S3 endpoint
  https://s3.<site>:9444: …` or `x509: …` TLS error (the certificate or SNI of `s3.<site>`), or a dial error:
  `no such host` for a missing DNS record, `connection refused` or a timeout when a firewall or the admin
  Service's `loadBalancerSourceRanges` drops the port.
- "The object store provider could not be checked yet: object store connection check failed: Object store check
  failed: …" for the provider row's check. Its error names `S3 endpoint https://s3.<site>` (443) or `Admin API
  https://s3.<site>:9443/rustfs/admin/v3` (the admin leg).

If the stage's time limit passes, the run fails with code `component_unhealthy` and "The stage did not finish
before its deadline. …" plus the last message above (`register_timeout` only when the stage had no code yet).
Fix the DNS record, the route, the firewall or `adminSources`, then **Retry**: the checks are idempotent and the
bootstrap check is skipped once `status.storeBootstrapDone` is recorded. After an install, **Test connection** on
the provider's Connection tab runs the same check on the stored row and answers `400 Object store check failed:
…`; creating a row, or changing its connection (endpoints, region or keys), runs it too.

## The internal store and platform backups

A second RustFS instance, `objectstore-internal`, holds the platform's own data; it has no gateway address, DNS
name or certificate of its own and is reachable only in-cluster, through the admin port for the portal and the
fence for the database namespaces. The run creates no bucket on it and mints no shared user: each project gets its
own versioned backup bucket `cnpg-backups-<projectId>` and one limited user `cnpg-backup-<projectId>`, created by
the portal when the project's first database needs a backup, whose policy allows that bucket only (no shared
prefix) and denies bucket create/delete and bucket-configuration writes. Backups land under
`<databaseId>/` in the project's bucket, and the portal writes that pair (never the root key) into the database's
backup Secret in the project's namespace. The database provider row holds the internal store's admin key, sealed,
to create those buckets and users ([managed-dbaas.md](managed-dbaas.md#backups-and-restore)); a shared `cnpg-backups`
bucket created by an earlier platform candidate is left unused. Enabling object storage on a running platform
wires no existing database: new databases of an engine with backups have them from their creation, and the owner of an older one
turns them on, which can restart it
([managed-dbaas.md](managed-dbaas.md#backups-and-restore)). An installer-registered provider (an operator store)
is unchanged and keeps its own `cnpg-backups` bucket and `backups` prefix.

## Capacity on the system group

Both RustFS stores are single-pod standalone instances on the platform's `system` node group: one Deployment each
on one proxmox-csi data claim, request 250m CPU and 512 MiB memory, memory limit 2 GiB, no toleration (the group
is untainted and the pods carry its node selector). On top of them the group runs ArgoCD, cert-manager, the
database and cluster controllers, MetalLB and the sandbox proxy when shared sandboxes are on.

- The Check row `capacity` counts each selected optional stateful component as 512 MiB on every `system` node.
- The Check row `object-store-space` requires the pair's whole data claims (`tenantSizeGiB` + `internalCapacityGiB`)
  to fit each system node's boot store with 15 % kept free, with the `std` StorageClass matching the boot storage.
  It is omitted once the run has recorded store inventory.
- Research measured the `homelab` system machine (2 cores, 4 GiB, one machine) with almost 2 GiB of working set
  before any store, and did not find room for two RustFS pods with headroom. A homelab site that enables the store
  should grow its `system` machine first. A machine size change is its own apply **before** an upgrade: edited
  together with an upgrade it fails `unexpected_rollout` ([managed-services.md](managed-services.md#upgrade-between-boms)).

## No copy outside the host

**There is no replica of either store off this platform's storage.** Both stores are kept on the platform's own
Proxmox storage through proxmox-csi: if that storage is lost, so are they. The Check row `object-store-copy` is
always a warning that says so. Keep a copy elsewhere (a backup to another S3 endpoint or a mirror job) if the
data matters; off-host copy is a later decision. Database backups land on the internal store, which is on the same
host storage.

## Limits

- **Single node, no replication.** Each store is one RustFS process on one claim; there is no distributed erasure
  set, no second replica, and no failover inside the store. A RustFS pod restart keeps the objects (the claim
  survives); a node or storage loss loses them.
- **Path-style only**, one hostname `s3.<site>`; no virtual-host buckets, no website hosting.
- **No console, no FTP/FTPS/SFTP/WebDAV.** The console is off; the 1.0.7 build compiles FTPS and WebDAV in, and
  the run switches them off by environment, with the ingress fence denying every port but 9000.
- **Gateway limits.** One request body of at most 64 MiB (each multipart part included), 100 requests per second
  per source IPv4 per gateway replica, 60 s client and server timeouts, HTTP/1.1 only, no `Upgrade`; the admin paths
  and ambiguous paths (dot segments, encoded slashes, backslashes) are refused. Keys with repeated or leading
  slashes are normalised by the store. A chunked upload is taken only with a declared size, which the store
  enforces ([the chart's README](../deploy/charts/proxcloud-services-gateway/README.md#chunked-uploads)). From chart
  0.3.2 a refusal is an S3 error with a message; before, it was an HTML page.
- **Quota is fail-open** for a short window after a bucket is created and is not a billing guarantee.
- **Settings cannot change on a built pair** except the certificate source; the two claims cannot be enlarged.
  Invalid claim settings an earlier release stored stop new applies at validation ([Upgrade](#upgrade)).
- **Single site.** The provider is the installation's own gateway; no cross-site replication.

## Upgrade

Sites moving from a release whose BOM has no object storage (any release before the one that pins the RustFS
components and services gateway) need no action on the upgrade itself: object storage is off by default, the
shipped BOM renders nothing for it, and an installation without a stored `spec.objectStore` block continues with
none.

- **Enabling on an upgraded site**: upgrade to the BOM that declares the store components, make sure the `system`
  group has room (grow the machines as its own apply **first**; see Capacity), then switch the block on and apply.
  An enabled block on a BOM without the components is refused, and so is any diff of a built block but `tls`.
  `v0.16.0` itself refuses this apply on every platform that already runs (`object_store_preserved`, in stage
  `workload-platform`); a later release does not. Upgrade the portal, then apply again. The plan shows the first
  enable as the change `object-store`. The apply stops, with nothing created, at a volume that is bound to or was
  released by a store namespace, or that has no owner and the class `std`; other volumes, NFS and hostPath ones
  included, do not matter. The Check row `object-store-claims` says so before the apply, by the same rule: it fails and
  names the claims and volumes in the way, it also fails while the volumes of an installed platform cannot be read, and
  it is gone once a run sent the claims. Delete a volume it names only when nothing needs its data, or take the setting
  back.
- **Enabled too early**: upgrading the portal does not move the platform, and the API saves an enabled pair also while
  the platform is still on a BOM without the stores (`status.bom` before `0.16.0`). The console no longer offers the
  switch there; the form of `v0.16.0` did. On such a platform the Check row `object-store` fails ("The BOM declares no
  object store route"), and with it every apply, Retry and upgrade, because the check reads the installed BOM. A run
  started through the API then marks the platform failed; what runs on it keeps running. The console switches these
  buttons off and says why. No store was built, so no data is at stake and the setting can be taken back: switch the stores off in step 1 of the
  page and save, or save through the API without `spec.objectStore`. Then upgrade the platform, enable the stores again
  and apply. In `v0.16.0` this could not be undone.
- **Upgrades with the store on**: the BOM moves the RustFS chart/image and the gateway chart like any other
  pinned chart; the store rolls in place, one deployment per store, its data claim kept (`helm.sh/resource-policy:
  keep`). A new gateway chart replaces the two gateway pods one after the other, with the address, the
  certificate and the stores unchanged; a transfer that runs longer than the pod's 30 s to stop is cut, and the client
  repeats it. An upgrade never moves the certificates or re-creates the claims; a mode change is its own apply. A
  second-major RustFS on-disk change would need a step down path its release notes state; read them before moving
  the pin.
- **Invalid claim settings from an earlier release**: an enabled block whose `tenantSizeGiB` or
  `internalCapacityGiB` is outside 1 to 65536 GiB, or whose `storageProfile` is not `std`. The portal upgrade keeps
  it as stored. Otherwise valid API `PUT` requests can still save unrelated changes or edit only `tls`; the console
  may block TLS edits on an invalid block. Apply preflight names each invalid field, and new applies stop at
  validation, including certificate changes and upgrades (including the seed part). A resumed run that already
  passed validation does not repeat that stage. A save corrects them as long as no run built the stores; on a built
  pair they cannot be corrected. Before upgrading the portal, read `spec.objectStore`
  (`GET /api/v1/admin/platform/installations/{id}`); if stores were built with such settings, contact the maintainers
  before you upgrade.
- **In the operator console** (**Managed services**), an installation with the pair enabled is installed, applied and
  upgraded like any other, once the platform is on a BOM with the stores. `v0.16.0` switched off its **Apply this
  release**, **Retry**, upgrade and **Remove managed services** whatever the server said; a later release follows the
  server's plan. The server still refuses an apply
  with `object_store_preserved` when the creation of a store's claim was not confirmed, or when stores are recorded
  that the settings no longer enable; the page then shows why.
- **Removing** deletes both stores with their data. The console asks for the typed approval `delete the data` next to
  the installation's name whenever a store is recorded or the last run failed with `object_store_preserved`, and
  sends it as `deleteData`; the API takes the same field. Make a copy of your own first. The run
  deletes the recorded volumes with the CSI token.
  Without it the server refuses the Remove. **`v0.16.0` does not refuse a Remove of a completed pair**: it deletes both
  stores' disks without asking. Upgrade the portal before you use Remove on such a site. A Remove that `v0.16.0`
  started and the new portal resumes stops with `object_store_preserved`; what it already deleted is gone.
- **Switching off** without a Remove is an API step: a save with `deleteData: "delete the data"` turns the block to
  `{"enabled": false}`, and an apply with the same approval deletes the store Applications and the recorded volumes.
  Object storage cannot be enabled again on that platform.
- **Sites that used the installer's object store** are a different path: the installer pins its own RustFS VM
  (`45-object-store.yml`, 1.0.4); the platform's store is a separate instance and does not adopt it.

## Advisories at the pin

When 1.0.7 was pinned, none of the project's 44 GitHub advisories affected it: each range ended at or before 1.0.1.
**That changed on 2026-12-21**: upstream published nine more, and all nine cover 1.0.7. The fixes are in RustFS 1.1.0;
this release still pins 1.0.7, and a later one moves it. Two of the nine bear on what this product uses:

- [GHSA-5w3q-7xwp-p66h](https://github.com/rustfs/rustfs/security/advisories/GHSA-5w3q-7xwp-p66h) (high, versions up to
  1.0.7): a bucket policy can grant what an identity policy explicitly denies. The product's project and backup users
  have such denies, for example on creating and deleting buckets, so do not rely on them against a bucket policy.
- [GHSA-f2x7-m8gh-p9q7](https://github.com/rustfs/rustfs/security/advisories/GHSA-f2x7-m8gh-p9q7) (moderate, 1.0.0 to
  1.0.7): the staged parts of a multipart upload can take more space than the bucket's quota allows. Watch the free
  space of the tenants' store.

Both ranges also cover the installer's own RustFS 1.0.4. The other seven are about the second object API next to S3, remote storage tiers,
legal holds, policy variables, table credentials, the recovery of an interrupted delete and the Console; the product
configures no storage tier and keeps the Console off, and the effect of the others here was not tested.

Two things outside the advisories bear on the design: the default build compiles FTPS/WebDAV code in,
switched off by environment and fenced on the network as above (they stay off unless enabled), and the binary
accepts legacy SigV2 and normalises repeated slashes — the gateway's ACLs refuse ambiguous paths and RustFS simple
mode reads only the gateway's single forwarded address. Most historical advisories were IAM policy-evaluation
bypasses, which is why the tenants' store and the platform's own store are separate instances.
