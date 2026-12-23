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
`kubernetes.io/hostname`.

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
- `config.database.engines` — the curated catalog (versions / default / replicas / `beta`).
- `config.database.lbAddressPool`, `config.database.scheduling.zoneKey`,
  `config.database.storageClasses` — the MetalLB pool, the replica spread key and the storage
  allowlist (see Networking on Proxmox).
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
  readEndpoint?, dashboards?, sso?, restoreFrom?}}`. A version out of support (PostgreSQL 14) answers `400` with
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
  `RESIZE {cpu,memoryGiB}`, `RESIZE_STORAGE {storageGiB}` (grow-only), `SCALE_REPLICAS`,
  `UPGRADE {version}` (catalog-gated, upward-only vs live values; off for valkey),
  `RESTART`, `RESET_PASSWORD` (returned once), `SET_ALLOWED_CIDRS`, `SET_SSO` (opensearch only:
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
  Dashboards). Engine-gated via `dbaas.Capabilities`.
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
store configured`, and `LIST_BACKUPS` answers an empty list: a database there has no backups.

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
without a base backup underneath it restores nothing. ProxCloud writes a per-database Secret
`<id>-backup-s3` on the DB cluster (the values never carry credentials). `SET_BACKUP
{enabled?, schedule, retentionDays}` changes the schedule (a 5-field cron, `""` = on demand
only; the store stays wired so continuous archiving and point-in-time recovery keep working),
`CREATE_BACKUP` takes one now and `LIST_BACKUPS` reads the engine's backup objects live, newest first: `name`, `phase`,
`createdAt`, `startedAt`, `finishedAt` and `error`, the operator's own text on why a run failed (empty when it did
not fail). For mariadb it is always empty: its operator keeps no object per run. The console shows it under the run.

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
  the primary is back. Open connections are closed after 5 seconds with chart 0.6.1, which the next point brings, and after 180
  where the provider still has an older one. The console says which before the click. For mysql the
  Percona operator adds its backup sidecar to the pods; for mariadb the chart adds the backup objects and leaves
  the `MariaDB` object as it is. Neither was tried on a cluster, so the console says that the database can restart.
- **A postgresql or ferretdb database takes the provider's chart in the same change**, if that is newer than its own:
  it restarts anyway, and only chart 0.6.1 and later have the short restart and the right first backup. mysql and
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
| mariadb | `PhysicalBackup` (`onDemand` stamp). With `instances > 1` the chart also renders a `PointInTimeRecovery`, but no binlogs are archived yet (below) |
| mysql | Percona `backup.storages` (xbcloud) with a weekly full and daily incrementals, plus `PerconaServerMySQLBackup` for on-demand |

Retention is a recovery window only for postgresql and ferretdb: barman keeps the older base backup the window still
needs. mariadb-operator deletes a backup once it is older than the retention, and the Percona operator keeps a number
of full backups. With the weekly schedule and 7 days, both hold little more than the newest full backup right after it
is taken. Choose a daily schedule or a longer retention for a mariadb or mysql database that must reach further back.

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
| mariadb | The same version. Restores the last physical backup taken at or before `targetTime`; omitted, the newest one. Changes made after that backup are not replayed, also for a replicated database |
| mysql | The same version and `backupName`: a `PerconaServerMySQLBackup` of the source that succeeded, from `LIST_BACKUPS` (scheduled runs are named `cron-<databaseId>-…`). `targetTime` answers `400`: the chart runs no binlog server, and the operator would leave the new database empty |

Select the source database's **service and region**, whatever the engine.
The source ID must identify one database in the project. A duplicate ID across locations is ambiguous.
Before creating anything, the portal also reads the source Application on that service. Its chart values must
be synced and point to the configured backup store; the database itself can be degraded. A conflict (`409`)
means the source could not be confirmed. Refresh the database and check its backup settings. If the cluster
cannot be read (`503`), wait until it is available. Neither check verifies that a base backup and enough WAL
exist to reach the requested time. PostgreSQL recovery uses the archive and optional time, not a named backup.

### What mysql and mariadb still lack

The policy, the project's bucket, the limited user and its S3 permissions are in place for both. These gaps were found
in the operators' sources and the chart, not on a cluster. Close the first two before mysql is offered, and the third
before mariadb is offered with a recovery to an exact time:

- **mysql backups:** the Percona backup Job calls the database pod on port 6450. Its pod carries the backup's name in
  `app.kubernetes.io/instance`, not the database id, so the namespace's default deny and the chart's NetworkPolicy
  block the call, on any store.
- **mysql restores on the platform-managed store:** the Percona operator lists the backup in the store from its own
  namespace before every restore. The store's ingress fence admits the database namespaces, the gateway, the admin
  sources and the host, not the operator's namespace.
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

