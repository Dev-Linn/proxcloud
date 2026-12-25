# Managed Databases (DBaaS) — operator guide

ProxCloud runs customer databases as **ArgoCD Applications on a dedicated, ops-built DB
Kubernetes cluster** — the managed-Kubernetes (kamaji) delivery pattern pointed at a different
cluster. One database = one Application rendering the `database-cluster` chart
(`deploy/charts/database-cluster`), which emits the engine operator CR, a LoadBalancer Service
and a NetworkPolicy. ProxCloud stays stateless about desired spec: the Application's
`helm.valuesObject` is the state store, status is read back off Application health + the LB
Service.

## Networking on Proxmox

No tenant network is involved. The chart's `<id>-lb` LoadBalancer Service gets its address from
**MetalLB**, out of the provider's `config.database.lbAddressPool` (annotation
`metallb.universe.tf/address-pool` on every tenant-facing LB Service: `<id>-lb`, the PostgreSQL
`<id>-ro-lb`, the OpenSearch `<id>-dash-lb`, and the Strimzi bootstrap + per-broker Services of
Kafka). The pool is a routable services subnet that tenants reach over their normal egress.
The only network filter in front of a database is the client's `allowedCidrs`, rendered as
`loadBalancerSourceRanges`. Leave the pool empty and MetalLB picks from any auto-assign pool.

**What `allowedCidrs` can and cannot isolate.** The filter sees the source address a connection
arrives with at the load balancer, which is the tenant's own address only when nothing translates
it on the way:

| Tenant network | Address the load balancer sees | What `allowedCidrs` can hold |
|---|---|---|
| SNAT on, `simple` zone | the Proxmox node's own address, the one of the node the VM runs on (measured) | only node addresses. The tenant subnet never matches: with it alone every connection is dropped |
| SNAT on, EVPN zone (the default zone kind) | the address of the zone's exit node, whatever node the VM runs on (not measured; it follows from where EVPN does its SNAT) | only exit node addresses. The tenant subnet never matches |
| SNAT off, or a VLAN zone, and the site routes the tenant subnet to the pool without NAT | the VM's address | the tenant's subnet, or single addresses of it |
| a site router that itself NATs tenants | that router's address | only that address, shared by every tenant behind it |
| any kind, SNAT on or off, and the node translates tenant traffic on the [platform bridge](managed-services.md#the-path-from-tenants-to-the-platform) (a node leg, or the one SNAT rule) | the platform-bridge address of the node that the traffic passes (not measured with SNAT off) | only these addresses (a `/32` each), for example `192.0.2.2/32`, shared by every tenant. The tenant subnet never matches. Ask the operator for each address your traffic can use |

With SNAT, allowing a node's address is not isolation: **every tenant behind the same NAT address
arrives with it and passes the filter**. In a `simple` zone that is every tenant whose VM runs on
the same node, and a VM that moves to another node is cut off. In an EVPN zone it is every tenant
that leaves through the same exit node, wherever its VM runs, so with one exit node it is every
tenant, and moving a VM changes nothing. No page or API tells a tenant these addresses. What then
separates tenants is the database's password and TLS only. (Measured on a lab, in a `simple` zone
only: the tenant subnet was refused and the node's `/32` let the VM in. That a second tenant
behind the same address passes follows from the SNAT rule and was not measured; nothing was
measured in an EVPN zone.) The same holds for NAS exports
([managed-k8s.md](managed-k8s.md)).

What a site must do, one of:

- **Route, do not NAT.** Give tenant subnets a route to the load balancer pool without source
  NAT (SNAT off on the networks that use databases, or a VLAN zone, and on the services side a
  route back to the tenant ranges), and tell tenants to put their own subnet in `allowedCidrs`.
  With SNAT off in an EVPN or `simple` zone the Proxmox nodes still route the traffic, so the
  provider's isolation rules still keep tenants away from each other and from the rest of the
  services network. In a VLAN zone the site's router does the routing, so it must keep tenants
  apart and away from the rest of the services network itself; ProxCloud's firewall rules do not
  see that traffic (not run on a lab). It cannot be combined with a node that
  translates on the platform bridge: all tenant traffic then has that address, also from subnets with SNAT off.
- **Accept it.** Keep SNAT, give tenants the node addresses to allow, and treat `allowedCidrs` as
  a filter against the outside only: a database is then reachable, at the network level, by every
  tenant of the installation, and its password and TLS are the boundary.

ProxCloud does not check which of the two a site runs, and accepts any `allowedCidrs` that are
networks in canonical form: an entry with host bits (`192.168.0.5/24`) is refused with the form to
write, because Kubernetes 1.36 refuses it on the Service; an entry a database already has stays. The routed
setup was not run on a lab.

