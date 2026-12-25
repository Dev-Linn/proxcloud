# Configuration

How the ProxCloud API (`proxcloud-api`) is configured, for contributors and operators.
The source of truth is `internal/config/config.go` (plus a few subsystems that read
their own env, noted below). Deployment wiring lives in `deploy/charts/proxcloud`.

## Sources and precedence

Configuration is a **config file overlaid by environment variables**, and
**env always wins over the file**.

- **Config file:** `application.yml`, loaded from `/opt/proxcloud/api/application.yml`
  by default. Override the path with `PROXCLOUD_CONFIG_FILE`. If the file is absent,
  the service runs on env + defaults alone.
- **Environment variables:** injected by the deployment (secrets, connection
  strings, toggles). Any env key listed below takes priority over its file key.

The Helm chart mounts a rendered `application.yml` (from `values.yaml`) at the
default path and injects the secret/connection env vars into the pod
(`deploy/charts/proxcloud/templates/api/configmap.yaml` and `deploy/charts/proxcloud/templates/api/deployment.yaml`).

Required config is validated at startup (`Config.Validate`): the service refuses
to start without `PROXCLOUD_DB_URL` pointing at a **writable primary**. RabbitMQ
is no longer required. A true legacy fanout flag is a startup **migration error**;
follow [the cutover runbook](postgres-jobs-migration.md) before clearing it.

## Configuration reference

Legend: **env** = environment variable, **file** = `application.yml` key, **helm**
= `values.yaml` path.

### Server

| Concern | env | file | helm | Default | Meaning |
|---------|-----|------|------|---------|---------|
| API port | — | `server.port` | fixed `8080` | `8080` | Public API listener. |
| Management port | — | `management.server.port` | fixed `8081` | `8081` | Health probes; also the unauthenticated debug triggers when `PROXCLOUD_JOBS_DEBUG_TRIGGERS` is on. |
| Log level | — | `logging.level.root` | through `api.applicationYml` | `INFO` | Root log level. |
| CORS origins | `PROXCLOUD_CORS_ALLOWED_ORIGINS` | — | `api.corsAllowedOrigins` | the origins of the UI and admin self URLs | Extra browser origins allowed to call the API (comma list), on top of the two consoles. |
| Request body cap | `PROXCLOUD_SERVER_MAX_BODY_BYTES` | — (env only) | through `api.extraEnv` | `1048576` (1 MiB) | The most a request body may hold on every route that has no cap of its own; `0` = no cap. A larger body is answered `413`. The routes with their own bound are listed below. |
| Write rate | `PROXCLOUD_SERVER_WRITE_RATE_PER_MINUTE`, `PROXCLOUD_SERVER_WRITE_BURST` | — (env only) | through `api.extraEnv` | `600`, `300` | One principal's mutating requests (`POST`, `PUT`, `PATCH`, `DELETE`) on one API pod: a bucket of `BURST` requests that refills at `RATE` a minute. Past it the answer is `429` with `Retry-After`, and its message names the same seconds. `RATE=0` = no limit. |
| Shutdown delay | `PROXCLOUD_SERVER_SHUTDOWN_DELAY` | — (env only) | `api.shutdown.delaySeconds` | `5s` | How long a stopping pod stays up, already not ready, before it stops taking connections. |
| Shutdown grace | `PROXCLOUD_SERVER_SHUTDOWN_GRACE` | — (env only) | `api.shutdown.graceSeconds` | `16m` | How long a stopping pod lets the requests that run finish. A server create is not one: it builds in a durable job, which the pod cancels and lets undo what it made (seconds), and another process resumes. A rebuild, an image made from a server and a load balancer create still run inside their request for up to 15 minutes, and a rebuild cut half way can leave its server without a boot disk. |
| Update check | `PROXCLOUD_UPDATE_CHECK` | — (env only) | `api.updateCheck` | `on` | Asks the project for the newest version at the first start and then once a day, which lets it count installations: `on`, `log` (print the request, send nothing) or `off`. A value the API does not know is `off`. See [update-check.md](update-check.md). |
| No tracking | `DO_NOT_TRACK` | — (env only) | through `api.extraEnv` | empty | Anything but empty, `0` or `false` turns the update check off, whatever the row above says. |
| Install method | `PROXCLOUD_INSTALL_METHOD` | — (env only) | set by the chart | `unknown` | `compose` or `helm`, set by the Compose file and the chart; the update check sends it. |

**Request limits.** The body cap is applied before authentication (a signed Admin API request's body is read to
check its signature). A body that announces more than the cap gets `413`; one that announces no length is cut off
at the cap and its handler answers `400`. Routes with their own bound, and why: a bucket object upload
(`POST /api/v1/project/{id}/cloud/{resourceId}/upload-bucket-file`) is streamed to the object store and bounded by
the bucket's quota; a template build context (`PUT /e2b/templates/{id}/files/{hash}/upload`) has the handler's
2 GiB cap and the project's context budget; a bank transfer's proof
(`POST /api/v1/payment/{id}/bank-transfers/{id}/submit`) has the handler's 3 MiB cap; the operator surfaces
(`/api/v1/admin/**`, `/admin-api/v1/**`) take 16 MiB, or the configured cap when that is larger. A route added
later that reads more than the cap has to be added to `bodyLimits` in `internal/server/limits.go`.