Clients see a few seconds of connection resets during a failover, reconnect to the SAME
host:port, and land on the new primary. No DNS TTL.

## Vertical autoscale (opt-in, surcharge-priced)

`SET_AUTOSCALE {enabled, maxCpu, maxMemoryGiB, maxStorageGiB}` — available on every engine.
Design: **the VPA is the brain, ProxCloud is the hand**. The chart renders a
VerticalPodAutoscaler in `updateMode: Off` (recommendation only — a VPA that evicts database
pods on its own schedule is a data-safety hazard); each sync cycle ProxCloud reads the
recommendation, clamps it into the customer's ceilings and applies it through the SAME values
patch RESIZE uses, so the operator performs its own safe rolling change. Disk rides the same
tick: when any of the database's PVCs passes 80% full (kubelet volume-stats via the provider's
Prometheus metrics config), the volume grows 20% (grow-only), up to `maxStorageGiB`.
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
restart asked for, turning backups on, a new size, a setting that needs a restart, and a move of the operator. The
database chart sets it from 0.6.1 on (`smartShutdownTimeout: 5`); it is no setting. PostgreSQL first shuts down in
*smart* mode, which refuses new connections and waits for the open ones, and a pooled connection never ends by itself.
After the 5 seconds it shuts down in *fast* mode: open transactions roll back, and nothing that was committed is lost. *Immediate*
mode is not used here.

How long a database of one instance takes no connection, measured with clients connected (PostgreSQL 18, a one-node test
cluster with the images on the node; a real volume adds the time it needs to detach and attach):

| What | 5 seconds | CloudNativePG's default, 180 seconds |
|---|---|---|
| Backups turned on | 20 to 31 s; 48 s the first time on a node, which pulls the sidecar's image | 209 s |
| The operator moves to a new version | 21 s | 200 s |
| Restart from the console | 24 s | not measured |

**An application must reconnect**, and should try again for a minute.

**A database on an older chart has the 180 seconds** until one of these gives it the 5. The first two do not restart it,
and the third restarts it once with the 5 seconds already in place:

- the upgrade of a managed-services platform to this release, which sets the field on every postgresql and ferretdb
  database before its first wave ([A database operator move](managed-services.md#a-database-operator-move)); the
  installer's stage 50 does the same;
- `bump-chart` onto 0.6.1 or later ([below](#chart-pin--platform-update));
- turning backups on, on the platform's store, when the provider's chart is 0.6.1 or later.

The database's row carries the live value as `database.shutdown_wait_seconds` (postgresql and ferretdb; absent while it
cannot be read), and the console's dialogs state it. They say 180 when it is absent.

By hand, for one database: `kubectl -n pc-db-<project> patch clusters.postgresql.cnpg.io <id> --type merge -p
'{"spec":{"smartShutdownTimeout":5}}'` (`<id>-pg` for ferretdb). ArgoCD leaves it, because the older chart does not name
the field.

The other engines do not wait for open connections. With an idle session and a running query, a plain container of the
image stopped in 0.3 s (mariadb), 3.8 s (mysql) and 0.3 s (valkey).

## Chart pin / platform update

From chart 0.6.0 a new PostgreSQL database runs an image on Debian 13. An existing one keeps its image when it takes the
chart; [managed-postgresql-version-baseline.md](managed-postgresql-version-baseline.md) says why, and how to move it.

Databases keep their chart pin when the provider's `chartVersion` moves. Operator override:
`GET /api/v1/admin/service/{id}/db-clusters` lists pins; `POST .../db-clusters/bump-chart`
(all) or `POST .../db-clusters/{clusterId}/bump-chart` (one) re-pins onto the provider's
current version.

From chart 0.5.2 a PostgreSQL (or FerretDB) database of one instance has no PodDisruptionBudget
(`enablePDB: false` on its CloudNativePG Cluster). With the budget, a drain of the database's node
waited without limit, because the budget of a single instance allows no eviction; that blocks
every replacement of the node. Without it the drain evicts the pod and the database restarts on
another node of the group: it is down for that restart. Databases of more than one instance keep
their budget. The platform BOM pins 0.5.2: a managed-services platform installed from this release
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
allows no disruption (`drain_blocked`, with namespace and name), and the replacement is refused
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
  The pod starts by itself once room is free: delete or shrink another database, or add a
  machine to the group. The field is absent while every pod has a node and once the database
  is READY. Nothing counts the room before a create.
- **Replica pod Pending** — the zone anti-affinity is a hard rule; fewer zones than
  `instances` leaves the surplus pod unschedulable. Add a zone, lower the replica count or set
  `config.database.scheduling.zoneKey` to a key the nodes do vary on.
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