A database's replicas spread across `topology.kubernetes.io/zone` as a **hard** anti-affinity
whenever `instances > 1` (CNPG `podAntiAffinityType: required`, the equivalent required
`podAntiAffinity` on every other engine). With fewer zones than instances the surplus pod
stays Pending. A single-node or single-zone site overrides the key with
`config.database.scheduling.zoneKey` (chart value `scheduling.zoneKey`), for example
`kubernetes.io/hostname`. From chart 0.6.2 `config.database.scheduling.antiAffinity: preferred` lets instances
share a machine where there are fewer machines than instances ([several instances on a small
site](#several-instances-on-a-small-site)).

Storage classes named `capacity` or `capacity-*` (HDD-backed NFS) are never offered to
databases: the provider's `storageClasses` list drops them and a create naming one is
rejected.

```mermaid
flowchart LR
    proxcloud["ProxCloud"]
    subgraph dbc["DB cluster (ops-built)<br/>ArgoCD + AppProject proxcloud-dbaas<br/>CNPG, Percona PS, mariadb-op, valkey-op, ..."]
        app["Application pc-d-&lt;id&gt;<br/>(chart database-cluster)"]
        pods["DB pods + PVCs<br/>ns pc-&lt;projectId&gt;"]
        lb["Service pc-d-&lt;id&gt;-lb<br/>(LoadBalancer)"]
    end
    client["Customer app"]
    proxcloud -- "Application CRs<br/>(kubeconfig, SSA)" --> app
    app --> pods
    app --> lb
    client -- "engine port" --> lb
```

Engines (valkey is beta-gated):

| Engine | Operator | HA semantics | Client port |
|---|---|---|---|
| `postgresql` | CloudNativePG ≥ 1.29.1 (+ `plugin-barman-cloud` for backups) | `instances` 1/2/3, operator failover | 5432 |
| `mysql` | Percona Operator for MySQL (PS) | group replication, size 1 or 3 | 3306 |
| `mariadb` | mariadb-operator 26.x | replication + chart-owned HAProxy | 3306 |
| `valkey` | valkey-operator (pre-GA, **beta**) | primary + replicas | 6379 |
| `ferretdb` | FerretDB v2 over a CNPG backend | CNPG instances + stateless frontends | 27017 |
| `opensearch` | opensearch-k8s-operator 3.0.2 | N same-size nodes (all roles), 1 or 3 | 9200 (HTTPS) |
| `kafka` | Strimzi 1.1.0 (KRaft, Kafka 4.2.0–4.3.0) | dual-role KRaft pool, 3 brokers | 9094 (SASL/SCRAM) |

The compute and storage under a database are **ops-owned**: nothing lands in the customer's
project except the endpoint. Billing therefore carries the full price on the
`database_cluster` resource type (pre-multiplied totals `vcpus_total`/`ram_gb_total`/
`storage_gb_total`). While the endpoint is absent the charge is **deferred, not waived**:
once the endpoint appears the engine back-bills the current cycle's elapsed hours from
creation.

## Cluster prerequisites (ops, out-of-band)

Everything in `deploy/dbaas-cluster/`: apply order, RBAC + kubeconfig recipe, AppProject
`proxcloud-dbaas`, `argocd-cm` Lua health checks for the engine CRDs, and the pinned operator
install list. Assumed pre-existing on the cluster: MetalLB with the address pool named in
`config.database.lbAddressPool`, a CSI driver with a default StorageClass, and ArgoCD (self-syncing) in
`argocd`.

The Lua health checks are load-bearing: the LB Service's built-in health keeps an Application
`Progressing` until the endpoint is programmed, so ProxCloud never reports READY without an
endpoint — and a missing engine-CRD check would leave Applications Healthy while the database
is degraded.

## Provider registration

Admin UI → System → Cloud providers → Add provider → **Database (DBaaS)**, or `POST
/api/v1/admin/service` with the doc shape documented in
`internal/platform/externalservice/dbaas.go` (`config.provider = "dbaas"`). Fields that matter:

- `secret.kubeconfig` — the DB cluster kubeconfig from `deploy/dbaas-cluster/rbac.yaml`'s
  recipe (token or client-cert only; encrypted at rest, stripped from admin reads).
- `config.argocd.*` — namespace/project/chartRepo/`chartVersion` (pinned, never latest).
- `config.database.engines` — the curated catalog (versions / default / replicas / `beta` / `closed`). `"closed": true`
  takes an engine off sale: a new empty database of it answers `400`, and the console's create form leaves it out.
  Everything an existing database takes goes on, its backups and a restore into a new database included. Close an engine
  instead of removing its entry: without the entry its databases cannot be scaled, upgraded or restored.
- `config.database.mariadbStagingGi` — optional, API only (a form save keeps it), in GiB: how much of a database
  machine's system disk one backup or restore of a MariaDB database may use for its copies. Set it to half of that
  disk. The portal writes it as `mariadb.stagingGi` at create, with `SET_BACKUP`, `CREATE_BACKUP` and a chart bump.
  Absent: the chart's default. A chart that does not know the value ignores it.
- `config.database.lbAddressPool`, `config.database.scheduling.zoneKey`,
  `config.database.storageClasses` — the MetalLB pool, the replica spread key and the storage
  allowlist (see Networking on Proxmox).
- `config.database.scheduling.antiAffinity` (`required`, the default, or `preferred`) and
  `config.database.scheduling.machines` (how many database machines there are for certain) — optional, API
  only: how strict the spread is ([several instances on a small site](#several-instances-on-a-small-site)).
  Another value of `antiAffinity` is refused when the provider is built.
- `config.database.limits` (`maxCpu`, `maxMemoryGiB`, `maxStorageGiB`) — optional, API only (a form
  save keeps it): the largest size of one instance that a create, `RESIZE`, `RESIZE_STORAGE` and the
  `SET_AUTOSCALE` ceilings accept, the most the autoscale tick grows a database to, and the
  `databaseLimits` the database service shows. A key that is absent or 0 takes its default: **32**
  vCPU, **128** GiB memory, **2048** GiB storage. The installer registers the provider without the
  block, so the defaults apply. The project quota does not count databases (they run on ops-owned
  nodes), so on a cluster tenants share these limits are the only bound: set them to what one
  database may take of the database nodes. A database already above a limit keeps running; it
  cannot be resized upward, by `RESIZE`, `RESIZE_STORAGE` or the autoscale tick, until the
  operator raises the limit.
- `config.database.backup` + `secret.backupAccessKey` / `secret.backupSecretKey` — the S3 store
  (see Backups and restore). For a platform-managed store (`platformManaged: true`) the row secret instead
  holds the internal store's admin credential (`secret.backupAdminAccessKey` / `secret.backupAdminSecretKey`),
  sealed and never in config; the portal uses it to create each project's limited backup user.
- `config.namespacePlacement` (`nodeSelector`, `tolerations`) — optional, API only (a form save keeps
  it). A `pc-db-*` namespace gets the `scheduler.alpha.kubernetes.io/node-selector` and
  `…/defaultTolerations` annotations and the label `proxcloud.io/platform-role: dbaas`, so the API
  server puts every new pod there on that node group, whatever the chart renders. It needs the
  `PodNodeSelector` and `PodTolerationRestriction` admission plugins on the DB cluster's API server;
  without them the annotations do nothing. Absent: nothing is stamped. A selector that is not label
  keys and values, or a toleration the API server would refuse, is refused when the provider is
  built: the API server checks the annotation on every pod create, so it would refuse every pod there.
- `config.database.egressFence: true` — optional, API only (a form save keeps it). A `pc-db-*`
  namespace gets the CiliumNetworkPolicy `proxcloud-default-egress`: its pods reach only their own
  namespace, kube-dns on 53 and the API server on 6443 (what CloudNativePG needs), so a tenant with a
  shell in its database pod cannot reach etcd, the kubelets, the Proxmox API or ArgoCD. It needs
  Cilium and `get`, `create` and `patch` on `ciliumnetworkpolicies` for the provider ServiceAccount,
  which `deploy/dbaas-cluster/rbac.yaml` does not grant: without them attaching a project and every
  database create fail with 403. Setting the key back to false leaves the policies in place; delete
  them by hand. With the platform-managed backup store (`platformManaged` and `platformInstallationId` on the
  provider) the fence admits the internal store's namespace (`config.database.backup.storeNamespace`, from the
  BOM's `objectstore-internal` component — not a hard-coded name) on 9000/TCP, and the CloudNativePG
  barman-cloud plugin server in `cnpg-system` on 9090/TCP (the CNPG-I lifecycle endpoint the operator calls; the
  instance-side barman-cloud sidecar in the database pod uploads directly, so the database-pod rule is kept until
  the lab drill traces the path). Any other object store is not admitted, so a provider
  that sets it together with
  `config.database.backup` is refused when it is built: behind the fence every PostgreSQL pod's WAL
  archiving would fail until `pg_wal` fills its volume.
- Both keys are stamped on a namespace when it is next ensured: a project's first attach to the
  provider, a new database create, or backups turned on for an older database (see Backups and
  restore). Nothing in the sync ensures a namespace again, so a project attached before the key was
  set keeps its namespace as it is until then, and pods already running are not moved.
- `config.services.database.<region> = true` — un-hides the client Databases surface and
  enables the sync.

Seed example: `deploy/seed/external-service-dev.json` (`svc-dbaas-dev`).

## Lifecycle

```mermaid
sequenceDiagram
    participant C as Customer
    participant S as ProxCloud
    participant A as ArgoCD (DB cluster)
    participant OP as Engine operator
    C->>S: Read database / list databases
    S->>A: Read Application + LB Service
    S-->>C: Status + endpoint
    C->>S: GET_CONNECTION_INFO
    S->>A: Read operator secret + LB ingress on demand (never stored)
    C->>S: Action (resize, scale, upgrade, ...)
    S->>A: Patch the Application values
    A->>OP: Render + sync chart
    C->>S: Delete database
    S->>A: Delete Application (resources-finalizer cascades)
```

- **Create** — client `POST /project/{id}/cloud` `{type: DATABASE_CLUSTER, data: {name,
  engine, version, replicas, cpu, memoryGiB, storageGiB, storageClass?, allowedCidrs, beta?,
  readEndpoint?, dashboards?, sso?, restoreFrom?}}`. A version out of support (PostgreSQL 14, MariaDB 10.6) answers `400` with
  `errors.details.reason` = `version_retired`, unless `restoreFrom` is set. Nothing is placed on a tenant network, so
  there is no network id to send. `cpu`, `memoryGiB` and `storageGiB` are whole numbers from 1 up
  to the provider's limit (by default 32, 128 and 2048); outside that the answer is `400`, for
  example `database: cpu must be a whole number from 1 to 32`. `restoreFrom` recovers another database of the project into
  the new one (see Backups and restore). `name` is a free label for people: it is trimmed, and
  an empty one, one over 64 characters or one with a control character answers `400`; it need
  not be unique, so a project can hold two databases of one name. The identity is the resource `id` of the answer, which every action and the
  delete take; `restoreFrom` names its source by that row's `externalId` (`pc-d-…`). Nothing
  looks a database up by its name.
- **Sync** — `syncjob.syncDbaasService` (every 15 minutes, gated on the `database` toggle)
  reconciles the project's `DATABASE_CLUSTER` rows from Applications labeled with the project
  id, plus the LB Service address. A list of the project's databases and a read of one database
  (`GET /project/{id}/cloud/{resourceId}`) run the same reconcile first, the read for the
  database's own service only, so both answer the status, the endpoint and the settings the
  cluster has now. It is best effort: when the database cluster cannot be read, the cached row is
  the answer, and the API log has the warning `dbaas: live database list refresh` (a provider
  whose configuration or kubeconfig does not load is skipped without that line). A row whose
  database the cluster's list does not hold is archived, and a read of that database answers
  `404`, once the row is two minutes old. The two minutes are there because the list is read
  before the rows: a database created in between would lose the row, and the id, its create
  answered. A database removed from the cluster by other means therefore stays listed while its
  row is younger than two minutes, and one whose row was archived and that is on the cluster
  again (put back by hand, for example) is listed again, under a new id, only at the first
  refresh two minutes after the archive.
- **Actions** — `GET_CONNECTION_INFO` (secret + LB read on demand, never stored),
  `RESIZE {cpu,memoryGiB}`, `RESIZE_STORAGE {storageGiB}` (grow-only), `SCALE_REPLICAS {replicas}`
  ([several instances on a small site](#several-instances-on-a-small-site)),
  `UPGRADE {version}` (catalog-gated, upward-only vs live values; off for valkey and mariadb),
  `RESTART`, `REBUILD_INSTANCE {instance}` (postgresql and ferretdb:
  [an instance that does not follow its primary](#an-instance-that-does-not-follow-its-primary)),
  `RESET_PASSWORD` (returned once), `SET_ALLOWED_CIDRS`, `SET_SSO` (opensearch only:
  Dashboards OIDC against a **public** IdP client — no client secret is ever stored),
  `SET_AUTOSCALE` (below), and the day-2 set: `MANAGE_ACCESS {databases, users, roles?}`
  (declarative logical databases and users for postgresql / mariadb / valkey (users only) /
  opensearch; new passwords are returned once), `RESET_USER_PASSWORD {username}`,
  `GET_LOGS {lines?}` (tail of every pod's engine log), `SET_PARAMETERS {parameters}` (the
  whole desired runtime-settings set, allowlisted per engine in `parameters.go`; a request
  without `parameters` answers `400`, `{}` clears every setting; a value is a string, and an
  `int`, `float` or `duration` setting also takes a JSON number: `{"random_page_cost": 1.1}` is
  read as `"1.1"`; a JSON number is taken by its value (`1e3` as `1000`, `200.0` as `200`,
  `1e-400` as `0`) and must be whole for an `int` or a `duration`; a number in a string is a plain
  decimal, `-` the only sign, no leading zero, exponent, underscore, `NaN` or `Inf`, and whole for
  an `int` or a `duration`; a `bytes` size is such a string with an optional `kB`, `MB` or `GB`;
  the `kind` of a setting says how the value is read),
  `SET_READ_ENDPOINT {enabled}` (postgresql: a second LB `<id>-ro-lb` serving replicas;
  mysql/mariadb: port 3307 of the existing proxy), `SET_BACKUP`, `CREATE_BACKUP`,
  `LIST_BACKUPS` (below), `SET_INDEX_POLICIES {policies}` (opensearch retention) and
  `SET_CUSTOM_DOMAIN {domain, certPem, keyPem, caPem?}` (opensearch BYO certificate on
  Dashboards). Engine-gated via `dbaas.Capabilities`. Some wait or are refused:
  [actions a database does not take now](#actions-a-database-does-not-take-now),
  [what a MariaDB database does not take](#what-a-mariadb-database-does-not-take).
- **Delete** — Application delete only; the ArgoCD resources-finalizer cascades the chart. The
  periodic sweep (`syncjob.sweepDbaasOrphans`) then reaps the marker, auth, backup-credential and customer-user secrets and
  GCs the emptied namespace. Project teardown also removes the namespace of a project that never had a database, once nothing is pending and no Application of the project is left.

### Where a database's disk is, and VM id 9999

On the managed platform a database's volume is a proxmox-csi disk named `vm-9999-pvc-<uuid>` on the
platform's boot store, attached to the node VM its pod runs on. To Proxmox a disk with that name
belongs to VM 9999, though ProxCloud creates no such VM. If a guest of your own has the id 9999,
**never destroy it with "Destroy unreferenced disks owned by guest" ticked**
(`qm destroy 9999 --destroy-unreferenced-disks 1`): Proxmox removes every disk named `vm-9999-…`,
which are the databases' volumes (and Kamaji's etcd). The managed-services Check (`csi-vmid`) and the
provider's Test connection warn on such a site; see
[managed-services.md](managed-services.md#vm-id-9999-and-the-csi-volumes). Not tried on a lab.

## Backups and restore

Backups are optional per provider: `config.database.backup` names **any S3 endpoint** (RustFS
on the Standard tier, Ceph RGW on the Full tier; plain `http://` works) and the credentials
ride in the provider secret (`secret.backupAccessKey` / `secret.backupSecretKey`). Without an
endpoint and bucket the whole backup surface (capability, UI, CRs) is off. The location is the
operator's choice; customers only pick a schedule and a retention. A project reads which it is
on the database service of `GET /api/v1/project/{id}/service`: `databaseBackupConfigured`. Where
that is `false`, `SET_BACKUP` and `CREATE_BACKUP` answer `400 this location has no backup object
store configured`, and `LIST_BACKUPS` answers an empty list: a database there has no backups. The engine is
asked first: for one without backups all three answer `400 engine <engine> does not support backups`, with a
store or without.

Operator-configured stores do not advertise a managed policy. On the platform-managed store every
backup-capable engine the provider offers (postgresql, ferretdb, mariadb, mysql) gets the policy, the
project's bucket and its credentials; [what mysql and mariadb still lack](#what-mysql-and-mariadb-still-lack)
lists what does not work for them yet. For this store, the console expects `databaseBackupPolicy` on the
service and `backup.policy` on the database to agree on `platform-db-v1`. PostgreSQL databases created before
that value carry `platform-postgresql-v1` on their Application; it means the same policy and nothing has to be
migrated. An `unavailable` policy makes the settings read-only and excludes that database from the restore
picker. The policy of the location with `backup.enabled: false` means that backups are available and not turned
on for that database (below). These fields describe configuration, not a completed backup. The engine catalog
never disables the provider: a database of an engine without backups gets no backup block and no policy, and a
provider that offers no backup-capable engine reports `unavailable`. A platform run's Databases provider opts
in (`config.database.backup.platformManaged` with `config.platformInstallationId`, endpoint the internal
store's in-cluster Service in the BOM's store namespace, bucket `cnpg-backups` as the **base name** each
project's own bucket is derived from, `config.database.backup.storeNamespace`, and the internal store's admin
credential in the row secret); setting the field in an operator provider's JSON cannot enable it. An
operator-configured store keeps its own bucket and prefix exactly as configured.

**Per-project isolation on the platform-managed store.** Every project gets its own bucket on the internal store,
`<bucket>-<projectId>` (`client.BackupProjectBucket`; with the default base that is `cnpg-backups-<projectId>`, 37
characters), created and versioned by the portal together with the project's limited IAM user
(`cnpg-backup-<projectId>`, from `client.EnsureProjectBackupUser`), created once per (project, provider) and
re-asserted on use by the portal (`dbaascred.Repo.Ensure`): the stored key pair is set on the user again whenever a
database needs a backup, so a store that lost the user (object storage off then on, or Remove then apply) matches
the record, and a new secret is minted only when nothing is stored. The user cannot create or delete buckets; its
canned policy allows what the engines' backup tools need (barman-cloud, mariadb-operator, xbcloud and the Percona
operator) on the project's own bucket only — `s3:ListBucket` (with no
`prefix` condition: RustFS 1.0.7 authorizes `HeadBucket`, which barman calls first and which carries no prefix, as
`s3:ListBucket`), `s3:GetBucketLocation`, `s3:ListBucketMultipartUploads`, `s3:ListBucketVersions` on
`arn:aws:s3:::<bucket>-<projectId>`, and the object actions (`GetObject`, `PutObject`, `DeleteObject`,
`AbortMultipartUpload`, `ListMultipartUploadParts` and the versioned forms) on `arn:aws:s3:::<bucket>-<projectId>/*`
— and explicitly denies bucket create/delete and bucket-configuration writes (policy, versioning, Object Lock, ACL,
lifecycle, CORS, encryption, tagging, logging, notification, public-access-block, replication) on every bucket. The
database's backups land under `<databaseId>/` (postgresql, ferretdb) or `proxcloud/<databaseId>/` (mariadb, mysql) in
that bucket (no project prefix); `proxcloud/<databaseId>-binlog/` is set aside for a mariadb binlog archive.
The secret key is sealed at rest
in the portal database (`dbaasBackupCredential`, keyed by project and provider) and written only into that
project's own per-database backup Secrets. There is no shared backup user, and the internal store's root key never
reaches a project namespace or an API answer. Project teardown, once the project's databases are gone, removes
`cnpg-backup-<projectId>` and its policy from the store, then the credential record; the project's bucket and the
backups in it remain (as the shared bucket's data did before). If the store refuses, the record stays and teardown
retries. A shared `cnpg-backups` bucket created by an earlier platform candidate is unused: platform-managed
backups never write to it. An installer-registered backup store is an operator-configured store (no
`platformManaged`) and keeps its own `cnpg-backups` bucket and `backups` prefix as before.

At create, every backup-capable engine (postgresql, mysql, mariadb, ferretdb) is wired to the
store with a weekly schedule (`0 2 * * 0`) and 30 days of retention (7 on the platform-managed
store, which accepts 1 to 30), because a WAL/binlog archive
without a base backup underneath it restores nothing. A new mariadb database gets a daily schedule (`0 2 * * *`) and 7 days
on every store: it ships no log, so what is written after a backup is in none ([limits](#limits-of-mariadb-backups)). ProxCloud writes a per-database Secret
`<id>-backup-s3` on the DB cluster (the values never carry credentials). `SET_BACKUP
{enabled?, schedule, retentionDays}` changes the schedule (a 5-field cron, `""` = on demand
only; the store stays wired so continuous archiving and point-in-time recovery keep working),
`CREATE_BACKUP` takes one now and `LIST_BACKUPS` reads the engine's backup objects live, newest first: `name`, `phase`,
`createdAt`, `startedAt`, `finishedAt` and `error`, the operator's own text on why a run failed (empty when it did
not fail). The console shows it under the run. For mariadb the list is the files in the store
([below](#the-backups-of-a-mariadb-database)).

**A database made before its platform had object storage** (postgresql, ferretdb, mariadb, mysql) is not wired
by enabling the store, and neither is a ferretdb, mariadb or mysql database made by `v0.16`, whose store took
PostgreSQL only: its owner turns backups on, in the console (the database's Backups tab, **Turn on backups**) or
with `SET_BACKUP {"enabled": true, "schedule": "0 2 * * 0", "retentionDays": 7}`. Until then
`CREATE_BACKUP`, and a `SET_BACKUP` without `enabled: true`, answer `409 backups are not turned on for
this database; …` and change nothing.

- **It restarts a postgresql or ferretdb database.** The barman-cloud sidecar joins every instance pod, so
  CloudNativePG replaces the pods: a database of one instance is down while it restarts, usually for about half a
  minute ([Planned restarts](#planned-restarts)). With replicas, the replicas
  restart first and then the primary in place, without a switchover: the database accepts no writes until
  the primary is back. Open connections are closed after 5 seconds with chart 0.6.1, which the next point brings, and usually after 180
  where the provider still has an older one or the database keeps its own. The console says which before the click. For mysql the
  Percona operator adds its backup sidecar to the pods; for mariadb the chart adds the backup objects and leaves
  the `MariaDB` object as it is. Neither was tried on a cluster, so the console says that the database can restart.
- **A postgresql or ferretdb database takes the provider's chart in the same change**, if that is newer than its own:
  it restarts anyway, and only chart 0.6.1 and later have the short restart and the right first backup. From 0.6.4 it also
  gets the [limit of the log](#when-the-disk-is-full), with several instances. One with several instances on a chart before 0.5.1 keeps its chart: the newer one
  changes its image too, which CloudNativePG refuses together with the limit. mysql and
  mariadb keep their chart, because a newer one can restart them. An operator-configured store changes no chart:
  `bump-chart` first.
- **Recovery reaches back to the first completed backup**, not further. With a schedule, the first backup of a
  postgresql or ferretdb database starts by itself once the database is healthy again, and the history is empty until
  then (chart 0.6.1; the backup objects are in ArgoCD sync wave 1). On an older chart, and for mysql and mariadb, it can start
  before the restart and fail, and a failed run is not repeated before the next scheduled time, up to a week later:
  check `LIST_BACKUPS` for a completed run and take one with `CREATE_BACKUP` if there is none. Without a
  schedule, always take the first one with `CREATE_BACKUP`.
- The portal applies the project namespace again (its egress fence then admits the store), writes the
  project's own credentials into `<id>-backup-s3`, then changes the Application in one patch. If a step
  fails the database is as it was; send the same request again.
- A database that already has a backup block or another policy marker keeps its store: it is never moved.
- [What mysql and mariadb still lack](#what-mysql-and-mariadb-still-lack) holds for a database turned on later too.

| Engine | Mechanism |
|---|---|
| postgresql, ferretdb | CloudNativePG through the **barman-cloud plugin**: an `ObjectStore` CR per database, `isWALArchiver` on the Cluster, `ScheduledBackup` (6-field cron, converted by the chart) and `Backup` CRs. Needs CNPG plus `plugin-barman-cloud` (and cert-manager) on the DB cluster |
| mariadb | `PhysicalBackup` `<id>-b-<hash of schedule and store>` (`onDemand` stamp; `<id>-backup` up to chart 0.6.3). With `instances > 1` the chart also renders a `PointInTimeRecovery`, but no binlogs are archived yet (below) |
| mysql | Percona `backup.storages` (xbcloud) with a weekly full and daily incrementals, plus `PerconaServerMySQLBackup` for on-demand |

Retention is a recovery window only for postgresql and ferretdb: barman keeps the older base backup the window still
needs. mariadb-operator deletes a backup once it is older than the retention, and the Percona operator keeps a number
of full backups. With the weekly schedule and 7 days, both hold little more than the newest full backup right after it
is taken. Choose a daily schedule or a longer retention for a mariadb or mysql database that must reach further back.

### The backups of a MariaDB database

mariadb-operator keeps one object for a schedule and none for a run, so ProxCloud reads the backups from the store
(from v0.18.0). The portal lists the database's folder, on the platform's own store at its admin address with the store's
root key, on an operator-configured store at `config.database.backup.endpoint` with the provider's keys. **An
operator-configured store must therefore be reachable from the portal too**, not only from the database cluster. After the
provider was given another store, a database that still has the first one is listed there, with the keys in its own
`<id>-backup-s3`.

- **`LIST_BACKUPS`** answers one entry for each file: `name` (`physicalbackup-<UTC time>.xb.gz`), `phase` `completed`,
  `createdAt` and `startedAt` (when the run started, from the name), `finishedAt` (when the file was complete) and
  `sizeBytes`. While the last run left no file it comes first, with the phase `running`, `pending` (its pod waits for a
  machine with room, `error` says for what) or `failed` (`error` is what the pod said, empty once the pod is gone).
  `Failed` on the `PhysicalBackup` object does not mean the last run: it stays while one of the last five failed jobs is
  kept. A run is tried up to six times, and between two tries it can show as `failed`.
- **The row of the database** has `last_backup`: `{phase, started_at, completed_at, error}`. `phase` is `completed`,
  `running`, `pending`, `failed`, `none` (nothing ran and there is no file) or `unknown` (the store or the cluster does not
  answer); `completed_at` is when the run of the newest file started. A restored database has
  `restored_from: {id, backup_at}`; `backup_at` is missing on one made before v0.18.0, where only the time that was asked
  for is known.
- **A store that does not answer** is `503` for the list and for a restore, never an empty list. The list and the restore
  wait 10 seconds for it. The page of databases waits 3 seconds, once a minute, and shows `unknown`.
- **Another schedule needs chart 0.6.4.** The operator's webhook refuses to change the schedule or the store of an
  existing backup object. Up to chart 0.6.3 there is one object for good (`<id>-backup`), and a changed schedule leaves the
  Application out of sync: the database serves but shows `PROGRESSING`, and `SET_PARAMETERS` answers `409` to other
  parameters than the ones applied last.
  `SET_BACKUP` now answers `409` there, changes nothing, and names the schedule that the cluster has. The retention, a run
  by hand and going back to that schedule are taken, and so is turning backups on for a database that never had them.
  After the provider was given another store, `SET_BACKUP` is refused altogether on a database that has them, which keeps the store and the keys it has: do not take the old store away before
  such a database is on 0.6.4 and its backup settings were saved once more. **From then on the portal lists only the new
  store**: the backups in the old one leave the list and cannot be restored from the portal, and nothing expires them any
  more. Chart 0.6.4 names the object after its schedule and its store. A changed schedule is a new object, which **takes one full backup at once**, and a run of the old one that
  is not over is stopped. The files stay: same folder, same retention.
- **A database on which such a change was refused already** gets free either way: `SET_BACKUP` with the schedule that the
  `409` names, or `bump-chart` to 0.6.4 ([chart pin](#chart-pin--platform-update)), which then applies the new schedule.
- **`bump-chart` to 0.6.4 takes one full backup of each MariaDB database it moves**, and stops a backup that runs. With many
  databases move them one by one, not all at once.

**Restore always produces a NEW database** (the physical backups only lay down on a fresh data
directory, the source keeps running):

```json
POST /api/v1/project/{projectId}/cloud
{"type": "DATABASE_CLUSTER", "data": {
  "name": "orders-recovered", "engine": "postgresql", "version": "17",
  "replicas": 1, "cpu": 2, "memoryGiB": 4, "storageGiB": 20,
  "restoreFrom": {"sourceDatabaseId": "pc-d-1a2b3c4d", "targetTime": "2026-11-01T09:30:00Z"}}}
```

`sourceDatabaseId` must be a database of the same project, engine and version with backups enabled;
`targetTime` (RFC3339) is optional. What an engine makes of it, and what else it asks for:

| Engine | Restore |
|---|---|
| postgresql | The same major version, also one that is out of support, on the Debian release of the source. Recovers to `targetTime`; omitted, replays the archive to its end |
| ferretdb | The same version, because it names a matched pair of frontend and DocumentDB images. Recovers to `targetTime`; omitted, replays the archive to its end |
| mariadb | The same version. Restores one file: the one that `backupName` names, else the newest one that started at or before `targetTime`, else the newest one. Not both fields; a field that is not text, or only blanks, is `400`. The new database does not start yet ([below](#what-mysql-and-mariadb-still-lack)). Changes made after that backup are not replayed, also for a replicated database |
| mysql | The same version and `backupName`: a `PerconaServerMySQLBackup` of the source that succeeded, from `LIST_BACKUPS` (scheduled runs are named `cron-<databaseId>-…`). `targetTime` answers `400`: the chart runs no binlog server, and the operator would leave the new database empty |

A restored postgresql database takes the `max_connections` that the source has when the restore is requested, but at
least 100, PostgreSQL's default. The other settings start at their defaults. `SET_PARAMETERS` replaces the whole set,
so when you set them again, include `max_connections`: left out, it returns to the default of 100. Wait until the new
database is ready before you change its settings. Until then `SET_PARAMETERS` can answer `409` and offer only `{}`: do
not send it, it removes `max_connections` and the restore can pause. A smaller restored database gets the value too,
and the portal checks only that it is from 10 to 5000, whatever the size: give the new database enough memory for it.

PostgreSQL's recovery pauses for good, and the new database stays in progress, when the archive says that the source
allowed more connections than the new database does. **Three cases still do that**:

- `max_connections` of the source is raised while the restore runs. Do not raise it until the new database is ready. If
  it was raised and the restore is paused, delete the new database and restore again.
- It was raised and then lowered or cleared again after the base backup that the restore starts from. Delete the new
  database, set `max_connections` of the source to the highest value it had since that backup, sending the source's other
  settings with it because `SET_PARAMETERS` replaces the whole set. Wait until that is applied (the source restarts) and
  restore again, with the same `targetTime` if you had one. Or take a new backup of the source
  with `CREATE_BACKUP`, wait until it is completed and restore without a `targetTime`: this recovers only the latest
  state. If the source can do neither, restore to a `targetTime` before the last transaction that the source committed
  before the raise. Everything committed after `targetTime` is missing from the new database. A time between that
  transaction and the raise does not work: recovery reads on to the raise and pauses.
- The base backup was taken while the source was below 100, and `max_connections` was cleared since. The source then has
  no value to take, and recovery runs with the lower one of the backup. Delete the new database, set `max_connections`
  of the source to 100, together with its other settings, wait until that is applied and restore again.

Select the source database's **service and region**, whatever the engine.
The source ID must identify one database in the project. A duplicate ID across locations is ambiguous.
Before creating anything, the portal also reads the source Application on that service. Its chart values must
be synced and point to the configured backup store; the database itself can be degraded. A conflict (`409`)
means the source could not be confirmed. Refresh the database and check its backup settings. If the cluster
cannot be read (`503`), wait until it is available. Neither check verifies that a base backup and enough WAL
exist to reach the requested time. PostgreSQL recovery uses the archive and optional time, not a named backup.

For mariadb the portal reads the store instead, before anything is created, and gives the operator the time of the very
file it found, whose name it keeps in `restore.backupName`. A change of the source that is not applied yet, such as another schedule, is not in the way; a version
upgrade that is not applied yet is. No file at or before the time, or a named file that expired, answers `409` and says
which files there are; a store that does not answer is `503`, and nothing is created. Before, such a restore made a new
database that waited for ever.

The operator can be told a time, not a file, and each instance of the new database reads the store by itself. A file that
leaves the store before the last one has read it is therefore lost to the restore. When it expired, normally every older
file did so before it, and the operator waits for ever; when an older one is still there (a file deleted by hand, or an
expiry that failed on the older one), the operator takes that one.
The new database's `status_message` names the lost file while it is being filled. Before you restore a file that is about
to expire, set a longer retention on its source, where the store takes one ([limits](#limits-of-mariadb-backups)).

### Limits of MariaDB backups

Every backup of a MariaDB database is a full copy of it. On the platform-managed store these copies share the room with the
log archive of every PostgreSQL database, and a full store stops that archive. So on this store:

| What | Limit | Otherwise |
|---|---|---|
| Schedule | One fixed minute and one fixed hour, on the days you want: at most one run a day. The schedule a database has already is taken again, whatever it is | `400` |
| Retention | 1 to 7 days | `400` |
| `CREATE_BACKUP` | Not while the store holds three backups that began in the last 24 hours, whatever started them, and not while the one asked for last has no file yet (after an hour it counts as failed) | `409`, with the time from which on to try again |
| The store does not answer, or has no bucket for the project | No backup is started | `503` |

These refusals carry `errors.details.reason` = `mariadb_backup`. **Room to plan** for the sum of the data of all MariaDB
databases, before compression: 8 times with the daily schedule and 7 days, 24 times if each database gets three backups a
day. It is a figure to plan with, not a hard bound: a run by hand that takes longer than an hour does not hold the next one,
each changed schedule takes one backup at once, also while three are there, and a database with a more frequent schedule from
before the limit keeps it until somebody changes it. An operator-configured store has none of these limits. A database that
kept more than 7 days before the limit goes on; its next `SET_BACKUP` has to name 7 or less.

### What mysql and mariadb still lack

The policy, the project's bucket, the limited user and its S3 permissions are in place for both. These gaps were found
in the operators' sources and the chart, not on a cluster, but for the ones that name the drill. Close the first two before mysql
is offered, the next two before the console offers a restore of mariadb again, and the last before mariadb is offered with
a recovery to an exact time:

- **mysql backups:** the Percona backup Job calls the database pod on port 6450. Its pod carries the backup's name in
  `app.kubernetes.io/instance`, not the database id, so the namespace's default deny and the chart's NetworkPolicy
  block the call, on any store.
- **mysql restores on the platform-managed store:** the Percona operator lists the backup in the store from its own
  namespace before every restore. The store's ingress fence admits the database namespaces, the gateway, the admin
  sources and the host, not the operator's namespace.
- **mariadb restores:** a backup carries the `root` password of its source, and the operator makes another one for the new
  database, which then restarts for ever. The customer's console offers no restore of MariaDB for that reason, neither next
  to a backup nor in the form for a new database; the API takes the request, and the database it makes is billed. Run on
  a local cluster ([the drill](ci-release.md#the-mariadb-drill), D1): with the source's password copied into `<id>-root`
  before the create, the same restore comes up with its rows.
- **mariadb restores from one instance into three:** a database of one instance writes no binary log, so its backup has no
  position from which the operator can start replicas. The new database gets the rows and never becomes ready (D11 of the
  drill). From three instances into three it works, and from one into one.
- **mariadb binlogs:** mariadb-operator archives them only from a database with `spec.pointInTimeRecoveryRef`, which the
  chart does not set, so ProxCloud never asks for a replay. A replay also makes the operator read the archive's index
  from its own namespace, which the same fence blocks.

## Pricing (DigitalOcean parity)

The seed price plan carries **one `database_cluster` rule per engine** (filter `engine eq …`),
rated on the pre-multiplied totals and derived from DigitalOcean's managed-databases price
list (monthly/730h; derivation table in `deploy/seed/price-plan-seed.json` `_readme`):

| Engine | vCPU/h | GB-RAM/h | GB-disk/h | DO anchor |
|---|---|---|---|---|
| postgresql, mysql, mariadb, ferretdb | $0.002740 | $0.015068 | $0.000295 | $15.15/mo (1c/1GB/10GB), exact at small tiers |
| valkey | $0.002945 | $0.014658 | $0.000295 | $15/mo (1c/1GB/10GB) |
| opensearch | $0.002740 | $0.006164 | $0.000295 | exact on all three DO tiers |
| kafka | — | $0.028767 | $0.000295 | DO prices the 3-broker cluster; RAM-rated |

Example: a PostgreSQL 2 vCPU / 4 GB / 60 GB single node rates to $60.90/mo (DO: $60.90);
Kafka with three 2c/2GB brokers at 40 GB each rates to about $149/mo (DO: $148.80).
Re-derive when DO reprices.

## HA and write-node failover (why the endpoint never moves)

The customer-facing address is the LB Service address. Failover never changes it; the "flip to
the new write node" happens INSIDE the cluster, behind the LB:

| Engine | Write-path routing behind the LB |
|---|---|
| postgresql | LB Service selects `cnpg.io/instanceRole: primary`; CNPG re-labels pods on failover/switchover, so the Service endpoints flip to the new primary |
| mysql | LB targets the Percona operator's HAProxy pods; HAProxy follows the group-replication primary election |
| mariadb | LB targets the chart-owned HAProxy, whose backend is the operator's `<id>-primary` Service — the operator re-points its endpoints on switchover/failover |
| ferretdb | LB targets the stateless frontends, which talk to the CNPG `-pg-rw` Service (operator-managed) |
| valkey | beta — routing unverified until the operator CRD is pinned |
| opensearch | LB targets all nodes (every node coordinates); cluster re-elects internally |
| kafka | Strimzi-created LBs: ONE bootstrap address + one per broker (advertised addresses), so N+1 LoadBalancer Services per cluster; partition leadership moves internally |

Clients reconnect to the SAME host:port and land on the new primary. No DNS TTL. In a planned restart nobody can write
for some seconds ([Planned restarts](#planned-restarts)). When the machine of a postgresql primary is lost it is longer:
44 to 75 seconds in the test below and up to 87 in an earlier series, on a cluster that calls a machine lost after 16
seconds. Kubernetes' own default is 50 seconds, so count on about a minute and a half, sometimes more. This holds while
the CloudNativePG operator runs. When it is lost with the same node, count on
[about six minutes or more](#when-the-cloudnativepg-operator-is-lost-too).

### What a failover can lose

A failover happens when the primary fails without a clean stop, for example with its machine. A planned restart, a new
size or an update of a postgresql or ferretdb database loses nothing that was confirmed: the old primary first hands
everything to the replicas.

| Engine | Instances | Confirmed writes a failover can lose |
|---|---|---|
| postgresql, ferretdb | 1 | none: there is no failover. The database is away until its instance runs again on its volume |
| postgresql, ferretdb | 2 | the last ones: a write is confirmed before the replica has it |
| postgresql, ferretdb, chart before 0.6.2 | 3 | the last ones, as with 2 |
| postgresql, ferretdb, chart 0.6.2 or later | 3 | none when one machine fails while both replicas follow; the exceptions are below |
| mysql | 3 | none when one machine fails: the group's majority has a write before it is confirmed |
| mariadb | 2 or more | none while a replica answers. After 10 seconds without an answer the primary confirms alone |
| valkey | 2 or more | the last ones: a write is confirmed before a replica has it |
| opensearch | 3 | none for an index with a replica shard, which is OpenSearch's default. An index without one is away with its node |
| kafka | 3 | none for a producer with `acks=all` on a topic with the chart's defaults (three copies, `min.insync.replicas` 2): two brokers have the record. The last ones with `acks=1`, or on a topic that was made with less |

The table is about the data. A ferretdb database is reached through its frontend, one pod with any number of instances:
when its machine is lost, clients cannot connect until the pod runs on another one, also when no write is lost.

The postgresql rows with two and three instances are measured (below); ferretdb has the same setting on the same
kind of `Cluster` and was not tried. The other engines are read in their and their operators' documentation and in the
chart, not tried.

**Three instances of postgresql or ferretdb** (`spec.postgresql.synchronous` on the CloudNativePG `Cluster`: `any`, `1`,
`preferred`). A write is confirmed once one of the two replicas has it on disk. What that means:

- **Every write waits for a replica.** With one client that writes without a pause, the median write took 4.2 to 7.8 ms
  instead of 2.0 to 4.1 ms (three runs each). All instances were on one computer: a real network adds its round trip.
- **Writes go on without a replica**, after a pause, while the CloudNativePG operator runs
  ([without it](#when-the-cloudnativepg-operator-is-lost-too) they wait). With the machine of one replica lost there was no pause. With both
  lost at once nobody could write for 78 seconds (machines called lost after 16 seconds), then the primary confirmed
  alone. What it confirms alone can be lost, also for some seconds after a replica is back.
- **"Ready" is not "follows the primary".** CloudNativePG waits for every replica that is Ready, also for one that is up
  and cannot follow. While the other replica answers, nothing is noticed. If that one goes too, **every write waits until
  one of them follows again**. In a test nobody could write for 88 seconds, until the machine of the other replica was
  started again. The database's page names such an instance when its log says why
  ([below](#an-instance-that-does-not-follow-its-primary)). The operator sees every one: it is missing in
  `select application_name, state from pg_stat_replication` on the primary.
- **Two instances that stop together are not covered**: the primary and the replica that had the write on one machine
  ([small sites](#several-instances-on-a-small-site)), or one failure right after the other. The third takes over with
  what it has.
- **A client can opt out**: `SET synchronous_commit = local`, also on its role or database, confirms before a replica has
  the write. It is no parameter of the console, and CloudNativePG refuses `synchronous_standby_names` as one.
- **An existing database** takes it with `bump-chart` to 0.6.2, one that is scaled from one or two to three instances
  with the scaling, when its chart is 0.6.2. CloudNativePG reloads the configuration: nothing restarts, and no write
  failed in the test (longest wait 0.7 seconds).

**Why not with two instances.** The one replica is then the only one that can confirm. In a test it was up but could not
follow: every write waited for the 128 seconds until it was repaired by hand, and would have waited longer. With the old
setting writes went on. An old primary that cannot follow after a failover is that state (#1200), so the failover itself
could stop the database. Losing the machine of the replica also stopped writes, for 17 seconds, where three instances did
not notice. Offer three instances where confirmed writes matter.

**Why `failoverQuorum` is off.** With it CloudNativePG fails over only when it can prove that a replica has every confirmed
write. In the test of a double failure (the replica away for a while, then the primary's machine lost and the stale
replica back) it held the failover back, and nothing was lost; without it the stale replica took over and all writes of
the time it was away were gone, 10,332 of 21,975 in the test. That was a cluster of two instances with the setting of
three; with three the other replica must be gone too. But "held back" has no end when the old primary does not
come back: somebody must then promote an instance by hand (`kubectl cnpg promote`), and the console neither shows the
state nor can do that. It also refuses a failover when the primary and one replica stop together. CloudNativePG 1.30
still calls it experimental in its documentation.

**The measurement** (2026-12-23, CloudNativePG 1.30.2 and PostgreSQL 18.7, a kind cluster in a virtual machine on a busy
computer). The CloudNativePG operator ran on the control plane node, which no test stopped. Five clusters with several
clients that write all the time. In each of seven rounds the node with the primaries lost its network and their processes
were killed; in two of the rounds the whole node was killed. Then every confirmed write was looked for on the new
primary:

| Instances and setting | Kills that lost writes | Writes lost | Nobody could write, median |
|---|---|---|---|
| 3, before chart 0.6.2 | 1 of 7 | 4 | 47 s |
| 3, chart 0.6.2 | 0 of 7 | 0 | 50 s |
| 3, chart 0.6.2 with `failoverQuorum` | 0 of 7 | 0 | 51 s |
| 2 (as the chart has it) | 3 of 7 | 9 | 45 s |
| 2, with the setting of three | 0 of 6 | 0 | 45 s |

The last row counts six kills: after the one of round 5 the check could not connect, and a later one found nothing lost. Every old
primary followed again after its node was back. In an earlier series of 35 kills two old primaries, both of a cluster of
two instances, could not follow again and had to be rebuilt. There two instances lost 1 write in one kill with their own
setting, and 3 in one kill with the setting of three, because the replica was just back and not waited for yet. Three
instances lost nothing in that series, with either setting.

### An instance that does not follow its primary

After a hard power loss the history of an instance can have gone another way than the new primary's. It then never
follows again, and CloudNativePG leaves it as it is. For postgresql and ferretdb databases with several instances the
database's row names such an instance in `database.stuck_instances`, and the database's page shows it. Each entry has:

- `name`;
- `since`: when its pod was last Ready. For a pod that is Ready on the timeline of an earlier primary it is the time of
  the last failover;
- `reason`, read from the last 200 lines of its log. A line counts when it is less than six minutes old: PostgreSQL
  repeats it;
- `rebuild`: whether a rebuild is offered. It is when the log says that the histories differ or that the primary no
  longer has the changes the instance missed.

An instance is named after five minutes. Without a reason in the log it is named after 15, with no rebuild on offer: it
may still be replaying. The key is absent when there is nothing to name, while the primary changes, and while the disk is
full. An instance that is Ready on the primary's timeline is named too, at once, when its log says that the primary dropped the
changes it needs, which happens with the [limit of the log](#when-the-disk-is-full) or when its replication slot is gone;
`since` is then the oldest such line of those 200, so it can be later than the real start. For this the sync reads the end
of the log of every replica. Where the log has no limit, as without backups, `reason` also says that the disk can fill, and
to rebuild the instance or grow the storage.

`REBUILD_INSTANCE {instance}`, **Rebuild** on the page, deletes the volume and the pod of that one instance, as
`kubectl cnpg destroy` does. CloudNativePG then makes a new one under a new name, as a copy of the primary. It reads the
cluster first and answers `409`, with nothing deleted, for the primary, for an instance that nothing says cannot follow,
while the primary changes, and while the primary is not Ready: the instance could then hold the last good copy. The
other instances are not touched. If another instance does not report its state either, CloudNativePG can wait with the
new one until that one is repaired or rebuilt too.

**When a machine has just failed, wait a minute before a rebuild.** Kubernetes takes about 40 seconds to notice that a
machine is gone, and until then a primary on it still counts as Ready.

The provider's credential needs `delete` on pods and `get` and `delete` on volume claims for it. A managed-services
platform gets them with platform chart 0.1.6. On a database cluster you run yourself, apply
[rbac.yaml](../deploy/dbaas-cluster/rbac.yaml) again. Until then the action answers `409` and says so.
None of this has run on a lab.

### When the disk is full

This is about postgresql and ferretdb. PostgreSQL stops when it has no room for its next log file. CloudNativePG then
waits (`Not enough disk space`), fails over to no other instance, and enlarges no volume.

- **The row says it**: `database.disk_full: true`, and `status_message` "The disk is full. Grow the storage, and the
  database goes on by itself, usually within a few minutes." The customer's page shows it with the button **Grow
  storage**. The operator sees the sentence under **Clients → Cloud resources**, in the list and on the resource's page.
- **`RESIZE_STORAGE` enlarges the volume claim of every instance**, which it leaves to CloudNativePG at any other time.
  First it asks the cluster for each claim, as a dry run. When one is refused the action answers `409` with the reason and
  nothing changes: the storage class does not allow expansion, or the provider's credential may not patch claims. It
  answers `409` too while the claims of the instances cannot all be read. Then the size is stored, and only then
  the claims grow. So no volume is larger than the size that is stored and billed, also when two API replicas grow the
  database at once or the caller goes away, and a claim never gets smaller.
- **It can be repeated.** While the disk is full the size the database has already is taken too, and enlarges the claims
  that are still smaller. A growth by a release before v0.18.0 leaves such claims, and so does one that the cluster refused
  halfway, for example at a quota: that answers `409` and says that the size is stored. Once the database runs,
  CloudNativePG enlarges such claims itself. When there are none the answer is `409`: choose a larger size, or wait.
- **[Autoscale](#vertical-autoscale-opt-in-surcharge-priced)** does the same when its disk leg is on. It stores no size that the
  cluster refuses, and no larger one before the volumes have the one before.
- **The right it needs:** `patch` on volume claims. A managed-services platform gets it with platform chart 0.1.7. On a
  database cluster you run yourself, apply [rbac.yaml](../deploy/dbaas-cluster/rbac.yaml) again.

**With backups, the log kept for an instance that does not follow has a limit.** The primary keeps its log for every other
instance until that one has read it, before v0.18.0 without a limit, until its disk was full. Now `max_slot_wal_keep_size` is a
quarter of the disk, and 512 MB at least, which CloudNativePG keeps anyway: 5 GiB of a disk of 20. It applies with several
instances and backups only. **It is no hard bound on the disk.** PostgreSQL drops the log at a checkpoint, so until the next one there
is more, usually up to `max_wal_size` (1 GB unless set), which PostgreSQL aims at and can exceed under heavy writes. A disk
of 1 or 2 GiB can still fill that way.

- **Without backups there is no limit, on purpose.** Nothing else has the log then: an instance that lost its place could
  not catch up, would stay Ready with old data, and a failover to it could lose every write since. So one that does not
  follow can fill the disk. The page names it and says so: rebuild it, or grow the storage. A full disk can grow again.
- **Turning backups on brings the limit**, with a reload, on database chart 0.6.4 or later. The log in the store begins
  then, so an instance that was behind already can miss a part of it: rebuild it if the page still names it. The portal never takes a
  database off its store again; a chart rendered without the backup block has no limit either.
- **A new database** has it from database chart 0.6.4. **A running one** gets it from `bump-chart`, or from the
  upgrade of a managed-services platform where the `Cluster` names none. PostgreSQL reloads it: nothing restarts. On a
  new chart it grows with the storage; what the platform upgrade wrote stays until the database takes the chart. One that
  had one instance at that upgrade and backups gets it with its next instances, because `SCALE_REPLICAS`
  [takes the provider's chart](#several-instances-on-a-small-site). With a backup store the operator configured it keeps its chart: use `bump-chart` first.
- **An instance that falls behind by more than that** reads the log from the backup store when the database has
  backups: CloudNativePG gives every instance a `restore_command` that asks the backup plugin, and the plugin reads
  the database's own store. PostgreSQL 15 to 17 then follows the primary directly again. **PostgreSQL 18 does not**:
  the instance goes on reading the store, some minutes behind, until it is rebuilt, because CloudNativePG 1.30.2 does
  not make its replication slot anew. Both are named on the page with **Rebuild**.
- **If all other instances fall that far behind at once, on PostgreSQL 18**, for example because their machines were
  away for long, writes on a database of three instances wait once they are back: they count as ready, and none
  confirms a write. Rebuild one, and writes go on.
- **A replication slot that a customer made**, for a change data capture tool for example, has the same limit on a database
  with several instances and backups. When its reader falls further behind the slot is lost, and the reader must start with a new copy.
- **What else fills the disk is not limited**: data, and the log that waits for a backup store that does not answer.

Tried with plain PostgreSQL containers (17.12 and 18.7): the limit takes effect with a reload, a replica that was
stopped for less than it follows again, and one that fell further behind reads the archive and then behaves as said
for its version. The rest is read in the sources of CloudNativePG 1.30.2 and its backup plugin 0.15.1. On a test site
a full database went on within a minute after its claims were enlarged by hand; the action itself has not run on a
lab.

### A larger disk for mysql

`RESIZE_STORAGE` and the autoscale tick grow a mysql database from database chart 0.6.4, which turns on
`enableVolumeExpansion` on its `PerconaServerMySQL`. Before that Percona's operator left the volumes as they were, while
the new size was stored and billed. On an older chart the action now answers `409` and changes nothing, and the tick
leaves the disk alone: use [`bump-chart`](#chart-pin--platform-update) first.

- **What the operator does:** it enlarges the volume claims of all instances at once, while they run, also when the
  database is not ready. Until they all have the size it makes no other change to the instances. Then it replaces the
  StatefulSet, whose volume size cannot be changed, and the pods stay.
- **It can restart the instances, one after another**, after that: when the new StatefulSet differs from the one the pods
  came from, for example after a parameter that needed a restart. The operator's own tests count with it. A database of one
  instance is away while it restarts. Grow it when that is acceptable.
- **The storage class must allow expansion.** Otherwise the operator writes an event on the claim, takes the size back
  on its own object and reports an error, and ArgoCD writes the size again. The database serves on and reads `DEGRADED`, and
  the size stays stored and billed. A quota that is used up does the same. Allow it on the class, or raise the quota.
- **`bump-chart` by itself restarts nothing** from chart 0.6.2 or 0.6.3; from an older one it replaces the pods. The
  upgrade of a managed-services platform changes no chart of a mysql database. A database whose size was raised on an older
  chart gets it on its volumes with the bump, as above.

Read in the source of Percona Operator for MySQL 1.3.1 (`pkg/controller/ps/volumes.go`), not run on a cluster. The field is
there in every version with the `ps.percona.com/v1` API that the chart uses.

### When the CloudNativePG operator is lost too

This is about postgresql and ferretdb. Only the operator picks a new primary, and only the operator takes a lost replica
off the list the primary waits for. The platform runs it as one pod on a machine of the node group `system`. When that
machine is lost, Kubernetes by default waits 50 seconds and then another 300 before it starts the pod on another one, so
about six minutes. With no other `system` machine that has room, it starts when the lost one is back. Until it runs:

- **A primary that was lost at the same time is not replaced.** Nobody can write, with any number of instances.
- **A primary of three instances (chart 0.6.2 or later) that lost both replicas at the same time confirms no write.**
  This is the case where three instances share two Proxmox nodes, and the node with both replicas and the operator is
  the one that fails. With two instances, or with three on an older chart, that primary writes on.

This is read in the source of CloudNativePG 1.30.2 and in what the platform installs; it was not tried.

### Several instances on a small site

Where the instances of a database go is the provider's setting, and which instance counts an engine offers is
`config.database.engines.<engine>.replicas`. What fits which site:

| Site | `zoneKey` | `antiAffinity` | Three instances |
|---|---|---|---|
| 3 or more Proxmox nodes with database machines | `topology.kubernetes.io/zone` | `required` | on any chart |
| fewer nodes, 3 or more database machines | `kubernetes.io/hostname` | `preferred` | on any chart |
| fewer of both | `kubernetes.io/hostname` | `preferred` | from database chart 0.6.2 |

The offer is `[1, 3]` in all three. On an older chart the portal holds a new database to the number of machines
(`databaseMaxNewReplicas` in the service list, and a `400` at create). To offer less, write less into `replicas`.

On a managed-services platform each run writes `replicas` and the three keys of `scheduling` from the `dbaas` group, over
what is there; `machines` is the group's count, and its minimum when it autoscales. Elsewhere they are yours to write.

- A chart before 0.6.2 does not read `antiAffinity`: it always puts each instance on a machine of its own.
- `SCALE_REPLICAS` writes the provider's placement when it adds instances, so a database made with one instance, or
  before the provider had a placement, gets the current one; a setting the provider no longer has goes back to the
  chart's default. A lower count changes no placement.
- **A postgresql or ferretdb database on a chart older than 0.6.2 takes the provider's chart in the same change**, when
  that is 0.6.2 or later: with the older one its primary restarts in place, without a switchover, and its instances cannot share a
  machine. So does one with backups on a chart older than 0.6.4 when the provider's is that or later: the older one has no
  [limit of the log](#when-the-disk-is-full). The new chart by itself restarts neither engine. Three cases keep the chart: a lower count, a database with a
  backup block on a store the operator configured, and a database on a chart before 0.5.1, which named older PostgreSQL
  images. For the last two use `bump-chart` first, the last with
  [parameters set by hand](#silent-connections) if it has several instances. Every other engine keeps its chart.
- It answers `409` in one case: the location is `preferred`, `machines` is lower than the count asked for (or not
  set), and the database is still on a chart older than 0.6.2 after that. Move it to the provider's chart first
  ([bump-chart](#chart-pin--platform-update)).
- **What happens to the instance that runs.** CloudNativePG first makes the new instances and waits until they are
  ready. If the placement of the old one then differs, it replaces that pod once, as in a
  [planned restart](#planned-restarts): new connections are refused for 5 seconds, or for up to 180 on a database that
  still has the long shutdown (`shutdown_wait_seconds`), and then until an instance takes writes again. The scale dialog
  names the seconds of the database. `kubernetes.io/hostname` with `preferred` is CloudNativePG's own default, so there nothing
  is replaced (read in the source of CloudNativePG 1.30.2, not run on a lab).
- **What it does not survive.** With fewer than three nodes, several instances can run on one node and stop together
  with it. The project's service list says so in `databasePlacementNote`, and the console shows it at create and in
  the scale dialog. A postgresql or ferretdb primary that is left alone can also have to
  [wait for the operator](#when-the-cloudnativepg-operator-is-lost-too).

### Actions a database does not take now

All of these answer `409` and change nothing. They are decided on the database's Application as it is at that moment.

- **`UPGRADE` and `SET_PARAMETERS` wait for an earlier change**: `An earlier change of this database is not applied
  yet. Wait until it is, then try again`. With several instances and chart 0.6.2 or later CloudNativePG refuses a new
  image and new parameters in one change, and that change would then never be applied. "Applied" means that ArgoCD has
  put the current settings on the cluster; the database need not be healthy. There is one exception:
  `SET_PARAMETERS` with exactly the parameters that were applied last is taken whatever else waits, except for the MariaDB
  databases of the next point. So parameters that the operator refused can be taken back; the refusal names the ones to
  send. Set the right ones after that.
- **`RESIZE_STORAGE`, `SCALE_REPLICAS` and turning backups on wait for a new version of a postgresql or ferretdb database**
  (`A new version of this database is not applied yet`), for the same reason: from chart 0.6.4 the
  [limit of the log](#when-the-disk-is-full) moves with the storage and comes with the second instance and with backups. The autoscale tick leaves the disk alone meanwhile. They wait only
  until the `Cluster` has the version, not until the database is healthy. A database with a full disk is grown also when ArgoCD tried
  the new version and failed: waiting does not help it.
- **`RESIZE_STORAGE` of a mysql database** is refused on a chart before 0.6.4, where its volumes
  [would not grow](#a-larger-disk-for-mysql).
- **A MariaDB database with several instances is not restarted before chart 0.6.2 is on the cluster**: `RESTART`,
  `RESIZE` and `SET_PARAMETERS` are refused (`UPGRADE` always is, with `400`), and the autoscale tick leaves its CPU and
  memory alone. On an older chart the application's user may write on a read-only server, and writes that reach the old primary while the
  operator moves it are lost. No confirmation overrides this. Move the database to chart 0.6.2 or later. The actions are
  taken again when a sync with that chart has succeeded. That sync ends only once the database's proxies are replaced,
  which closes the connections that hold the old right. From then on the actions are taken also while the database is
  down. If that sync failed, repair the cause and sync the Application again.
- **What the `app` user of MariaDB may no longer do** from chart 0.6.2 on: write while the server is read-only
  (`READ ONLY ADMIN`), give that right to others and, on 10.6, anything that needs `SUPER`, such as `SET GLOBAL`. Set
  parameters in the console instead.

### What a MariaDB database does not take

These answer `400` and change nothing:

- **`SCALE_REPLICAS`.** mariadb-operator copies the data to added instances only where replication ran before, and one
  instance has none: the new ones would start empty, and a failover to one of them would lose the rows. With fewer
  instances the first pod stays, whichever one takes the writes. Choose the number when you create the database. For an
  existing one create a new database with the number you want and copy the data with a dump (`mariadb-dump`). The address
  changes, what is written after the dump is missing, and both databases cost money until the old one is deleted. A restore
  is no way there yet ([why](#what-mysql-and-mariadb-still-lack)).
- **`UPGRADE`.** A database stays on its version. The backups of the old version stay in its folder, and nothing would keep
  a restore from reading them as the new one's. Copy the data with a dump into a new database of the version you want.
  Both ways need an engine that the location still sells: where the catalog says `closed`, no new database can be made.
- **`MANAGE_ACCESS` with `backupFirst: true`.** The backup would run after the change, and removing a logical database
  deletes its data. Make a dump first, or take a backup and wait until it is completed, then make the change without
  `backupFirst`. Only an operator can get data back from a backup [for now](#what-mysql-and-mariadb-still-lack).

New databases get the versions of the provider's catalog; MariaDB is offered in 11.8. Databases on 10.6, 10.11 and 11.4
keep running and keep their backups, also where the catalog does not list their version. The row of a
MariaDB database carries `replicas_ready` and, while it is not ready, what its operator says in `status_message`.

## Vertical autoscale (opt-in, surcharge-priced)

`SET_AUTOSCALE {enabled, maxCpu, maxMemoryGiB, maxStorageGiB}` — for every engine, on a DB cluster that you set up
yourself with the prerequisites below.

**Not on a managed-services platform.** A platform run installs no VerticalPodAutoscaler. From v0.17.1 on
`enabled: true` answers `400` with the reason on a provider that a platform run registered, for every engine, and the
console says so on the database's page (`databaseAutoscaleRefusal` in the project's service list). It is refused also
where you added the VPA to the platform cluster by hand, and for new ceilings of a database that has autoscale on.
Before v0.17.1 it could be turned on: without the VPA the sync of the database's Application then fails on the
VerticalPodAutoscaler, every later change of the database waits behind it, and the surcharge is billed. Such a
database takes its changes again once its owner presses **Turn off autoscale** on its page (`enabled: false`). Every
change that waited, such as a new size, then takes effect and can restart the database. ProxCloud does not turn it off
by itself. On the platform cluster, this prints the id and the project of each database that has it on:

```bash
kubectl get applications.argoproj.io -A -l proxcloud.io/project -o jsonpath='{range .items[?(@.spec.source.helm.valuesObject.autoscale.enabled==true)]}{.metadata.name}{"\t"}{.metadata.labels.proxcloud\.io/project}{"\n"}{end}'
```

Design: **the VPA is the brain, ProxCloud is the hand**. The chart renders a
VerticalPodAutoscaler in `updateMode: Off` (recommendation only — a VPA that evicts database
pods on its own schedule is a data-safety hazard); each sync cycle ProxCloud reads the
recommendation, clamps it into the customer's ceilings and applies it through the SAME values
patch RESIZE uses, so the operator performs its own safe rolling change. Disk rides the same
tick: when any of the database's PVCs passes 80% full (kubelet volume-stats via the provider's
Prometheus metrics config), the volume grows 20% (grow-only), up to `maxStorageGiB`. A postgresql or ferretdb database
whose [disk is full](#when-the-disk-is-full) already is grown too. A mysql database grows from
[chart 0.6.4](#a-larger-disk-for-mysql) on.
`maxCpu` and `maxMemoryGiB` are whole numbers from 1, `maxStorageGiB` from 0 (0 turns the disk leg
off), each up to the provider's limit (by default 32, 128 and 2048); outside that the answer is a
`400` such as `maxStorageGiB must be a whole number from 0 to 2048`. A ceiling set before the
provider's limit was lowered stays stored, and the tick stops at the limit.

Scale-UP only by design — automatic shrink flaps and is where databases lose caches; scaling
down stays a deliberate customer RESIZE. Billing: the scaled-to size bills through the normal
declared-size totals (the tick raises the declared values), plus a flat surcharge
(`autoscale_enabled`, $0.0137/h ≈ $10/mo per database) while enabled. Prerequisites on the DB
cluster: the VPA recommender, and Prometheus metrics config on the provider for the disk leg —
see `deploy/dbaas-cluster/README.md`.

## Planned restarts

**A planned restart of a postgresql or ferretdb database closes open connections after 5 seconds.** That holds for a
restart asked for, turning backups on, a new size and a setting that needs a restart. The
database chart sets it from 0.6.1 on (`smartShutdownTimeout: 5`); it is no setting. PostgreSQL first shuts down in
*smart* mode, which refuses new connections and waits for the open ones, and a pooled connection never ends by itself.
After the 5 seconds it shuts down in *fast* mode: open transactions roll back, and nothing that was committed is lost. *Immediate*
mode is not used here.

How long a database of one instance takes no connection, measured with clients connected (PostgreSQL 18, a one-node test
cluster with the images on the node; a real volume adds the time it needs to detach and attach):

| What | 5 seconds | CloudNativePG's default, 180 seconds |
|---|---|---|
| Backups turned on | 20 to 31 s; 48 s the first time on a node, which pulls the sidecar's image | 209 s |
| The operator moves to a new version, without in-place updates (before v0.17) | 21 s | 200 s |
| Restart from the console | 24 s | not measured |

**A move of the operator restarts no database** from v0.17 on: it replaces its instance manager inside the running pods
([A database operator move](managed-services.md#a-database-operator-move)).

**With several instances** the replicas restart first. From chart 0.6.2 on the old primary then shuts down and an updated
replica takes over: nobody can write in between, 4 to 9 seconds in a test, and up to 14 with backups. On an older chart the
primary restarts in place, as with one instance: 19 seconds or more without writes in the test. The platform upgrade to this
release sets the switchover on a database that has several instances then. One that gets them later has it from its new chart
([`SCALE_REPLICAS`](#several-instances-on-a-small-site)).
Turning backups on restarts it in place on every chart.

**When the platform or a machine restarts** ([more](managed-services.md#when-a-machine-or-a-proxmox-node-stops)):

| | One instance | Several instances |
|---|---|---|
| Upgrade of a managed-services platform from 0.16.x | No restart. No write on a new connection failed on test sites (PostgreSQL) | The same |
| An upgrade that replaces the machines | Away: 75 seconds on a one-node site, 4 minutes 8 seconds on a lab | An instance on another machine takes over; not measured |
| The machine that runs it stops | Away until the machine is back, and up to 90 seconds more, when its volume is on that Proxmox node | An instance on another machine takes over: 66 to 74 seconds without writes on a test site when the primary's machine lost its power |
| The only Proxmox node, or the only `dbaas` machine, stops | Away until it is back | The same |

To get several instances use `SCALE_REPLICAS`, **Scale replicas** in the console
([what it does to the instance that runs](#several-instances-on-a-small-site)). The database's page recommends it while the database
has one instance and the engine offers more.

**An application must reconnect**, and should try again for a minute.

**A database on an older chart has the 180 seconds** until one of these gives it the 5. The first two do not restart it,
and the third restarts it once with the 5 seconds already in place:

- the upgrade of a managed-services platform to this release, which sets the field on every postgresql and ferretdb
  database before its first wave ([A database operator move](managed-services.md#a-database-operator-move)); the
  installer's stage 50 does the same;
- `bump-chart` onto 0.6.1 or later ([below](#chart-pin--platform-update));
- turning backups on, on the platform's store, when the provider's chart is 0.6.1 or later.

The database's row carries the live value as `database.shutdown_wait_seconds` (postgresql and ferretdb; absent while it
cannot be read), and the console's dialogs state it. They say 180 when it is absent. In the same way
`database.replicas_ready` is how many instances are ready, beside `database.replicas`, the number asked for. While it is
lower, the database's page shows "1 of 3 ready" and keeps reading.

By hand, for one database: `kubectl -n pc-db-<project> patch clusters.postgresql.cnpg.io <id> --type merge -p
'{"spec":{"smartShutdownTimeout":5}}'` (`<id>-pg` for ferretdb). ArgoCD leaves it, because the older chart does not name
the field.

The other engines do not wait for open connections. With an idle session and a running query, a plain container of the
image stopped in 0.3 s (mariadb), 3.8 s (mysql) and 0.3 s (valkey).

## Silent connections

A connection on which nothing is sent does not notice that the other end is gone. From chart 0.6.3 the database's side
asks after 60 silent seconds, and closes the connection when three questions, 10 seconds apart, get no answer: 90 seconds
in all (TCP keepalive).

- **postgresql and ferretdb:** `tcp_keepalives_idle`, `tcp_keepalives_interval` and `tcp_keepalives_count` on the
  `Cluster`. The kernel's default was over two hours. PostgreSQL reloads them: no restart, and open connections get them
  too. A running database gets them with `bump-chart`, or from the upgrade of a managed-services platform, which writes
  them where the `Cluster` names none. For ferretdb this is the connection between the FerretDB front end and its
  PostgreSQL. An application talks to the front end, where nothing changes.
- **mariadb:** the HAProxy in front probes the client and the server. When the server's machine is gone, the proxy closes
  the client's connection too, where a silent one stayed open for up to 8 hours. A running database gets it with
  `bump-chart`, which replaces the proxies, as every bump does, and so ends the open connections once.

**The client needs a keepalive of its own as well.** When the machine that holds the client's connection loses its power,
or the address moves to a machine that does not know the connection, nobody is left to tell the client. For libpq that is
`keepalives_idle=60 keepalives_interval=10 keepalives_count=3` in the connection string; most other drivers and pools have
the same. Not measured on a lab.

On a database cluster you run yourself, bump postgresql and ferretdb databases to 0.6.4 before a later chart that changes
the PostgreSQL image: with several instances CloudNativePG refuses a new image and new parameters in one change. A database with several
instances on a chart before 0.5.1, which named older images, meets that already on the way there: ArgoCD's sync fails
and nothing changes. Set the parameters on its `Cluster` before the bump, which restarts nothing, with 256 times the GiB
of its storage as the [limit of the log](#when-the-disk-is-full) (here 20 GiB; 512MB at least; leave it out for 0.6.3, and for a database without backups): `kubectl -n pc-db-<project> patch clusters.postgresql.cnpg.io <id> --type merge -p
'{"spec":{"postgresql":{"parameters":{"tcp_keepalives_idle":"60","tcp_keepalives_interval":"10","tcp_keepalives_count":"3","max_slot_wal_keep_size":"5120MB"}}}}'`
(`<id>-pg` for ferretdb). ArgoCD leaves them. The upgrade of a managed-services platform does this by itself. If such a
database got more storage after that, set the limit again before the bump.

## Chart pin / platform update

From chart 0.6.0 a new PostgreSQL database runs an image on Debian 13. An existing one keeps its image when it takes the
chart; [managed-postgresql-version-baseline.md](managed-postgresql-version-baseline.md) says why, and how to move it.

Databases keep their chart pin when the provider's `chartVersion` moves. Operator override:
`GET /api/v1/admin/service/{id}/db-clusters` lists pins; `POST .../db-clusters/bump-chart`
(all) or `POST .../db-clusters/{clusterId}/bump-chart` (one) re-pins onto the provider's
current version, which must be one exact version (`0.6.3`, not `0.6.x`). An older chart than the database has is refused
(`409`; `bump-chart` for all lists it under `errors`). A database whose own pin is a range counts as on the version ArgoCD
resolved it to, and is refused while ArgoCD names none.
To stop a new chart, put the provider's pin back, and the databases that have it already keep it. Two actions of a customer move a postgresql or ferretdb database too: turning backups on, on the platform's
store, and [more instances](#several-instances-on-a-small-site).

From chart 0.5.2 a PostgreSQL (or FerretDB) database of one instance has no PodDisruptionBudget
(`enablePDB: false` on its CloudNativePG Cluster). With the budget, a drain of the database's node
waited without limit, because the budget of a single instance allows no eviction; that blocks
every replacement of the node. Without it the drain evicts the pod and the database restarts on
another node of the group: it is down for that restart. Databases of more than one instance keep
their budget. The platform BOM names the chart version (`tenantCharts.database` in
`deploy/platform/platform-bom.yaml`, or `GET /api/v1/admin/platform/bom` on a running portal):
a managed-services platform installed from this release
registers its database provider with it, and an upgrade to this BOM writes it on the provider. An
existing database takes the change with `bump-chart`, once the provider pins
0.5.2 or later; until then it keeps its budget. On CloudNativePG 1.30.1 the bump of a database of
one instance from 0.5.1 to 0.5.2 removed its budget without restarting it (one production site,
2026-11-20: the same pod and postmaster start, no failed connection).

From chart 0.6.1 a planned restart of a postgresql or ferretdb database is short
([Planned restarts](#planned-restarts)) and its first backup waits until the database is healthy. The bump itself
restarted no PostgreSQL database (test cluster, from 0.5.3). Such a sync waits for the database, and ArgoCD reads no
newer values while a sync waits: so when a database is changed, the portal ends the sync that still runs, and a size
that fits reaches a database that is down because its size did not. A delete ends that sync too: ArgoCD deletes nothing
while a sync runs.

An upgrade of a managed-services platform that replaces the platform cluster's machines checks
this before it starts: its plan lists every PodDisruptionBudget on the platform cluster that
allows no disruption (`drain_blocked`, with namespace and name, the customer's name of the database and
the project), and the replacement is refused
until none is left. For a database that is the bump above
([managed-services.md](managed-services.md#the-platform-clusters-machines)). The database is then
down while its machine is replaced; take a backup of it first.

## Connection secrets (contract, pinned by TestConnectionSecretContract)

| Engine | Secret | Exposed account |
|---|---|---|
| postgresql | `<id>-superuser` (CNPG-minted; `<id>-app` for databases created without superuser access) | `postgres` role, `username`/`password` keys, database `app` |
| ferretdb | `<id>-pg-app` (CNPG backend `<id>-pg`) | same keys, Mongo wire |
| mysql | `<id>-secrets` (operator-minted) | `root` under key `root` (PS has no declarative app users) |
| mariadb | `<id>-auth` (**ProxCloud-provisioned**) | user `app`, database `app` |
| valkey | `<id>-auth` (**ProxCloud-provisioned**) | ACL user `default` |
| opensearch | `<id>-admin-password` (operator-minted, default securityconfig) | `username`/`password` keys |
| kafka | `<id>-auth` (**ProxCloud-provisioned**, KafkaUser BYO-password) | SASL user `<id>-app`, SCRAM-SHA-512 |

The ProxCloud-provisioned secrets live OUTSIDE the Application on purpose: a chart-generated
password would re-roll on every ArgoCD render, and values must never carry secrets (the
Application CR is readable by anyone with argocd read).

## Troubleshooting

- **Endpoint stuck pending** — `kubectl -n pc-<project> get svc <id>-lb`; empty
  `EXTERNAL-IP` → MetalLB (events on the Service; an exhausted or misnamed
  `config.database.lbAddressPool` parks the Service `<pending>`).
- **Database stays PROGRESSING with "Waiting for room on the database nodes"** — a pod of the
  database cannot be scheduled: no database node has the CPU or memory its size asks for
  (requests equal limits, at least 1 CPU). A create is not refused for it; the database's row
  carries the scheduler's sentence in `database.status_message` (the tenant's database page
  shows it under the status), for example `0/4 nodes are available: 1 Insufficient cpu, ...`.
  The pod starts by itself once a node it can run on has room. A group of a fixed size needs you:
  delete or shrink another database, or add a machine. A group that
  [autoscales](managed-services.md#node-autoscaling) may be adding a machine already, or may be unable to: it is at its
  maximum, or at its share of it on the one Proxmox node this instance needs (the maximum is split evenly over the nodes).
  The portal's token may not read which, so the text names both. The autoscaler writes it on the pod
  (`kubectl -n pc-db-<project> describe pod <pod>`): `TriggeredScaleUp` means that a machine is on its way,
  `NotTriggerScaleUp` that none comes, with the reason; then raise the group's maximum. The field is
  absent while every pod has a node and once the database is READY. Nothing counts the room before a create.
- **Replica pod Pending** — the zone anti-affinity is a hard rule; fewer zones than
  `instances` leaves the surplus pod unschedulable. Add a zone, lower the replica count or set
  `config.database.scheduling.zoneKey` to a key the nodes do vary on; from chart 0.6.2 `antiAffinity: preferred`
  makes the rule a soft one.
- **MariaDB with several instances: the HAProxy pods are missing or keep their old configuration (chart 0.6.2 or later)** —
  they are applied after the database's users, databases and grants. One of those that is not Ready stops the sync before
  them: `kubectl -n pc-db-<project> get users.k8s.mariadb.com,databases.k8s.mariadb.com,grants.k8s.mariadb.com`.
- **"The disk is full"** — [grow the storage](#when-the-disk-is-full). If the row still says so after some minutes, look at
  the claims (`kubectl -n pc-db-<project> get pvc -l cnpg.io/cluster=<id>`, `<id>-pg` for ferretdb): `CAPACITY` below the
  new size means that the storage has not enlarged the volume; the claim's events say why.
- **Database shows PROGRESSING with sync `OutOfSync` and backups on (postgresql)** — the
  `barmancloud.cnpg.io` `ObjectStore` CRD is missing: install `plugin-barman-cloud`.
- **Application Degraded on first create (ferretdb)** — frontend crash-loops until the CNPG
  backend accepts connections; the startup probe absorbs the normal window.
- **A backup was asked for and the history does not show it (postgresql, ferretdb, chart 0.6.1 or later)** — backups
  are applied once the database is healthy. Look at the database's own status first; the backup follows by itself.
- **A restart took over three minutes** — the database still has the 180 seconds: `kubectl -n pc-db-<project> get
  clusters.postgresql.cnpg.io <id> -o jsonpath='{.spec.smartShutdownTimeout}'` ([Planned restarts](#planned-restarts)).
- **A deleted database's Application stays with a `deletionTimestamp`** — ArgoCD deletes nothing while a sync runs
  (`status.operationState.phase` is `Running`), and a sync that waits for an unhealthy database does not end by itself. The
  portal ends it at the delete, and every sweep tries again, from 30 minutes after the database was created.
- **`not managed by proxcloud — refusing`** — the object lacks the
  `app.kubernetes.io/managed-by: proxcloud` label; pre-existing/hand-made objects are invisible
  and untouchable by design.