The write rate is per principal (the authenticated user, personal access token owner or admin key), per API pod
and in memory: with N pods a principal gets up to N times the rate. Requests the gate identifies nobody on (a
payment callback, an invite link) are not limited here, and neither is the sandbox API (`/e2b`), which has its
own quotas. Two requests are a `POST` and take nothing: a call of the MCP endpoint (`/mcp`), and the resource list
(`POST /api/v1/project/{id}/resource`). The tool call inside an MCP call is counted as the API request it runs: a
tool that reads with a `GET` or the resource list takes nothing, a tool that writes takes one request of the
bucket.

- The resource list changes nothing of the caller's, but it is not free for every type: a list of
  `KUBERNETES_CLUSTER`, `DATABASE_CLUSTER` or `SANDBOX` reads the cluster and brings the project's cached rows up
  to date on each call, before it answers. This limit does not bound that refresh, and nothing else does yet.
- Every other `POST` is counted, also one that only reads. Fourteen tools that `tools/list` marks read-only take a
  request of the bucket. Ten are on an action route (`POST .../cloud/{resourceId}/action` or
  `POST .../cloud/action`): `get_database_connection`, `get_kubeconfig`, `get_sandbox_access`, `get_sandbox_logs`,
  `get_server_protection`, `list_backups`, `list_dns_records`, `list_server_snapshots`, `list_flavors` and
  `list_public_images`. Four are an operator's:
  `get_sandbox_release_gates`, `test_metrics_config`, `test_object_store` and `test_proxmox_connection`.

The limit stops one runaway script from taking the API and the
Proxmox cluster behind it away from everyone else; it is not a meter. The defaults are far above what a console
session or the SDKs send.

There is deliberately no read or write timeout on the API listener: both are per connection and would cut event
streams, console sessions, object transfers and server creates. A slow client is held to the 10 s header timeout,
the 120 s idle timeout and the body cap.

