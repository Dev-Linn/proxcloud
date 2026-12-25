# C2: Containers

ProxCloud spans three zones: the **management cluster** (a Kubernetes cluster that
runs the portal), the **Proxmox cluster** (the hosts, the platform-owned VMs and
the tenant VMs), and **build and delivery** (CI, registry, charts). Storage comes in
two tiers, described at the end.

Status legend and maintenance rule: [README.md](README.md).

## C2a. Management cluster

```mermaid
flowchart TB
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a
  classDef planned fill:#f2f2f2,stroke:#8a8a8a,stroke-dasharray:5 5,color:#555555

  browser["Browsers, MCP clients, SigV4 callers"]:::impl

  subgraph mgmt["Management cluster (Kubernetes)"]
    gw["Gateway / Ingress<br/>HTTPRoute or Ingress per host"]:::impl
    webc["web/client SPA<br/>React, nginx"]:::impl
    weba["web/admin SPA<br/>React, nginx"]:::impl
    api["proxcloud-api (Go)<br/>:8080 /api/v1, /admin-api/v1, /e2b, /mcp, SSE<br/>:8081 health, job triggers, callbacks<br/>CSI gateway listener (off by default)"]:::impl
    sched["Scheduler and jobs<br/>in the API process, PostgreSQL lock"]:::impl
    pg["PostgreSQL<br/>pgdoc JSONB document store"]:::impl
    workers["Bounded durable workers<br/>PostgreSQL primary, always running"]:::impl
    reader["Optional history/metrics replica<br/>explicit opt-in only"]:::impl
    kc["Keycloak<br/>realms + config-cli import"]:::impl
    argo["ArgoCD<br/>managed K8s and DBaaS apps"]:::impl
    capi["Cluster API + CAPMOX"]:::impl
    mlb["MetalLB"]:::impl
  end

  pve["Proxmox VE API :8006"]:::impl
  s3off["Off-site S3 backups"]:::planned

  browser --> gw
  gw --> webc
  gw --> weba
  gw --> api
  gw --> kc
  api --- sched
  api --> pg
  api --- workers
  workers -->|"enqueue, lease, retry, finance on primary"| pg
  api -.->|"history/metrics only; configured failure = 503"| reader
  api -->|"JWKS, Admin API: identity providers, users, realm mail server"| kc
  api -->|"Applications"| argo
  api -->|"API token"| pve
  api -->|"CSI gateway token of csi@pve, made by the API"| pve
  capi -.->|"services cluster VMs"| pve
  pg -.->|"WAL archive"| s3off
```

ArgoCD is not deployed by the ProxCloud chart. The managed Kubernetes and DBaaS
providers expect an ArgoCD instance on a management cluster and write
`Application` objects to it (see [managed-k8s.md](../../managed-k8s.md) and
[managed-dbaas.md](../../managed-dbaas.md)). In split mode the installer builds that
management cluster, the services cluster, as VMs through Cluster API.

The API and durable workers always use the **writable primary** (`-rw` for CNPG).
The optional reader is for history/metrics only; empty means primary fallback,
configured failure means 503 for those reads. It is never a queue/finance endpoint.
Mail keeps its existing SMTP path until the separate durable outbox is wired.
Existing deployments follow the [drain/reconcile and retain runbook](../../postgres-jobs-migration.md):
Helm needs a prior stored retained manifest, Argo needs live `Prune=false,Delete=false`;
new defaults alone do not protect a historical broker/PVC.

### API surfaces

All surfaces are served by the single `proxcloud-api` binary (`cmd/api/main.go`,
router in `internal/server/server.go`).

| Surface | Port | Auth | Purpose | Status |
|---|---|---|---|---|
| `/api/v1/**` | 8080 | OIDC bearer (customer or admin realm) or personal access key `pk.sk` | Customer API, plus the operator routes under `/api/v1/admin/**` (admin realm, permission-gated) | Implemented |
| `/admin-api/v1/**` | 8080 | AWS SigV4 (`hmac_keys`) or the admin-api realm (its client has no flow on the realms the chart and Compose derive, so there it is SigV4) | Public admin API for automation | Implemented |
| `/mcp` + `/.well-known/oauth-protected-resource` (also as `/.well-known/oauth-protected-resource/mcp`) | 8080 | OIDC bearer (RFC 9728 discovery names one authorization server, the customer realm, whose public client `proxcloud-mcp` agents sign in with; the audience of that name binds a token to `/mcp`, required with `PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE`, logged when missing otherwise) or a `pk.sk` API key | MCP server; tools dispatch in-process through the app router. Every answer of `/mcp` carries `X-Accel-Buffering: no`: a `subscriptions/listen` stream stays open after its first event, and a proxy must not hold it. The operator check `GET /api/v1/admin/mcp/reach` asks these paths, the identity provider's metadata URLs and a listen stream from the API itself, through its public URL and the edge (the stream with the caller's own bearer, sent only to that URL) | Implemented |
| `/api/v1/events/{projectId}` | 8080 | OIDC bearer (a short-lived stream token is not built yet) | Server-sent events per project | Implemented |
| `/openapi.json` | 8080 | public | OpenAPI 3.1 document of the customer API (`/api/v1` without `/admin/**` and `/internal/**`); `TestOpenAPIParity` holds it to the router | Implemented |
| `/livez` | 8080 | public | Liveness target of the API port: static `ok`, asked by the `:8081` liveness probe | Implemented |
| `/actuator/health*`, `/__build` | 8081 | none; not routed by the chart's gateway or ingress | Liveness, readiness, build info | Implemented |
| `POST /debug/<job>` | 8081 | none; not routed by the chart's gateway or ingress | Manual job triggers, `gen-hmac-key` included, only with `PROXCLOUD_JOBS_DEBUG_TRIGGERS` on (development and lab); the scheduler does not mount them. Production runs a job on demand through `/api/v1/admin/job/*` (admin credential) | Implemented |
| Billing service callbacks | 8081 | shared token | Suspend/resume and mail callbacks from an external billing service | Implemented |
| CSI gateway `/api2/json/**` | `PROXCLOUD_CSI_GATEWAY_ADDR` (TLS only; off when empty) | per-cluster credential `csi@proxcloud!<clusterId>`, only its SHA-256 stored | The PVE calls a tenant cluster's proxmox-csi controller may make, each checked for ownership, sent on with one gateway token per Proxmox provider, which the API makes (stage 10 of a platform's first install, or the operator's action) or the installer does. Called by the proxmox-csi controllers of new tenant clusters, which run on the services cluster (`PROXCLOUD_CSI_GATEWAY_URL`); only the services nodes reach the port (chart NetworkPolicy) | Implemented |
| Load balancer gateway `PUT /lb/v1/state` | the same listener | per-cluster credential `lb@proxcloud!<clusterId>`, only its SHA-256 stored | A tenant cluster's whole load balancer state (its Services of type LoadBalancer with their load balancer annotations and affinity, its nodes, and for a Service that ends TLS the hashes of the Secrets it names; a Secret itself only when the portal's answer asked for its hash; beside the state, the Services that are being deleted, each with its keep-address annotation as the object has it then; protocol 2 from v0.11.1, which only adds to 1); stored, then the cluster's balancer pair converges in the background. On Docker Compose the listener is opt-in (`--cluster-gateway <address>`, published on that address, self-signed certificate made by the API). Called by each cluster's load balancer controller (`cmd/lb-controller` in the `proxcloud-api` image, on the services cluster next to the control plane, cluster chart 0.1.17; from chart 0.1.19 it sends when a watch of the tenant's Services, Nodes and named TLS Secrets says something changed, and every 30 s), egress limited to DNS, its namespace's control planes and the gateway | Implemented; new clusters get the controller from the BOM's tenant chart when every gate holds; not run on a lab |
| `/e2b/**` | 8080 | a project's `e2b_` sandbox API key (`X-API-Key` or bearer), only its SHA-256 stored | E2B-compatible sandbox API ([e2b-compat.md](../../e2b-compat.md)) | Implemented |
| `/api/v1/internal/sandboxes/**` | 8080 | the sandbox provider's `proxyWakeToken` | sandbox-proxy's wake call for a paused sandbox | Implemented |
| `/api/v1/internal/registry/token` | 8080 | a registry login in the Basic header: a `pcr_` token (only its SHA-256 stored) or a function's derived pull login | Token service of the platform's container registry: signs 5-minute passes ([auth.md](../../auth.md#container-registry-logins)). It refuses every login until a provider of the kind `registry` exists: a platform run registers one, and no release's BOM names its chart yet | Implemented |
| `/api/v1/nocloud/**` | 8080 | the per-VM seed token in the path | cloud-init seeds of servers | Implemented |
| `/api/v1/console/**` | 8080 | the console token in the path | VNC console WebSocket proxy | Implemented |
| SSO discovery and per-org SSO routes (`/api/v1/auth/sso/discover`, `/api/v1/auth/providers`, `/api/v1/organizations/{id}/sso`, `/api/v1/admin/sso`, `/api/v1/admin/sso/platform`) | 8080 | public / OIDC | Email-first login, the portal's sign-in buttons, SSO self-service, operator stop, the read-only list of the realm's providers for everybody | Implemented |

## C2b. Proxmox cluster and storage tiers

```mermaid
flowchart TB
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a
  classDef planned fill:#f2f2f2,stroke:#8a8a8a,stroke-dasharray:5 5,color:#555555

  api["proxcloud-api"]:::impl

  subgraph host["Proxmox VE hosts"]
    papi["pveproxy REST API :8006"]:::impl
    sdn["SDN: zones, vnets, subnets<br/>dnsmasq DHCP, SNAT"]:::impl
    fw["proxmox-firewall (nftables)<br/>datacenter, vnet and VM rules"]:::impl
    sto["Storage profiles<br/>per-node storage ids"]:::impl
    pci["PCI mappings (GPU)"]:::impl
    ha["HA rules and replication"]:::impl
  end

  subgraph tenantzone["Tenant pools, one per project"]
    vm["Tenant servers<br/>full clones, firewall on"]:::impl
    tpl["Project templates<br/>cloned from a tenant VM"]:::impl
  end

  subgraph sys["Platform-owned VMs"]
    mgmtvm["Management cluster VMs"]:::impl
    svc["Services cluster<br/>Kamaji, DB operators, CSI"]:::impl
    rfsvm["RustFS VM"]:::impl
    sbx["Sandbox cluster workers<br/>pool proxcloud-sandbox, vnet pcsbx<br/>gVisor, no CSI, no NAS"]:::impl
    sbxe["Sandbox entry appliance<br/>pool proxcloud-sandbox-entry<br/>HAProxy, TCP 443 passthrough"]:::impl
    sbxr["Sandbox registry (Zot)<br/>on the services cluster, MetalLB 443<br/>blobs in RustFS / RGW"]:::impl
    sbxb["Template build bucket<br/>RustFS / RGW"]:::impl
  end

  subgraph tiers["Storage backends"]
    ceph["Full tier: Ceph<br/>RBD, CephFS, RGW"]:::impl
    zfs["Standard tier: local ZFS"]:::impl
    nas["Standard tier: TrueNAS<br/>NFS, SMB, iSCSI"]:::impl
  end

  pbs["Configured shared backup store / PBS"]:::impl

  api -->|"API token"| papi
  papi --> sdn
  papi --> fw
  papi --> sto
  sdn --> vm
  fw --> vm
  pci --> vm
  sto --> ceph
  sto --> zfs
  sto --> nas
  ha --> vm
  svc --> nas
  svc -->|"tenant clusters' proxmox-csi controllers, per-cluster credential, TLS"| api
  api -->|"CSI migration: tenant API servers, Kamaji admin kubeconfig"| svc
  svc -.->|"control plane, konnectivity"| sbx
  svc -->|"cluster autoscalers: replicas of the MachineDeployments"| svc
  sbxe -->|"443 to sandbox-proxy, TLS ends there"| sbx
  svc -.->|"wildcard certificate, cert-sync"| sbx
  api -->|"entry firewall, HAProxy config (guest agent)"| sbxe
  sbx -->|"image pulls, project account, 443 only"| sbxr
  sbxr -->|"blobs, S3 multipart (Full: RGW)"| ceph
  sbx -->|"build pods: contexts by presigned GET"| sbxb
  sbx -->|"build pods: push, project build account"| sbxr
  sbxr -.->|"Standard: RustFS"| rfsvm
  papi -->|"configured vzdump / restore target"| pbs
```

| Element | What ProxCloud does with it | Status |
|---|---|---|
| Project pool (`<poolPrefix><projectId>`, default prefix `pc-`) | Created at project bootstrap; every tenant VM and template lives in it; sync and teardown are scoped to it. | Implemented |
| Tenant servers | Full clones of an admin template or a project template; flavor, cloud-init, tags; firewall on before first boot. User-data, vendor-data and instance metadata arrive by a platform NoCloud seed: a per-VM token URL on the API on a vnet with DHCP, a `cidata` CD otherwise. | Implemented |
| SDN zones and vnets | One vnet per tenant network, ownership alias `st:<projectId>:<name>`. Isolation mode `shared` (one zone) or `evpn-per-project` (one EVPN zone per project); the cluster firewall rule set separates tenants in both. | Implemented |
| proxmox-firewall | Cluster isolation rules (reconciled every sync), per-VM anti-spoof (ipfilter, macfilter), security groups as cluster firewall groups, and one cluster IP set per group that a rule names as its remote (the group's members, `<group id>-m`). Test connection refuses a cluster with the datacenter firewall off or a node on the legacy iptables firewall. | Implemented |
| Load balancers | HAProxy on platform-owned VMs in the project's pool, one NIC on a project network, one on a public network; config pushed through the guest agent, so the API talks to the guest only through PVE. A new balancer runs on two appliances with keepalived (VRRPv3, unicast over the project network) moving its public address (`lb:<id>`) between them; its UDP listeners are served by the kernel's IPVS (NAT, with a UDP masquerade on the project NIC), filled by a second keepalived in a unit of its own, present only on a pair that has a UDP listener; a balancer made before v0.11.0, or with `ha: false`, stays on one VM. A `tls` or `https` listener ends TLS on the appliance with certificates of the project: the portal keeps each chain and key sealed with its encryption key (`lb_certificates`) and writes them, over the same guest agent path and before the config that names them, into a root-only directory of each appliance. A Kubernetes cluster's balancer is a pair the portal builds from the cluster's state (load balancer gateway): one address per Service, the cluster's workers as members, an idle timeout of an hour. A Service's TCP port ends TLS with the certificates of the `kubernetes.io/tls` Secrets the Service names: the cluster's controller reads those Secrets from the tenant API and hands each one to the portal once, which checks and seals it as a project's certificate, under the cluster's balancer. | Implemented; the pair not run on a lab with a public network, the cluster's balancer not on a lab at all |
| Public networks | Admin-designated bridges with an IPv4 pool; a public NIC (`net1`) gets one address, pinned by ipfilter. The management bridge is refused. | Implemented |
| PCI mappings | GPU flavors reserve concrete mappings on the scheduled node. | Implemented |
| HA rules and replication | Protected VMs with replication and node-affinity rules. | Implemented |
| Platform-owned VMs | Management cluster VMs and the RustFS VM in a dedicated system pool, the platform token has `NoAccess` there. | Implemented |
| Services cluster VMs | The services cluster, in the same system pool. | Implemented |
| Cluster autoscaler | One upstream cluster autoscaler per cluster with a node group that autoscales (cluster chart 0.2.0, `templates/autoscaler.yaml`), at the cluster's Kubernetes minor, next to the cluster's Cluster API objects: on the platform cluster for tenant clusters and the separate sandbox cluster, on the seed for the platform cluster. It reads pods and nodes through the cluster's admin kubeconfig and sets the replicas of its MachineDeployments within the limits the chart writes on them; its Role holds no `delete`, Cluster API drains and removes the machine. | Implemented; run in kind with the real Cluster API core (`test/autoscaler`), not on Proxmox |
| Sandbox cluster | A platform-owned Kamaji cluster from the cluster chart: control plane on the services cluster, workers in pool `proxcloud-sandbox` on their own vnet, gVisor (`runsc`, systrap, `allow-suid` on by default so `sudo` works as on E2B) for tenant code, a Cilium egress guardrail, no CSI token and no NAS dataset. Its CAPMOX token `capmox@pve!sandbox` sees only a node-local ISO store. Its `node-setup` DaemonSet installs E2B's envd and `sandbox-init` on every node (runtime image `proxcloud-sandbox-runtime`), so a provider with envd on and a sandbox domain runs envd as each sandbox's agent (SB5). Tenants reach it only through the portal: the native API (SB3) and the E2B-compatible API at `/e2b` with a project's sandbox API key (SB5); the portal creates, execs into, reads the logs of and deletes Sandbox CRs with its service account, bills them per minute and refuses all new usage while a release gate does not hold, on both APIs alike. Release gates: isolation drops for the sandbox CIDR in both directions (in place, `sandboxCidrs`), NodeRestriction on its control plane (checked by stage 55), single-stack IPv4 (checked by stage 55), per-NIC VM firewall with address pinning and the `unsecured` taint until it is in place (in place, kept by the portal's sync with a narrow `ProxCloudSandboxGuard` role on the pool). Egress leaves through its own SNAT address on the exit node (`sandbox.network.snat`). The portal checks NodeRestriction, the isolation drops and the fence itself before a sandbox provider goes live and again before each create ([managed-sandbox.md §3](../../managed-sandbox.md#3-tenant-api-billing-quota-suspension-and-release-gates-sb3)). Built by installer stage 55 from `deploy/sandbox-cluster/`, with a `sandbox-system` node group (CAPI-set label, tainted), always built, where Cilium's operator, MetalLB's controller, the agent-sandbox controller and, when a sandbox domain is set, `sandbox-proxy` run apart from tenant code; stage 60 registers its sandbox provider `DISABLED` for the operator to set live once the gates hold. | Implemented |
| Sandbox entry | Sandbox ports at `https://<port>-<id>.<domain>` (SB4): a platform HAProxy appliance (the P8-1 appliance with one TCP listener) in its own pool, one NIC public and one on the sandbox vnet, passes 443 to `sandbox-proxy`'s MetalLB address; TLS ends in `sandbox-proxy` with a wildcard certificate cert-manager issues on the services cluster (DNS-01 through PowerDNS with a TSIG key limited to the sandbox zone, or the operator's Secret) and `cert-sync` copies across. The workers' VM firewall admits the appliance alone to that address. Installer stage 56 builds it; the portal's sync keeps the appliance's firewall and HAProxy config ([managed-sandbox.md §4](../../managed-sandbox.md#4-public-entry-tls-and-wake-sb4)). | Implemented |
| Sandbox registry | Zot on the services cluster behind one MetalLB address, TLS from a CA of its own, its blobs in a bucket of the object store (RustFS on Standard, RGW on Full) with a service user limited to that bucket (SB6a). The sandbox nodes pull the built-in templates and `sandbox-proxy` from it (the envd runtime image of SB5 still comes from `images.registry`), each project with an account of its own that reads `library/**` and its own `t/<project>/**` only; template builds push with a per-project build account that writes only its own `t/<project>/**` (SB6b), and the portal can inspect/dry-run unreferenced candidates with its `gc` credential; both real manifest deletion paths are currently held, so the credential is not an automatic pruning authorization. An account sync next to Zot (`sandbox-proxy registry-users`) derives the accounts from the sandbox cluster's tenant namespaces. Installer stage 55 (registry) copies the digest-pinned images of `deploy/templates/images.yaml` in and pre-pulls them on every node; the workers' VM firewall admits that one address and port ([managed-sandbox.md §6](../../managed-sandbox.md#6-the-sandbox-registry-sb6a)). | Implemented |
| Template build bucket | A bucket of the same object store as the registry's blobs, its own service user (SB6b). The portal streams E2B build contexts into it (multipart, `UNSIGNED-PAYLOAD`); build pods on the sandbox workers fetch them with presigned GETs, so the workers' VM firewall and the build namespace's policy admit its one endpoint ([managed-sandbox.md §7](../../managed-sandbox.md#7-custom-templates-sb6b)). | Implemented |
| Shared backup storage / PBS | Owned vzdump archives, guarded tenant restore/delete and configured backup-store selection exist; automatic PBS provisioning and universal schedule/storage acceptance are not implied. | Implemented integration; site prerequisites required |

### Storage tiers

| Tier | Backend | Used for | Status |
|---|---|---|---|
| Full | Ceph RBD / CephFS as Proxmox storage | VM disks on Ceph sites (referenced through storage profiles) | Implemented |
| Full | Ceph RGW | Tenant buckets: per-project RGW user, keys, quotas, bucket settings | Implemented |
| Standard | Local ZFS (`zfspool`) | VM disks, pinned to the node holding the storage | Implemented |
| Standard | TrueNAS NFS as a capacity-class profile ("Capacity HDD (NFS)") | Bulk data volumes only: no boot disks, databases or snapshots (API-enforced) | Implemented |
| Standard | TrueNAS NFS and SMB tenant file shares, NAS-created stores for templates and backups | `SHARE` product through the WebSocket API; datasets `nas-templates`, `nas-backup` | Implemented |
| Standard | TrueNAS NFS dataset per tenant cluster, csi-driver-nfs | Kubernetes RWX (`shared-file` class) | Implemented |
| Standard | Shared LVM on a TrueNAS iSCSI LUN | Boot-capable shared profile, no snapshots (site setup, no code) | Implemented |
| Standard | TrueNAS storage plugin, multipath, LINSTOR, democratic-csi iSCSI | Other shared block | Planned |
| Standard | RustFS | Internal bucket store on sites without Ceph, deployed by the installer | Implemented |
| Standard | RustFS tenant buckets | Bucket product on sites without Ceph | Implemented |
| Both | Admin-declared profile flags (`shared`, `snapshots`, `thin`, `liveMigrate`, `replication`), validated on save against detection | Shown to tenants as volume-type specs | Implemented |
| Both | Per-storage capability detection (type table: tier, default class, flags; per-node active/avail) + admin class override | Provider Storage tab; profile validation; scheduler node restriction and free-space filter; template placement | Implemented |
| Both | Profile `tier` / `class` (derived from its storages) and `bootDisk` / `dbaas` caps, API-gated | Capacity class refuses boot disks (create, retype), server snapshots with an attached capacity disk, and database storage classes named after it; volume billing attributes `profile` and `storage_class` | Implemented |
| Both | HA / replication gating per profile | Protected add-on | Implemented |

A storage profile is a slug mapped to a storage id per node (or `*`) plus
capability flags that may only be a subset of what the detected storage supports.
The scheduler restricts placement to the nodes where the profile's storage is
currently active (`*` = every such node) and skips a node whose profile storage
would drop below `config.storageHeadroomPct` (default 10 %) free after the disk;
a data-volume create checks the same on the server's node. PVE clones to another
node only from shared to shared storage: a template whose volumes all sit on
shared storage (NFS, RBD, CephFS) is full-cloned to a picked node whose profile
storage is shared too; a local template or a local profile is created on the
template's own node only, and a profile not active on that node answers 409. A
detached volume on local storage attaches only to a server on its VM's node (PVE's
disk reassign needs one node, even on shared storage). On shared storage it attaches
to any server on a node where that storage is active: the disk rides a new holder VM (a
carrier, which nothing else may use), which migrates offline without copying data, and
is reassigned on the target's node. `LIST_ATTACH_TARGETS` lists the eligible servers;
anything else is 409. Retype moves the disk to another
profile's storage on the same node (`move_disk`, source deleted); the volume row is
marked moving for the copy, so a sync that sees the new volid first keeps the row, and
the row then follows the disk and keeps its id. The wait and the follow outlive the
request, and a sync leaves a row alone that took its new volid after the sync listed. A retype of a row still marked moving answers 409.
An attach to another server follows the same way: the reassign gives the disk a new volid, and the row
keeps its id, its name and its bill item (an attach of a row still marked moving answers 409). In both, a new
volid that a row of another project still holds (a reused VM number) is not taken: that row stays, the action
archives the volume's own row, and the sync gives the volume a new one once the stale row is retired. A server's delete
that keeps its data volumes follows too: each moves to the project's holder under a new volid, and its row, which the
delete marks moving from the retire to the follow, keeps its id, its name and its bill item. A rebuild,
a snapshot rollback and a restore end with a reconcile of the project's volume rows, which
archives the row of a disk that is gone; when it cannot run (a VM of the project locked or unreadable), a
rebuild still archives the row of the boot disk it destroyed. A detached volume can be deleted on its
own. PVE has no name for a disk: the name a tenant gives a volume is the row's
(`data.volume.label`), and a sync carries it over. A profile's class is the lowest effective class
of its storages (admin override, else detected); a capacity-class profile never
takes boot disks, managed databases or snapshots, whatever it claims, and a save
that claims them is refused. Each volume row carries its own profile and storage
class, so price rules can filter on them.

## C2c. Build and delivery

```mermaid
flowchart LR
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a
  classDef planned fill:#f2f2f2,stroke:#8a8a8a,stroke-dasharray:5 5,color:#555555

  test["test.yml<br/>go test, rebrand gate"]:::impl
  docker["docker.yml<br/>api, web, admin,<br/>sandbox-proxy, sandbox-runtime images"]:::impl
  sbxt["sandbox-templates.yml<br/>built-in template images"]:::impl
  vmtools["vm-export-tools.yml<br/>VM export tool image"]:::impl
  capictl["clusterctl.yml<br/>proxcloud-clusterctl image:<br/>clusterctl, kubectl, provider manifests"]:::impl
  capmoximg["capmox.yml<br/>proxcloud-capmox image:<br/>CAPMOX v0.9.2 from source with go-proxmox v0.12.0"]:::impl
  chartmirror["charts-mirror.yml<br/>third-party charts of the platform BOM,<br/>fetched as pinned"]:::impl
  vmexport["vm-artifact-export.yml, export job<br/>self-hosted: copy, sanitize, cold boot, bundle"]:::impl
  vmpublish["vm-artifact-export.yml, hosted jobs<br/>publish (vm-artifacts.yml), attest and verify the attestation, verify by anonymous pull"]:::impl
  vmcatalog["vm-catalog.yml<br/>hosted only, no input: rebuild the VM catalog from main and the registry,<br/>verify each image attestation, push, attest, move v1"]:::impl
  helm["helm.yml<br/>lint, OCI chart publish"]:::impl
  ghcr["ghcr.io<br/>images and OCI charts"]:::impl
  chart["Chart proxcloud<br/>api, SPAs, gateway, Keycloak, CNPG"]:::impl
  platchart["Chart proxcloud-platform<br/>clusterctl hook, provider RBAC, AppProjects,<br/>MetalLB pool"]:::impl
  dbchart["Chart database-cluster<br/>DBaaS engines"]:::impl
  k8schart["Chart proxmox-kamaji-cluster<br/>tenant and sandbox clusters;<br/>kubeadm mode: platform cluster (unused yet)"]:::impl
  sbxchart["Chart proxcloud-sandbox<br/>gVisor runtime, guardrail, identities,<br/>sandbox-proxy; function objects<br/>behind functions.enabled (version: platform BOM)"]:::impl
  inst["Installer (Ansible)<br/>make install, day-2 targets"]:::impl
  compose["One-host Compose install<br/>deploy/compose, proxcloud-up.sh"]:::impl
  host["Single Docker host<br/>portal only"]:::impl
  vmt["VM template pipeline<br/>build.py, Packer, tags"]:::impl
  k8st["K8s node template pipeline<br/>k8s-node-templates.yml, image-builder"]:::impl
  k8sseed["Private build seed<br/>local NoCloud cidata ISO"]:::impl
  mgmt["Management cluster"]:::impl
  pve["Proxmox cluster"]:::impl

  docker --> ghcr
  sbxt --> ghcr
  vmtools -->|"smoke, scan, one tag per commit"| ghcr
  capictl -->|"scan, one push per proxcloud-clusterctl-v* tag"| ghcr
  capmoximg -->|"scan, one push and one attestation per proxcloud-capmox-v* tag"| ghcr
  chartmirror -->|"charts-mirror: push on a charts-mirror-v* tag, a served version is not pushed over"| ghcr
  helm --> ghcr
  chart --> helm
  dbchart --> helm
  k8schart --> helm
  sbxchart --> helm
  platchart --> helm
  ghcr -->|"helm install, ArgoCD"| mgmt
  ghcr --> inst
  ghcr -->|"released api, web, admin images"| compose
  compose -->|"Traefik, Keycloak, PostgreSQL, API, consoles"| host
  inst -->|"k3s, ArgoCD Applications, register"| mgmt
  inst -->|"API: roles, tokens, stores, VMs"| pve
  inst -.->|"Optional SSH with root privileges: gateway MAC announcements on SDN nodes"| pve
  inst --> vmt
  vmt -->|"templates in pc-templates"| pve
  k8st -->|"static mode: private seed generation"| k8sseed
  k8sseed -->|"exact owned ISO upload; attach for install only"| pve
  k8st -->|"verify seed detachment/deletion, then tag node templates"| pve
  ghcr -->|"tool image, pulled by pinned digest"| vmexport
  pve -->|"template guard (API), read-only disk copy (storage mount)"| vmexport
  vmexport -->|"cold boot: two clones, guarded cleanup"| pve
  vmexport -->|"three-file bundle and public evidence (run artifacts), their sha256 (job outputs)"| vmpublish
  vmpublish -->|"VM image by the digest of its own push, provenance attestation, anonymous pull check"| ghcr
  vmpublish -->|"catalog-refresh: workflow dispatch, no data"| vmcatalog
  ghcr -->|"image tags, manifests, attestations (verified)"| vmcatalog
  vmcatalog -->|"signed catalog v1-serial, bundle, pointer v1"| ghcr
```

The one-host Compose install (`deploy/compose`) runs the same released API and console
images on a single Docker host behind Traefik, with Keycloak and PostgreSQL next to them.
It carries the portal only: no management cluster, no ArgoCD and no managed services.
Its Keycloak realm files are generated from the chart's realm templates and a test keeps
them equal.

`vm-export-tools.yml` builds the image the VM export containers run from
(`images/vm_export/tools/Containerfile`) and pushes it to GHCR under one tag it never replaces,
after a smoke test and the Trivy gate. `images/vm_export/capsule.py` pins one reviewed
digest of it: the export job pulls that digest and starts containers only from its local
ID, so publishing a new tool image changes nothing until a reviewed change moves the pin.

`capmox.yml` builds `proxcloud-capmox` (`deploy/capmox`): the Cluster API provider for Proxmox at the
version the platform BOM names (v0.9.2), from the upstream source of its release tag with the two
commits of upstream pull request 978 (go-proxmox v0.12.0) as a patch pinned by sha256, because the
upstream v0.9.2 image deletes no machine on pve-manager 9.2.30 and later. From `v0.9.2-pc.2` a patch of
our own compares the VM's SMBIOS UUID (or its name) with the machine's before a delete, because Proxmox
reuses VM numbers. On a `proxcloud-capmox-v*`
tag that matches the image's version label and is on `main`, it scans the image with the Trivy gate,
pushes it once and attests its build provenance. The BOM pins the digest as `images.capmox`; the
provider manifest inside `proxcloud-clusterctl` names it for a new platform, and a platform run sets
it on the provider's Deployment of an installed one (`internal/platformlife/capmox.go`). The run also raises the
memory limit of this provider and of the one for Kamaji, which upstream's manifests set too low.

`clusterctl.yml` builds `proxcloud-clusterctl` (`deploy/clusterctl`): clusterctl, kubectl and the
Cluster API provider manifests as a clusterctl local repository, every download checked against a
pinned sha256. clusterctl and kubectl are built from the upstream source of their release tags with a
`go.mod`/`go.sum` patch that raises `golang.org/x/net` and `golang.org/x/text`, because the Trivy gate
refuses the upstream release binaries. On a `proxcloud-clusterctl-v*` tag that matches the image's version label and is on
`main`, it scans the image with the Trivy gate and pushes it once. The clusterctl Job of the planned
managed-services platform (ADR 0009) is to run it by digest, so installing providers needs no GitHub
call; no cluster runs it yet.

`vm-artifact-export.yml` is one manual run from a template in `pc-templates` to a public VM
image. Its `export` job runs on a self-hosted runner inside the lab and holds the image
token but no registry credential: it guards and copies the template read-only, sanitizes
the copy in containers without network, cold-boots two clones through the PVE API and
uploads the three-file bundle plus one public evidence record as run artifacts. The hosted
jobs of the same run publish the bundle to GHCR (`vm-artifacts.yml`, a reusable workflow
that accepts only this run's successful export job, and only for the variant, OS and
Kubernetes version that were dispatched), attest the digest of that push and the sha256 of
the evidence record, check the attestation with the command the run prints, and verify the
image with an anonymous pull. The export job reads its lab secrets from the environment
`vm-artifact-export`; that the export runner accepts no other workflow is a setting of the
organization, not of this repository. The state of a cold boot is kept on the export runner
outside the job's temp directory, so the next run can finish a cleanup the previous one
could not. Details: [VM artifact export and publishing](../../vm-artifact-publishing.md).

`vm-catalog.yml` publishes the VM catalog: the list of VM image packages and of their published images a portal may
offer. It runs on a hosted runner only and takes no input: on a schedule, by hand, and when the hosted
`catalog-refresh` job of an export run dispatches it with no data. It refuses a re-run and a commit that is no longer
the head of `main`, rebuilds the catalog from `images/vm_catalog/` and from the registry, keeps only images whose own
attestation by `vm-artifact-export.yml` (exact identity, subject name and digest) and contract files verify, pushes it
under a new tag, signs it with its own attestation and moves the pointer `v1` last. Portals trust a catalog signed by
this file only. Details: [VM catalog](../../vm-catalog.md).

Both SPA images normalize only nginx's public document root to 0755 directories
and 0644 files; the entrypoint also sets generated `config.js` to 0644 so nginx
workers can serve public assets regardless of checkout or runtime umask.

The Kubernetes template workflow's static build mode delivers a private local
NoCloud `cidata` ISO, not an HTTP seed that depends on a first DHCP lease. Its
network configuration applies to both the live installer and installed build
system, with an explicit Packer SSH address. This seed crosses the runner-to-PVE
storage boundary with temporary build credentials and topology: never publish it
as an artifact or serve it from a public listener. Final guest sanitization and
seed media detachment/deletion precede template publication. Failure or forced
termination is not evidence of cleanup; private per-run state records the exact
owned seed volume for reviewed recovery without indiscriminate deletion. Static
mode refuses same-name existing templates rather than treating NIC removal as
proof of in-guest sanitization. The existing DHCP mode remains an explicit
alternative, not a reason to enable a competing host DHCP server. This delivery
path is covered by synthetic tests; full ISO boot/reboot acceptance remains a
separate controlled canary.

## C2d. Optional managed-services gateway (chart only)

The [gateway chart](../../../deploy/charts/proxcloud-services-gateway/README.md) renders nothing by default.
No platform run installs it or provisions its tenant backend yet. No path here leads to the internal object store.
The gateway runs in its own namespace, separate from both store namespaces. Its TLS Secret stays with the gateway.

```mermaid
flowchart LR
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a
  classDef planned fill:#f2f2f2,stroke:#8a8a8a,stroke-dasharray:5 5,color:#555555

  client["Tenant S3 client"]:::planned
  tls["Operator TLS Secret"]:::impl
  gateway["Chart proxcloud-services-gateway<br/>MetalLB, two HAProxy pods<br/>disabled by default"]:::impl
  store["Tenant objectstore Service<br/>Dedicated tenant-store namespace<br/>RustFS, console off"]:::planned
  tls -->|"read-only certificate and key"| gateway
  client -.->|"HTTPS 443, path-style S3"| gateway
  gateway -.->|"HTTP 9000, original Host and request target"| store
```

## C2e. Optional container registry (in no BOM yet)

The [registry chart](../../../deploy/charts/proxcloud-registry/README.md) renders nothing by default. A platform run installs
it where the settings ask for it and the release's BOM names the chart, which none does yet. The run writes the keys and the
certificate's Secret, and opens the firewall of the sandbox machines where functions are on. The images are on a volume of the registry's own, away from the object storage that holds the
database backups.

```mermaid
flowchart LR
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a
  classDef planned fill:#f2f2f2,stroke:#8a8a8a,stroke-dasharray:5 5,color:#555555

  client["docker, CI, cluster nodes"]:::planned
  cert["TLS Secret<br/>cert-manager over DNS-01, or uploaded"]:::impl
  subgraph pod["One pod, namespace registry"]
    front["Front, registry-front<br/>logins, project borders, quotas"]:::planned
    zot["Zot<br/>127.0.0.1 only, checks each pass"]:::impl
  end
  volume["Volume registry-data<br/>class std-registry, speed limit"]:::impl
  portal["Portal<br/>signs passes of 5 minutes"]:::planned
  run["Platform run<br/>chart, keys, provider"]:::impl
  machines["Sandbox machines<br/>only with functions"]:::planned
  run -->|"over the seed's ArgoCD"| pod
  run -->|"HTTPS 443, before the provider"| front
  machines -.->|"one opening, 443"| front
  cert -->|"read-only"| front
  client -.->|"HTTPS 443, distribution API"| front
  front -.->|"HTTP, loopback"| zot
  front -.->|"/token"| portal
  portal -.->|"repositories, deletes, usage"| front
  zot -->|"images"| volume
  front -.->|"counts bytes, read-only"| volume
```

## Container table

| Container | Technology | Runs where | Status |
|---|---|---|---|
| Helm chart `proxcloud-services-gateway` | HAProxy (image pinned by digest, `docker.io/library/haproxy` 3.2.29) on one HTTPS LoadBalancer, two replicas; `deploy/charts/proxcloud-services-gateway`, tag `proxcloud-services-gateway-v<version>` | Platform system nodes | Implemented (a platform run installs it with the object store; publishes on its own tag, pinned in the platform BOM) |
| Helm chart `proxcloud-registry` | Zot 2.1.24 (minimal build, by digest) behind the front of the `proxcloud-sandbox-proxy` image, one pod on one HTTPS LoadBalancer address, a volume of its own; `deploy/charts/proxcloud-registry` 0.1.0, tag `proxcloud-registry-v*` | Platform system nodes, namespace `registry` | Implemented (the platform run builds it; disabled, not published; the front's image has no pin yet; in no BOM, and not run on a lab) |
| `web/client` | React, Vite, TypeScript, OIDC PKCE; served by nginx (`web/Dockerfile`) | Management cluster | Implemented |
| `web/admin` | React, Vite, TypeScript; served by nginx | Management cluster | Implemented |
| `proxcloud-api` | Go, chi router, one binary (`cmd/api`) | Management cluster | Implemented |
| Scheduler and durable workers | Cron producers require `PROXCLOUD_JOBS_SCHEDULER_ENABLED`; a second scheduler runs the maintenance jobs, which charge nothing, unless `PROXCLOUD_JOBS_MAINTENANCE_ENABLED` is `false`; bounded durable workers always start, including with scheduler/debug off. Owner+epoch and DB-time CAS fence native per-profile billing attempts | Inside every API pod | Implemented (engine/billing; mail outbox follow-up) |
| PostgreSQL | JSONB document store via `internal/pgdoc`; CloudNativePG cluster (default), bundled subchart, or external. A chart hook Job (`seed`) writes the platform and billing configuration into empty tables on install and upgrade | Management cluster | Implemented |
| Legacy RabbitMQ | Not connected to the API or readiness. Default absent; explicit migration-only retain with Helm keep + Argo prune/delete protection. Drain/reconcile and snapshots required **before** omission; no PVC cleanup | Historical management-cluster resource only | Deprecated, retained for recovery |
| Keycloak | codecentric keycloakx subchart + keycloak-config-cli realm import, or an external issuer. The API manages per-org identity providers through the Admin API with the `proxcloud-idp-admin` service account (identity providers and users; the rest of the realm, flows included, read only; in the Keycloak ProxCloud installs also the realm settings, to set the portal's mail server and "Forgot password" in the customer realm). The realm import creates the public client `proxcloud-mcp` of MCP agents in the customer realm (PKCE required, loopback redirects only, no password grant). With per-org SSO the realm import adds the customer realm's sign-in flows `proxcloud first login` and `proxcloud post login` and the flow `proxcloud reset password` (a reset by mail asks for the account's one-time code; in force in the bundled Keycloak) and never deletes a flow or a provider | Management cluster | Implemented |
| Gateway / Ingress | Gateway API `HTTPRoute` or `Ingress` per host (`deploy/charts/proxcloud/templates/gateway`, `api`, `web`) | Management cluster | Implemented |
| ArgoCD | Reconciles the platform (installer `Application` objects with inline values); receives `Application` objects for managed K8s and DBaaS | Management cluster (deployed by the installer, not the chart) | Implemented |
| Cluster API + CAPMOX, MetalLB | Services cluster and tenant K8s workers on Proxmox, load-balancer IPs | Management and services clusters | Implemented |
| Services cluster | Kamaji, DB operators, proxmox-csi (its own, and the controller of each new tenant cluster, against the CSI gateway), csi-driver-nfs | VMs in a system pool | Implemented, without csi-driver-nfs |
| Proxmox VE hosts | pveproxy, SDN, proxmox-firewall (nftables), storage, PCI mappings | Proxmox cluster | Implemented |
| Tenant VMs | QEMU full clones in the project pool | Proxmox cluster | Implemented |
| HA rules and replication | `ha-manager` rules, `pvesr` | Proxmox cluster | Implemented |
| Ceph (Full tier) | RBD/CephFS for disks, RGW for buckets | Ceph cluster | Implemented |
| TrueNAS (Standard tier) | NFS, SMB, iSCSI, WebSocket API | Appliance outside the Proxmox cluster | Implemented |
| RustFS (Standard tier) | S3 + admin API, deployed by the installer with internal buckets; also serves tenant buckets (provider `rustfs`, registered by the installer) | VM in the system pool, or TrueNAS app | Implemented |
| Configured shared backup store / PBS | PVE vzdump/restore target; guarded archive operations in the API, no automatic PBS appliance installation | Operator-provided storage | Implemented integration; site acceptance required |
| Helm chart `proxcloud-platform` | `deploy/charts/proxcloud-platform` (tag `proxcloud-platform-v*`). The managed-services platform's own objects (ADR 0009), one part per BOM component: `clusterctl init` as an ArgoCD Sync hook Job (cluster-admin service account, image `proxcloud-clusterctl` by digest) for the seed and the workload cluster; on the workload cluster the provider service account and RBAC of `deploy/{mgmt,dbaas}-cluster/rbac.yaml` (shared objects once) plus a CiliumNetworkPolicy grant, both tenant AppProjects, a locked `default` AppProject, MetalLB pool `services` and the tenant chart repository entry without credentials. Applied by the platform job as the BOM components `capi`, `capi-tenant` and `platform`; the platform BOM pins 0.1.5 from 0.17.0-rc.1 on, published by its tag (0.1.4 by the BOMs of 0.14.1 to 0.16.1, 0.1.3 by those of 0.9.0 to 0.14.0, 0.1.2 by those of 0.8.0 to 0.8.2); 0.1.5 names the machines that answer for the load balancer addresses (`platform.metallb.nodeSelectors`), 0.1.4 added `delete` on MachineDeployments to the provider RBAC (a removed node group) | ghcr OCI | Implemented (0.1.2 ran on a lab and on one production site with those BOMs; 0.1.5 ran on test sites, in the platform upgrades from 0.16.1) |
| Helm chart `proxcloud` | `deploy/charts/proxcloud` | ghcr OCI | Implemented |
| Helm chart `proxcloud-sandbox` | `deploy/charts/proxcloud-sandbox` (tag `proxcloud-sandbox-v*`). The sandbox runtime of the managed platform: in mode `shared` on a node group `sandbox` of the platform cluster, in mode `separate` on the platform-owned sandbox cluster (cluster chart `addons.sandbox`). node-setup (runsc from the pinned package file, the network guard) and telemetry on the sandbox nodes only; RuntimeClass `gvisor` whose `scheduling` puts every gVisor pod there (one toleration, `proxcloud.io/sandbox`); a CiliumNodeConfig for the guard's CNI chain on those nodes; the guardrail of `deploy/sandbox-cluster`; agent-sandbox v1.0.9 and sandbox-proxy on the system side; the portal's identities `sandbox-system/proxcloud-sandbox` and `proxcloud-sandbox-firewall` (shared: namespaces, RoleBindings of one namespaced ClusterRole, nodes read; held to `sb-*` tenant namespaces and sandbox nodes by ValidatingAdmissionPolicies) and a pod policy on every tenant namespace (gVisor only, no host access but the read-only runtime directory). 0.1.0 published, pinned by the platform BOM up to 0.12.0; 0.2.0 (function objects behind `functions.enabled`) published, pinned by no BOM; 0.2.1 (sandbox-proxy drains when it stops) published, pinned by the platform BOM of 0.13.0-rc.1 (`upgradeFrom` 0.1.0); 0.2.2 (the proxy build that holds a request while a function's only instance restarts) published and pinned by the platform BOM from 0.13.0 to 0.14.2 (`upgradeFrom` 0.1.0, 0.2.1); 0.2.3 (shared: a Role in `sandbox-system` that lets the portal's identity list the pods there, which image adoption reads) published from `release/v0.14` and pinned by the platform BOM of 0.14.3 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2); 0.2.4 (the runtime build of `main` `e039f984`, whose `sandbox-init` kills a command at its exec timeout) published from `main` (2026-12-10) and pinned by the platform BOM of 0.15.0-rc.1 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2, 0.2.3); 0.2.5 (the proxy and runtime builds of `main` `a87bff35`, Go 1.27.5 and `golang.org/x/net` v0.64.0) published from `main` (2026-12-11) and pinned by the platform BOMs of 0.15.0-rc.2 to 0.15.3 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2, 0.2.3, 0.2.4); 0.2.6 (the warming deny-all CiliumNetworkPolicy rules Cilium accepts, #857) pinned by the platform BOMs of 0.16.0-rc.1 to 0.16.1 (`upgradeFrom` 0.1.0, 0.2.1, 0.2.2, 0.2.3, 0.2.4, 0.2.5); 0.2.7 (a newer sandbox-proxy, #1179) published and pinned by the platform BOM from 0.17.0-rc.1 on (`upgradeFrom` those and 0.2.6) | ghcr OCI | Implemented (not run on a cluster; the identity shape and the policies ran on the v0.12.0 spike) |
| Helm chart `database-cluster` | `deploy/charts/database-cluster` | ghcr OCI | Implemented |
| Helm chart `proxmox-kamaji-cluster` | `deploy/charts/proxmox-kamaji-cluster` (tag `proxmox-kamaji-cluster-v*`). Tenant and sandbox clusters with a Kamaji control plane (default); from 0.1.11 `controlPlane.kind: kubeadm` renders the platform's own workload cluster of managed services (ADR 0009: one `KubeadmControlPlane` VM with kube-vip, node groups, no tenant add-ons), which stage 7 of the platform job applies; 0.1.12 gives that control plane's kubelet its own `node-ip` and kube-vip a longer lease; 0.1.13 places a node group's replicas by `machinePlacement`; 0.1.14 renders a `MachineHealthCheck` per node group of two or more machines when `machineHealthCheck.nodeStartupTimeoutSeconds` is above 0, which replaces a worker that registered no Node; 0.1.15 reads a Kubernetes version and a delete-first rollout per node of a node group, on the MachineDeployment only; 0.1.16 (published) renders `deletion.nodeDeletionTimeoutSeconds` on the control plane's and every node group's machines; 0.1.17 (published) renders a cluster's load balancer controller and, in default mode, MetalLB's class `proxcloud.io/internal`; 0.1.18 (published) gives a node group its own Proxmox pool, address range (an `InClusterIPPool` and `net0` on it with `defaultIPv4: false`) and DNS servers, and `addons.sandbox` installs chart `proxcloud-sandbox` in mode separate on the platform's sandbox cluster; 0.1.19 (published; pinned by the platform BOM for new tenant clusters since v0.11.1 and for the platform cluster since v0.12.0-rc.1) starts the load balancer controller with `--watch=true`, so it watches the cluster's Services, Nodes and named TLS Secrets and sends a change within seconds; 0.1.20 (published; pinned by the platform BOMs from 0.12.0-rc.3 to 0.14.3 for new tenant clusters and the sandbox cluster) lets Cilium's operator tolerate a cluster's own taints (`ciliumOperatorTolerations`), which the platform's sandbox cluster needs to come up: every node of it joins tainted, and holds the operator to nodes with given labels (`ciliumOperatorNodeSelector`), there the system group, because its ClusterRole reads every namespace's Secrets, and does the same for MetalLB's controller (`proxmox.metallb.controllerNodeSelector`, `controllerTolerations`), which may rewrite its own webhook's configuration; 0.1.21 (published from `main` 2026-12-10; pinned by the platform BOMs from 0.15.0-rc.1 to 0.16.1 for new tenant clusters and the sandbox cluster) syncs the Gateway API schema carrier Secrets with server-side apply; 0.2.0 (published, pinned by no release) renders node groups with a minimum and a maximum and the cluster autoscaler that scales them, and takes resource requests for the hosted control plane; 0.2.1 (published; pinned by the platform BOMs from 0.17.0-rc.1 to 0.17.1 for new tenant clusters, the sandbox cluster and the platform cluster) gives the hosted control plane kubeadm's startup and liveness times and asks its API server every second whether it is ready; 0.2.2 (published, pinned by no release) gives each container of the hosted control plane a CPU request; 0.3.0 (published, pinned by no BOM) keeps that request and names the nodes that announce MetalLB's addresses; 0.3.1 (the source on `main`, not published, pinned by no BOM) writes its version on the Deployment of the hosted control plane, by which the portal moves one cluster after the other, and spreads the new pod of a single replica away from the old one | ghcr OCI | Implemented (kubeadm mode not run on a cluster; the MachineHealthCheck not run on a cluster) |
| CI | GitHub Actions `test.yml`, `docker.yml` (api, web, admin, sandbox-proxy, sandbox-runtime), `helm.yml`, `sandbox-templates.yml`, `clusterctl.yml` (proxcloud-clusterctl, on its tag), `capmox.yml` (proxcloud-capmox, the Proxmox provider of the platform BOM built from source with a newer go-proxmox, on its tag), `charts-mirror.yml` (the third-party charts of the platform BOM, fetched as pinned and republished under `ghcr.io/mutex-solutions/charts-mirror` on its tag; published once, by `charts-mirror-v1`, and the BOM's source for them), `bom-verify.yml` (platform BOM pins against the registries by anonymous pull; with `--release` it is the first job of `docker.yml` and a step before the chart push of `helm.yml` on a `v*` tag), and the self-hosted `vm-templates.yml` and `k8s-node-templates.yml` | GitHub | Implemented |
| Installer | Ansible playbooks and Makefile (`installer/`): allinone, split service stages and day-2 targets exist; published-artifact fresh install and current full split acceptance remain separate. Stage 60 and `add-node` use optional inventory SSH with root privileges to set and verify gateway MAC announcements for `simple` zones; an unverified node gets a manual workaround warning | Operator workstation | Implemented code; do not infer production acceptance |
| VM template pipeline | `images/build.py` + Packer (a vendor cloud image is cloned; an OS without one is installed from its release ISO), `vm-templates.yml`; tag-published, one copy per node on local-disk sites | Self-hosted runner in the Proxmox network, or the installer from the first management host | Implemented |
| K8s node template pipeline | image-builder; static NoCloud seed ISO or explicit DHCP mode | Self-hosted runner with PVE API and build-guest SSH access; no guest-to-runner HTTP needed in static mode | Implemented; static ISO runtime acceptance pending |

The implemented sandbox components above do not enable managed saved lifecycle:
[saved-runtime admission](../../saved-runtime-admission.md) keeps pause/resume,
paused wake/connect, fork and AutoPause/AutoResume held. Registry dry-run metadata
also does not authorize real manifest deletion. Consult those explicit safety
boundaries rather than an unqualified `Implemented` component label.

## Trust boundaries

| Boundary | Credential / control | Status |
|---|---|---|
| S3 client to services gateway | TLS from an existing Secret, exact SNI and Host, path and request limits. The tenant store checks S3 signatures over the original host and target; no admin route or gateway credentials | Implemented (gateway chart only; backend integration planned) |
| Browser or agent to API | OIDC bearer JWT validated per realm (`azp` bound), or `pk.sk` personal access key | Implemented |
| Automation to admin API | AWS SigV4 with `hmac_keys`, or the admin-api realm | Implemented |
| E2B SDK to `/e2b` | A project's `e2b_` sandbox API key (SHA-256 stored); its creator's project rights are checked on every call | Implemented |
| Registry client (docker, a cluster node, a build) to the registry's token service | A `pcr_` token of one project or a function's derived pull login, in the Basic header. A member's token is checked against its member's rights for every pass. The pass is signed with the provider's Ed25519 key and names one registry, the repositories and the actions | Implemented (the portal's side, and the run that builds the registry; no release offers it yet) |
| Portal to the container registry | HTTPS to the registry's public host, certificate checked against the system's roots, redirects refused. A pass of 5 minutes that the portal signs for itself (kind `portal`) names one repository with `pull` or `delete`, the list of all repositories, or nothing for the usage. The answer of the list is cut to the member's project | Implemented (the portal's side; the registry itself is planned) |
| sandbox-proxy to the wake endpoint | The sandbox provider's `proxyWakeToken` (bearer) | Implemented |
| sandbox-proxy to the function routes (wake, activity) | A token of its own, `PROXCLOUD_FUNCTION_WAKE_TOKEN` (bearer), never the sandbox wake token. The portal takes it as the provider's `secret.functionWakeToken` on `POST /api/v1/internal/functions/{id}/wake` and `/activity`: compared in constant time against every provider before any lookup, good for that provider's functions only, kept in memory for 3 seconds. Its holder can keep the provider's functions awake and at `maxInstances`, and write the report the functions gate reads; it reads nothing. From v0.15.0 the routes also take the public proxy's token (`secret.functionPublicWakeToken`, stored only by a platform run), for functions served on the public address only. The proxy's side is off (`FUNCTION_DOMAIN` unset) until the install settings tick functions: the platform run of that apply mints the token once, writes it as Secret `sandbox-system/sandbox-proxy-wake` and stores it on the provider, and a later apply keeps it (from 0.13.0, whose BOM pins the chart with the proxy's function mode) | Implemented (not run on a lab) |
| The portal's sandbox identity in a function namespace (`fn-*`) | ClusterRole `proxcloud-function-namespace` of the sandbox chart: Deployments, their scale, Secrets write-only, pod lists, logs, the quota. Shared placement: a RoleBinding per namespace, which an admission policy holds to `fn-*` and to that role; separate placement: cluster-wide rules. Policy `proxcloud-function-objects` holds its Deployments, scales and Secrets to `fn-*` tenant namespaces in both. In the chart (0.2.0 and newer) behind `functions.enabled`; the platform BOM pins such a chart from 0.13.0, and a platform renders it only with `spec.sandbox.functions` ticked (placement `shared`). Not run on a lab | Implemented |
| A VM or a browser console to `/api/v1/nocloud/`, `/api/v1/console/` | A per-VM seed token or a console token in the path | Implemented |
| Management port `:8081` | On the cluster Service only, never on the gateway or ingress. Billing callbacks are mounted only when a shared token is configured | Implemented |
| API to Proxmox | Privilege-separated API token with the `ProxCloudPlatform` role; test connection warns on missing privileges and on `root@pam`. With `PROXCLOUD_PLATFORM_ENABLED` the API also holds the managed-services platform's `capmox@pve!capi` and `csi@pve!csi`, pasted write-only and sealed with the data key in `platformSecret` (never returned or audited); the preflight reads with both; a platform run (`platform.run/v1`, behind the flag and `PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED`) clones, configures, firewalls and deletes the seed VM in `proxcloud-seed` and uploads and deletes its `pcplat-` CD with the CAPI token. The API then reaches the seed's k3s API on 6443 over TLS pinned to a CA it generated, with a 3-hour bootstrap token, then the seed's stored service-account token | Implemented (platform run: not run against a real Proxmox) |
| Services cluster to Proxmox | CAPMOX with `capmox@pve!capi` (`ProxCloudCAPI` on the services pool, its boot and ISO stores, `PVETemplateUser` on `pc-templates`) and proxmox-csi with `csi@pve!csi` (`ProxCloudCSI` on the services pool and its boot store), never `/pool` or `/storage` as a whole; each user also holds its own row on that pool, so a later `/pool` grant to it does not reach the services VMs (the portal can no longer write one: it holds no `Permissions.Modify` on `/pool`). The mint role's `Permissions.Modify` on `/storage` still lets a stolen portal token grant itself `Datastore.Allocate` on the boot store and reach those VMs' disks (accepted for M1, [ADR 0009](../../adr/0009-managed-services-platform-lifecycle.md#a8-risks-accepted-for-the-first-milestone) A8). The console's managed-services script (`GET /api/v1/admin/setup/proxmox-script?managedServices=true&bootStorage=<store>`) writes the same rows, the portal's mint grant, and pool `proxcloud-seed`, where only the CAPI token holds a role (nothing runs there yet). That fences the seed VM, not its disk on the boot store: the CSI token's `Datastore.Allocate` there opens every volume on it, the seed's included (accepted for M1, ADR 0009 A2 "Limit"). Installs before 2026-11-15 keep their broader token rows until an operator removes them ([proxmox-permissions.md](../../proxmox-permissions.md#managed-services)) | Implemented |
| Tenant to tenant on the SDN | Cluster firewall rules (forward and input DROP inside the CIDR pool, per-project ACCEPT), reconciled every sync; non-overlapping CIDRs; optional per-project EVPN zone | Implemented |
| Tenant VM to the network | VM firewall `policy_in DROP`, ipfilter/macfilter anti-spoof, security groups. Tenant Kubernetes workers have no VM firewall or address filter unless the operator uses **Protect** on the cluster or enables the provider's worker firewall. | Implemented; tenant Kubernetes worker protection is opt-in ([Worker firewall](../../managed-k8s.md#worker-firewall)) |
| Tenant database pod to the cluster it runs on | Ingress default-deny on every `pc-db-*` namespace; with `config.database.egressFence`, a CiliumNetworkPolicy that lets its pods reach only their namespace, kube-dns and the API server on 6443 (not kamaji-etcd, kubelets, the PVE API or ArgoCD), plus with the platform-managed backup store the internal store namespace (`config.database.backup.storeNamespace`, from the BOM) on 9000/TCP and the CNPG barman-cloud plugin server in `cnpg-system` on 9090/TCP (the CNPG-I lifecycle endpoint the operator calls; the database-pod rule is kept until the lab drill traces the path); with `config.namespacePlacement`, its new pods pinned to their node group by the API server. Fence and placement land on a namespace when it is next ensured (a project's first attach or a new database), not on namespaces ensured before the key was set | Ingress implemented; fence and placement implemented, opt-in, set by nothing yet, not lab-verified |
| Public NIC to management network | Public networks on the management bridge are refused at test connection and at attach. What the uplink itself routes is filtered at the operator's edge | Implemented |
| Identity matching by email | Only IdP-verified emails resolve to a user for add-member and invites. An invitation's token admits only the account whose proven address is the invited one, both compared in one form (`user.NormalEmail`: ASCII letters in lower case, every other byte exact); the wrong-address answer masks the address; token lookups are limited per account. User rows only for tokens of the customer realm: an operator token on a customer route is refused | Implemented |
| Tenant IdP to customer realm | Keycloak brokering through the product's first-login flow `proxcloud first login` when the realm has it (an existing account is linked only after a sign-in to it; no mail link, no profile page), else Keycloak's stock flow; a guard on every API request holds the IdP to its verified domains and its own accounts; enforced SSO | Implemented |
| Operator's realm-level IdP to customer realm | A provider the operator added to the realm for everybody. The same guard asks the realm about the alias (Keycloak Admin API, the SSO service account, one answer a minute) and judges the session like a password one: enforced SSO applies, an account bound to an organization's provider stays closed to it, first sign-in joins nothing. Turned off or deleted in Keycloak, or the Admin API not answering: refused. An alias in the product's `org-` namespace is never one. The realm offers such a provider the product's first-login flow (an address that has an account is linked only after a sign-in to that account; no automatic or mail link) and a post-login flow that asks the account's one-time code. On the kinds Google, Microsoft and GitHub the API pins both flows, sync mode Import, Trust Email (Google only, with the essential claim `email_verified`), link-only and stored tokens off, at start and every 5 minutes, audited; a changed Trust Email or sync mode is refused until set back; Microsoft and GitHub are turned off while the realm verifies addresses by mail. The account's address cannot be changed in Keycloak by its holder | Implemented |