**Shutdown.** On `SIGTERM` the pod answers its readiness probe `DOWN` and waits the delay while it still serves,
so every proxy drops it first. Then it stops taking connections and lets running requests finish for up to the
grace; at the same time the scheduler stops firing, gives its running jobs 30 s, and cancels them. The chart sets
`terminationGracePeriodSeconds` to delay + grace + 30 and the Compose file sets `stop_grace_period: 17m`. Server
creates build in durable jobs: the pod cancels them and waits, within the grace, for them to undo what they made,
and the next process resumes them (see [cloud-integration.md](cloud-integration.md#a-create-that-does-not-finish)).
A rebuild, an image made from a server or a load balancer create that runs when the grace ends is cut, as any
request is; what such a cut leaves is described with each. A second signal ends the wait.


### PostgreSQL (required)

| Concern | env | file | helm | Default | Meaning |
|---------|-----|------|------|---------|---------|
| Primary DSN | `PROXCLOUD_DB_URL` | `db.url` | derived from `cnpg.*`, `postgresql.*` or `externalPostgresql.*`; Secret `db-url` | — (required) | **Writable primary**, also used for durable jobs, leases, retries and all finance. CNPG always uses `-rw`. Supply credentials through a Secret, not a committed DSN example. |
| Optional reader | `PROXCLOUD_DB_READ_URL` | `db.read-url` | optional `db-read-url` in `api.existingSecret`, `externalPostgresql.readExistingSecret` / `readSecretKey`, or explicit `cnpg.statusReadReplica` | empty → primary | **History/metrics only**; never worker/finance input or writes. A configured failed reader makes those reads fail 503, not silently fall back. |
| Pool size | `PROXCLOUD_DB_MAX_CONNS` | — (env only) | through `api.extraEnv` | `20` | The most connections the primary pool opens, per API pod. Unset: a `pool_max_conns` in the DSN, else 20. Before this setting the pool had pgx's default, the larger of 4 and the CPU count. Every pod also holds a small second pool for session locks. Keep pods × (this + 4) under the server's `max_connections`. |
| Idle time, lifetime | `PROXCLOUD_DB_MAX_CONN_IDLE_TIME`, `PROXCLOUD_DB_MAX_CONN_LIFETIME` | — (env only) | through `api.extraEnv` | `5m`, `1h` | A connection nobody used for the idle time is closed; one older than the lifetime is closed after its current use, so the pool follows a failover instead of keeping connections for the life of the process. Go durations. |

PostgreSQL is the sole primary datastore: every document kind is a
`(id text primary key, doc jsonb not null)` table (see
[data-model.md](data-model.md)). The chart builds the DSN from the CloudNativePG
cluster (`cnpg.enabled`, the default), the bitnami `postgresql` subchart, or
`externalPostgresql.*` when both are off, and injects it as env;
the credentials come from a secret (or `externalPostgresql.existingSecret`).
Documents are (de)serialized with the standard-library `encoding/json` (no ORM
or external codec) and stored verbatim in each table's `doc` jsonb column.

The optional reader is not a general read/write split. Leave it empty when no
replica exists. CNPG `statusReadReplica: false` is the default; opt-in with
`cnpg.instances >= 2` derives `-ro` only for that status reader. An existing API
Secret may omit `db-read-url` (optional key reference, primary fallback). An
explicit external reader Secret/key must exist. Seed jobs use the primary only.

### RabbitMQ (deprecated; migration retention only)

The API does not connect to RabbitMQ. Old `PROXCLOUD_RABBITMQ_{HOST,PORT,USERNAME,PASSWORD}`
/ `rabbitmq.*` file settings are ignored with a warning. Chart broker toggles
now default false and require explicit legacy-retain migration values; they do
not wire broker credentials into the API. Existing queues/PVCs are not deleted.
Protect the live broker **before** removing it from desired state, with a retained
Helm release phase and Argo pruning protection where applicable. See
[the drain/reconcile runbook](postgres-jobs-migration.md); flag false alone is
not evidence that the old queue is empty.

### Encryption (data-at-rest key)

| Concern | env | file | helm | Default | Meaning |
|---------|-----|------|------|---------|---------|
| Default key | `PROXCLOUD_ENCRYPTION_DEFAULT_KEY` | `proxcloud.encryption.default.key` (alias `default-key`) | `api.encryptionKey` (or `api.existingSecret`) | — | Key used to encrypt sensitive fields at rest. |

The chart renders `api.encryptionKey` into a Secret and injects it as
`PROXCLOUD_ENCRYPTION_DEFAULT_KEY`. It protects provider and integration secrets and the secrets of admin hmac keys, and
changing it locks all of those out: hmac key rows that no longer decrypt fail authentication until they are minted again.
Alternatively, point `api.existingSecret` at a
pre-made Secret carrying `db-url` / `encryption-key` (and `sso-client-secret` when
SSO is enabled). No broker credential or replica key is required.

### Self URLs

Used to build absolute links (mail, redirects, MCP resource metadata).

| Concern | env | file | helm | Meaning |
|---------|-----|------|------|---------|
| Base URL | `PROXCLOUD_SELF_BASE_URL` | `proxcloud.self.base-url` | `api.selfUrls.base` | Overall public base URL. |
| API base URL | `PROXCLOUD_SELF_API_BASE_URL` | `proxcloud.self.api-base-url` | `api.selfUrls.api` | Public API URL (also the MCP resource base). |
| UI base URL | `PROXCLOUD_SELF_UI_BASE_URL` | `proxcloud.self.ui-base-url` | `api.selfUrls.ui` | Customer console URL. |
| Admin base URL | `PROXCLOUD_SELF_ADMIN_BASE_URL` | `proxcloud.self.admin-base-url` | `api.selfUrls.admin` | Admin console URL. |

### OIDC realms

Three realm configs, each an issuer URI + client id, and an optional discovery URI
(where the API fetches the OIDC metadata when the public issuer is not reachable from
the pod; the token `iss` must still equal the issuer). See `docs/auth.md` for the
identity model. Empty issuer = realm disabled (tokens for it are rejected); with an
empty issuer the chart renders no env for that realm at all.

| Realm | env (issuer / client / discovery) | file | helm |
|-------|-----------------------|------|------|
| Customer (`auth.main`) | `AUTH_MAIN_OAUTH2_ISSUER_URI` / `_CLIENT_ID` / `_DISCOVERY_URI` | `auth.main.oauth2.issuer-uri` / `.client-id` / `.discovery-uri` | `auth.main.issuer`, `.clientId` (`proxcloud-ui`), `.discoveryUri` |
| Operator (`auth.admin`) | `AUTH_ADMIN_OAUTH2_ISSUER_URI` / `_CLIENT_ID` / `_DISCOVERY_URI` | `auth.admin.oauth2.issuer-uri` / `.client-id` / `.discovery-uri` | `auth.admin.issuer`, `.clientId` (`proxcloud-admin`), `.discoveryUri` |
| Admin API (`auth.admin-api`) | `AUTH_ADMIN_API_OAUTH2_ISSUER_URI` / `_CLIENT_ID` / `_DISCOVERY_URI` | `auth.admin-api.oauth2.issuer-uri` / `.client-id` / `.discovery-uri` | `auth.adminApi.issuer`, `.clientId` (`proxcloud-admin-api`), `.discoveryUri` |

The installer points `auth.main` at the Keycloak realm `proxcloud` and `auth.admin` and
`auth.admin-api` at `proxcloud-admin` (`keycloak.main_realm` / `admin_realm`); the dev
compose stack uses one realm, `proxcloud`, for all three.

The API refuses to start when the customer issuer is also the operator or Admin API
issuer: every customer account could then act as an operator
([auth.md](auth.md#realms-and-clients)). `PROXCLOUD_AUTH_ALLOW_SHARED_REALM=true`
(file: `auth.allow-shared-realm`; no helm value) starts it anyway, for a development
machine only. The root `docker-compose.yml` sets it; nothing else does.

`PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE=true` (file: `auth.mcp-require-audience`; helm: through
`api.extraEnv`) refuses a customer's sign-in token on `/mcp` that was not issued for it: neither
the audience nor the client is `proxcloud-mcp`. Off by default; such a client is then named in the
log. How a client is moved: [auth.md](auth.md#tokens-issued-for-mcp).

### Per-organization SSO

| Concern | env | helm | Default | Meaning |
|---------|-----|------|---------|---------|
| Keycloak client | `PROXCLOUD_SSO_KC_CLIENT_ID` | — | `proxcloud-idp-admin` | Service-account client the API uses to manage organizations' identity providers. |
| Client secret | `PROXCLOUD_SSO_KC_CLIENT_SECRET` | `auth.sso.clientSecret` (or `sso-client-secret` in `api.existingSecret`) | — | Its secret. The chart sets the SSO env only with `auth.sso.enabled`. |
| Realm mail | `PROXCLOUD_SSO_KC_MANAGE_MAIL` | set with `keycloakx.enabled` and `auth.sso.enabled` | `false` | `true` for the Keycloak ProxCloud installs: the API sets the portal's mail server and "Forgot password" in the customer realm ([auth.md](auth.md#per-organization-sso-guard)). Needs `manage-realm`. |
| Reserved domains | `PROXCLOUD_SSO_RESERVED_DOMAINS` | `auth.sso.reservedDomains` | — | Email domains no organization may claim (comma list); the self URL domains are always reserved. |
| Internal IdPs | `PROXCLOUD_SSO_ALLOW_INTERNAL_IDP` | `auth.sso.allowInternalIdp` | `false` | Development only: allows a customer IdP on http or a private address. |

### Cloud providers

Proxmox VE clusters, Ceph RGW stores and the managed K8s/DBaaS management
clusters are **not** configured through env. They are external-service records
created in the admin console (System → Cloud providers) or as `externalService`
documents; see [cloud-integration.md](cloud-integration.md). One related key is
read from env:

| Concern | env | file | Default | Meaning |
|---------|-----|------|---------|---------|
| Default region | `PROXCLOUD_DEFAULT_REGION` | `proxcloud.default-region` | `default` | Region stamped on a provider binding when the provider sets none (`project/bootstrap.go`), and the admin handlers' region fallback. A Proxmox provider without a region gets it written at the next start of the API, so a later change does not move it ([Several Proxmox clusters](cloud-integration.md#several-proxmox-clusters)). |
| CSI gateway address | `PROXCLOUD_CSI_GATEWAY_ADDR` | `proxcloud.csi-gateway.addr` | — (off) | Listener for tenant clusters' proxmox-csi controllers (e.g. `:8443`), see [managed-k8s.md](managed-k8s.md). Separate from `:8080` and `:8081` on purpose. |
| CSI gateway certificate | `PROXCLOUD_CSI_GATEWAY_TLS_CERT`, `PROXCLOUD_CSI_GATEWAY_TLS_KEY` | `proxcloud.csi-gateway.tls-cert`, `.tls-key` | — | PEM files. The listener serves TLS only; an address without both fails startup. Read again a minute after the last handshake, so a renewal in place needs no restart. |
| CSI gateway URL and CA | `PROXCLOUD_CSI_GATEWAY_URL`, `PROXCLOUD_CSI_GATEWAY_CA_FILE` | `proxcloud.csi-gateway.url`, `.ca-file` | — (off) | `https://<host>:<port>` as the services cluster reaches the gateway, and the PEM CA that signs its certificate. Set, new Kubernetes clusters run their proxmox-csi controller on the services cluster against the gateway; empty, they get no proxmox-csi (except on `sharedWorkers`). Required together. When the certificate file is on this replica and is not for the host of the URL, no cluster gets block volumes and the operator reads why (`gateway_certificate`), until the file is replaced: no restart is needed. Independent of the address: the replica that creates a cluster need not serve the gateway. The listener also answers `PUT /lb/v1/state`, the call of a cluster's load balancer controller ([managed-k8s.md](managed-k8s.md)). |
| Load balancer controller image | `PROXCLOUD_LB_CONTROLLER_IMAGE` | `proxcloud.csi-gateway.lb-controller-image` | — (off) | The image the load balancer controllers of managed Kubernetes clusters run: this API's own (`proxcloud-api`, which carries `cmd/lb-controller`). Set with a gateway URL, new clusters on a provider that serves the product balancer get a controller ([managed-k8s.md](managed-k8s.md)); empty, none does. Written on a cluster at its create, at "Enable load balancer controller" and at its chart bump, never by the sync. Compose sets it with `--cluster-gateway`, the installer chart with `api.csiGateway.enabled`. |
| CSI gateway self-signed certificate | `PROXCLOUD_CSI_GATEWAY_SELF_SIGNED` | `proxcloud.csi-gateway.self-signed` | `false` | `true`: on start, when the certificate file does not exist, the API writes an ECDSA P-256 key and a self-signed certificate (ten years, SAN = the host of the URL) to the two files, and the certificate is the CA (`CA_FILE` defaults to the certificate). When both files exist and the certificate does not cover the host of the URL (the address changed), the same key signs a new one for the earlier hosts and this one, and the file becomes that certificate followed by the first, which the clusters go on trusting (from v0.17.0; before, the old one stayed). A pair the API did not make is left as it is, with a warning in the log. A certificate without its key stops the start. Needs the URL and both paths. For a site with no certificate of its own: Docker Compose sets it with `--cluster-gateway`. Keep the files: the clusters trust that certificate. |

In Helm the gateway rows come from `api.csiGateway.*`: `enabled` sets the address from
`port` (default `8443`), `url` the URL (empty: made from `service.loadBalancerIP` and `port`), and the certificate, key and CA are a cert-manager
certificate the chart mounts; `service.*` and `allowedCIDRs` expose the port to the
services cluster's nodes only.

The gateway's PVE token is per compute provider: `config.csiGatewayTokenId` and `secret.csiGatewaySecret` on the Proxmox
provider ([proxmox-permissions.md](proxmox-permissions.md#the-csi-gateway-token)). The portal makes it: the first install
of managed services, or `POST /api/v1/admin/service/{id}/block-volumes` (**Turn on block volumes** on the provider's
page). Without them the gateway answers its clusters with an error, and new clusters get no block volumes. The two are
one value: a provider update that names `csiGatewayTokenId` without a `csiGatewaySecret` beside it leaves both as they
are, and an empty `csiGatewayTokenId` clears both.

### Scheduled jobs (billing / metrics crons)

The **scheduler and debug triggers are off by default**: a fresh deploy creates
no timed billing work. Durable workers nevertheless start on every API pod and
finish **already-enqueued** work. These are producer/route gates, not a queue
pause, and there is no `QUEUE_ENABLED` setting.

| Concern | env | file | Default | Meaning |
|---------|-----|------|---------|---------|
| Scheduler | `PROXCLOUD_JOBS_SCHEDULER_ENABLED` | `proxcloud.jobs.scheduler-enabled` | `false` | Auto-start the charge/metrics crons (charges bills on a timer). |
| Maintenance jobs | `PROXCLOUD_JOBS_MAINTENANCE_ENABLED` | `proxcloud.jobs.maintenance-enabled` | `true` | The portal's own upkeep, with a scheduler of its own: it charges nothing and runs with the scheduler off too ([maintenance jobs](jobs-scheduling.md#maintenance-jobs)). `false` only to [start a restored database without new timed jobs](jobs-scheduling.md#maintenance-jobs); every page of the operator console then says so. Any other word refuses startup. |
| Debug triggers | `PROXCLOUD_JOBS_DEBUG_TRIGGERS` | `proxcloud.jobs.debug-triggers` | `false` | Expose the unauthenticated on-demand `POST :8081/debug/*` triggers **without** starting the crons — for deterministic, manual runs on a development or lab install. The scheduler does not expose them. |
| Worker concurrency | `PROXCLOUD_JOBS_WORKER_CONCURRENCY` | — (env only) | `2` | `1..16` bounded workers per API pod (`api.jobs.workerConcurrency`). Always active, using the writable primary. |
| Poll interval | `PROXCLOUD_JOBS_POLL_INTERVAL` | — (env only) | `1s` | Go duration, `100ms..1m` (`api.jobs.pollInterval`). |
| Lease duration | `PROXCLOUD_JOBS_LEASE_DURATION` | — (env only) | `1m` | Go duration, `10s..10m` (`api.jobs.leaseDuration`); engine uses database-time owner+epoch CAS fencing. |
| Sync project timeout | `PROXCLOUD_JOBS_SYNC_PROJECT_TIMEOUT` | — (env only) | `5m` | The most one project's pass may take in the 15-minute services sync, so a project whose provider hangs cannot use up the run for the projects after it. Go duration; `0` = no bound. |
| Legacy Rabbit fanout | `PROXCLOUD_JOBS_RABBIT_FANOUT` | `proxcloud.jobs.rabbit-fanout` | `false` | **true refuses startup**, including a true YAML setting. Stop producers, drain/reconcile and record old queue evidence before clearing. |

Storage placement is configured per Proxmox provider too, not through env. The
keys live in the provider's `config` (full shape and behaviour:
[cloud-integration.md](cloud-integration.md#storage-capabilities-and-placement)):

| Key | Set by | Default | Meaning |
|-----|--------|---------|---------|
| `storageProfiles.<slug>` | Connection tab, Storage profiles block | — | `storages` (node or `*` → storage id), optional `label`, flags `shared` / `snapshots` / `thin` / `liveMigrate` / `replication`, caps `bootDisk` / `dbaas` (`false` closes the profile). Validated against a live detection on save. |
| `capabilities` | capability detection (sync cycle, Storage tab Re-detect, profile save) | absent until first detection | `{detectedAt, storages}`. Never hand-edited. |
| `storageClasses.<storage>` | Storage tab class select / `PUT /api/v1/admin/service/{id}/storage-classes`; installer | — | `class` = admin override (`performance` / `standard` / `capacity`, wins over the detected class); `suggestedClass` = installer fio result, shown only. |
| `backupStorage` | installer (stage 60, with a NAS `backup` export); **Platform setup → Storage**; `PUT /api/v1/admin/service/{id}` (`{"config":{"backupStorage":"nas-backup"}}`) | none | The shared store server backups go to (NFS, CephFS or PBS, with `backup` content). Setup status warns when the store was not detected as shared, accepting `backup` content, and active on at least one node. With no store, `LIST_BACKUPS` answers an empty list and `CREATE_BACKUP`, `RESTORE_BACKUP` and `DELETE_BACKUP` answer `409`. Creation checks live storage. |
| `importStorage` | installer (stage 60, with a NAS `templates` export); **Platform setup → Storage**; `PUT /api/v1/admin/service/{id}` (`{"config":{"importStorage":"nas-templates"}}`) | none | The store with `import` content the portal streams customer images to. An attached ESXi host (storage type `esxi`) lists that content too, but is read-only and cannot be used. Absent, or an ESXi host: the customer console offers no image import. Test connection warns when the token cannot delete files there. |
| `importUnknownSizeMaxGiB` | `PUT /api/v1/admin/service/{id}` (`{"config":{"importUnknownSizeMaxGiB":20}}`); no UI field yet | none | A URL whose server states no size is refused unless this is set. Such an image is spooled to the portal's temporary directory up to this limit, so size that disk for it. |
| `storageHeadroomPct` | `PUT /api/v1/admin/service/{id}` (`{"config":{"storageHeadroomPct":15}}`); no UI field yet | `10` | Percent of a storage's total size that must stay free after placing a disk (server create, add volume, retype). `0` is allowed; a value that is not a number or outside 0–99 falls back to 10. |
| `isoStorage` | `PUT /api/v1/admin/service/{id}`; no UI field yet | `local` | Node-local store where a Kubernetes node's bootstrap ISO (its kubeadm join token) lands. Never a shared store; keep it in line with the installer's `services.iso_storage`, see [managed-k8s.md](managed-k8s.md). |
| `lbImage` | `PUT /api/v1/admin/service/{id}`; no UI field yet | `debian-13` | Template a load balancer VM is cloned from (Debian family, guest agent and cloud-init). |
| `csiGatewayTokenId` | the portal (`csi@pve!gateway-<8 hex>`: the first install of managed services, or **Turn on block volumes**); installer (stage 60, split mode: `csi@pve!gateway`); with `secret.csiGatewaySecret` | none | The CSI gateway's PVE token for this provider, see below. |

Network MTU is set per EVPN zone on the Proxmox provider
(`config.network.zones.<zone>.mtu`, default 1450; vlan and simple zones take no MTU).
There is no deployment-wide MTU setting.

The debug triggers (`POST :8081/debug/*`, the list is in
[jobs-scheduling.md](jobs-scheduling.md#manual-triggers)) exist only with
`PROXCLOUD_JOBS_DEBUG_TRIGGERS` on, never because the scheduler is on. They have no
authentication, and they include `run-charge`, `run-project-deletion` and
`gen-hmac-key` (mint an Admin API key, see `docs/auth.md`): anything that can reach the
management port could call them. Keep the flag off on a production install and run a
job on demand through the authenticated `/api/v1/admin/job/*` endpoints instead.

### Durable savings reminder enqueue (not delivery)

`PROXCLOUD_MAIL_REMINDER_OUTBOX_ENABLED` defaults **false** (environment only).
True requires a >=32-byte `PROXCLOUD_ENCRYPTION_DEFAULT_KEY` and opts savings-expiry
reminders into atomic rendered/encrypted outbox decisions on PRIMARY. Separate
bounded outbox/invitation composition and safe status machinery is implemented;
that infrastructure is not a blanket email-delivery enablement. It starts
neither a scheduler nor an SMTP dispatcher; configured gateways do not enable
sending. Queue-only rollout cannot yet deliver these reminders. Other mail remains
best-effort. Existing durable decisions never fall back to direct SMTP when the
flag is switched OFF, and keyless cancellation remains active. No production
recipient rollout or backfill is implicit. See [safety and rollback limits](mail-outbox-safety-limits.md).

### Billing provider

ProxCloud ships a **complete billing system** — profiles, a rating engine, bills,
credits, savings plans, dunning and suspension — and it needs nothing but
PostgreSQL. That is the `native` provider and it is the default: check out this
repository, run it, and billing works.

Some deployments run a separate billing service instead. `external` delegates the
rating step to it. ProxCloud still resolves *what* to bill, because it owns the
resource cache and nothing else can.

| Concern | env | file | Default | Meaning |
|---------|-----|------|---------|---------|
| Provider | `PROXCLOUD_BILLING_PROVIDER` | `proxcloud.billing.provider` | `native` | `native` or `external`. An unrecognised value fails startup rather than silently defaulting. |
| Service URL | `PROXCLOUD_BILLING_URL` | `proxcloud.billing.url` | — | External only. In-cluster URL of the billing service. **Required** when provider is `external`. |
| Service token | `PROXCLOUD_BILLING_TOKEN` | `proxcloud.billing.token` | — | External only. Bearer token for that service's internal API. **Required** when provider is `external`. |
| Call timeout | `PROXCLOUD_BILLING_TIMEOUT` | — | `60s` | External only. Bounds one charge call, which carries every billable resource for a profile. |
| Callback token | `PROXCLOUD_BILLING_CALLBACK_TOKEN` | `proxcloud.billing.callback-token` | — | Shared secret the billing service presents when calling **back** into proxcloud to suspend/resume clouds, activate projects or send mail. Empty → those callbacks are not mounted at all. |

**What changes between the two.** Only the charge step. Every other billing
surface — the client REST API, the admin API, project cost reads, the billing
repository — behaves identically.

**What does not run under `external`.** The billing jobs that drive the in-tree
engine directly are not scheduled, because the billing service runs its own:
`savingsContractExpiration`, `savingsContractExpiryReminders`,
`reminderNotifications`, `paymentGatewayTransactionScanning`,
`autoSuspensionJob`, `monthlyBill`, `monthlyCollect`. Running both would mean two
dunning passes, two sets of customer emails and two attempts on the same saved
card. Non-billing jobs (metrics ingestion, cloud sync, project deletion) always
run — the external provider still needs this pod to keep the resource cache fresh.

> The external provider deliberately does **not** fall back to the native engine
> when the billing service is unreachable. Both engines write bills, and during a
> migration they may write to different databases, so a silent fallback could
> charge a cycle twice in two places. A failed run is easier to recover from.

### Mail / SMTP

The mail gateway is resolved on every send. An SMTP integration set in the admin
console (Admin → Integrations, stored in the database) wins; otherwise the
`PROXCLOUD_MAIL_*` **environment variables** below (`internal/platform/mail/mail.go`)
are the fallback. With neither (no integration and `PROXCLOUD_MAIL_SMTP_HOST`
unset) the service uses a no-op mailer and email side-effects silently do nothing.
In the Keycloak ProxCloud installs, the customer realm gets the same mail server
(password reset mails); with the chart this needs `keycloakx.enabled` and
`auth.sso.enabled`.

| Concern | env | Default | Meaning |
|---------|-----|---------|---------|
| SMTP host | `PROXCLOUD_MAIL_SMTP_HOST` | — (unset ⇒ no-op mailer) | Relay host. |
| SMTP port | `PROXCLOUD_MAIL_SMTP_PORT` | `587` | Relay port. |
| SMTP username | `PROXCLOUD_MAIL_SMTP_USERNAME` | — | Relay auth user. |
| SMTP password | `PROXCLOUD_MAIL_SMTP_PASSWORD` | — | Relay auth password. |
| From address | `PROXCLOUD_MAIL_FROM` | — | Envelope-from / sender. |
| Business name | `PROXCLOUD_MAIL_BUSINESS_NAME` | `ProxCloud` | Sender display / branding in templates. |

Set these in Helm via the first-class `api.mail.smtp.*` block (plus `api.mail.from` and `api.mail.businessName`),
which the chart injects into the pod as the `PROXCLOUD_MAIL_*` env vars above
(see `deploy/charts/proxcloud/templates/api/deployment.yaml`). Nothing about mail
renders into `application.yml`.

### Consoles (browser runtime)

The two console images (`proxcloud-web`, `proxcloud-admin`) are static bundles behind nginx. Their
entrypoint (`web/docker-entrypoint.sh`) writes `/config.js` (`window.__PROXCLOUD__`) and the
response headers from the container's environment at start. Nothing here is a secret: the browser
reads all of it.

| Concern | env | helm (`ui.*` / `admin.*`) | Default | Meaning |
|---------|-----|------|---------|---------|
| API URL | `PROXCLOUD_API_URL` (or `PROXCLOUD_API_HOST` + `PROXCLOUD_API_PREFIX`) | `apiUrl` | `<api.selfUrls.api>/api/v1` | Where the console calls the API. |
| Issuer | `PROXCLOUD_OAUTH2_ISSUER` | `auth.main.issuer` / `auth.admin.issuer` | — | The realm the console signs in against. |
| Client | `PROXCLOUD_OAUTH2_CLIENT_ID` | `auth.main.clientId` / `auth.admin.clientId` | `proxcloud-ui` / `proxcloud-admin` | Its public client. |
| Scope | `PROXCLOUD_OAUTH2_SCOPE` | — | `openid profile email` | Requested scopes. |
| Sign-in on plain HTTP | `PROXCLOUD_ALLOW_INSECURE_AUTH` | `allowInsecureAuth` | `false` | See below. |
| More API origins | `PROXCLOUD_CSP_CONNECT_SRC` | `cspConnectSrc` (list) | — | Space-separated origins added to `connect-src` of the policy below. |

**Sign-in needs HTTPS.** The consoles sign in with the authorization code flow and PKCE. A browser
only has WebCrypto in a secure context: `https://`, or `http://localhost`. Opened over plain HTTP
on any other address, a console shows "This console must be served over HTTPS" and does not start
a sign-in. `PROXCLOUD_ALLOW_INSECURE_AUTH=true` is the explicit exception for a lab on plain HTTP:
the console then signs in **without PKCE**, so the realm's clients must not require it
(`keycloakConfigCli.requirePkce: false`, `sslRequired: none`). The installer sets all three for
`ingress.tls: none`, and the development `docker-compose.yml` sets the flag so that
`PROXCLOUD_HOST=<lan address>` keeps working. It has no effect on `https://` or `localhost`.

**The session lives in the tab.** Tokens are kept in `sessionStorage`: closing the tab ends the
console's session, and a new tab signs in again through the identity provider's own session (a
redirect with `prompt=none`, no click and no password, once per tab) and shows the page it was opened
on; without such a session it shows the login page. An invitation link of the customer console opened
in a new tab shows its own sign-in page instead. When the API answers `401` the console renews the
session once with its refresh token and repeats the request; when the renewal is refused, the login
page shows.
On the realms the chart or the Compose install derives (`keycloakConfigCli`), a refresh token is
good for one use and an access token for five minutes; on `master` for one minute, Keycloak's own
default there, which covers the tokens of the Keycloak admin console and `admin-cli` too.

**Response headers.** Every response carries `X-Content-Type-Options: nosniff`,
`Referrer-Policy: strict-origin-when-cross-origin`, `X-Frame-Options: DENY`, a
`Permissions-Policy` (no camera, microphone or geolocation; `payment` for the customer console
only) and a `Content-Security-Policy`:

- scripts: the image's own files only (no inline script, no `eval`), plus Stripe.js and the
  Airwallex SDK on the customer console;
- `connect-src`: the console's origin, the API origin and its `ws`/`wss` form (the server
  console), the issuer origin, the payment providers, and `PROXCLOUD_CSP_CONNECT_SRC`. Set that one
  when an external identity provider serves its token or userinfo endpoint from another host than
  its issuer, or when the API's public URL (`api.selfUrls.api`) is not on the host of `apiUrl`;
- frames: the customer console may embed any `https:` page, because custom menu items are pages
  an operator chooses (the frame is sandboxed); the operator console embeds nothing external.
  Neither console can be framed by any site (`frame-ancestors 'none'`);
- images: the console's origin and any `https:` site (avatars, a configured logo); styles allow
  inline `style` attributes, which the charts need.

With `PROXCLOUD_ALLOW_INSECURE_AUTH=true`, `http:` pages and images are allowed as well.
`index.html` is served `Cache-Control: no-cache` and the content-hashed files under `/assets/`
as immutable, so a deploy reaches open browsers at their next navigation.

**HSTS is not set by the consoles.** Their nginx speaks plain HTTP behind whatever terminates TLS,
and that is where `Strict-Transport-Security` belongs: for example
`nginx.ingress.kubernetes.io/hsts` on ingress-nginx, or a `headers` middleware with `stsSeconds`
on Traefik, through `ui.ingress.annotations` / `admin.ingress.annotations`.

### Feature set

The available feature set is a fixed list in code (`internal/platform/feature`:
`billing`, `search`, `mailchimp`) and
is not config-driven. There is no license mechanism — ProxCloud is open-source and
imposes no licensed limits. The meaningful **runtime toggles** are the
scheduled-jobs flags above and per-region service enablement managed at runtime
(not via this config file).

## Bundled vs external dependencies

The chart can run everything in-cluster or point at your own managed services.
Toggle the bundled component off and fill in the matching `external*` block:

| Dependency | Bundle toggle | Bring-your-own |
|------------|---------------|----------------|
| PostgreSQL | `cnpg.enabled` (CloudNativePG cluster, the default; needs the operator) or `postgresql.enabled` (bitnami subchart) | `externalPostgresql.*` (both toggles off) |
| Legacy RabbitMQ | both `rabbitmqCluster.enabled` and deprecated `rabbitmq.enabled` default **false**; explicit migration retain only | no API broker connection; old `externalRabbitmq.*` accepted but unused |
| Keycloak (OIDC) | `keycloakx.enabled` (codecentric/keycloakx) | set `auth.main.issuer` / `auth.admin.issuer` (+ `auth.adminApi.issuer`) to the external issuer |

For the deployment side — ingress, TLS, Gateway API routes, secrets wiring, and the
external-IdP checklist — see `deploy/charts/proxcloud/README.md` and
`deploy/charts/proxcloud/values.yaml` (a minimal starting point is in
`values-dev.yaml`).
