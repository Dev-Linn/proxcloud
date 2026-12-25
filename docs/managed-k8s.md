# Managed Kubernetes (kamaji provider) — operator runbook

How to register, operate and debug the `kamaji` managed-Kubernetes provider. A
kamaji provider is a **management cluster** reached over a stored kubeconfig:
each customer cluster is one ArgoCD `Application` that ProxCloud writes to that
cluster's API, and Kamaji runs the cluster's control plane as pods there
(`TenantControlPlane`).

> ## Status on Proxmox
>
> **Evidence boundary:** the operations below describe historical development-lab
> acceptance of the managed-provider flow, not a blanket production certification
> or a clean install from published release artifacts. The new static ISO template
> builder is a separate path: configuration/tests pass, but live ISO boot, installed
> reboot and Goss acceptance have not yet run.
>
> Creating a cluster was verified on that lab: a tenant control plane on Kamaji, worker VMs through CAPMOX, Cilium and MetalLB, with
> workers in the project's pool on the project's network, under tokens minted per cluster and revoked after the delete.
> Verified on PVE 9.2 with CAPI v1.14.4, CAPMOX v0.9.2 and Kamaji CP provider v0.22.0: create, scale-out, RWX volumes on a
> NAS dataset, a tenant LoadBalancer, project suspend and resume, a refused create, delete with everything it held.
> **Block volumes (proxmox-csi) come through the CSI gateway**, which keeps every PVE credential out of the tenant
> cluster: a new cluster gets them when the portal runs the gateway (on in the installer's split mode), the compute
> provider holds its token and the Kubernetes provider pins chart 0.1.7 or later. Without the gateway a cluster gets
> no block volumes: see [section 9](#9-how-a-cluster-lands-on-proxmox). Not available: GPU node groups. [Autoscaling](#autoscaling-a-node-group) ran once on a test site. Not run: the
> installer's split mode end to end, and a NAS the workers reach without SNAT (the lab has none).

Code: `internal/cloud/kamaji` (config, values builder, Application builder,
service, sync provider), `internal/cloud/kamajik8s` (minimal management-cluster
API client), `internal/platform/project/cloud_kamaji.go` (the
`KUBERNETES_CLUSTER` surface), `internal/platform/externalservice/kamaji.go`
(provider accessors).

## Gateway API for new clusters

Cluster chart `0.1.10` offers **NGINX Gateway Fabric** (`nginxGatewayFabric`) instead
of a new ingress-nginx installation. The addon is opt-in and includes pinned tenant
Gateway API Standard prerequisites, but creates no application Gateway, route, TLS
issuer or DNS entry. Existing legacy ingress releases and their traffic are preserved,
not automatically migrated by an addon edit or platform bump. See the
[Gateway API contract, CRD lifecycle and migration runbook](managed-k8s-gateway-api.md).
Source implementation and offline rendering are not a live Gateway API canary.

## 1. Management-cluster prerequisites

One-time, per management cluster (apply order:
[`deploy/mgmt-cluster/README.md`](../deploy/mgmt-cluster/README.md)):

1. The Kamaji stack is running (Kamaji operator and its DataStore, plus the
   Cluster API machinery the cluster chart uses).
2. **ArgoCD is installed.** ArgoCD is the delivery plane: ProxCloud only writes
   `Application` objects through the Kubernetes API and never talks to the ArgoCD
   API.
3. `deploy/mgmt-cluster/` is applied: `rbac.yaml` (ProxCloud ServiceAccount,
   least-privilege RBAC, token), `appproject.yaml` (AppProject `proxcloud-k8s`,
   the source/destination guardrail), `argocd-health.yaml` (custom health checks
   for `TenantControlPlane` / `Cluster` / `MachineDeployment`).
4. **Chart pinning.** Publish/copy the cluster chart to the registry your ArgoCD
   can reach and verify the exact version exists before registering it. A chart
   directory/version in this checkout is **not** proof of a public OCI artifact;
   no public ProxCloud chart release has been published yet. Installer stage 50
   packages the checkout's charts into its services-cluster registry, a separate
   path from the GitHub tag-based chart workflow. Never `latest`: the provider and
   every existing cluster pin an exact version, and the registry must keep it.
   The values contract lives in `internal/cloud/kamaji/values.go` and is pinned by
   `TestBuildValues`. The chart is `deploy/charts/proxmox-kamaji-cluster`, and
   `config.argocd.chartName` has no default: the provider config must name it.

### Node-template build network

Building a Kubernetes node image does **not** require DHCP as a Kubernetes
prerequisite. The manual `k8s-node-templates` Actions workflow defaults to
`network_mode=static`: existing `BUILD_IP` (host CIDR), `BUILD_GATEWAY`,
`BUILD_NAMESERVER` and optional build VLAN secrets of the GitHub environment
`pve-build-1` generate a private local NoCloud `cidata` ISO. The live installer and installed build OS receive the
same fixed-MAC Netplan configuration; Packer has an explicit SSH address, with no
guest-to-runner HTTP seed route. Direct script use still defaults to legacy DHCP,
so set `PVE_BUILD_NETWORK_MODE=static` explicitly.

The runner needs xorriso/OpenSSL and access to template disks plus an ISO-capable
store (`PVE_ISO_STORAGE`, optionally different from `PVE_TEMPLATE_STORAGE`). Keep
the reserved build address outside all allocators. Static guest provisioning,
reboot and Goss precede final guest sanitization, exact seed detachment/deletion
and build-NIC removal; private logs/seed files must never become public artifacts.
A killed runner is not cleanup proof. Do not adopt an old same-name template as
clean just because its NIC was removed, or start a competing DHCP server as a
workaround. See the [template pipeline](../images/README.md#static-mode-workflow-default-no-dhcp)
and [quickstart command](quickstart.md#d-managed-kubernetes-databases-and-sandboxes-split).
The installer consumes the output node→VMID map; stage 50 does not call this build
or import Actions Secrets. Runtime acceptance of the new static ISO path remains
pending for the chosen Kubernetes version; successful Debian/Ubuntu OS cloud-image
canaries do not prove it.

## 2. Provider setup (admin → Cloud providers → Add provider → Kubernetes)

Seed-file twin of the form: `deploy/seed/external-service-dev.json`
(`svc-kamaji-dev`).

| Form field | Config key | Notes |
|---|---|---|
| Management kubeconfig | `secret.kubeconfig` | The ProxCloud ServiceAccount kubeconfig assembled per the recipe in `deploy/mgmt-cluster/rbac.yaml`. Plain token or client certificate only, no exec plugins. Encrypted at rest. |
| Region | `config.region`, `config.regions` | Cached clusters use `config.region` or the sole entry in `config.regions`. With several entries, specify `config.region`. |
| Services | `config.services` | `{"kubernetes": {"<region>": true}}` — drives the client-portal nav gating and the sync. |
| ArgoCD namespace / project | `config.argocd.namespace` / `.project` | Must match `deploy/mgmt-cluster` (`argocd` / `proxcloud-k8s`). |
| Chart repo / name / version | `config.argocd.chartRepo` / `.chartName` / `.chartVersion` | All three required. OCI repo **without** the `oci://` prefix. The version is the pin for NEW clusters; existing clusters keep their own pin until moved (§3). |
| DataStore | `config.cluster.dataStoreName` | Kamaji DataStore name (default `default`). |
| DNS zone | `config.cluster.dnsZone` | Optional. API FQDN = `<clusterId>.<zone>`. Cluster ids (`pc-c-<8hex>`) never change, and a cluster made before this format keeps the id it has; nothing reads the prefix. |
| Version → image matrix | `config.cluster.versions` | Curated map `k8s version → node image id`: the only versions offered to customers. Textarea grammar: `1.35.4=<image-id>` per line. |
| Image variants | `config.cluster.imageVariants` | Alternative node-image builds of the same version, e.g. a GPU build. Grammar: `1.35.4@nvidia=<image-id>`. |
| Proxmox provider of the workers | `config.cluster.proxmoxServiceId` | The id of one Proxmox provider: new clusters get their workers there. Needed only with `pveApiUrl` and several Proxmox providers. ProxCloud writes it where it is certain; else set it through the API. See [Which Proxmox a cluster is on](#which-proxmox-a-cluster-is-on). |
| Worker firewall for new clusters | `config.cluster.workerFirewall` | Optional, API only, default `false`. A JSON boolean: the save answers 400 to any other value. `true`: every new cluster's workers go behind the Proxmox VM firewall. **Not verified on a lab**; see [Worker firewall](#worker-firewall). |
| RWX dataset size | `config.cluster.rwxGiB` | Optional, API or installer (`services.kamaji.rwx_gib`). See [section 9](#9-how-a-cluster-lands-on-proxmox). |
| Block volumes for tenants | — | Through the CSI gateway only, with no credential in the tenant ([section 9](#9-how-a-cluster-lands-on-proxmox)). `csiSharedStores` and `pveCsiUrl` were removed: the API answers 400 to a `cluster` block that still has one, and the form drops them on save. |
| Load balancer | `config.cluster.loadBalancer` | Optional: `{"publicNetworkId": "<id>", "flavorId": "<id>"}`, both or neither (the form's **Load balancer public network** and **Load balancer flavor id**). The public network of each cluster's load balancer, on the workers' Proxmox provider, with a gateway and on a plain bridge, not an SDN vnet; the flavor of its two appliances, active. Checked on save. Absent: every cluster keeps MetalLB alone. See "Load balancers of a cluster's Services" in [section 9](#9-how-a-cluster-lands-on-proxmox). **Not verified on a lab.** |
| Flavors allowlist | `config.cluster.flavors` | Flavor ids offered for node groups. Empty = no restriction. |
| Node startup timeout | `config.cluster.nodeStartupTimeoutSeconds` | API only (the form keeps the key). Seconds a worker may run without a Node before Cluster API replaces it; absent = 1800, `0` = never. `0` or a whole number from 900 to 86400: the save answers 400 to anything else ([Values the save refuses](#values-the-save-refuses)). Read by cluster chart 0.1.14 and later. See [A worker that does not join](#a-worker-that-does-not-join). |
| Repair guard | `config.cluster.repairMaxUnhealthy` | API only. Machines of a node group that may be without a Node while one is still replaced; absent = 1. A whole number of 1 or more, never a percentage: the save answers 400 to anything else. |
| Control plane requests | `config.cluster.controlPlaneRequests` | Written by a managed platform whose `kamaji` node group autoscales, not by hand. A save of the provider keeps it, also from a page that was opened before the run. `true`: the control plane of a new cluster states the CPU and memory it needs (135m and 640Mi per replica, and from cluster chart 0.2.2 5m for the konnectivity server), so that a machine more is added when none has room. Read by cluster chart 0.2.0 and later. |
| Namespace placement | `config.namespacePlacement` | Optional, API only: `{nodeSelector, tolerations}`. A `pc-*` namespace gets the `scheduler.alpha.kubernetes.io/node-selector` and `…/defaultTolerations` annotations and the label `proxcloud.io/platform-role: kamaji`, so the API server puts new tenant control-plane pods there on that node group. They are stamped when the namespace is next ensured: a project's first attach to the provider, or a new cluster create. Nothing in the sync ensures a namespace again, so a project attached before the key was set keeps its namespace as it is until then, and pods already running are not moved. Needs the `PodNodeSelector` and `PodTolerationRestriction` admission plugins on the management cluster's API server; without them the annotations do nothing. Absent: nothing is stamped. A selector that is not label keys and values, or a toleration the API server would refuse, is refused when the provider is built: the API server checks the annotation on every pod create, so it would refuse every pod there. |

### Which Proxmox a cluster is on

A Kubernetes provider with `config.cluster.pveApiUrl` holds one Proxmox API address, so its clusters have their workers on
one Proxmox cluster, and `config.cluster.proxmoxServiceId` names it. A provider without that address takes the address of the
Proxmox provider each cluster is put on, so it may serve several and needs no name. Not run on a lab with two Proxmox clusters.

**New clusters** go on the provider named there. When another Proxmox provider lists `pveApiUrl` in its `apiUrl` or `apiUrls` and
the named one does not, they go on the one that lists it, and a project without that one gets `400`; the provider's page then
shows a note. The one exception is the Proxmox provider of the managed-services installation that registered the Kubernetes
provider. When the key is empty they go on the project's only Proxmox provider, with the same `400` when only a provider outside the
project lists the address. In a project with several:

- with `pveApiUrl`: on the one that has this address in its `apiUrl` or `apiUrls`. When none has it, a create answers `409` and
  changes nothing, because a guess gave the cluster tokens of one Proxmox and the address of the other;
- without `pveApiUrl`: on the first one attached to the project.

**One Proxmox cluster registered twice.** ProxCloud refuses a second registration when it is made
([Several Proxmox clusters](cloud-integration.md#several-proxmox-clusters)), but one from before that check stays, and
`differentCluster: true` lets one through. **Test connection** on the provider says whether you have one. A cluster create does not ask the
clusters for their nodes. It goes by the addresses the two list:

- both list `pveApiUrl`: a project that has only one of them gets its clusters there, whichever is named; a project with both gets
  them on the named one;
- one lists it: a project that has only the other one gets `400` when it creates a cluster, unless the other one is the named one
  and the installation's;
- none lists it, for example because it is a name or a forwarded port that only the management cluster uses: a project that does not
  have the named one gets the same `400`. With managed services installed the first start of v0.18.0 names the installation's. The
  Kubernetes provider's page shows a note.

In the last two cases add the address to `apiUrls` of the registration that does not list it, in the last one to both unless the
named one is the installation's. Do it **before the update** to v0.18.0, and no create is refused. Afterwards it works too: a save of
an address that leads to a cluster registered twice is accepted while one of the provider's stored addresses answers.

A create also answers `409` when the operator names another provider while it waits for its turn; try again.

**Who sets it.** The installer and a managed-services run write it with the provider. For any other Kubernetes provider with
`pveApiUrl` ProxCloud fills an empty key when the API starts, when a further Proxmox provider is stored, and when the
Kubernetes provider is created. The first rule that answers counts:

1. the Proxmox provider of the managed-services installation that registered it;
2. the only Proxmox provider that has `pveApiUrl` among its addresses. One that is `DISABLED` does not count while another one is
   enabled;
3. when none has it, a disabled one included, the only Proxmox provider there is.

Equal regions do not count: the installer and the provider form use the same region key by default.

It never replaces a value there. **A save that changes `pveApiUrl`** and not the key has the key decided again, because the old name
was about the old address: the Proxmox provider that lists the new address, else rules 1 and 3, else empty. The provider form is such
a save, and so is a block sent back with the key as it was read. To choose the name yourself, send it in a second save, or send
another one than the stored one together with the address.

A key filled in, changed or emptied by ProxCloud on a stored provider is in the audit log as an `UPDATE` of the provider by the
system, with the old and the new value of `config.cluster.proxmoxServiceId`; the two are stored together or not at all.
When no rule answers, nothing is written, the API log has a warning at each start, and the provider's page shows a note. Then set it yourself. A save replaces the whole `cluster` block, so send the stored block with the
key added:

```bash
# AUTH='Authorization: Bearer <operator token>', API=<api url>/api/v1, ID=<Kubernetes provider id>, PVE=<Proxmox provider id>
curl -fsS -H "$AUTH" "$API/admin/service/$ID" \
  | jq --arg pve "$PVE" '{config: {cluster: (.data.config.cluster + {proxmoxServiceId: $pve})}}' \
  | curl -fsS -X PUT -H "$AUTH" -H 'Content-Type: application/json' -d @- "$API/admin/service/$ID"
```

Naming one takes the Kubernetes service away from the projects that have only other Proxmox providers, unless one of them lists
`pveApiUrl`: a create there answers `400`. For a provider without `pveApiUrl` leave the key empty unless you want that.

Anything that is not the id of a Proxmox provider answers `400`. A save without the key that leaves the address as it is keeps the
stored value, also one that somebody else stored meanwhile, and so does the provider form, which has no field for it. `""` clears it;
where a rule above answers it is filled again at the next start of the API. On a provider of a managed-services installation the next run writes the
installation's Proxmox provider back. A Proxmox provider that is named here cannot be deleted (`400`), also while the Kubernetes
provider is disabled: delete the Kubernetes provider first, name another one, or save `""` and delete it before the API starts again.

**Existing clusters keep theirs.** The provider is recorded at a cluster's create, on two Secrets of its namespace on the
management cluster (its cloud secret and its marker). An upgrade, a node group edit, block volumes, the load balancer
controller and the worker firewall go by that record, whatever the Kubernetes provider names by now and whichever Proxmox
provider the project got first. One of the two Secrets is enough. While the record cannot be read these answer `502`, and
`409` when the two do not agree or the recorded provider is not registered any more; nothing is changed. A cluster with no
record at all follows the rule for new clusters.

**Before you name another one, or change the address,** while clusters exist: some counts go by the key and the address and not by the
record, so the clusters made before are no longer seen there on their own Proxmox, unless it lists `pveApiUrl`. These are the room
that autoscaled clusters may still grow into (in the quota of a server or a volume), the workers still to be built when another
cluster or server is placed, the list of what uses a node image before it is deleted, and the notice about clusters spread over
nodes that share no network. While the key is empty, that quota room is held on the Proxmox provider a new cluster would go on, or on the first one attached when a create is refused.

### Values the save refuses

A create of a Kubernetes provider (the managed-services install registers its provider through the same check) and
an update that sends the `cluster` block answer `400` with the field and the reason when one of these three keys has
a value that cannot be used. **Not verified on a lab**: the tests run on the handlers.

| Key | Accepted | Why |
|---|---|---|
| `nodeStartupTimeoutSeconds` | `0`, or a whole number from 900 to 86400 (digits in a string are read as the number) | Cluster API deletes a worker with no Node this long after the newest of its creation and its VM being ready. The floor of 900 s is the 15 minutes the status sync gives a running machine to join before it asks for attention, so the repair never deletes a machine the product still calls "joining". On the lab of 2026-11-19 (nested, loaded) the slowest worker was provisioned 5 min 23 s after its create. Nothing was measured on slow real storage: where one clone takes longer than 15 minutes, set more than the floor, or `0`. Above a day use `0`. |
| `repairMaxUnhealthy` | a whole number, 1 or more | A percentage is rounded down by Cluster API: 40 % of one or two machines is 0, and nothing is replaced. |
| `workerFirewall` | `true` or `false` | Any other value (`"yes"`, `1`) reads as off while the operator believes new clusters are protected. |

A lab round saved `30`, `-5`, `"40%"` and `"yes"` with 200 before this check existed. A value like these that is
already stored does not break anything that reads the provider: it is read as the default (1800 s, a guard of 1,
firewall off), and an update that does not send the `cluster` block still passes. The provider's answer
(`GET /admin/service/{id}`, the list, and every save) then carries `configNotes`, a list of sentences that the
provider's page shows above its tabs: one per stored value that is ignored, and one when
`nodeStartupTimeoutSeconds` or `repairMaxUnhealthy` is set while `config.argocd.chartVersion` is older than 0.1.14.
On such a chart the two keys have no effect: they are stored, and a cluster gets its health check once it is on
chart 0.1.14 or later. `workerFirewall` needs no chart. `configNotes` is computed at each read and never stored.

**Changing a setting later.** The installer's `services.kamaji.*` keys take effect only when stage 60 first registers the provider: it skips a provider
whose name already exists, so a re-run neither applies a changed key nor overwrites one set by hand. On an existing site use the
form above, or for the keys it has no field for (`rwxGiB`) the API. An update replaces each top-level key of
`config` whole, so send the complete `cluster` block, or you lose its versions and URLs:

```sh
# AUTH='Authorization: Bearer <operator token>', API=<api url>/api/v1, ID=<provider id>
curl -s -H "$AUTH" "$API/admin/service/$ID" | jq '{config: {cluster: (.data.config.cluster | del(.csiSharedStores, .pveCsiUrl)) + {rwxGiB: 100}}}' \
  | curl -s -X PUT -H "$AUTH" -H 'Content-Type: application/json' -d @- "$API/admin/service/$ID"
```

It applies to clusters created afterwards. Existing clusters keep what they were created with: their dataset, their MTU, their
StorageClasses and any CSI token (see "Taking the token back" in [section 9](#9-how-a-cluster-lands-on-proxmox)).
A numeric key may be a number or a string of digits, since the installer sends strings.

## 3. How a cluster is represented

```mermaid
sequenceDiagram
    participant C as Customer
    participant S as ProxCloud
    participant A as ArgoCD (mgmt cluster)
    participant KJ as Kamaji / Cluster API
    C->>S: Read cluster / list clusters
    S->>A: Read Application (health, sync)
    S->>KJ: Read TenantControlPlane and MachineDeployments
    S-->>C: Status
    C->>S: Download kubeconfig
    S->>KJ: Fetch the admin-kubeconfig Secret on demand (never stored)
    C->>S: Delete cluster
    S->>A: Delete Application (cascades through the rendered objects)
```

- Each cluster is one ArgoCD `Application` named `<clusterId>` in the ArgoCD
  namespace: source = the pinned chart, full generated values inline,
  destination = namespace `pc-<projectId>`, project `proxcloud-k8s`, finalizer
  `resources-finalizer.argocd.argoproj.io`.
- The cluster's `name` is a label for people, kept in the Application's annotation
  `proxcloud.io/display-name`; every object is named after the generated id. A create
  trims it, and an empty one, one over 64 characters or one with a control character
  answers `400`.
- **Ownership marker:** ProxCloud only lists, patches and deletes objects labeled
  `app.kubernetes.io/managed-by: proxcloud`. Anything else on the management
  cluster is invisible to it. Two deletes reach objects without the label, which
  Cluster API or the chart make for a cluster whose Application carries it: a worker
  Machine ([replace](#a-worker-that-does-not-join)) and a MachineDeployment
  ([a node group that is removed](#a-node-group-that-is-removed)). Both are held to
  the project's namespace and to the cluster-name and node-group labels.
- **Sync** (`syncjob.syncKamajiService`, every 15 minutes) reconciles the
  project's `KUBERNETES_CLUSTER` rows from Applications labeled with the project
  id, enriched from the TenantControlPlane and MachineDeployments. The same pass,
  and a read of the project's clusters, deletes the MachineDeployment a kept node
  group no longer needs ([a node group that is removed](#a-node-group-that-is-removed)).
  A row whose cluster the management cluster's list does not hold is archived, and a read of
  that cluster answers `404`, once the row is two minutes old. The two minutes are there
  because the list is read before the rows: a cluster created in between would lose its row
  and the id its create answered. A cluster removed from the management cluster by other means
  therefore stays listed while its row is younger than two minutes, and one whose row was
  archived and that is on the management cluster again (put back by hand, for example) is
  listed again, under a new id, only at the first refresh two minutes after the archive.
- **Post-create changes** (k8s upgrade, node groups, OIDC, add-ons, kubeconfig
  rotation, platform update) all mutate the stored desired spec and re-apply the
  whole Application. Every cluster pins the chart version it was created with;
  the provider's `chartVersion` only affects new clusters. An existing cluster
  moves through the customer's *Apply platform update* or the admin's per-cluster
  **Bump** / **Bump all** on the provider page. The admin Bump was run on Proxmox
  (0.1.5 to 0.1.6 on the lab: ArgoCD synced the new pin, the workers stayed); the
  customer's *Apply platform update* has not been.
- **A cluster behind the provider's chart** is shown where the move is offered, and nowhere else. The tenant
  console compares the cluster's `chart_version` with the provider's `kubernetesPlatformVersion` (the project's
  services list, `GET /api/v1/project/{id}/service`) and shows "Platform update available" with both versions on the cluster's
  page. The operator's provider page lists `chartVersion` per cluster next to `providerChartVersion`
  (`GET /api/v1/admin/service/{id}/k8s-clusters`) and counts the clusters behind. The cluster's own row in the
  tenant API carries `chart_version` only: a script reads the provider's version from the services list. A
  cluster with a load balancer controller is behind in a second way, which no chart version shows: its controller
  runs another image than the portal pins now (a portal release that changed nothing in the chart). The portal
  compares the image in the cluster's Application with its own (`PROXCLOUD_LB_CONTROLLER_IMAGE`) and asks no
  cluster: the tenant's row then carries `lb_controller_update: true` (absent otherwise, and on a provider without a
  chart pin, where the tenant's action refuses) and the page offers the
  update with the words "the load balancer controller only: no machine is replaced"; the operator's row carries
  `lbControllerBehind`, shows "controller image behind" and **Update controller**, and counts as behind. The
  tenant's action, **Update controller** and **Bump all** are the same apply: the controller's image, and its one
  pod is replaced (`TestChartControllerImageMovesTheControllerAlone`). The portal's image name carries its release,
  so every portal upgrade puts each cluster with a controller behind in this way, whether or not the release
  changed the controller; a portal that is rolled back offers the move back to its own image. Neither
  place says what a newer chart adds; for 0.1.13 to 0.1.14 that is the automatic replacement of a worker that
  does not join ("A worker that does not join" below), while Replace and the worker firewall work on any chart
  version. Nothing moves a cluster by itself: a platform upgrade changes the provider's version only.

### Downloading the kubeconfig

You can download the kubeconfig as soon as the Secret is available, even while workers are still joining.
If the TenantControlPlane or its admin-kubeconfig Secret is missing during creation, follow the
[API retry interval](api.md#error-model). The MCP tool `get_kubeconfig` reports the same status and message in
its error text. If either object is missing when the control plane is ready or more than 15 minutes have passed
since creation began, the answer is `409` without `Retry-After`: `The kubeconfig is unavailable. Contact the operator.`
Stop automatic retries. A slow cluster can still finish creating after that window. Once both objects are available,
the download returns `200` with the kubeconfig.

`ROTATE_KUBECONFIG` follows the same retry rules when either object is missing. Once both exist, Kamaji can
accept the request even while the control plane is starting. The action returns `200` with `ROTATING` on acceptance,
including when a rotation is already pending.

### The Secret of the container registry

A customer can give a namespace of a cluster a pull login of the project's container registry (console: **Container
registry → Access tokens → Use in cluster**; `internal/platform/project/registry_cluster.go`). The portal then writes the
Secret `proxcloud-registry` into that namespace, over the control plane's address on the services network and with the
cluster's admin kubeconfig, as it reads StorageClasses. It writes on that request only, touches no other object, and never
a Secret of that name without the label `app.kubernetes.io/managed-by: proxcloud`.

- An API allowlist that leaves the portal out makes the request fail after 10 seconds, with a message that says so.
- The nodes pull from the registry's own address: they need to resolve its host name and to reach it on port 443.
- Deleting the cluster ends the login at once. Deleting the Secret in the cluster does not: the token stays in the project's
  list until it is revoked, or until the next request for that namespace.

### Deletion and orphan finalization

Delete removes the Application; the resources finalizer makes ArgoCD cascade the
delete through everything the chart rendered. The delete answers `202` before
that cascade has run. What must outlive the cascade is released after it: the
cluster's Proxmox token `capmox@pve!<clusterId>` (and a `csi@pve!<clusterId>`
an older cluster may hold), its addresses, its RWX dataset, its per-cluster
Secrets and, when the project's last cluster is gone, the `pc-*` namespace. The
delete itself cannot do that: CAPMOX deletes the workers with that token.

Two things do the release, with the same checks and the same steps:

1. **The release job** (`kamaji.release/v1`, `project.KamajiReleaseRunner`). The
   delete, and a project teardown, queue one durable job per cluster
   ([durable-jobs.md](durable-jobs.md)). Its runner is part of the API process
   and runs with or without the job scheduler. Its first look at the cluster
   comes within about 5 seconds of the delete (the runner's poll), the next
   ones 15 seconds apart and then at growing intervals, a quarter of the job's
   age, at most every 5 minutes. It releases the cluster at the first look that
   finds the cascade over. After 24 hours without that it gives up: the job
   is `dead` with `cascade_not_finished` in `GET /api/v1/admin/durable-jobs`, and
   the sweep is what is left. A dead release job is not replayed (`409`).
2. **The sweep** (`syncjob.sweepKamajiOrphans`), the backstop: once per provider
   sync, for every marker Secret of the provider on the management cluster. It
   also reaps leftovers of projects whose ProxCloud record is already gone, and
   of a create that died halfway. It never touches a marker younger than 30
   minutes, counted from the cluster's **creation**: a sweep that finds a marker
   with no Application cannot tell a finished delete from a create that has not
   applied its Application yet. The job has no such wait, because a delete is
   accepted only for a cluster whose Application was applied.

**When the cascade counts as over.** All of: no Application, no
TenantControlPlane, no MachineDeployment and no Machine of the cluster on the
management cluster, and no VM whose name starts with `<clusterId>-` in the
project's pool on Proxmox (CAPMOX names a VM after its Machine). While any of
these is left, or the management cluster or Proxmox does not answer, nothing
of the cluster is released (the look at the pool comes before every release
step, the CSI one included) and the job looks again later. Its last result
is then `cascade_running` (something of the cluster is left; nothing is
logged for it) or `release_failed` (a look or a release step failed; only
this one writes a line to the API log, with the reason:
`kamaji: release of a deleted cluster, will retry`). On a management
cluster whose ClusterRole is older than the Machines grant
([Provisioning status](#provisioning-status-reason-and-needs-attention), "RBAC") the
Machines cannot be listed; the other checks decide there.

A node that is down does not hold a release. A VM on it has no name in
Proxmox's list after about five minutes, so the look at the pool cannot tell a
worker from any other VM of the project, and it does not try: a worker on a
dead node keeps its Machine, and the Machine holds the release. The one case
this leaves open is a management cluster with the older ClusterRole and a
worker on a node that is down for more than those minutes: the token is
revoked while that VM exists, CAPMOX cannot delete it afterwards, and an
operator removes the VM and the stuck Machine by hand. Apply
`deploy/mgmt-cluster/rbac.yaml` to close it.

A create that fails runs the same release at once (`AbandonCluster`), with the
same look at the pool, for the token it had just minted and the addresses it
had reserved.

**How long a deleted cluster's Proxmox token lives.** With the release job: until
the first look after the cascade, so seconds to a few minutes after the last
worker is gone, on every install. A lab delete on 2026-11-17 had its worker VM
gone 45 seconds after the delete; in a job's first minute the looks are about
15 seconds apart. Seen on a lab once (2026-11-18, the build `dev-03bc9f3` of
`main`, no scheduler, no provider sync): after a plain delete of a joined
one-worker cluster the job's looks read `cascade_running` until the Application
was gone, 135 to 150 seconds after the delete, and its next look, 2 minutes 53
seconds after the delete and 23 to 38 seconds after the cascade ended, revoked
the token; its seven ACL rows were gone with it. Not run on a lab: a cascade
that hangs (the job `dead` after 24 hours), `release_failed`, a project
teardown, an API restart while the job is pending, a VM `<clusterId>-…` left
in the pool, and a cluster with a `csi@pve!<clusterId>` token or an RWX
dataset; those are covered by tests with a fake management cluster and a fake
Proxmox on PostgreSQL. Should the job not have run (an API from before v0.8.2, a job
that could not be queued, a job that gave up), the sweep's timing applies: with
the scheduler the first provider sync after the cascade and after the marker's
30 minutes; without the scheduler (the Compose install's default) not until an
operator starts a provider sync
(`POST /api/v1/admin/job/external-service/sync`). That older timing was seen on
a lab (2026-11-17, v0.8.0, no scheduler): a token still listed 3 minutes after
the delete went one second after an operator's sync, and the token of a cluster
deleted 22 minutes after its creation survived two syncs.

Until the release the token is listed in Proxmox with its ACL rows
(`ProxCloudCAPI` on the project pool, the boot store, the vnet and `/nodes`).
Its secret lives only in a Secret of the cluster's namespace on the management
cluster, which the cascade deletes, so what is left is a credential nobody
holds, not one in use. The revoke removes the token's own ACL rows before the
token. A token deleted by a release up to v0.10.1-rc.2 left their lines in
`/etc/pve/user.cfg` until that file was next written; until then every `pveum`,
`qm` and `pvesh` call on a node prints `user config - ignore invalid acl token
'capmox@pve!<clusterId>'`, once per row. It is harmless, and any `pveum` change
drops the lines ([proxmox-permissions.md](proxmox-permissions.md)).

Project teardown also removes the `pc-*` namespace of a project that never had a
cluster, once nothing is pending and no Application of the project is left.

```sh
# namespaces ProxCloud owns, with what's left inside them
kubectl get ns -l app.kubernetes.io/managed-by=proxcloud
kubectl get applications.argoproj.io -n argocd -l app.kubernetes.io/managed-by=proxcloud
kubectl get tenantcontrolplanes,machinedeployments -n pc-<projectId>
```

### Provisioning status: reason and "needs attention"

`cluster.status` stays what ArgoCD reports (PENDING, PROGRESSING, READY, DEGRADED). Next to it the sync says why a
cluster is not there yet. While a node group is unsettled (a MachineDeployment whose `replicas`, `readyReplicas` or
`upToDateReplicas` differ from what it asks for, or a Machine that is not Running with a Ready node), its entry in
`cluster.node_groups` carries `progress = {code, since, machines, attention}`:

- `code`: the reason of the group's worst machine (one whose code is not retried, then one that is past its bound,
  then the least advanced, then the oldest). The table below has the codes.
- `since`: when that machine last made progress (RFC 3339).
- `machines`: how many machines share the code.
- `attention`: that machine made no progress for longer than its bound, or its code is one that is not retried.
  Each machine is measured from its own last progress: a group needs attention as soon as one of its machines
  does, whatever the others do. Up to v0.8.2 the clock was the newest progress of any machine of the group, so a
  new worker that joined cleared the attention of two that had not joined for hours, for 15 minutes (seen on a
  production site on 2026-11-18). The operator's Machines view applied the per-machine rule already; both now agree.

`cluster.attention = {code, since}` is the same for the whole cluster: `control_plane_stalled` or
`provider_access_refused`. It carries control-plane and provider codes only: **a worker that stalls is reported on
its node group's `progress.attention`, never on `cluster.attention`**, so a client that wants "this cluster needs
attention" reads both (seen on a lab: a worker that could not join set `node_groups[0].progress.attention` after
its 15 minutes, and the cluster had no `attention` key). Both fields are absent on a settled cluster. Attention is
not a terminal state: it is computed again at every sync and goes away when the cluster recovers. It is evaluated
only at a provider sync, which a list of the project's clusters and a read of one cluster also run: with neither,
and the scheduler's 15-minute sync, it can show up to one interval after the bound has passed, and on an install
without the scheduler only when an operator starts a sync. The consoles show an amber **Needs attention**
chip on the list and the cluster page, and read a cluster that needs attention once a minute instead of every 15 s.

The source is what Cluster API and CAPMOX report on the management cluster: `Machine`
(`cluster.x-k8s.io/v1beta2`), `ProxmoxMachine` and `ProxmoxCluster`
(`infrastructure.cluster.x-k8s.io/v1alpha2`). They are read once per project sync, and only when a cluster has
something to explain. Only the code and the time are stored: an upstream message names PVE nodes, VMIDs and storage
paths and never reaches a tenant. The first match in this order wins:

| Code | When | The tenant reads | Attention |
|---|---|---|---|
| `provider_access_refused` | A ProxmoxCluster or ProxmoxMachine condition that is not True carries Proxmox's refusal of the token ("authentication failure", "not authorized", "401 unauthorized"), or the ProxmoxCluster has no `ProxmoxAvailable` condition 10 min after it was made (CAPMOX reports only after it opened the Proxmox API) | The platform cannot reach the virtualization provider. Contact the operator. | at once |
| `no_capacity` | The Machine's failure message or the ProxmoxMachine's condition says CAPMOX could not reserve memory on the node (`cannot reserve ... of memory on node`, reason `VMProvisionFailed` at CAPMOX v0.9.2; a condition counts only with that reason, so a clone that is retried is `vm_create_retrying` whatever its message says) | The host has no free capacity for this machine, and it is not retried. Reduce the count or pick a smaller flavor; to retry, reduce the count by one and raise it again. | at once |
| `vm_create_failed` | Reason `VMProvisionFailed` or `TaskFailed`, phase `Failed`, or a failure message on the Machine: CAPMOX skips the machine from then on | Creating the virtual machine failed and is not retried. Reduce the count by one and raise it again, or delete and recreate the cluster. | at once |
| `vm_create_retrying` | Reason `CloningFailed` or `PoweringOnFailed` | Creating the virtual machine failed; retrying automatically. | by bound |
| `node_not_ready` | Phase Running, `NodeReady` not True | The node joined but is not Ready. Check it with kubectl. | 20 min |
| `waiting_control_plane` | Phase Pending and the control plane is not Ready | Waiting for the control plane. | never |
| `creating_vm` | Reason `Cloning`, `WaitingForDiskReconciliation`, `WaitingForStaticIPAllocation`, `WaitingForBootstrapDataReconciliation`, or no ProxmoxMachine condition yet | Creating the virtual machine. | by bound |
| `starting_vm` | Reason `WaitingForVMPowerUp`, `WaitingForCloudInit`, `WaitingForBootstrapReady`, `WaitingForClusterAPIMachineAddresses` | Starting the virtual machine. | by bound |
| `not_joined` | Phase Provisioned, or `NodeHealthy` with reason `NodeDoesNotExist` | Inside the bound: "The machine runs but has not joined the cluster yet." With attention: "The machine runs but has not joined the cluster: most likely it could not reach the cluster's endpoint. Contact the operator, who can read the join error of the machine and check the path from your network to the endpoint. A machine that failed to join does not try again by itself: once the cause is repaired, use Replace on that machine in the list of instances below, which makes a new machine in its place and keeps the node count." The tenant gets the likely cause, not a finding: the machine's own join error goes to the operator only ([A worker that does not join](#a-worker-that-does-not-join)). The tenant cannot see or repair that path, so the text does not ask them to check it ([Reaching the platform](#9-how-a-cluster-lands-on-proxmox)) | 15 min |
| `provisioning` | Anything else, and a machine that Cluster API has not made yet | Preparing the machine. | by bound |
| `control_plane_stalled` | No endpoint, or the control plane has no status or is `Provisioning`, 15 min after the create | The control plane is taking longer than expected. Wait, delete and recreate, or contact the operator. | n/a |

The bounds, counted for each machine from its own last progress (the newest of its creation, `status.lastUpdated`
and, for a running machine, the last change of `NodeReady`):

| State of the machine | Bound |
|---|---|
| Not made yet (counted from the newest of the MachineDeployment's creation, ArgoCD's last finished sync and the last change of the cluster's values, which the portal stamps on the Application as `proxcloud.io/values-changed-at`: right after a scale-up the last sync is still the one before it) | 15 min |
| Pending | 15 min; never while the control plane is not Ready |
| Provisioning | 30 min, plus 5 min for each further machine of the cluster in Provisioning, at most 90 min. CAPMOX clones all machines at once, so on slow disks each one takes longer ([section 9](#9-how-a-cluster-lands-on-proxmox)) |
| Provisioned, no node | 15 min |
| Running, node not Ready | 20 min (the first node waits for the CNI) |

A machine that is being deleted (a scale-down, the old half of a rollout, a replacement) counts neither as progress
nor as a stall. Not covered: a control plane stuck in a later upgrade and a machine stuck in Deleting have no clock;
ArgoCD sync errors are not read; the status sync does not read the MachineHealthChecks (the operator's Machines view
does); the admin cluster list has no attention badge.

**While a change of a node group runs.** `SET_NODE_GROUPS` writes the new groups to the cluster's Application before
it answers, and `node_groups` is read from there: the next list of the clusters, or read of the one cluster, shows the
new `count` and a new group at once, with `ready_replicas` behind it and, where the Machines can be read, a
`progress`. That refresh is best effort: when the management cluster cannot be read, the cached row answers, as old
as the last refresh or services sync, and the API log has the warning `kamaji: live cluster list refresh` (a provider
whose configuration or kubeconfig does not load is skipped without that line). `cluster.status` does not say that
the change runs: it is ArgoCD's, and ArgoCD calls a MachineDeployment healthy as soon as it has its Machines, so a
scale-up or a new group can read READY while its nodes are still joining. A caller that waits for the change
compares `ready_replicas` with `count` and waits for `progress` to go. A scale-down reads READY with the lower
`count` at once, while Cluster API still drains and deletes the machines: nothing in the cluster's row says they are
still there, and their server rows go at a later sync of the Proxmox provider, once the VMs are gone. A removed
group leaves the row at once as well. From v0.14.1 the portal deletes its MachineDeployments after the values change
([a node group that is removed](#a-node-group-that-is-removed)); up to v0.14.0 nothing deleted them, and the group's
workers stayed. While a group moves to other Proxmox nodes (an upgrade or an edit that puts it on an image those
nodes hold), its old workers stay until the new ones are ready, and the group's `replicas` and `ready_replicas`
count both: they can read as much as the old count plus the new one, and `replicas` equals `count` again once the old workers are
gone.

**READY after a change of a node group.** On a production site (2026-11-18) the row read PROGRESSING for 1 min 46 s
to 2 min 21 s after a node group had settled (ready = count, no `progress`), three times out of three. The portal
adds no delay of its own there: `cluster.status` is the health ArgoCD keeps on the Application, read at every list
of the page and passed on as it is (the one exception is the ClusterResourceSet case of
[troubleshooting](#5-troubleshooting), within 30 minutes of the create), and Cluster API sets a MachineDeployment's
phase to Running as soon as it has its replicas (read in Cluster API v1.14.4,
`core/reconcilers/machinedeployment/machinedeployment_status.go`). **The cause is not determined.** Not read:
which part of the Application ArgoCD still called Progressing in that window, and whether ArgoCD's health was only
waiting for its next refresh. To decide it on a lab, read during the window
`kubectl -n argocd get application <clusterId> -o jsonpath='{.status.health}{"\n"}{.status.reconciledAt}'`, then
`kubectl -n argocd annotate application <clusterId> argocd.argoproj.io/refresh=normal` and read again: Healthy
right after the refresh means ArgoCD's health was stale and the portal can ask for that refresh itself; still
Progressing means a part of the Application is, and `argocd app get <clusterId>` names it.

A likely cause, **from memory of ArgoCD 3 and not re-read in its source or measured**: ArgoCD 3 ignores updates of a
tracked resource that change only its status, so the Application's health is recomputed at the periodic reconcile
(120 s plus up to 60 s of jitter by default) and not when the MachineDeployment's status changes. That fits the 1
min 46 s to 2 min 21 s seen. If the read above shows a stale health, there are two fixes, neither made here: the
status sync sets `argocd.argoproj.io/refresh=normal` on the Application when the cluster's own objects are settled
and ArgoCD still says Progressing; or `deploy/mgmt-cluster/argocd-health.yaml` gets a
`resource.customizations.ignoreResourceUpdates` override for `cluster.x-k8s.io/MachineDeployment` that does not
ignore its status.

### A worker that does not join

A worker's first boot runs `kubeadm join` once. When it fails (no route to the cluster's endpoint, a wrong image)
the VM keeps running, CAPMOX reports it provisioned, and Cluster API waits for a Node for ever: the chart skips
CAPMOX's cloud-init check, which needs root in every guest and would only mark the machine failed, not repair it.
On a production site (2026-11-18) two workers stayed like that for hours, and replacing them took two
"raise the count, wait, lower the count" cycles, because a group cannot go to 0. Three things act on such a
machine. **None of them was run on a lab.**

**1. Automatic replacement (cluster chart 0.1.14 and later).** For each node group of two or more machines the
chart renders a `MachineHealthCheck` (`<clusterId>-<group>`). A Machine of the group that has no Node after the
startup timeout is deleted by Cluster API, and its MachineDeployment makes a new one: a new clone on the same
Proxmox node and a new join.

- The timeout is the Kubernetes provider's `config.cluster.nodeStartupTimeoutSeconds`, 1800 when the key is absent;
  `0` turns the replacement off (no MachineHealthCheck is rendered). Cluster API counts from the newest of: the
  Machine's creation, the cluster's infrastructure ready, the control plane initialized, the machine's VM ready.
  Until the VM is ready the clock runs from the creation, so **a value below the slowest clone of the site deletes
  machines that are still being cloned, in a loop**. 1800 s is the bound after which this page already calls a
  single cloning machine stalled; it was not measured on a lab.
- The guard is a number of machines, `config.cluster.repairMaxUnhealthy`, 1 when absent, never a percentage (Cluster
  API rounds a percentage down: 40 % of one or two machines is 0, and nothing would ever be replaced; the chart
  refuses one). Machines are replaced only while at most that many of the group are **not healthy**, and Cluster
  API counts every machine without a Node as not healthy, the ones that are still starting too (read in Cluster API
  v1.14.4, `machinehealthcheck_controller.go`: "the number of not started or unhealthy machines"). So a scale-up by
  several machines holds the replacement back until the others have joined.
- **What it does not repair.** When more machines of a group than the guard are without a Node, nothing is
  replaced. The chart caps the guard at the group's count minus one, so this always holds when every machine of a
  group failed: that is a cause of the site (the image, the path to the endpoint), a new clone fails the same way,
  and the loop of clones stops here instead of running for ever. The production case, two of two, is this one. For
  the same reason **a group of one machine gets no MachineHealthCheck at all**. Use the replace action below once
  the cause is repaired.
- **What it does not stop.** A cause that hits fewer machines than the guard, for as long as it lasts: each such
  machine is replaced again after every timeout. The operator's Machines view shows the count of healthy machines
  per group, and young machines in a group that never settles are that loop.
- It checks no Node condition: a node that joined and went NotReady, and a node whose Proxmox host reboots, are
  never replaced by it (start at boot is the tool for a reboot: a worker has `onboot` from its node template, and
  the provider sync sets it on the node templates this portal imported and on the running workers that lack it,
  see [After a Proxmox node reboots](managed-services.md#after-a-proxmox-node-reboots)). A Machine whose Node
  object was deleted is replaced; that is Cluster API's own rule for every MachineHealthCheck.
- New clusters get the block when the provider's `chartVersion` is 0.1.14 or later. An existing cluster gets it
  when it is moved onto such a chart (**Bump** on the provider's page, or the tenant's platform update); **it acts
  at once on a machine that is already past the timeout**, within the guard. A cluster on an older chart renders
  as before, and what its values hold is not touched.
- **The provider's two keys are the setting of every cluster on chart 0.1.14 or later.** The portal writes them
  into a cluster's values at every change it makes to that cluster (a bump, a platform update, a node group edit,
  an upgrade, an add-on change), replaces a block the cluster already has, and removes it when the provider says
  `0`. A change of the provider's keys does not reach a cluster by itself: on the provider's page, **Apply
  settings** on the row of a cluster that is already on the provider's chart writes it now
  (`POST /api/v1/admin/service/{id}/k8s-clusters/{clusterId}/bump-chart`; **Bump all** skips such clusters,
  unless their load balancer controller's image is behind the portal's). This
  is the way to stop a loop of clones on one cluster: raise the timeout or set `0` on the provider, then Apply
  settings on that cluster. A block edited by hand in the ArgoCD Application is overwritten at the portal's next
  change of the cluster. There is no per-cluster setting.
- The MachineHealthCheck is left out of the Application's health (`argocd.argoproj.io/ignore-healthcheck`): its
  own health in ArgoCD is "as many healthy as expected", which would be false whenever a machine is still starting
  (ArgoCD's health script for the kind is quoted from memory here, not re-read).

**2. Replace one machine.** Tenant console, the cluster's page, **Replace** next to a node group's status for each
machine of the group that needs attention, and on every row of the instance list (action `REPLACE_MACHINE` with
`{machine, confirm}`); admin console, **Machines** on the cluster's row, **Replace**
(`POST /api/v1/admin/service/{id}/k8s-clusters/{clusterId}/machines/{machine}/replace`, body `{"confirm": true}` or
none, permission `admin:service:manage`). The portal deletes that Machine and Cluster API makes a new one.

- The node group's count and placement are not changed, so nothing is checked against the quota and none is needed:
  the new machine takes the place of the old one, on the same Proxmox node (a MachineDeployment is pinned to its
  node). For a moment both VMs exist; CAPMOX checks the node's free memory before it clones, so on a node with no
  room for one more machine of the flavor the new machine can end in `no_capacity`. Replace it again once the old
  VM is gone.
- A machine that has a Node is drained by Cluster API before its VM is deleted. What is on the node's own disk is
  lost; volumes stay.
- A machine that is the last Ready node of its node group is refused with `409` and
  `details.reason = "last_ready_node"`; the consoles then ask once more and send `confirm`. A machine without a
  Node needs no confirmation.
- It works on any chart version. It needs `delete` on `machines.cluster.x-k8s.io` for the portal's service account
  (RBAC below); without it the action answers `502`: a tenant is told to contact the operator, the operator's
  route says what to apply (`deploy/mgmt-cluster/rbac.yaml`, or platform chart 0.1.3).
- The instance list holds the project's synced servers whose name starts with the cluster's id. A machine has no
  row there when its VM was never made (`vm_create_failed`, `no_capacity`), on a provider with shared workers, and
  **when no sync has listed the VM yet**: on the production site, with the job scheduler off, the two workers that
  never joined were never in the list. So the node group's `progress` carries `machineNames`, the names of at most
  five machines of the group that need attention, and the console puts **Replace** next to each in the table of
  node groups. The names are those of the last provider sync, like the rest of `progress`: a name that is gone
  since answers `404`, and the next sync corrects the list. A group with more than five such machines shows five;
  the others appear as these are replaced, and the operator's view lists every Machine.

**3. The join error, for the operator.** For each machine in `not_joined` past its bound (at most five per
request), the operator's Machines view reads two files of the worker through the Proxmox guest agent and shows
them under the machine: the `errors` of `/run/cloud-init/result.json` and an excerpt of
`/var/log/cloud-init-output.log` (at most 6000 bytes).

- The excerpt starts at the last `kubeadm join` (the command, or kubeadm's `[preflight] Running pre-flight checks`)
  and runs to the end of the log, so it holds kubeadm's error and cloud-init's own failure lines. The SSH host key
  output (`Generating public/private … key pair` to the end of the key's art, and the `SSH HOST KEY` blocks) and
  cloud-init's `ci-info:` tables are left out: on the node image of the platform BOM cloud-init writes the host
  keys after the failed join, and on the lab of 2026-11-19 the last 40 lines of the log were key art alone. When
  the excerpt is over 40 lines or 6000 bytes it keeps the first line of the join, the last eight lines and,
  between them, the latest lines that name an error, with `[... N lines left out ...]` for each gap; of a line
  over 1000 bytes it keeps the end. A log with no join in it is answered the same way from its start. **Tested on
  a log built to the shape the lab reported, not on a recorded log, and not verified on a lab.**

- It is read live at each request and never stored. Before it leaves the API the text loses kubeadm's bootstrap
  token (`abcdef.0123456789abcdef`, also after `--token` and `token:`), the CA hash (`sha256:<64 hex>`), any
  other run of 32 or more hex characters (a certificate key), JSON web tokens, Proxmox API tokens, PEM blocks,
  the `*-data` values of a kubeconfig, any run of 64 or more base64 characters, and the credential forms every
  upstream message loses. A tenant never gets any of it: the tenant's page says "contact
  the operator".
- The call is `GET /nodes/{node}/qemu/{vmid}/agent/file-read` with the portal's token of the Proxmox provider that
  hosts the workers (the cluster's Secret records it). Proxmox VE 9 asks `VM.GuestAgent.FileRead` or
  `VM.GuestAgent.Unrestricted` for it; the portal's role holds the second on `/pool` since it sets guest passwords,
  so **no privilege was added** ([proxmox-permissions.md](proxmox-permissions.md)). It reads these two paths of a
  managed worker only, never a tenant's server. The read runs for whoever may open the Machines view, that is
  with `admin:service:read`: an operator who may not change a provider still makes the portal read these two files
  inside a tenant's worker, and sees their masked text.
- When nothing can be read the view says why in general words (the token is refused, the guest agent does not
  answer, Proxmox did not answer in time), not with Proxmox's message.

**Operator detail.** Admin console, the Kubernetes provider's page, **Managed clusters**, **Machines** on a cluster's
row (`GET /api/v1/admin/service/{id}/k8s-clusters/{clusterId}/machines`, permission `admin:service:read`): every
worker Machine read live, with its phase, VMID and PVE node, addresses, the same code and attention, and the
conditions with their upstream reason and message. Credentials are cut out of the messages (among them
`PVEAPIToken=user@realm!id=<secret>`) and each is clipped to 400 characters. The view also carries each node
group's MachineHealthCheck (`healthChecks`: timeout, guard, expected and healthy machines), the join error of a
machine that did not join, and **Replace** per machine ([A worker that does not join](#a-worker-that-does-not-join)).

**RBAC.** The sync needs `get` and `list` on `machines.cluster.x-k8s.io` and on `proxmoxmachines` and
`proxmoxclusters.infrastructure.cluster.x-k8s.io`. `deploy/mgmt-cluster/rbac.yaml` and chart `proxcloud-platform`
0.1.2 and later grant them; a managed-services platform installed from this release has them.
On an install with the older ClusterRole nothing breaks: the sync leaves `progress` and `attention`
out (a 403 or 404 on the read), and the Machines dialog answers "The ProxCloud service account cannot read Machines:
re-apply deploy/mgmt-cluster/rbac.yaml". That advice holds on an installer-built site; on a managed-services platform
installed from an earlier BOM the `platform` Application reverts a hand-applied ClusterRole (self-heal), and the access
comes with Remove and a new install ([managed-services.md](managed-services.md)). Any other error on the read fails that project's sync, so the cached row
keeps its last state instead of losing the flag.

Replacing a machine needs `delete` on `machines.cluster.x-k8s.io`, and the Machines view reads
`machinehealthchecks.cluster.x-k8s.io` (`get`, `list`). `deploy/mgmt-cluster/rbac.yaml` and chart
`proxcloud-platform` 0.1.3 and later grant both. A managed-services platform installed from
this release has both. **A platform on an earlier BOM (0.8.x) keeps chart 0.1.2** until it is
upgraded to this release's BOM ([managed-services.md](managed-services.md#upgrade-between-boms)): it has neither, the
replace action answers `502` there, and the
Machines view shows no health check (the rest of the view works). An installer-built site gets them by applying
`deploy/mgmt-cluster/rbac.yaml` again. `delete` on Machines is one of the portal's two writes on Cluster API objects
(the other: [a node group that is removed](#a-node-group-that-is-removed)).
**The grant is cluster-wide**: the ClusterRole lets the portal's service account delete any Machine in any
namespace of the management cluster, also a control-plane Machine of a kubeadm cluster whose Cluster API objects
are on that cluster (whether the platform cluster's own objects are within its reach was not checked). Only the
portal's code confines it: it deletes a Machine only in the namespace of a project, of a cluster whose Application
carries this provider's label, with that cluster's name label and a node group label, which control-plane Machines
do not have. A deleted worker Machine is made again by its MachineSet, so the action does not lower a node group's
count; it does take a node away until the new one is Ready.

### High availability of the control plane

A cluster's API server runs on the platform's machines, with one replica or three. `ha: true` at create gives three.
From v0.17.0 an existing cluster gets them with the action `SET_HA`:

```json
{"action": "SET_HA", "data": {"ha": true}}
```

What each number of replicas survives ([numbers and where they were measured](managed-services.md#what-stops-and-for-how-long)):

| | One replica | Three replicas |
|---|---|---|
| Upgrade of a managed-services platform with three members of etcd | An open connection is closed once. On test sites no new request failed; where the `kamaji` machines were short of processor time, up to all of them for 24 to 40 seconds, once, in three of thirteen upgrades | None failed; where the machines were short of processor time, a few for up to 17 seconds in two of thirteen |
| The same with one member of etcd | About 10 to 16 seconds, for some clusters minutes | Not offered there |
| Platform update or new Kubernetes version of the cluster | Requests can fail for some seconds | The same |
| The machine that runs the API server stops | Away until Kubernetes starts it on another machine, or the machine is back | The others answer, when they are on other machines and two members of etcd run |
| The only Proxmox node, or the only `kamaji` machine, stops | Away until it is back | The same |

The cluster's nodes and workloads are not affected by any of these, unless they are on the Proxmox node that stops. The cluster's page
recommends the change while the cluster has one replica.

- **Up only.** `ha` must be `true` (`400` otherwise), and a cluster that has three replicas answers `409`. There is no
  way back to one.
- **It needs three members of the etcd that the clusters share.** On an etcd of one member, three API servers
  still stop with that member, and with three members on one machine they stop with that machine. The portal reads what a platform run recorded
  (`status.etcd` of the managed-services installation that registered the Kubernetes provider):

  | Members of etcd | `SET_HA`, and create with `ha: true` | `kubernetesHA` in the project's service list |
  |---|---|---|
  | 3 in service, on 3 physical nodes | taken | `{"available": true}` |
  | 3 in service, on several machines of fewer nodes | taken; `SET_HA` answers a `warning` beside `result` | `{"available": true, "message": …}` |
  | 3 on one machine, fewer than 3, or a run that has not ended the growth | `409`, "High availability is not offered at this location yet: …" | `{"available": false, "message": …}` |
  | not known | taken; `SET_HA` answers a `warning` beside `result` | `{"available": true, "message": …}` |

  "Not known" is a provider that no installation registered (a services cluster the installer built), or one whose platform
  runs have not recorded the number: the first apply or upgrade with a BOM that has `kamaji-etcd` 0.19.0 does, also when the site keeps one member.
  Check it yourself there: `kubectl -n kamaji-system get statefulset`.
- **While it is applied** the replica that runs is replaced once: Kamaji writes the number of replicas into the
  arguments of the konnectivity server beside the API server (read in the source of Kamaji 26.12.4). API requests can
  fail for some seconds; none failed under load on a test site. Nodes and workloads keep running.
- **Quota and price.** No quota entry counts control planes, at create as here: they run on the platform's machines and
  not as servers of the project. The price follows the plan's rules on `cp_replicas` ([Billing](#4-billing)). The
  console shows the price before and after, and sends nothing while it could not read it. "No price is published" means
  that the portal read the price plans and found none for the project.
- **Is it there yet?** The cluster's page shows "1 of 3 replicas" until the new ones exist, and reads the cluster again
  at least once a minute. While it stays so, the API still stops with one machine: look at the sync state.
- **Platform update first?** Not needed. From cluster chart 0.2.0 the replicas are also spread over the machines
  where possible, and a budget keeps two of the three through a drain.

In the console the button is **Turn on high availability** on the cluster's page. The MCP tool is
`enable_kubernetes_ha`. The action ran on a test site, from one replica to three.

### CPU of a hosted control plane

On a managed platform a hosted control plane requests no CPU, unless the `kamaji` machines of the platform [autoscale](managed-services.md#node-autoscaling)
(then 135m for each replica). A pod without a request gets what the others leave when its machine is busy, so the control planes
get slow first. On test sites with two cores of 2.0 GHz for each `kamaji` machine, a cluster with one API server was away for up
to 79 seconds while the platform's network agent was replaced beside it.

- **What to do.** Give the group `kamaji` more machines or more cores when the Check row `kamaji-cpu` warns
  ([before an upgrade](managed-services.md#how-to-upgrade)).
- **Cluster chart 0.2.2 is published, but no release pins it.** It gives each container a small CPU request. When a running cluster
  moved to it from 0.2.1, the starting pods had a request and the serving ones had none, and on three of seven test sites its API
  failed for 10 to 56 seconds, with three replicas too. Do not set it as a provider's `chartVersion`.
- **Charts 0.3.0 (published) and 0.3.1 (the source) have the request too**, and no platform BOM pins them: the API server requests 30m,
  the controller manager 10m, the scheduler and the konnectivity server 5m each, 50m for one replica. A site of the installer registers
  the chart of its checkout for a new provider, and `make install` moves its own sandbox cluster to that chart, outside of the order
  below. Give an etcd that runs there [a request of its own](install.md#a-cpu-request-for-an-etcd-that-runs) first, and run it at a quiet
  hour: the same failure is possible. On a site with customers set neither as a provider's `chartVersion` before a test site has shown the
  move, as described at the end of this section.
- **Why so little.** A pod whose request does not fit does not start, which is worse than a slow one. A control plane uses about
  0.6 GiB of memory, so on a machine with up to about 11 GiB for each core the memory runs out first. For one machine that also holds
  Kamaji and three members of etcd:

  | Machine | CPU left for control planes | Control planes by CPU | By memory | Clusters with one replica |
  |---|---|---|---|---|
  | 2 cores, 4 GiB (Homelab) | 1750m | 35 | 3 | 2 |
  | 4 cores, 8 GiB (Standard) | 3750m | 75 | 9 | 8 |
  | 2 cores, 16 GiB | 1750m | 35 | 21 | 20 |
  | 2 cores, 32 GiB | 1750m | 35 | 44 | 34 |

  By memory is as the portal counts it: nine tenths of the machine, 640 MiB for each control plane, and etcd as two of them. For the
  clusters count each replica, and those of the largest cluster twice: an update starts the new pods beside the old ones. Where they do
  not fit the old ones go on serving, and the cluster stays in progress until the group has more cores or machines.
- **An existing cluster gets the request with its platform update** (*Apply platform update*, or the operator's **Bump**) to such a chart,
  and not before: the update replaces the pods of its control plane once
  ([what is noticed](managed-services.md#what-stops-and-for-how-long)). An upgrade of the platform to a BOM that pins one changes no
  control plane for it. It gives the etcd that the clusters share [a request of its own](managed-services.md#three-members-of-etcd) first.
- **The move itself can cut APIs, so clusters move one after the other.** The kernel gives pods with a request many times the CPU of those without. While a
  new API server starts, for about 6 seconds of processor time, those without a request on the same machine wait. On three of seven test sites the
  move of all clusters at once cut customer APIs for 10 to 56 seconds that way, also with three replicas. Now:
  - **One cluster after the other** (from v0.18.0). The portal moves the next cluster of the provider to another chart only when every API server of
    the one before is a new one and Ready, or after 15 minutes. Until then a platform update is refused with 409, and **Bump all** waits.
    **Bump all** moves the clusters of one API server first: three that start at once cut the API of a cluster that has only one and no request yet. That holds for a cluster
    that has a request too: its new API servers take the CPU of those without one just the same. An update that keeps the chart waits for nobody.
  - **The new pod of a single replica** (from chart 0.3.1): the scheduler prefers another machine than the one that serves. It is a preference, not a
    rule: with one machine, or when the others are full, the new pod starts beside the old one. The measurement below shows no effect of it, only
    of the order.
  - **What is left.** API servers without a request beside one that starts answer some requests late. On a site with one `kamaji` machine, or whose
    machines are full, do it at a quiet hour.
  - **Do not stay half way.** Once some clusters have a request, every start of one of their pods takes the CPU from those without: a Kubernetes upgrade,
    a new cluster, or the drain of a `kamaji` machine, which starts several at once. Where such a chart is pinned, move all clusters with **Bump all** soon.

  Measured with the real programs (Kubernetes 1.36.8, etcd 3.6.18) in the cgroups a kubelet makes, on three "machines" of two threads at
  2.0 GHz held to 1.2 cores and 55 to 75 percent busy. This is no test site: no network agent, no Kamaji, no nested virtualization.

  | Move | Requests that failed (5 s limit) | Longest stretch of failures | Requests over 1 s |
  |---|---|---|---|
  | Six clusters of one replica, two on a machine, all at once, 3 rounds | 267 of 2,834 | 9 to 10 seconds in each round | 733 |
  | The same, one every 25 seconds, 3 rounds | 0 of 12,650 | none | 107 |
  | The same at once, neither old nor new pods request CPU, 3 rounds | 0 of 2,919 | none | 20 |
  | One cluster of three replicas alone, 3 rounds: its own requests | 0 of 332 | none | 2, the slowest hundredth 0.7 to 0.9 seconds |

  The three API servers of a cluster still start together, beside the old ones. One at a time (`maxSurge: 0`) failed no request less, 0 of 662. It would also
  stop serving API servers in [a platform run that replaces them](managed-services.md#what-stops-and-for-how-long) when the new ones take more than 5 minutes: the run holds the
  Deployment paused with all old and all new pods, and Kubernetes takes from a paused one what its strategy does not allow. So the chart sets no strategy.

  **Before a platform BOM pins 0.3.1** a test site with three `kamaji` machines of 2 cores has to show the same: one cluster with three replicas, one with
  one, and on the same machines a control plane that stays without a request, which must not be a cluster of the provider, or **Bump all** moves it too. A new
  connection to each every 0.2 seconds, first with 0.3.0 for all at once (the gap has to show), then with 0.3.1 through **Bump all**.

### Autoscaling a node group

From cluster chart 0.2.0 a node group can have a minimum and a maximum instead of a count
(`{"name", "flavorId", "autoscale": true, "min": 1, "max": 5}` at create and in `SET_NODE_GROUPS`; `count` is ignored
then). It is off until a customer turns it on for a group, and a cluster with no such group renders what it did
before. **Run once on a test site:** a group grew from 2 to 5 nodes within 3 minutes 40 seconds after the pods were created, and was
back at 1 within 11 and a half minutes after they were gone. The rest of this section was not run on a lab yet.

**What runs.** One upstream Cluster API cluster autoscaler per cluster (`<clusterId>-autoscaler` in `pc-<projectId>` on
the management cluster), of the cluster's Kubernetes minor. A new group starts at its minimum. A node is added when a
pod does not fit by what it *requests*, and removed when it has been less than half requested for about 10 minutes and
its pods fit elsewhere. A node that holds a pod of `kube-system` without a disruption budget (`metrics-server`, for
example) can stay about an hour longer. A pod without requests never adds a node. The minimum is 1 or more. Control plane nodes and
GPU flavors do not autoscale, nor do node groups on shared workers
(`node group "x": autoscaling is not available on this provider`).

**A chart below 0.2.0.** The switch is refused with 409. For an existing cluster the text says to apply the platform
update first; where the provider's own `config.argocd.chartVersion` is below 0.2.0, and at a create there, it says to
contact the operator, who raises that pin.

**The Proxmox provider of Cluster API first.** An autoscaler deletes machines all the time, and only from build
`v0.9.2-pc.2` on does the provider leave a VM alone that took the number of a machine it deletes. A managed platform's
upgrade brings it. On a site of the installer stage 50 sets it, which `make upgrade` does not run: run
`make install` of this release before a customer turns autoscaling on.

**Who holds the size.** A group stays one MachineDeployment per Proxmox node, and its minimum and maximum are split over
the nodes: `machinePlacement` holds the shares of the minimum, `machinePlacementMax` those of the maximum. The number of
machines is in none of them: it is the MachineDeployments' `spec.replicas`, which the autoscaler writes and the values
leave out. The portal reads it there for an edit, for placement and for the status, so `count` in `node_groups[]` is
the minimum, `min` and `max` are the bounds, and `replicas` and `ready_replicas` are the live size. A group is settled
when it has as many ready nodes as its MachineDeployments ask for.

| Edit | What happens |
|---|---|
| Fixed size to autoscale | The nodes that run stay, raised to the minimum if there are fewer |
| Raise the minimum | Up to the maximum it takes room the group holds already; above it the rest is placed like new workers (409 when it does not fit). Then the autoscaler adds the nodes |
| Raise the maximum | What is added is placed like new workers: 409 when the hosts have no room for it, 503 when Proxmox cannot be read |
| Lower the maximum below what runs | Nothing at once. Nodes leave one by one when they are not needed |
| Autoscale to a fixed size | The group goes to the `count` sent. At the live size no machine moves |
| Upgrade | Rolls at the live size; the bounds stay. 409 when the new image is on other hosts and those have no room for the maximum, or the cluster has too few free addresses for the move |

- **The maximum is held on the hosts, also against other customers.** At a create and at an edit the maximum must fit,
  by the placement rule of [section 9](#9-how-a-cluster-lands-on-proxmox); what does not fit is refused. From then on
  every host counts the group's share of the maximum as used: for the servers and clusters of every project, for the
  host a protected server fails over to and for the maximum of the platform's own groups, whether the nodes run or
  not. So a maximum that the hosts cannot hold is not accepted, and held room is not sold twice. An edit keeps the
  shares the group holds and places only what it adds. A lower maximum, a fixed size, a move to other hosts and a removed
  group give room back once ArgoCD has applied them and the old MachineDeployments are gone, down to what runs: until then
  the autoscaler still goes by the limits on the MachineDeployments, and those are what is held. A share is never below what runs on its node, so the shares may sum to more than a maximum that was lowered; the sync,
  or a read of the cluster, takes them back as nodes leave.
- **What the held room does not cover.** A VM an operator makes in Proxmox by hand can take it, as for every other
  placement. So can the growth of a server that is resized, which is not placed again. A server create counts the held
  memory and vCPUs and not the held disk. An operator's migration of a server goes to the host the operator names,
  whatever is held there. A larger flavor is checked for the nodes that are not Ready yet: those the
  minimum still lacks, and those that are asked for, on the host where they come. Those that run are replaced like those of
  a fixed group, without a check. While such an edit is checked the room at the old size still counts, so it can be refused where
  it would just fit: lower the maximum first.
- **While the management cluster does not answer,** a new server on a site where a node group was ever set to autoscale is
  refused with `503 Free capacity cannot be checked right now. Try again in a moment.`, after one wait of up to 10 s and
  also when the project is over its quota: what is held cannot be read. That
  goes for a site where every group is back at a fixed size too, because the MachineDeployments can still allow the old
  maximum. Protection of a server is not turned on then either (502). A Kubernetes provider with clusters where no node
  group was ever set to autoscale is not asked by a server create, or by the quota check of anything that is not a
  cluster: the check of a cluster create and of a node group edit reads its own provider, as before. The portal records
  the first time in the collection `kamajiAutoscale`, and that stays.
- **A maximum below the number of Proxmox nodes** leaves some of them without a share. A stopped workload whose volume
  is on such a node's local storage cannot start again there.
- **A move to other nodes keeps the size.** When an upgrade or an edit takes away a node that runs machines of the
  group, the new machines are placed for what runs and not for the minimum. The old ones go once that many are ready
  ([a node group that is removed](#a-node-group-that-is-removed)), and the shares then return to the minimum. Edits in
  the middle of the move keep that number: the old machines and their replacements are not added up. The cluster's 16
  worker addresses must hold the old and the new machines together, so 8 machines are the most that can move at once.
  Everything counts at the most it may become: every group of the cluster at its maximum, and the hosts that are left at
  their share of it, because the autoscalers go on until those are empty. A machine that takes the last address would
  leave the move waiting for ever. So a group of 8 with a maximum of 10 is refused, and moves once its maximum is 8; and
  next to a group of up to 8 at most 4 machines move. A move that does not fit is refused before anything changes, and so is
  an edit that asks for more addresses while a move runs. Reduce the groups and their maxima first, wait until the move has
  ended, or put the image on the hosts the workers are on.
- **Volumes survive a removal.** Cluster API drains the node, waits until no volume is attached, and then deletes the
  VM. A node stays while a pod on it uses a volume that no other node can reach. `emptyDir` data is lost, as in an
  upgrade. A pod annotated `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` keeps its node.
- **A node that stopped answering stays** and is billed, as in a fixed group (`scale-down-unready-enabled: "false"`): in
  a small cluster a broken path to the API looks the same and would cost healthy nodes. Replace it by hand
  (`REPLACE_MACHINE`).
- **A cluster without one Ready node does not grow** (`scale-up-from-zero: "false"`). Its first nodes come from Cluster
  API, and the autoscaler would add more for the add-ons that wait for them.
- **One node more than needed after a restart of the autoscaler.** From Kubernetes 1.36 on, an autoscaler that restarts
  while a node is still booting and pods wait does not count that node and may add one more, never above the maximum.
  It restarts when autoscaling is turned on or off for another group, at a new Kubernetes minor and after a suspension.
  The node leaves when it is idle.
- **Switched off, the autoscaler stays** (`autoscaler.enabled` in the values is never set back): a node it was removing
  when it stopped is only freed again at its next start. A fixed group then has its count as minimum and maximum, and
  is never scaled.
- **A machine that never joins** is removed by the autoscaler above the minimum, and replaced by the MachineHealthCheck
  at the minimum ([A worker that does not join](#a-worker-that-does-not-join)), whose guard for such a group is its
  maximum minus one.

**The addresses of the cluster's own MetalLB.** A worker that joins announces every address of it for a moment, and some then
stay on it: connections to addresses that move are cut (#1206). The autoscaler adds workers without anybody doing anything.
Services on the ProxCloud load balancer are not affected. From cluster chart 0.3.0 the owner can choose that only nodes of
groups with a fixed size announce: the switch **Only fixed node groups answer for load balancer addresses** on the
cluster's page, or

```json
{"action": "SET_FIXED_NODES_ANNOUNCE", "data": {"enabled": true}}
```

- **It is off, for a new cluster too.** With it on, no node answers for a Service with `externalTrafficPolicy: Local` whose
  pods run only on autoscaled nodes, although `kubectl` still shows its address: NGINX Gateway Fabric makes such Services.
  That is worse than what it prevents, and only the owner knows where the pods run. Keep them on a
  fixed group (`nodeSelector` on `proxcloud.io/node-group`) before you turn it on.
- **When it is in effect.** It starts when one group autoscales and the fixed ones have two machines or more, two of them
  Ready. After that one Ready node is enough. A fixed group with a `NoSchedule` or `NoExecute` taint does not count:
  MetalLB does not run there. A new or renamed group is named once it has a Ready node, by the services sync or a read of
  the cluster. The cluster's row says it: `fixed_nodes_announce` is the choice, `announcing_groups` the
  groups that answer (empty: all nodes).
- **When all nodes of the fixed groups are down, no address answers**, although autoscaled nodes run: they take the addresses
  over only when the portal notices, at the next services sync (every 15 minutes) or read of the cluster, and ArgoCD has
  applied it. Without the choice MetalLB moves the addresses by itself. Have fixed nodes on more than one Proxmox node where the
  network's zone allows it ([one node in a `simple` zone](#one-proxmox-node-in-a-simple-zone)).
- **Turning it on or off can move addresses once**, and so can an edit that changes the fixed groups. A worker that joins a
  fixed group still disturbs them.
- **How:** the portal writes `proxmox.metallb.nodeSelectors`, which the chart renders into the cluster's
  `L2Advertisement`. A cluster on an older chart answers 409, and its page does not show the switch. Not run on a lab yet.

**Quota.** A group counts at its maximum: at a create, at an edit, and for the other clusters of the project. The room
between the workers that exist and the maximum is held, also for a cluster on another Kubernetes provider over the same
Proxmox: a server, a resize, a volume, an image, a restore or a
cluster's block volume counts it as in use, so a `409 Quota exceeded for servers: 5 in use, ...` can name more than the
server list shows. `quota-usage` and the console's quota overview show that room as reserved. A lowered maximum removes
no node, so while more run than it allows the group counts at what runs (`most` in `node_groups[]`), and gives the
room back as they leave. A lower maximum, a fixed size and a removed group count at what their MachineDeployments still
allow until ArgoCD has applied them, in number and in size: for the project's servers, volumes and other clusters, and
for another group of the same cluster. An edit back to what is still allowed asks for nothing more. An edit that raises none of the limits asks for nothing, also in a project over its limits; what
the cluster holds is read from its live values for that, not from its row. The other checks of the project read it there
too, at the sizes the values carry; the row stands in while the management cluster does not answer, except for a new
server, which is refused then. What an edit adds is
held from its check until its values are written, and what a new cluster asks for until its row is there, so a server or
a volume of a cluster that is created in between does not get it. When the operator changed a flavor under the same
name, the next edit of a group on it writes the new size and asks for the difference. The groups of a cluster, with their maxima,
must sum to 15 workers or fewer. A group that still runs more than a lowered maximum counts at what runs there too: an
edit that lowers one group and adds another answers 400 until enough nodes have left. Both are judged by what the edit
really keeps, also when a fixed size set just before has not been applied yet. A node is billed as a server while it
exists.

**Suspension.** Before a suspension or an operator's disable pauses the project's VMs, the portal sets
`autoscaler.paused` on its clusters that autoscale (the autoscaler goes to 0 replicas), or it would add billed nodes for
the pods of the paused ones. It tries a refused change again and waits for ArgoCD, up to 90 s in all, and then pauses the
VMs in any case; the API log then has `suspender: autoscalers not stopped, the servers are paused anyway`. An operator's
disable does the same a second time once the project is `DISABLED`, for what a member changed in the meantime. A cluster
with an autoscaled group cannot be moved to a cluster chart below 0.2.0 (409): that chart renders nothing for it, so its
autoscaler could not be stopped. After a resume the services sync, or a read of the
cluster, starts the autoscaler again: at the earliest 10 minutes after the pause, when the project is enabled and every
machine is ready, or 30 minutes after it was first found enabled.

**To look at it:** `kubectl -n pc-<projectId> logs deploy/<clusterId>-autoscaler`, and the
`cluster.x-k8s.io/cluster-api-autoscaler-node-group-min-size` and `...-max-size` annotations of the cluster's
MachineDeployments. Do not scale a MachineDeployment by hand: the autoscaler takes the size as its own.

### A node group that is removed

The chart renders one MachineDeployment per node group and per node of the group's image,
`<cluster id>-<group>-<node>`. When a node group edit (`SET_NODE_GROUPS`) leaves a group out, or an edit or an upgrade
(`UPGRADE`) moves a group to an image that is on fewer or other nodes, a MachineDeployment is no longer rendered.
ArgoCD does not delete it: Cluster API puts an owner reference (the Cluster) on every MachineDeployment, and ArgoCD
does not prune an owned object that left the manifests. Up to v0.14.0 the workers of a removed group therefore
stayed, as servers of the project and on its bill, until the cluster was deleted (#667; seen on one cluster on
2026-12-04, and again in a control run on a lab at v0.14.0: each MachineDeployment carried the owner reference, the
Application stayed `Synced`, no longer listed the removed group's objects and started no sync in 72 minutes, and the
worker was still running at the end).

From v0.14.1 the portal deletes these objects itself, after the values change of `SET_NODE_GROUPS` and of `UPGRADE`
(`kamaji.Service.PruneMachineDeployments`): every MachineDeployment of the cluster whose name the cluster's values,
as they are then, do not render. Cluster API drains and deletes its machines; a worker stays in the server list, and
is billed, until its VM is gone. The sweep also takes what an earlier removal left behind, so the first node group
edit or upgrade of a cluster after the upgrade removes the workers of the groups removed before it.

**A group that stays and moves to other nodes keeps its old workers until the new ones are ready.** When an upgrade
or an edit takes a node out of a kept group's image, the MachineDeployment on that node is no longer rendered either,
but the group is still in the values. It is deleted only when the group's rendered MachineDeployments together have
as many ready replicas as the group's `count` (a group that autoscales: as its `machinePlacement` places, which is what
ran before the move). That is `status.readyReplicas`, each object counted up to its own
`spec.replicas`, so the one worker more of a rolling replacement on one node does not stand in for a node that has
none yet, and up to what the values place on its node (the group's `machinePlacement`, else the chart's even split):
right after an edit an object still asks for what the older values gave it, and a ready worker that the same edit
takes away (a scale-down together with the move) does not stand in for one that is not made yet. An object that is
not made yet, has no status or is being deleted counts 0. Until then the old workers stay Ready and serve, on the
version they had. So the group never has fewer ready workers than its `count` because of this delete, also when the
new image is on none of the nodes the group was on, and also on a cluster whose chart does not check room for the
replacements (before 0.1.13, [placement](#9-how-a-cluster-lands-on-proxmox)).

The object is then deleted with no request of the tenant, by the next pass that reads the cluster: the services sync
(every 15 minutes), or any list of the project's clusters or read of one cluster, which run the same read
(`kamaji.ClusterSyncProvider.List`). Such a pass deletes only the object of a group that is still in the values;
what a removed group left behind stays the node group edits' and the upgrades' to delete. One exception: a removed group
whose MachineDeployment carries the limits of an autoscaler is deleted by such a pass too, because it can still grow. It reads the cluster's
MachineDeployments and then its values again before it deletes, under the cluster's lock ([two changes of one
cluster](#a-node-group-that-is-removed)), so no change of the cluster falls between that read and the delete; while a
change of the cluster runs, the pass leaves the cluster to the next one. A delete that fails there is logged
(`kamaji: a MachineDeployment of a node group that has its workers on other nodes now was not deleted`) and tried
again by the next pass.

What follows from keeping the old workers:

- **Nothing bounds the wait.** When the replacements never become ready (no room on the new nodes, an image that
  does not boot, a worker that does not join), the old workers stay, serve and are billed until someone acts: the
  group's `progress` names what a new machine waits for once that machine exists, and [a worker that does not
  join](#a-worker-that-does-not-join) or one more edit is the way on. For a wrong image the operator first corrects the
  version's line, and the next edit takes it ([a node group keeps its image](#a-node-group-keeps-its-image)). While no new machine exists at all (the sync
  controller has not applied the values), the group has no `progress`: every machine it has is ready, and its
  `replicas` equals `count`, because only the old MachineDeployments exist. The cluster's row shows nothing then:
  only a look at the MachineDeployments shows that the move is not done. `replicas` above `count` comes later, when
  new workers exist beside the old ones. The portal does not give up for the tenant.
- **Old and new workers exist together for a time**, and each is a server of the project and billed while its VM
  exists: a group holds as much as its old count plus the new one until the old ones are drained. The project's usage
  counts them all ([quota](#4-billing)): no request is refused for it at the move, another create in the project can
  answer 409 meanwhile, and the project can stand over a limit until the old workers are gone.
- **A MachineDeployment that a v0.14.0 upgrade or edit left on a node its group no longer uses** is deleted by the
  first sync or read after the upgrade to v0.14.1, when the group has its `count` ready on its other nodes: its
  workers are drained then, with no request.

The delete at an edit or an upgrade runs before the action's answer, so a slow management cluster delays the answer,
and the answer does not depend on it: when a delete fails, the answer is the same, the other MachineDeployments that
are due are still deleted, the API log has a warning with the cluster's id, and the next node group edit or upgrade
of that cluster tries again. Not deleted with the MachineDeployment: the removed group's machine and bootstrap
templates and its MachineHealthCheck, which select nothing and go with the cluster.

**Two changes of one cluster.** Every change of a cluster reads its Application and writes all of it back. From
v0.15.0 the read and the write are one step under a lock of the cluster (`k8s-app-<provider id>-<cluster id>`, a row of
the `shedLock` table, so it holds across API replicas): `UPGRADE`, `SET_NODE_GROUPS`, `SET_HA`, `SET_OIDC`, `SET_ADDONS`,
`SET_FIXED_NODES_ANNOUNCE`,
`APPLY_PLATFORM_UPDATE`, the operator's bump of the chart, the switch to the CSI gateway and the load balancer
controller's enable of one cluster run one after the other, and none writes back values that another one changed after its read. A change waits up to 30 s
for the one that runs, then answers `409 Another change of this cluster is running. Try again in a moment.` and
changes nothing. The switch to the CSI gateway (not its dry run) and the load balancer controller's enable take the
lock before their first write (the adopted disk rows and the gateway's Secrets; the new credential, which stops the
old one at once, and its Secret), so their 409 too leaves everything as it was. The deletes of MachineDeployments take
the same lock: those after `SET_NODE_GROUPS` and `UPGRADE` wait as a change does, and those of the later pass (the
sync, a read of the clusters) do not wait. Up to v0.14.1 two
changes that crossed lost one of them: one that read the values before a node group was removed, and wrote after the
delete, put the group back, and new workers were made in place of the drained ones; and an edit that put a moved group
back on its old node between the later pass's read of the values and its delete lost the old node's workers. Proven
by tests that run both crossings 50 times, and 50 times without the lock as the control; not run on a lab. The
lock covers the portal's writes only: an Application edited by hand meanwhile is still overwritten by the next change.

**RBAC.** The delete needs `delete` on `machinedeployments.cluster.x-k8s.io`. `deploy/mgmt-cluster/rbac.yaml` and
chart `proxcloud-platform` 0.1.4 grant it; apply the file again on an installer-built site. The platform BOM pins
0.1.4 from v0.14.1: a managed-services platform installed from that release has the rule, and one installed earlier
gets it with the upgrade to that release's BOM ([managed-services.md](managed-services.md#upgrade-between-boms)), whose
plan has the chart's three rows (`capi`, `capi-tenant`, `platform`) and replaces no machine. On a management cluster
whose ClusterRole is older, the delete answers 403 and a removed group keeps its workers, as before v0.14.1. **The
grant is cluster-wide**, like the one on Machines: the ClusterRole lets the portal's service account delete any
MachineDeployment in any namespace of the management cluster. Only the portal's code confines it: the Application
must carry this provider's label and the project's, and is not being deleted; the object is in the project's
namespace and carries that cluster's name label and a node group label; its name is one the values do not render;
and nothing is deleted when the values render no MachineDeployment or hold a group with an image entry that is not
`<node>=<vmid>` (the chart renders nothing for such values, so nothing would replace the object).
`TestPruneMachineDeployments` holds these against the chart's own render,
`TestPruneKeepsAKeptGroupsMachineDeploymentUntilItsWorkersAreReplaced` the rule for a kept group, and
`TestNodeGroupEditDeletesTheMachineDeploymentsItNoLongerRenders` both through the route, the sync and the read. The
later pass needs no rule of its own: it reads with `get` and `list` and deletes with the same `delete`. Not run on a
lab yet.

## 4. Billing

- `kubernetes_cluster` — the flat control-plane fee: a price-plan rule on
  attribute `existence` (e.g. `0.10`/hour), charged once the API endpoint exists
  (`internal/cloud/billingresource/kubernetescluster.go`). Worker VMs bill through
  the ordinary instance rules; never add k8s rules for them. A rule on attribute
  `cp_replicas` (1 or 3) charges more for a control plane with high availability; with
  the flat rule alone `SET_HA` changes no price. It counts the replicas that exist, at most those the hosted control
  plane was given, not the ones asked for (`cp_replicas_live` in the cluster's row): a `SET_HA` that does not reach the
  control plane costs nothing, also while an update runs a second pod beside the first.
- Example rules live in `deploy/seed/price-plan-seed.json`.

## 5. Troubleshooting

Start from the ArgoCD Application — it aggregates everything the chart rendered:

```sh
# health + sync state of every ProxCloud cluster
kubectl get applications.argoproj.io -n argocd -l app.kubernetes.io/managed-by=proxcloud
# one cluster's full resource tree with per-resource health (or use the ArgoCD UI)
argocd app get <cluster-id> --show-operation
kubectl get application <cluster-id> -n argocd -o jsonpath='{.status.health}{"\n"}{.status.sync}'
```

| Symptom | Look at |
|---|---|
| Create answers `409 Could not mint the cluster's Proxmox tokens: the operator must fix a permission of the portal on Proxmox first. Nothing was created, and trying again does not help until then.` | Proxmox refused the portal token an ACL row for the cluster's token (a 403). The tenant's message names no path on purpose. The path is in Proxmox's own words, `Permission check failed (<path>, <privileges>)`, in two places: the operator's **Audit** page, on the `CLOUD_RESOURCE_CREATE` event with outcome `FAILURE` (`internalReason`), and the API log line `backend request failed` with the same request id as the answer's `X-Request-Id`. The usual cause is an ACL row of the portal's own on that store or zone, which hides the mint role its parent passes down: run the managed-services script again, then the Check ([proxmox-permissions.md](proxmox-permissions.md#a-row-of-the-portals-own-on-a-store-or-a-zone)). Until v0.8.0 this was a `502 The compute backend is unavailable` with no audit event. |
| Create answers `502 The compute backend is unavailable. Try again later.` | Proxmox did not answer, or failed for another reason than a permission. The reason is in the same two places. |
| Machines stuck, CAPMOX logs `not authorized to access endpoint` | PVE refused the cluster's token. The PVE access log (`/var/log/pveproxy/access.log`) names the call. `GET /cluster/status` answering 403 is normal and ignored ([proxmox-permissions.md](proxmox-permissions.md#managed-kubernetes)). A refused clone is checked against the template's NICs too. |
| `error waiting for agent` for a few minutes | Normal while the clone boots. |
| Tenant `LoadBalancer` Service `<pending>` for up to 15 minutes after create | The MetalLB pool arrives by ClusterResourceSet, which retries until the chart's CRDs and MetalLB's webhook answer, with CAPI's growing backoff between tries: on the lab it applied 8 minutes after the cluster was Available. The Application reads `Progressing` until then; the portal shows the cluster READY once the control plane, every node group and the sync are done and the ClusterResourceSet is the one part left, for up to 30 minutes after create. A cluster still `PROGRESSING` past that: `kubectl get clusterresourceset -n pc-<projectId>` and its `ResourcesApplied` condition. |
| Application `OutOfSync` / `SyncFailed` | `argocd app get <cluster-id>` sync error. "not permitted in project proxcloud-k8s" → the chart needs a cluster-scoped resource; add exactly that group/kind to `deploy/mgmt-cluster/appproject.yaml`. Chart pull errors → registry or pin problem (§1.4). |
| Application Healthy but cluster unusable | Health checks not loaded or wrong: verify the `argocd-health.yaml` keys exist in `argocd-cm` and the application controller was restarted. |
| Cluster shows **Needs attention** | The reason is on the cluster page per node group; the table under "Provisioning status" in §3 has every code. The operator's detail is **Machines** on the provider page. `not_joined` on the lab of 2026-11-17 was a cluster network without a router: the VM ran, and its kubelet never reached the API endpoint. |
| `kubectl logs` and `exec` fail with `No agent available`, webhooks time out, nodes are Ready | The tunnel to the workers. From cluster chart 0.2.0, or on a platform with Kamaji 26.12.4-edge or newer, it heals by itself in about 80 seconds, some more with three API servers; otherwise restart the agents ("The tunnel back to the workers" in §9). |
| Cluster stuck `PROGRESSING`, no endpoint | `kubectl get tcp -n pc-<projectId>` → TenantControlPlane status. Pending CP pods → management-cluster capacity or DataStore. |
| Delete hangs | The Application keeps its finalizer while the cascade runs; inspect what is left in the tree (`argocd app get`). Remove the finalizer by hand only if you accept orphaning the rendered objects, then clean up per §3. |
| Orphaned namespaces/secrets | §3 orphan-finalization check. |
| Cluster missing from the portal | The `kubernetes` service toggle for the region is off, or the Application lacks the ProxCloud labels. |

## 9. How a cluster lands on Proxmox

What the create path resolves (`internal/platform/project/cloud_kamaji_create.go`):

| What | From | Note |
|---|---|---|
| Workers' pool | the project's pool | they sync and bill as servers of their flavor (`fl-`, `sp-` tags) |
| Version | the customer's pick, a key of `config.cluster.versions` | a provider with no version (how managed services registers it, before a node image is published) refuses every create: `400 cluster: this provider offers no Kubernetes version yet…`, before addresses are reserved or tokens minted. An `UPGRADE` to a version that is not a key of `config.cluster.versions` answers `400 version is not offered by this provider`, on a provider with no version too, and changes nothing |
| Network | the customer's pick, one of the project's networks | the zone must have no DHCP server (EVPN, VLAN, or a `simple` zone without one). ProxCloud creates a `simple` zone with DHCP unless its config says `"dhcp": false` ([managed-services.md](managed-services.md#2-prerequisites)), so on a Proxmox provider whose default zone is a zone with DHCP a create answers `400 Worker nodes need a network without DHCP (an EVPN or VLAN zone, or a simple zone without a DHCP server)`; the managed-services Check reads the zone in Proxmox and warns about it (`tenant-network`). With shared workers (`cluster.shared`) no tenant network is used and this row does not apply. A `simple` zone does not connect Proxmox nodes: on a site with several, a cluster on it runs on one of them and is lost with it ([rule 6](#one-proxmox-node-in-a-simple-zone)). Use an EVPN or a VLAN zone for a cluster that should survive a node |
| Quota | the project's limits, like servers | every worker counts against `servers`, `vcpus`, `ramMb` and `diskGb`, a group that autoscales at its maximum ([Autoscaling a node group](#autoscaling-a-node-group)); a create or node group edit over them answers 409 and takes nothing. A node group edit asks for the new groups less the workers the cluster holds as servers at that moment (the servers named `<cluster id>-…` that do not carry the portal's creation stamp `pc-c-<unix>`, and their root disks, as the project's usage counts them), and never for less than the new groups less the replicas the cluster last reported. An edit to no more workers than the count of the node groups on the cluster's row, than the cluster holds as servers and than the replicas it last reported asks for nothing, over a limit too, except where some of those servers are the workers of a removed node group whose MachineDeployment stands (below): with a row of 5 and 5 replicas, 1 worker of `w` and 4 of such a group, an edit of `w` to 4 answers 409. The servers and the replicas both hold workers that are leaving: the one worker more of a rolling replacement (after an upgrade, for example), the old workers of a node group next to its new ones while it moves to another Proxmox node, and the workers of a scale-down that are not gone yet. Those make no room: an edit to more workers than the node groups' count, and no more than the cluster holds as servers and last reported as replicas, is counted as what the project holds once the edit has settled (its usage less the cluster's workers, plus the new groups), each of the cluster's workers once, and answers 409 when that is over a limit. That refusal leaves the workers over the node groups' count out of `in use`, so the number is lower than the one `quota-usage` shows at that moment: with a limit of 3 servers and a group of 3 that is replacing a worker (4 servers), an edit to 4 answers `Quota exceeded for servers: 3 in use, 1 requested, limit 3`, and with a limit of 4 it passes. Up to v0.14.1 such an edit asked for nothing and could leave the project over a limit. The workers another cluster of the project is replacing stay in the usage until they are gone, as for any create: with two clusters of 3 that both replace a worker and a limit of 7 servers, an edit of the first to 4 answers `Quota exceeded for servers: 7 in use, 1 requested, limit 7`, though the project ends at 7 once the second has its three workers again. The node groups' count is the one on the cluster's row, which is up to 15 minutes old. While that row was read with more replicas than its count and is older than a scale-up, an edit to more workers than the old count is taken for one that adds workers, an edit that changes nothing or scales down too, and answers 409 when the project would end over a limit: with a row of count 3 and 4 replicas and a limit lowered to 3 since, an edit to 4 after the group was scaled to 4 answers 409, and so does an edit down to 4 after it was scaled to 5. Both pass once the row is refreshed, and passed up to v0.14.1. While the cluster's row is older than a scale-up it reports fewer replicas than the cluster holds as servers, and an edit then asks for the new groups less those replicas, an edit that changes nothing too, until the row is refreshed (up to 15 minutes). While a scale-up is still cloning, the workers that are no servers yet are asked for again: an edit then counts as its final total, a scale-down to more workers than are servers too, and it answers 409 when that total is over a limit. A server of the tenant's named like a worker makes no room when the portal created it; one whose row has no creation stamp is taken for a worker, and after a scale-down it can stand in for a worker that is gone until the cluster's row is refreshed (up to 15 minutes). The workers of a node group that neither the cluster's row nor the edit names are told by the group's MachineDeployment, which the edit reads on the management cluster. While that object stands, as for a group removed before whose object the portal could not delete ([a node group that is removed](#a-node-group-that-is-removed)), they stay after the edit and make no room: the edit asks for its new groups less the cluster's other workers. With a limit of 5 servers, 1 worker of `w` and 4 of such a group, an edit of `w` to 5 answers `Quota exceeded for servers: 5 in use, 4 requested, limit 5`. Up to v0.14.1 it answered the same while the cluster's row was up to date (`w` 1); while the row was out of date and still said `w` has 5, it asked for nothing, and the project ended at 9 where the object stayed. While a scale-up is still cloning, an edit that adds no workers is refused too: with a row of `w` 3 and 3 replicas, 1 worker of `w` that is a server and 4 of such a group, an edit of `w` to 3 answers `Quota exceeded for servers: 5 in use, 2 requested, limit 5`. Once the object is being deleted or gone, the workers are leaving and stand in for the cluster's own, so an edit that changes nothing or scales down still passes in the minutes after one node group took the place of another. A group the edit removes is on the cluster's row, and its workers stand in for the cluster's own too, so a swap of them for workers of another group passes; they leave with the edit's delete of its object, which runs after the check. Where that delete fails, as on a management cluster whose ClusterRole has no `delete` on MachineDeployments (403), they stay, and the swap can leave the project over its limit: with a limit of 5 servers and a row of `w` 1 and `gone` 4, an edit that removes `gone` and sets `w` to 5 passes, and the project ends at 9 until the object is deleted. While the management cluster cannot be read, an edit under a limit answers `503 Quota usage is temporarily unavailable`. The old workers of a group that moves to other Proxmox nodes stay until the new ones are ready ([a node group that is removed](#a-node-group-that-is-removed)), and old and new are servers of the project together: an upgrade asks the quota nothing and an edit that keeps the count asks for nothing, so the move is not refused for it, and until the old workers are gone the project can stand over a limit and another create in the project can answer 409. From v0.17.0 the quota counts the workers another cluster of the project on the same Proxmox provider has asked for and no worker row holds yet (#1043): the request reads the live values of the provider's clusters (`kamaji.Service.ListClusterValues`) and takes those whose `proxmox.pool` is the project's pool (`PoolFor`), so another project's cluster (in its own pool) is no sibling, and of each takes the node groups its values render at the sizes they carry (`machineCount`, `machineCores`, `machineMemoryMiB`, `machineRootVolume.diskSize`), less its worker rows, as usage for every key. Two creates or edits sent together therefore do not both pass the quota: the first writes its values under the place lock the next request takes before its check, so the next counts it. An edit of a cluster never counts that cluster's own old values; its rows and replicas do. When the values cannot be read the request answers `503 Quota usage is temporarily unavailable`, as for a failed usage read. A node template must carry no `pc-c-` tag, or its workers do not count as the cluster's and an edit asks for them again; the templates of `images/k8s-node-template.sh` and of the template updates carry none |
| Addresses | 16 for workers, 8 for tenant LoadBalancers, reserved from the top of the subnet | hence at most 15 workers: a rolling replacement needs a spare |
| Credentials | `capmox@pve!<id>` (management side); no CSI token, block volumes use the CSI gateway's | minted at create, revoked after the delete cascade (with a `csi@pve!<id>` an older cluster may still hold) |
| Bootstrap ISO store | the Proxmox provider's `config.isoStorage`, default `local` | must be node-local, see "Bootstrap ISOs" below |

**Node images.** `config.cluster.versions` maps a version to its template per PVE node, as printed by
`images/k8s-node-template.sh`: `{"1.35.10": "pve1=9210,pve2=9211"}`. PVE clones to local storage only on the
template's node, so a node group has one MachineDeployment per entry. The zone label comes from that pin, so no
cloud controller manager is needed. The image is the provider's: a node group in a request names an `imageVariant`
at most, and an `imageId` in a request is ignored (before v0.8.0 it went into the values as it came, so a caller of the
API could pin a group to nodes and template VMIDs of its choice; the console never sent it).

**Sites without shared storage: where a node group's replicas go.** On a site where every node has its own pool
(six nodes, each with a local ZFS pool), the image must exist on every node that should run workers
(`config.cluster.versions`: `"1.35.10": "pve1=9210,pve2=9211,..."`; [template-updates.md](template-updates.md#publish-on-all-nodes) has
one action that publishes a version on all nodes, one node at a time), and a worker's disk is on the node that runs it.

**All new workers are cloned at the same time.** A create or a scale-up makes one MachineDeployment per node that
gets replicas, and Cluster API starts the clones of all new workers together; ProxCloud does not queue them. On slow
shared storage that load is felt by other VMs. On a lab with ZFS on slow disks, three clones started in the same
second took 6 to 7 minutes each against 3.5 minutes for one alone, the load average reached 31 on one node, and the
controllers of another Kubernetes cluster on the same hosts restarted (its etcd waited up to 5 seconds for a
write). Create large node groups in steps where the storage is slow.

How many replicas each node runs depends on the cluster's chart version:

- **Chart 0.1.12 and older:** the chart splits `machineCount` evenly over the image string's entries, the first
  entries taking the remainder, blind to what is free. A full node still gets its share and its machines hang
  (`no_capacity` under "Provisioning status").
- **Chart 0.1.13 and later:** ProxCloud decides and stores the split per group (`machinePlacement: {<node>:
  <replicas>}` in the Application's values; `node_groups[i].placement` in the API). The chart renders exactly that.

The placement rule (`kamajiPlaceGroups`, `pve.PlaceReplicas`, `pve.RemoveReplicas`):

1. **Baseline.** Where the group's workers are now: its stored placement, else the even split of its current count. For
   a group that [autoscales](#autoscaling-a-node-group) before or after the edit it is what its MachineDeployments ask
   for.
   A re-render never moves a running worker; only the difference is placed or removed. An edit that changes no count
   writes the baseline as it is and asks Proxmox nothing (so the first edit of a cluster moved to 0.1.13 stores the
   even split it already runs).
2. **Scale-up and create** place each new replica one at a time on a node that
   - holds the image (an entry of the image string, whose template VMID Proxmox still shows on that node) and is
     online,
   - has the cluster's worker storage active (`proxmox.storage` in the values, fixed at create),
   - has room on that storage for the root disk with the provider's storage headroom (`storageHeadroomPct`),
   - stays under `maxcpu × overcommitCPU` with the flavor's vCPUs,
   - has the flavor's memory free after the memory kept for protected VMs.

   Among those the node with the fewest replicas of this group wins, then the one with the most free memory, then by
   name: a group is spread when several nodes fit. Every pick counts at once, for the next replica and for the next
   group of the same request. On shared storage a disk is taken from every node's view of the pool.

   What counts as taken on a node, the same for the server scheduler (`pve.PickNode`, `pve.CommittedMem`):
   - **Memory:** the larger of (a) the configured memory of every running VM the provider's token may audit and
     (b) the node's own used memory (`mem` of the node's row in `GET /nodes`, which the token reads with
     `PVEAuditor` on `/nodes`). On top of that comes the configured memory of every VM the token may audit that
     does not run (stopped, or cloned and not booted yet: it takes nothing of (b)), of the workers that are decided
     and not built yet (rule 3) and of the picks of this request. (b) is there for the VMs the token may not audit: Proxmox leaves them out of
     `GET /cluster/resources`, and on a managed-services install those are the platform's own machines (pools
     `proxcloud-seed` and `proxcloud-system` carry `NoAccess` for this token by design), on any site also VMs that
     belong to nobody ProxCloud knows.
   - **CPU:** the vCPUs of every VM the token may audit, running or stopped, against `maxcpu × overcommitCPU`.
   - **Known limits.** A VM the token may not audit counts with the memory it uses now, not its configured size,
     and not while it is stopped; it does not count at all on a node where the running visible VMs' configured
     memory is already above the node's used memory (the larger of the two is taken, they are not added). The
     other way round, on a node whose used memory is the larger figure, a running visible VM counts only with
     what it uses now: several creates in a row can still overfill a node that carries hidden VMs, once the
     earlier VMs have booted and use less than their size. A hidden VM's vCPUs are never counted. The node's used
     memory is Proxmox's figure, so it includes the host itself, LXC containers and, on ZFS, the ARC: such a node
     reads less free than the sum of its VMs says, on every site. Cap the ARC (`zfs_arc_max`) if it takes room
     you want placed.
3. **Workers not built yet count.** A clone takes minutes. The workers of every cluster on this Proxmox provider
   that are decided and that Proxmox does not have yet (per group its placement, or its share of the maximum if it
   autoscales, less its VMs on the node: tagged `pc-k8s-<clusterId>` and named after the group and the node) count as VMs of the
   group's size: memory and CPU on the node, and the root disk on the cluster's worker storage (off that node's pool, or
   off every node's view of a shared one), which Proxmox still shows free. From v0.17.0 a server create counts their
   memory and CPU too, and this placement counts the servers whose create waits in the queue, on top of what the node
   reports as used. Both read what is decided before they read the VMs, so a build that ends in between is not missed. Of
   another Kubernetes provider the workers count once a node group of it was set to autoscale. A worker of a fixed group
   that an operator migrated to another node still counts on the old one as well, where its placement names it. The memory the
   platform's own node groups may still grow into (`config.reservedPlatformMemory` of the Proxmox provider, MiB per node,
   written by a platform run) is kept free like the memory for protected VMs.
   Decisions on one Proxmox provider run one at a time (a lock from the
   snapshot to the Application that records the decision), so two creates in a row do not both take the last free node.
4. **Scale-down** removes each replica from the node whose MachineDeployment has the most replicas that are not ready
   (a stuck machine goes before a healthy one), then the node with the most replicas of the group, then the one with
   the least free memory, then by name. Nothing is checked, so it never fails on Proxmox: the nodes' free memory is
   read for the order only, and when Proxmox does not answer (or the MachineDeployments cannot be read) that
   criterion is skipped. Free memory is counted as in rule 2. ProxCloud decides only how many replicas each node
   loses: **which machine of that node goes is Cluster API's choice** (the MachineDeployment's deletion order,
   `Random` by default; the chart does not set it). On the lab a scale-down removed the older, original worker
   of the node and kept the one added last. "A running worker never moves" holds per node, not per machine.
5. **The image string changes** (an UPGRADE to a version published on other nodes, or an edit that gives the group
   another `imageVariant`): replicas on nodes that still hold the image stay, a new node starts at 0, and the replicas
   of a node that no longer holds it are placed as new ones, by rule 2. After a change of `config.cluster.versions`
   alone [a group keeps the image it runs](#a-node-group-keeps-its-image).
6. **In a `simple` zone all workers go to one Proxmox node** (from v0.17.0), see the next section.

#### A node group keeps its image

After the operator has given a version another image in `config.cluster.versions`, an edit (`SET_NODE_GROUPS`) leaves every
group on the image it runs, and new workers of the group are cloned from that one too. A new node group, a group whose
`imageVariant` the edit changes and an `UPGRADE` take the provider's image of that moment. Up to v0.17.0 an edit of one group
put all groups of the cluster on the new image, which replaced their workers.

- **Nodes that are added to the line** are used by the next edit, on a cluster with chart 0.1.13 or later, when the line still
  names every template the group runs (`pve1=9210,pve2=9211` becomes `pve1=9210,pve2=9211,pve3=9212`). No worker is
  replaced for that. A cluster on an older chart uses them after its platform update or an upgrade.
- **A node that is taken out of the line** still gets new workers of the groups that run its template, as long as the
  template is there.
- **A wrong image is repaired by an edit.** When an upgrade or a create went to an image from which no machine came up, correct
  the line and edit the node groups (the same counts will do): a group moves to the corrected line when at least one of its
  templates has made a machine and none of them joined. The line must still name every template from which a machine did join,
  so no worker that ever joined is replaced. On a chart before 0.1.13 this works only while no machine joined from any
  template of the group's image. When the Machines cannot be read, the groups keep their image and the API log says so
  (`kamaji: Machines not read, the node groups keep their images`).
- **Keep the old templates** while a group uses them.
  [Delete](template-updates.md#delete-a-withdrawn-template) refuses to remove a template that a node group names. When one
  was removed in Proxmox by hand, its node gets no new worker of the group on chart 0.1.13 or later. Not checked are a larger
  flavor for the same workers and, on an older chart, more workers: such an edit is accepted and its new machines cannot be
  cloned, while the old workers stay. The way out is an upgrade, or a new group in place of the old one.
- **To bring a group to the new image on the same Kubernetes version**, add a node group, move the workload to it and remove
  the old group.

#### One Proxmox node in a `simple` zone

A network in a `simple` zone is a separate bridge on every Proxmox node: workers on two nodes do not reach each other, and
pods and DNS fail between them while the cluster reads READY. On a site with more than one Proxmox node ProxCloud
therefore reads the zone of the cluster's network when a request asks for room, and in a `simple` zone:

- **A create** puts all node groups on one node: the one with the most free memory on which every group fits, a group that
  autoscales at its maximum. When there is none it answers 409.
- **More workers, a new node group or a higher maximum** go to the node that has the cluster's workers. When that node has no
  room, or not the image, the edit answers 409. A node group with another name is made again, so it goes to that node too.
- **An upgrade, a new node group or another `imageVariant`** whose image is not on that node answers 409 (an upgrade and
  another variant from v0.18.0; before, the workers moved to the nodes that have the image, which could be several). Publish
  a version, and each variant of it, on every node that held the one before. After a node is taken out of the provider's
  versions, these are refused for the clusters on it. Other edits go on while the template is on the node:
  [a group keeps its image](#a-node-group-keeps-its-image). ProxCloud moves no cluster to another node: to
  retire a node, its clusters have to be made new on another one first.
- **A larger flavor of a group that autoscales** places its maximum again, on that node (from v0.18.0; before, on any).
  While it is checked the room at the old size still counts, so it can be refused where it would just fit: lower the
  maximum first.
- **A cluster that is on several nodes already** (made before v0.17.0, or moved there by an upgrade before v0.18.0) gets
  no more workers: such an edit answers 409. Fewer workers, a removed group, another name for a group, labels, a larger
  flavor and an upgrade work as before, and can use several nodes.
- **While the zone cannot be read**, a request that needs a place answers 503. One that places nothing does not read it: a
  scale-down, and an upgrade whose image is on the nodes the workers are on.

**To find the clusters that are spread already:** from v0.18.0 the Kubernetes provider's page lists them above its
clusters, with their Proxmox nodes (`spreadClusters` in `GET /api/v1/admin/service/{id}/k8s-clusters`). A node counts when
a worker's VM is on it, or when an autoscaled group may make one there. With shared workers
(`cluster.shared`) the list can miss a cluster: their VMs may be in a pool that the portal cannot read. ProxCloud moves no
worker of a cluster on the list. What to do, with the cluster's owner:

1. Create a new cluster, which gets one node, or one that spans several on a network of an EVPN or a VLAN zone, and move
   the workloads. This is the way without a loss.
2. Or bring the cluster to one node: remove or lower the node groups until all workers are on one Proxmox node (one group
   with one worker is, and a group that autoscales needs a fixed size first), wait until the others are gone, and raise
   them again. **Bump** a cluster on a chart before 0.1.13 first, or its workers are spread again. Pods whose volume is on
   the local storage of a node that lost its workers cannot start elsewhere: save that data first.

The nodes a zone is limited to (`nodes` of the zone in Proxmox) are not read, in no type of zone.

A plain bridge, a VLAN, EVPN, QinQ or VXLAN zone and a site with one Proxmox node: rules 1 to 5 alone. A cluster on a
chart before 0.1.13 is not placed by ProxCloud at all.

#### Refused placements

Refusals are all or nothing and happen before anything is reserved, minted or written:

| Answer | When |
|---|---|
| `409 Node group "G": only K of N new workers fit (flavor F: X vCPU, Y MB, Z GiB disk). Reduce the count, choose a smaller flavor, or contact the operator.` | Not every new replica has a node |
| `409 Node group "G": only K of N new workers fit for its maximum of M (flavor F: X vCPU, Y MB, Z GiB disk). The room for the maximum is held from the start. Lower the maximum, choose a smaller flavor, or contact the operator.` | The nodes have no room for the maximum of a group that autoscales |
| `409 Node group "G": this version's image is not on the Proxmox nodes of K of its workers. Moving them needs N free worker addresses and the cluster has M. Every group counts at its maximum, and so do the nodes the workers leave. Reduce the groups and their maxima first, wait until a move that is under way has ended, or ask the operator to put the image on those nodes.` | A group that autoscales would move, or moves already, and the cluster's 16 worker addresses do not hold every group at its maximum beside the most the old nodes may still have |
| `409 Node group "G": no node that holds this version's image has the cluster's storage. Contact the operator.` | The cluster's storage is active on none of the image's nodes |
| `409 Node group "G": no node still holds the group's image. Contact the operator.` | The template of the group's image string is gone from every node that has the cluster's storage (removed or moved after the provider's versions were set). For a new group correct `config.cluster.versions`. A group that runs [keeps its image](#a-node-group-keeps-its-image): upgrade the cluster, or add a new group in its place |
| `409 The network of this cluster does not connect Proxmox nodes, so all its workers must run on the same node, and no node has this version's image and room for all of them. …` | A create in a `simple` zone |
| `409 Node group "G": … All workers of this cluster must run on the same Proxmox node, because its network does not connect the nodes.` | The node of a cluster in a `simple` zone has no room, or not the image or the storage: more workers, a larger flavor of a group that autoscales, or an upgrade |
| `409 The workers of this cluster are on several Proxmox nodes and its network does not connect those nodes, so the workers cannot all reach each other. It cannot get more workers. …` | More workers, a new group or a higher maximum for a cluster in a `simple` zone that is on several nodes |
| `503 proxmox cluster unavailable` | Nodes, VMs, storage or the zone of the cluster's network could not be read |
| `409 Another change is being placed on this provider. Try again in a moment.` | The lock was held for 30 s. A server create and turning on protection of a server take it too |

What it does not do:

- **Local volumes at scale-down.** Removing a group's last replica on a node leaves the PersistentVolumes on that
  node's storage behind: their pods cannot start elsewhere. The order above empties a node last, the console warns
  when a group is scaled below the number of hosts it runs on, and PersistentVolumes are not read.
- **A node dropped from the image string loses its workers once the group has them elsewhere.** From v0.14.1 the
  portal deletes that node's MachineDeployment, but not before the group's MachineDeployments on the other nodes have
  the group's `count` of ready replicas ([a node group that is removed](#a-node-group-that-is-removed)): the
  replacements are built first, then the old workers are drained and deleted, at the next services sync or read of
  the cluster. Up to v0.14.0 nothing deleted it (ArgoCD does not prune it), and those workers stayed. Room for the
  replacements is checked before the edit is written. Publishing a version on fewer nodes than the current one
  therefore moves workers at each cluster's upgrade to it. A node group edit does not
  ([a node group keeps its image](#a-node-group-keeps-its-image)).
- **Nodes whose storage has another name.** One storage name per cluster: a node where it is not active gets no
  replica.
- **No capacity check** for a flavor changed in place (every worker of the group is replaced where it is) or for the
  one surge machine of a rolling upgrade. "Provisioning status" shows the result. Run once on a test site, a new flavor and count
  together, 1 node to 2 larger ones: the old node left after the new ones were Ready, 4 minutes in all.
- **Existing clusters are untouched** until an operator sets the provider's `chartVersion` to 0.1.13 and bumps each
  cluster (**Bump** on the provider page, or the tenant's *Apply platform update*). A cluster on an older chart gets
  no `machinePlacement` and no check, exactly as before. After the bump its render is the same until its node groups
  change. Later charts keep the placement of 0.1.13. The platform BOM names the chart for tenant clusters
  (`tenantCharts.kubernetes` in `deploy/platform/platform-bom.yaml`, or `GET /api/v1/admin/platform/bom` on a running
  portal): a managed-services platform installed from this
  release registers its Kubernetes provider with that version as `chartVersion`, and an installer-built
  site registers the chart's source version. A platform installed from an earlier BOM keeps the `chartVersion` it
  was registered with until the operator sets it on the provider, or until an upgrade to this release's BOM writes
  the new one (an apply on a platform of a BOM this build does not carry is refused, `bom_unsupported`).

**Reaching the platform.** Workers sit on a tenant vnet with no route to the management network. The API-server
endpoint is an address on the services subnet, which tenants reach over their normal egress: MetalLB.
That egress is not enough on every layout. When a Proxmox node translates the worker's traffic (SNAT: in a
`simple` zone the worker's own node, in an EVPN zone an exit node) and the platform machine that holds the endpoint
address runs on that same node, the worker's TCP connection is dropped on the node unless the node itself routes the
platform network: a one-node site with a `simple` tenant zone and the platform network on a VLAN behind the site's
router is this case (found on the first production site, v0.8.0). The workers then run, stay `not_joined`, and
cloud-init's `kubeadm join` has timed out on `https://<endpoint>:6443`. kubeadm runs once: after the path is
repaired such workers must be replaced: **Replace** on each machine, by the tenant or the operator, and for a group of two or more with one such machine Cluster API does it by itself after the startup timeout ([A worker that does not join](#a-worker-that-does-not-join)). The rule, its
table, the Check row `tenant-path` that warns of the layout, and the supported layouts are in
[managed-services.md](managed-services.md#the-path-from-tenants-to-the-platform). On an existing VLAN site, check
[when one source NAT rule is enough](managed-services.md#an-existing-vlan-site-with-a-directly-connected-platform-bridge-snat-only)
before the node leg command, which gives the node a leg that stays over network reloads. **Test the tenant path** there
opens a connection. The worker's join error is shown to the operator in the admin console's Machines view.
In an EVPN zone that egress is the zone's (Proxmox holds the gateway and does the SNAT). In a **VLAN zone**
Proxmox holds no gateway and does no DHCP or SNAT: the network is a bare VLAN (the API writes and answers
`dhcp: false`, `snat: false`), and the site must provide a router that holds the subnet's first address (the
`gateway` the network shows, which every worker gets as its default route) and routes to the services subnet.
Without that router a worker boots, never reaches its control plane, and the cluster stays `PROGRESSING` with
no ready node. Nothing in a
tenant reaches the PVE API: proxmox-csi's controller runs on the services cluster and calls the CSI gateway.

**The tunnel back to the workers (konnectivity).** The API server cannot dial a worker. The konnectivity agent, a pod on
each worker, opens a connection to port 8132 of the cluster's API address, and the API server uses it for `kubectl logs`,
`exec`, admission webhooks and the metrics API. When the path of that connection dies without a word, for example because
the address moved to another machine, the agent has to notice: it holds one connection per API server and opens no second
one. By default it checks once an hour. The agent's own health check stays green meanwhile, so Kubernetes does not restart
it.

From cluster chart 0.2.0 both ends check after 60 silent seconds and wait 20 seconds for the answer. Measured with the
konnectivity server and agent v0.36.0 and v0.35.0 in containers, one agent, one request a second, all packets of the live
connection dropped:

| `--keepalive-time` | Rounds | Requests failed for |
|---|---|---|
| default (1h) | 3 | more than 400 s, the end of the test |
| 60s, requests until the fault | 10 | 80 to 82 s |
| 60s, tunnel idle 9 to 53 s before the fault | 10 | 27 to 71 s |

- **What the platform update of an existing cluster restarts for it:** the pods of the hosted control plane, once, which
  chart 0.2.0 replaces in any case. The agents get the same value from Kamaji 26.12.4-edge, as soon as
  the platform runs it. The chart also gives them `--sync-forever=true`: an agent goes on looking for API servers,
  so new ones have a tunnel before the old ones stop. A platform upgrade that replaced the cluster's API servers has written
  it already; otherwise the update also replaces the agents, once.
- **How the agents are replaced:** one worker at a time. An agent that is told to stop goes on serving for the 30 seconds
  Kubernetes gives it, and with other workers the server sends new requests to their agents. A cluster with ONE worker has no
  tunnel between the end of the old agent and the start of the new one: 2 to 3 s in five rounds with containers, plus the
  time the kubelet needs to start a pod. A `logs -f` or `exec` that runs through the old agent ends with it.
- **A cluster below chart 0.2.0 on an older Kamaji whose tunnel is dead:** `kubectl -n kube-system rollout restart daemonset konnectivity-agent`.
  Nodes stay Ready in this fault, because the kubelet dials the API server itself.

Earlier releases gave tenant workers a `pve-api` Service on the services subnet that forwarded to the PVE nodes
(`config.cluster.pveCsiUrl`), for a proxmox-csi controller inside the tenant. Stage 60 (`make upgrade` runs it)
deletes it once no cluster's `<id>-csi-config` on the services cluster still holds a token and no cluster Application
has StorageClasses without `proxmox.csi.gateway` (a migration whose Application patch failed), and otherwise names the
clusters to move first ("Moving a cluster onto the CSI gateway" below). By hand:
`kubectl -n proxcloud-system delete svc/pve-api endpointslice/pve-api` on the services cluster. The services cluster's own
proxmox-csi calls the PVE API directly and never used it.

**Node credentials (NodeRestriction).** Kamaji's default admission plugin list leaves out `NodeRestriction`, so on a
tenant API server without it a worker's kubelet credential (`/var/lib/kubelet/pki/kubelet-client-current.pem`, readable
by anything that gets root on the node) can label, taint and cordon any other Node, set `node-restriction.kubernetes.io/`
labels, and read any Secret of the cluster by creating a pod bound to its own node that mounts it. Chart 0.1.6 sets
`KamajiControlPlane.spec.admissionControllers` to Kamaji's list plus `NodeRestriction` (`kamajiControlPlane.admissionControllers`
in the chart values; the portal does not render the key, so the chart default applies). A node can then change only its own
Node and create only mirror pods, which may not reference Secrets. Measured on the lab, Kubernetes 1.35.10, same cluster
before and after a Bump from 0.1.5:

| As a worker's kubelet credential | 0.1.5 | 0.1.6 |
|---|---|---|
| PATCH another Node: label, taint, cordon | allowed (200) | refused: `is not allowed to modify node` |
| create a pod bound to itself mounting a Secret, then read the Secret | allowed, Secret read | refused: `can only create mirror pods`; a mirror pod: `may not reference secrets` |
| label its own Node `node-restriction.kubernetes.io/…` | allowed | refused |

Kubelet heartbeats, Cilium, the proxmox-csi node plugin (PVC attach and mount), MetalLB (L2 announcement) and pods,
`exec` and `logs` kept working, and a worker joining afterwards registered with its node group's label and taint. The
API server rolls in under a minute; `exec` and `logs` answer `No agent available` for about 30 seconds after, until the
konnectivity agents reconnect. A cluster created before 0.1.6 gets the plugin with a **Bump** onto 0.1.6 or later; nothing
on the workers changes.

**Bootstrap ISOs.** CAPMOX writes each new worker's user-data, kubeadm join token included, to
`user-data-<vmid>.iso`, mounts it as a CD, and after the node has joined unmounts and deletes it. The token
lives 15 minutes (CABPK's default) but is renewed until the machine is up, so a node that never joins keeps a
live one. Whoever can read the store can join a node of their own to the cluster. CAPMOX v0.9.2 passes no store
to go-proxmox, which uploads to the first enabled `iso` store in `GET /nodes/<node>/storage` as the token sees
it, and PVE lists stores in Perl hash order: with two iso stores visible the pick changes from call to call.
So each cluster's token sees one iso store, the provider's `config.isoStorage` (default `local`, PVE's stock
directory store on every node), and a create answers 409 when that store is shared (NFS, CIFS, CephFS, ...),
takes no ISO images, when the boot store takes ISO images as well, or when `capmox@pve` itself lacks
`PVEDatastoreAdmin` there. The services cluster's token follows the same rule (installer `services.iso_storage`,
default `local`, checked in preflight). Clusters on `sharedWorkers` use the operator's token: give it
`PVEDatastoreAdmin` on one node-local store and no other iso store.

Clusters created before this release have their token's ISO grant on the old store (`nas-templates` on an
installer site). After upgrading the portal, the sync's sweep moves each one: it grants the new store and
revokes the old, once no `user-data-*.iso` is left on the old store (a node still booting from it would
otherwise keep its file for ever, since CAPMOX deletes it only on stores its token sees). Until then the log
says `bootstrap ISO move waits for a node to join` with the file's name. A node that starts booting from the old
store while its grant is being taken away gets the old store back, and the move waits for it the same way. A
worker that never joins holds every old cluster's move until it is removed. Test connection on the Proxmox provider
warns when `isoStorage` is shared or takes no ISO images: existing clusters only ever move to that store, so a
shared one would otherwise leave them where they are without a word. The user grant comes first; the create and
the move read it off the ACL list the way PVE does, so a grant through a group or a parent path with propagate
counts. Give it on any node, or by stage 10 (`make install` and `make upgrade` run it, writing only what is
missing):

```sh
pveum acl modify /storage/local --users capmox@pve --roles PVEDatastoreAdmin --propagate 0
# check one cluster after the next sync: Datastore.* on local, nothing on the old store
pveum user token permissions capmox@pve <clusterId> --path /storage/local
pveum user token permissions capmox@pve <clusterId> --path /storage/nas-templates
```

**Block volumes.** Why no PVE token goes to a tenant cluster, which earlier releases did with
`config.cluster.csiSharedStores: true`: the plugin's token reaches the tenant cluster, where a cluster-admin can read it, and
**PVE's ACLs do not hold it to the project**: to attach or delete a disk, PVE checks `Datastore.Allocate` on the store and
not the VM that owns the disk, and proxmox-csi cannot work without that privilege, since all its disks are named
`vm-9999-pvc-*`. Scoping the token to the project's pool does not help. Seen on PVE 9.2 with a token on the project's pool
and the store only: it cannot read another project's pool or VM config, but it lists every disk on the store, attaches
another project's PVC or boot disk to its own worker (a pod then read the files), and passes PVE's check to delete one (the
task ran and failed only because that disk was in use). Moving the plugin to the management side would not close this, as a
tenant can create a `PersistentVolume` naming any disk. Hence the gateway below, which checks every call.

**Block volumes through the CSI gateway.** The replacement keeps every PVE credential out of the tenant
cluster. The portal API serves a CSI gateway (`internal/cloud/csigw`, its own TLS listener, `PROXCLOUD_CSI_GATEWAY_ADDR`,
off by default) that the proxmox-csi controller calls as if it were PVE, with a credential per cluster
(`csi@proxcloud!<clusterId>`). The gateway allows only the calls proxmox-csi-plugin v0.22.0 makes and checks each one: a
disk is the cluster's when the gateway's `csiVolume` registry says it created it for that cluster (written before the disk,
so a name is taken once), a VM when it is in the cluster's pool with its `pc-k8s-<clusterId>` tag right now (read on
every call, since PVE reuses a freed vmid at once), a task when the gateway
answered with its UPID. A crafted `volumeHandle`, NodeID or StorageClass is only an input it checks; another cluster's disk
does not even show in a listing, so a delete of it is a no-op and an attach finds nothing. It refuses replication,
`/cluster/nextid`, VM create, migrate and `/access/ticket`, and records every refusal in the audit log. It calls PVE with
one token per provider ([proxmox-permissions.md](proxmox-permissions.md#the-csi-gateway-token)).

A **new** cluster takes this path when the portal has `PROXCLOUD_CSI_GATEWAY_URL` and its CA
([configuration.md](configuration.md)), the compute provider holds the gateway token (`config.csiGatewayTokenId`,
`secret.csiGatewaySecret`) and the workers are the project's (not `sharedWorkers`). Every storage profile that may hold
boot disks is then a StorageClass, the provider's default profile first (it is the default class; without a usable
default the first slug is), and chart 0.1.7 or later is needed: with an older `chartVersion` on the Kubernetes provider
the create answers 503. Without the gateway a new cluster gets no proxmox-csi at all; the API log says why
(`kamaji: cluster made without block volumes`). A gateway token that Proxmox does not accept, or that lacks a right the
portal cannot give it, refuses the create with a 409 (from v0.17.0; before, the cluster was made and its volumes never
attached).

- The create gives the gateway's Proxmox token its rows on the project's pool and the classes' stores
  ([proxmox-permissions.md](proxmox-permissions.md#the-csi-gateway-token)), mints the cluster's credential and writes `<id>-csi-gateway` (the controller's `config.yaml` and the
  gateway CA) next to the cloud secret on the services cluster. No CSI token is minted on PVE, and the resource set
  carries only the privileged `csi-proxmox` namespace.
- The chart runs the controller in `pc-<projectId>` on the services cluster (`templates/csi-controller.yaml`): the plugin,
  attacher, provisioner and resizer, each with the Kamaji admin kubeconfig (`admin.svc`, the in-cluster address, so the
  API allowlist does not apply). Leases and storage capacity objects stay in the tenant's `csi-proxmox`; the lease names
  depend on the driver name only. The tenant keeps the node plugin, the CSIDriver and the StorageClasses, with the
  upstream controller at 0 replicas and no config Secret. Snapshots are not offered.
- The tenant's disks are VOLUME rows of the project (`data.volume.k8sCluster`), from the registry, at the size PVE
  reports, and bill like volumes from the disk's creation. The portal refuses to delete or change them itself (409):
  the PersistentVolumeClaim owns them. The sync's reconcile leaves a `creating` row alone for 15 minutes; after that it
  makes the row `ready` if PVE has the disk (a create whose answer was lost) and drops it if not. It closes a row whose
  disk is gone, and takes size and volid from PVE.
- Once a deleted cluster's workers are gone, the release revokes the credential, then deletes every disk the registry
  still holds for it, `Retain` PersistentVolumes included: with the cluster gone nothing can mount them. A disk PVE
  refuses to delete (still in use) keeps the cluster's marker, and the sweep tries again; the cluster's PVE tokens,
  addresses and dataset are released in the meantime. The release does not look which VM a disk is attached to: one that
  somebody attached to another VM by hand is deleted too, so copy the data you want to keep. Before each delete the API log
  has `csi gateway: deleting a disk of a deleted cluster` (level `INFO`, so not with
  `logging.level.root` at `WARN` or `ERROR`) with `cluster`, `project` and `volume`.

Deployments: the chart's `api.csiGateway` (its own port, a Service with `externalTrafficPolicy: Local`, a certificate from
a CA made with cert-manager, a NetworkPolicy that admits the port from `allowedCIDRs` only); `make install` in split mode
turns it on with the services nodes (`services.network.nodes`) as the only sources, at the first mgmt node's address.
A Local Service answers only on a node running an API pod, so with three mgmt nodes the installer pins the API to the
first. Existing clusters keep the tenant-side controller until an operator moves them (below). On Docker Compose the
listener is `--cluster-gateway`, which `install` asks for when it turns managed services on
([compose README](../deploy/compose/README.md#optional-features)).

**Turning block volumes on.** Two things, in this order (from v0.17.0):

1. **The listener**, at an address of the portal that the platform's nodes reach: Compose
   `./proxcloud-up.sh install --cluster-gateway <address>` (it restarts the API, for some seconds), Helm the values
   below.
2. **The Proxmox token.** The first install of managed services makes it by itself. On a platform that runs already,
   press **Turn on block volumes** on the Proxmox provider's page (`POST /api/v1/admin/service/{id}/block-volumes`).
   Nothing has to run as root: the portal token makes it with the rights the managed-services script gave it. The
   installer (split mode) writes its own token, which is used as it is.

**With Helm** the chart cannot know which address is free and which nodes may call, so the listener is off until you
give both. It needs cert-manager in the portal's cluster:

```yaml
api:
  csiGateway:
    enabled: true
    service:
      loadBalancerIP: 192.0.2.50      # a free address of that cluster's load balancer, reached by the platform's nodes
    allowedCIDRs: [192.0.2.16/28]     # the platform's nodes: the row block-volumes of the Check lists them
```

- The gateway's URL is made from that address and `port` (8443). Set `url` (`https://<host>:<port>`) instead for a DNS
  name, a `NodePort`, or an address that an annotation gives.
- Without an address the chart refuses to render. Without `allowedCIDRs` the listener refuses every call, and the notes of
  `helm upgrade` say so. The rule is a NetworkPolicy: the network of the portal's cluster must enforce those.
- The Check lists the addresses once the settings of managed services are saved: read the row, set the values, then
  install. On a routed platform network the calls arrive from the Proxmox node's address: allow that one.

New clusters have a default StorageClass from then on. **Nothing turns on by itself**: a portal upgraded from v0.16.x
without a listener, or with one and no token, makes clusters as it did, and says so in the Check (row `block-volumes`),
on both provider pages, on the customer's create form and cluster page, and in the API
(`GET /api/v1/admin/service/{id}/block-volumes`, `kubernetesBlockVolumes` in `GET /api/v1/project/{id}/service`):

| `code` | What it says |
|---|---|
| `gateway_off` | The listener is off |
| `gateway_certificate` | The listener's certificate is not for the host of its URL: restart the API when it makes its own, else issue one for that host. With Helm cert-manager does that within minutes of a new `api.csiGateway.url`. The API reads the new file without a restart |
| `no_token` | The listener is on and the provider has no gateway token: **Turn on block volumes** |
| `token_refused` | Proxmox does not accept the token (deleted, or another secret): **Check and repair** makes a new one |
| `rights_missing` | The token lacks rights on a pool or a store: **Check and repair** writes the rows |
| `unknown` | Proxmox did not answer |
| `chart_too_old` | The Kubernetes provider pins a cluster chart before 0.1.7 |
| `class_names` | The provider has no storage profile for boot disks, or none of their ids can be the name of a StorageClass (below) |
| `shared_workers` | Available: such a provider's clusters use the operator's own proxmox-csi token, not the gateway |
| `not_called` | Available, but the controller of the named cluster has not called for 15 minutes or more since its credential was made or the API started: the platform's nodes may not reach the address (a firewall, a route) |

**The names of the classes** are the ids of the storage profiles. Kubernetes takes lowercase letters, digits, `-` and `.`, so
a profile like `Fast_NVMe` is left out, and the card on the provider's page names it: add a profile with such an id for the
same store. A profile named `shared-file` is left out of a cluster that has the NFS class, which has that name (a new one
gets it with `rwxGiB` set and a TrueNAS provider on the project). The
workers' boot disks stay on the default profile's store in both cases. A profile that has no store on the PVE node which
the version's image names first is left out too: a cluster of that version then has no class of it, and none at all when no
other profile has a store there. The customer's create form names such versions.

**New token** on the same page replaces the token while volumes stay attached: the new one gets the rows of every live
cluster and of every store that still holds a cluster's disk before it is saved, and the old one is deleted after. A
token the portal did not make (its id is not `csi@pve!gateway-<8 hex>`, as the installer's `csi@pve!gateway`) is left on
Proxmox and named, with the command that removes it. When the database does not say whether the new token was saved,
neither token is deleted and the error names the new one: press **Check and repair**, then remove the token the
provider's page does not show. The rights are read in one call to Proxmox; missing rows are written one by one, so a
new token takes one write per project that has a cluster and must be done within 60 seconds.

**What the listener changes for load balancers.** The load balancer controllers of clusters call the same listener,
and that stays a separate choice: a cluster gets a controller only when the Kubernetes provider also has
`config.cluster.loadBalancer`. Where that block is saved already, turning the listener on gives **new** clusters the
controller in default mode, with public addresses and appliances the project pays for ("Modes" below). Existing clusters
do not change.

**Block volumes for a cluster that has none.** A cluster made while the gateway was off, or by a release before it,
gets its StorageClasses in place; no worker is replaced:

```sh
# what it would do; writes nothing
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  "$API/api/v1/admin/service/<kubernetesProviderId>/k8s-clusters/<clusterId>/block-volumes?dryRun=true"
# do it
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  "$API/api/v1/admin/service/<kubernetesProviderId>/k8s-clusters/<clusterId>/block-volumes"
```

The provider's cluster table has it as **Enable block volumes**, and the customer has the same on the cluster page
(cluster action `ENABLE_BLOCK_VOLUMES`, MCP tool `enable_kubernetes_block_volumes`). The cluster stays on its own chart,
which must be 0.1.7 or later: on an older one it is a 409 that asks for the platform update first (**Bump** in the
cluster table, `APPLY_PLATFORM_UPDATE` for the customer), which can replace workers. Every other
reason it cannot be done is a 409 that names it too, and nothing is written then. Four to know:

- **Another class is the default now**, usually `shared-file` (NFS). The chart makes the first block class the default,
  so the change is refused until it is accepted (`makeDefault=true`). Volumes that exist stay as they are. A later claim
  that names no class lands on the block class, and one that asks for `ReadWriteMany` then stays Pending: such a claim
  must name `shared-file`. Block volumes with NFS as the default are not offered by the chart. A cluster that is given
  the NFS class and does not have it yet is asked the same.
- **Claims that wait.** A claim without a class that is Pending, in a cluster without a default class, gets a volume as
  soon as the class appears, and it is billed from then.
- **The cluster has a StorageClass of the same name, or proxmox-csi installed by its owner.** Remove or rename it first.
- **The cluster's API does not answer the portal**, usually because of its API allowlist: the portal reads the
  StorageClasses at the control plane's LoadBalancer address and waits 10 seconds. The operator may send
  `skipClusterCheck=true`; a class or driver of the same name in the cluster then stops the add-on (look at the
  cluster's `HelmChartProxy`). The customer is told to ask the operator.

A cluster that is deleted meanwhile is a `404` and is not made again; the credential made for it goes with its release.

A cluster on the older tenant-side controller is moved with `…/csi-gateway` instead (below).

**When the gateway's address changes.** The API extends its self-signed certificate: the same key signs a certificate for
the new host and every earlier one, so what the clusters trust stays the same (from v0.17.0; before, the old
certificate stayed and no cluster could connect). New clusters get the new address. A cluster made before keeps the old
one in its Secret: its volumes stay mounted, and attach, detach, resize and delete stop until the Secret names the new
address. Per cluster, on the platform cluster, in bash or zsh (the file holds the cluster's credential: it is readable by you
alone and removed at the end):

```sh
( set -euo pipefail
  NS=pc-<projectId>; ID=<clusterId>; URL=https://<new address>:8444
  PATCH=$(mktemp); trap 'rm -f "$PATCH"' EXIT
  kubectl -n "$NS" get secret "$ID-csi-gateway" -o json | jq -e --arg url "$URL/api2/json" '
    .data["config.yaml"] | @base64d | fromjson
    | if (.clusters | length) == 1 and (.clusters[0] | (.url | endswith("/api2/json")) and (.token_secret | length) > 0)
      then .clusters[0].url = $url else error("not the config of a gateway controller") end
    | {stringData: {"config.yaml": tojson}}' > "$PATCH"
  kubectl -n "$NS" patch secret "$ID-csi-gateway" --type=merge --patch-file "$PATCH"
  kubectl -n "$NS" rollout restart deployment "$ID-csi-controller" )
```

The first step that fails ends it: a Secret that cannot be read, or that holds something else, changes nothing. The certificate and the credential in it stay
valid. For the cluster's load balancer controller press **Enable load
balancer controller** again, which writes the new address. `--no-cluster-gateway` stops the same calls, for every cluster.

**Going back to v0.16.** That release writes no rows for the gateway's token. Projects that have a cluster keep working;
a cluster in a project that had none gets StorageClasses whose volumes never attach, until its pool has the row. As root
on a node, with the token id of the provider's page:

```sh
pveum acl modify /pool/pc-<projectId> --tokens 'csi@pve!gateway-<…>' --roles ProxCloudCAPI --propagate 1
```

A PersistentVolume on a node-local store (`zfspool`, `lvmthin`) carries its PVE node as its zone, so its pod runs only on
workers of that node; on a shared store (NFS, RBD) it follows the pod to any worker.

**Load balancers of a cluster's Services: the gateway side.** The same listener serves one more call, for a cluster's
load balancer controller (below; chart 0.1.17, which the platform BOM pins for new tenant clusters from v0.11.0, and 0.1.19 from v0.11.1). `PUT /lb/v1/state` (`internal/cloud/lbgw`, `cmd/api` sends `/lb/v1/` there and every
other path to the CSI gateway, unchanged) takes `Authorization: PVEAPIToken=lb@proxcloud!<clusterId>=<secret>`, the
header `ProxCloud-LB-Protocol` (1, or 2 from v0.11.1: below) and a body of at most 64 KiB: the Services of type
LoadBalancer the controller owns (uid, ports with protocol, port and node port, `externalTrafficPolicy`,
`healthCheckNodePort`, `loadBalancerSourceRanges`, the PROXY annotation, the IP families; with protocol 2 also the
load balancer annotations, the session affinity, the nodes of a node selector and the hashes of its TLS Secrets) and the nodes' InternalIPs. Nothing in it names a
project, network or VM. The credential (`lbGatewayCredential`, `_id` = the cluster id: project, compute and Kubernetes
provider, the cluster's network; only the secret's SHA-256; last seen written at most once a minute) allows this one
call for its own cluster, and minting it again rotates it.

- Each Service is checked on its own, and a refused one gets a reason the controller turns into an Event: a UDP port
  from a controller that speaks protocol 1 refuses the whole Service (`UDPNotSupported`), a port that is neither TCP
  nor UDP too (`ProtocolNotSupported`), the annotation `proxcloud.io/lb-internal` with any value but a false one (`InternalNotSupported`, or
  `InvalidAnnotation` for a value that is no boolean),
  IPv6 or dual stack
  (`IPFamilyNotSupported`), node port 0,
  a node port outside 30000-32767 or policy Local without a health port (`NoNodePort`), source ranges that do not fit
  one firewall rule of 512 characters (`TooManySourceRanges`; `0.0.0.0/0` means any), more than 50 Services or 20 ports
  (`TooLarge`). A node whose address is not one of the cluster's 16 worker addresses is answered `NotAWorker` and never
  becomes a member; so is one of the reservation's 8 MetalLB addresses, which are not worker addresses.
- A body over 64 KiB is refused as a whole (`413`, `TooLarge`) and nothing of it is stored: the cluster's balancer
  stays as the last state that fitted made it, every address stays, and no change to a Service or a node reaches
  the balancer until the state fits again. The controller says so in a Warning Event `TooLarge` on each of its
  Services. What makes a state large is long `loadBalancerSourceRanges` and many load balancer annotations; no other
  annotation of a Service is in the body, and a value over 256 characters is sent cut (below). The Services that
  are being deleted are named beside the state and not counted in its 64 KiB: at most 50 a request and 16 KiB
  together, each with its uid and its `proxcloud.io/lb-keep-address` value, of which a controller later than
  v0.11.1's sends 8 characters at most (a boolean has 5; a longer value is no boolean and stays none). With the
  values as written, 50 Services with long ones were over the 16 KiB, and the wish of every one of them was
  dropped, the valid ones too: their addresses then went by the state the portal last stored. While a Service is
  being deleted, a state over the limit costs that controller a second request a turn: it cannot tell this `413`
  from that of an older portal (the controller's part, below), so it asks once more without those Services.
- A cluster's calls are limited: 30 at once, then one more every 2 s (30 a minute for as long as it lasts). A call
  over that is answered `429` `TooManyRequests` with a `Retry-After` header before its body is read: nothing of it
  is stored, the cluster's balancer and every address stay as they are, and the next call that is taken carries the
  whole state, so a change arrives late and is never lost. A controller's turn is one call, two when a certificate
  is asked for or a refused state is asked once more without its Services that are being deleted (above), and a
  quiet cluster sends one per 30 s: the limit is met by a cluster whose Services, Nodes or TLS
  Secrets change about once a second for a minute (a Service that flaps), which costs a call a second since the
  controller watches (chart 0.1.19). The controller is the one of v0.11.1, unchanged: it says the refusal in a
  Warning Event `TooManyRequests` on each of its Services, with the seconds until the next call is taken, takes no
  address from that turn and sends again at the next change, or after its interval (10 s) with none: the newest
  state is the one that arrives, at most about 10 s after the last change. A certificate the portal asks for is the
  second call of a turn, which a cluster at the limit has refused, and the controller sends one Secret at most once
  a minute: a new or renewed certificate of such a cluster is served up to a minute after its changes stop, and the
  old one until then. While the changes go on, about every second turn is refused, and a Service's Events go
  between that Warning and `EnsuredLoadBalancer`. The API logs `lb gateway: rate limit` with the cluster and writes one audit event of the
  cluster's project, each at most once per cluster a minute. The figures are fixed, with no setting. A refused
  credential takes none of a cluster's calls. The count is kept per API process: two API replicas take twice as
  many, and a restart starts every cluster at 30.
- The answer is the state as it is: per Service `ready` with its address, `building`, or `refused`. Nothing is built in
  the request: the state is stored (`lbGatewayState`) and a converge starts when there is something to converge. The
  controller sends its state when it changes and, unchanged, every 30 s (a controller of v0.11.0 every 10 s, whether
  it changed or not), and a pass over the pair costs about 16 Proxmox
  calls, so a PUT starts one only when the state is not the one the last pass applied, when that pass left the
  balancer unsettled (building, `DEGRADED`, an address still to give back), or when the last look at a settled
  balancer is a minute old (`lbPassDue`; kept per API process, so the first PUT after a restart always starts one).
  That look is what finds an appliance someone stopped: the other appliance takes the address within seconds, and the
  stopped one is started again within about 70 s (the provider sync starts it too). A quota raised for a Service
  refused `QuotaExceeded` is seen by the same look.
- One converge runs per cluster, under the lock `lbc-<clusterId>`. The lock lasts one minute and its holder extends it
  while it works, so an API that is restarted in the middle of a pass (an upgrade, a change of the gateway listener)
  keeps the cluster's balancer from converging for a minute at most; PUTs are stored meanwhile and the first one after
  that minute is applied.
- A project that is suspended or being deleted is refused with 409 `ProjectNotEnabled` and nothing changes; its state
  is applied after the resume. A controller older than the gateway takes is answered `ControllerTooOld`, which says to
  bump the cluster.
- Refusals are audit events (`LB_GATEWAY` / `DENY`). One of an authenticated controller (a Service or node refused,
  the whole request refused) is audited once per change. A refused credential is always the same 401 to the caller;
  the API log line (`lb gateway: refused credential`) names the cluster the header claimed, when it has the form of a
  cluster id, and the reason: `malformed`, `unknown cluster`, `revoked` (the cluster was released, or its credential
  was minted again and the controller still presents the old one, which lasts until it reads the new Secret) or
  `wrong secret`. `revoked` and `wrong secret` for a cluster that has a credential are also audit events of that
  cluster's project, at most one per cluster and reason a minute. A header that names no known cluster is only
  logged: it belongs to no project, and anyone who reaches the listener could fill the audit log with them. The
  secret is in neither.
- The cluster's balancer is one load balancer row, always a pair, built with the first Service from the Kubernetes
  provider's `config.cluster.loadBalancer` (`publicNetworkId`, `flavorId`; checked on save: an active flavor, and a
  public network of the workers' compute provider with a gateway, on a plain bridge). It stays until the cluster is
  deleted, also with no Service left. Each Service gets one public address (owner `lb:<id>`, one `floatingIps` of the
  quota each, `QuotaExceeded` over it), one listener per (address, port) bound to that address only, and one pool per
  port in mode tcp of the accepted workers on the node port: a TCP check for policy Cluster, an HTTP check on
  `healthCheckNodePort` for Local, PROXY v2 when annotated. Idle connections are cut after an hour (a tenant's own
  balancer keeps 60 s): MetalLB, which the product balancer replaces, has no idle timeout. The config stays within
  45 KiB: the newest Service that does not fit is refused `TooLarge`. A repeated PUT takes no second address.
- A Service gone from the state loses its listeners at once, and its address once no appliance holds it any more. The
  approved design kept an unreferenced address for a day; there is no grace here, because the state is always the
  cluster's whole list, and an address is not kept across a Service's delete and create.
- A tenant's change or delete of the row answers 409 (its Services make it); `REPLACE_APPLIANCES` and the health read
  work as on any pair, and project teardown deletes it. When the cluster is released (`kamaji.OnClusterGone`, with or
  without a controller), the credential is revoked first, then the appliances, the addresses with their `FLOATING_IP`
  rows, the row and the state go.
- Each appliance the platform builds this way is an audit event of the project: `CLOUD_RESOURCE_CREATE` on the load
  balancer, by the actor `System`, with the cluster (`clusterId`) and the VM (`serverId`). A build that fails is one
  with outcome `FAILURE`, once for a reason and not at every retry; the backend's own words are for the operator alone.
- What the tenant pays: the two appliances are `SERVER` rows of the project with their `VOLUME` rows, billed from the
  first Service until the cluster is deleted, and each address is a billed `FLOATING_IP`. The pass that allocates an
  address writes that row, billed from the allocation on, and the pass that gives the address back archives it: a
  provider sync is not needed for either, and finds the row as it would have made it. The cluster's row says what a
  pass decided (each Service's address, the kept addresses, the ones on their way back) before the appliances are
  pushed, so the cluster page's kept list and `quota-usage` follow a Service's delete at the start of that pass,
  not at its end. The addresses are checked against `floatingIps`, and each appliance against `servers`, `vcpus`,
  `ramMb` and `diskGb` before it is built, as a server's create is: a project with room for one gets a balancer on
  one appliance. A pass that stopped with its API leaves nothing behind for good: the next build removes an appliance
  the balancer does not name, and the next pass uses or gives back such an address. **The quota
  caps the cluster's Services**: a project's public addresses count together (its servers', its own load balancers',
  each Service's), and the quota the seed gives a provider is 5 (`deploy/seed`, `floatingIps`), so a cluster in
  default mode gets at most five Services of type LoadBalancer, each NGINX Gateway Fabric Gateway included; the next
  one stays `<pending>` with a Warning `QuotaExceeded`. Which addresses count is on the tenant's dashboard ("Public
  addresses in use": each Service by its name and cluster, each kept address, each balancer and server) and in
  `GET /api/v1/project/{id}/quota-usage` (`network`). Raise it for one project on its admin **Quota** tab
  (`PUT /api/v1/admin/project/{id}/quota`), or for every project without a quota of its own in the compute
  provider's default quota (`config.provisioning.quota`, `PUT /api/v1/admin/service/{id}/quota`); the refused Service
  gets its address within about a minute. What HA means is
  that of any pair ([cloud-integration.md](cloud-integration.md#high-availability-a-pair-of-appliances)): where both
  appliances run on one node (a one-node site, a `simple` zone, or the appliance image on one node only) the balancer
  survives an appliance failure, not the loss of that node, and the cluster page says so.
- On Docker Compose the listener is opt-in, with a certificate the API makes itself
  (`proxcloud-up.sh install --cluster-gateway <address>`, [managed-services.md](managed-services.md#9-limits-on-the-compose-install)).

Run on one lab, in two drills (v0.11.0-rc.1 on 2026-11-21, v0.11.0-rc.2 on 2026-11-22; a nested three-node Proxmox
cluster, both appliances on one node, Ubuntu 26.04 appliances with packages from apt through the lab's router, one
cluster with one or two workers, clients outside the cluster; a sample, not a promise):

- **The first Service** had its address in `status` 3 min 25 s to 4 min 22 s after it was applied and answered from
  outside after 6 min 7 s to 6 min 37 s, most of it the two appliance builds. The address is written before anything
  answers on it (3 min 12 s before, on rc.2): a tool that waits for `status.loadBalancer.ingress` takes the Service
  for ready too early. The Event stays `EnsuringLoadBalancer` until it serves.
- **Listeners follow a Service's ports** (rc.2): a port added to a live Service answered after 16.8 s; a changed
  `targetPort` after 0.5 s, with nothing to change on the balancer; a changed `nodePort` was followed in 12.7 s; a
  removed port lost its firewall rule after 9.5 s and left the HAProxy config after 14.4 s; a second Service had its
  own address and answered after 32 s, and its address was out of the balancer 33.6 s after its delete. Each change
  is one reload of both appliances, the standby first.
- **The other listeners through those changes** (rc.2): the first port, under 10 new connections a second, lost 0
  requests, and one long-lived connection on it survived six reloads. This was shown for listener and Service
  changes with `externalTrafficPolicy: Cluster` and every node healthy, and holds for nothing wider.
- **Members follow the nodes, and requests are lost when they change** (rc.2, once per direction). A new worker was
  a member 14 s after its Node object appeared, 53 s before it was Ready, and HAProxy takes a new member for healthy
  until two checks fail: 22 of 44 requests failed in 4.4 s. A removed worker left the config 14 s after its Node was
  gone, but its VM had stopped before: 52 requests failed in 10.3 s. The same is to be expected at every worker
  replacement. **From v0.11.1** a node is sent once it is Ready, and a connection a member does not take is tried on
  another member after a connect timeout of 2 s (`option redispatch 1`): a request waits instead of failing. Not run
  on a lab.
- **A member that is down is tried again after every reload** (rc.2, twice). With a policy `Local` Service on a
  cluster where one node has no local endpoint, each change of another Service of the cluster cost that Service 11 to
  12 requests in 2.2 to 2.4 s: a reload starts every member as up. A dead node across a reload was not run. **From
  v0.11.1** a member's state is kept over a reload (the apply saves `show servers state`, the config reads it back,
  and a backend is named by its pool so that a change of another Service does not rename it). Shown on HAProxy 3.0
  and 3.2 in the container test (`test/integration/lb_appliance_test.go`), not on a lab.
- **A stopped master appliance** cost 3.1 to 3.5 s. The portal started it again 31 s later on rc.2, with no sync and
  no tenant action (one run; the bound is about 70 s, the look once a minute).
- **The controller's cost** (rc.2, one idle cluster with one Service): 18.6 Proxmox calls a minute, against 132 on
  rc.1, where every PUT started a pass.
- **An API stopped during a change** (rc.2, three times): the cluster's lock ran out after about 58 s, and the change
  was live 190 to 209 s after the stop, because the balancer's own lock was held for up to 3 minutes (a one-minute
  lease its holder extends from v0.11.1, as the cluster's; tests only). On rc.1 the
  cluster's lock was held for 20 minutes (24.7 minutes without a converge). Traffic was not touched in either.
- **A refused credential** (rc.2): after a rotation the old one was refused with one log line that names the cluster
  and the reason, and one audit row; the controller had the new one after 75 s.
- **On rc.1, not run again:** five Services on five addresses of one pair; the refusals as Events (UDP, no node port,
  `loadBalancerIP`, quota); class `proxcloud.io/internal` on MetalLB; PROXY protocol v2; an allowed source range;
  policy `Local` health checks; an idle TCP connection of 330 s; Nodes that are not the cluster's workers refused and
  audited; a suspended project; the gateway down during a Service's delete; the clean-up at a Service's and a
  cluster's delete; enable on an existing cluster in class-only mode, with its MetalLB address unchanged.

With builds of 0.17 on test sites a load balancer had its address after about 5 minutes, in a new cluster and in an existing one. A hard stop of
the appliance that served cost 3 seconds.

Not run on a lab: the refusal of a source address outside `loadBalancerSourceRanges`, NGINX Gateway Fabric in default
mode, a cluster made on chart 0.1.16 and then enabled, two nodes (VRRP across nodes, the loss of a node), the default
Debian 13 appliance image, a project's delete with a balancer, the consoles (every step went through the API), the
installer path, and a production site. UDP ports and TLS termination are not in this release.

**Load balancers of a cluster's Services: the controller.** Each cluster that has one runs its load balancer
controller (`cmd/lb-controller`) on the services cluster next to its control plane, as the proxmox-csi controller:
Deployment `<cluster>-lb-controller` in `pc-<project>` (cluster chart 0.1.17, `templates/lb-controller.yaml`), one
replica, the CSI controller's security context, no service account token. It reads the tenant API through the Kamaji
admin kubeconfig (`admin.svc`, the in-cluster address, so the cluster's API allowlist does not apply) and calls the
gateway with the token of `<cluster>-lb-gateway`, a Secret the portal writes next to the Application (token and the
gateway's CA; the Application names it and never carries it). Its NetworkPolicy lets it reach DNS, the control planes
of its namespace on 6443 and the gateway's address and port (any address when the gateway URL names a host), nothing
else: it reads objects the tenant writes from inside the cluster that also holds kamaji-etcd. The binary is the
second one of the `proxcloud-api` image: no image, tag or workflow of its own.

- A turn lists every Service and Node and PUTs the whole state, so a PUT never comes from a half-filled cache. When a
  turn comes depends on the cluster's chart.
  - **From chart 0.1.19 (`--watch`)** the controller watches the Services, the Nodes and the TLS Secrets its Services
    name, and a turn comes one second after a change: a new Service, a changed port or annotation, a node that joins
    or leaves, a Service that is deleted is at the portal within 2 seconds. The watch is a trigger and nothing more:
    it says that something changed, the turn lists everything and decides from the list. An event that is lost, a
    stream that is down or an API server that refuses the watch therefore costs time and never gives a wrong state.
  - **A state that did not change is sent every 30 s** and not in between: a kubelet's heartbeat is a list and no
    request, and so are the controller's own writes when they come back to it as events. The portal's last answer
    stands for the state until then. While that answer leaves something open (the portal is still building, it asked
    for a certificate, a status or a finalizer could not be written), and after a turn that failed, the controller
    asks again every 10 s (`-interval`), since the portal's answer changes without anything changing in the cluster.
  - **A state that changed is sent twice:** at once, and once more 10 s later (`-interval`). The portal answers a
    state it did not have before its pass over the appliances, which starts with the request: the first answer says
    each Service as the balancer served it until then (a refused Service that was put right is still answered
    refused), and a pass that was running leaves the new state to the next request. The second request brings the
    answer of the pass, and that one stands until the 30 s. Under an older chart the turn after a change does the
    same.
  - **A watch is a plain HTTP request** on the controller's own client, no informer and no cache
    (`internal/cloud/kamajik8s/watch.go`): the API server is asked to keep a stream for 5 minutes, and the next one
    starts at the resourceVersion the last one reached (events and bookmarks carry it), so nothing happens unseen
    between two streams. After `410 Gone` the next stream starts without one and the API server sends every object
    again. Every end of a stream, whatever ended it, is a turn. Between two streams there is 1 s; after a stream in
    which the API server said nothing the wait doubles, up to 30 s, so an API server that is down, or one that
    answers and hangs up, is asked twice a minute and not in a loop. A connection that died silently is given up 30 s
    after the time the stream should have ended. All the while the 30 s resync goes on.
  - **Under charts 0.1.17 and 0.1.18** the same image runs without `--watch`: a turn every 10 s (`-interval`), as
    before, and of those turns the ones whose state did not change are sent every 30 s.

  It owns a Service of type LoadBalancer of class
  `proxcloud.io/lb`, and in default mode also one without a class; never `proxcloud.io/internal` or another class.
  Which nodes are members is two rules, and both must hold. The first is Kubernetes' own service controller's
  (`k8s.io/cloud-provider` `controllers/service/controller.go`, `stableNodeSetPredicates`: `nodeNotDeletedPredicate`,
  `nodeIncludedPredicate`, `nodeUnTaintedPredicate`): a node is out while it is being deleted, while it carries the
  label `node.kubernetes.io/exclude-from-external-load-balancers` with a value that is not a false boolean (`false`,
  `0` and `f` keep the node in; `true`, an empty value and anything that is no boolean take it out; until v0.11.1
  the label took a node out whatever its value), and while it carries the cluster autoscaler's taint
  `ToBeDeletedByClusterAutoscaler` (new in v0.11.1). Ready is not part of that rule: a member that goes NotReady or
  is cordoned stays, and the balancer's health check decides whether it serves. The second rule is this
  controller's own, for a node the balancer does not have yet: it is sent from its first turn Ready on, because
  HAProxy before 3.1 starts a member new to its config as up (v0.11.0 sent a node as soon as its object existed; the
  lab's figures below say what that cost). Together: the first rule says who may be a member; a node that may be
  one becomes one at its first Ready and then stays one, Ready or not, until the first rule takes it out; a node
  taken out starts over and waits for Ready again. The controller sends the whole state at every turn, so a taint
  takes a node out at the next turn, where Kubernetes' controller waits for another reason to sync. What was sent is the process's memory: a
  controller that starts takes every node it finds for a member, Ready or not, so a restart takes no member out of
  a balancer, and a node that joins in that very turn is sent before it is Ready. The oldest Service is sent first,
  so a full balancer refuses the newest.
- An owned Service gets the finalizer `proxcloud.io/load-balancer` before it is first sent. A Service deleted, turned
  into another type or of another class keeps it until a PUT without it is accepted, then loses it (and its address in
  the status); while the gateway cannot be reached it stays `Terminating`, as with any cloud controller.
- `status.loadBalancer.ingress` gets the address when the portal answers the Service `ready`, which it does when the
  appliance that holds the address serves the Service's listeners (v0.11.0 wrote it as soon as an address was
  allocated, minutes before a cluster's first Service answered; Kubernetes' own service controller also patches the
  status only with what a provider returns once its balancer is provisioned). An address already written stays while
  a later change is building and goes when the portal names none. `ipMode: Proxy` when the TCP ports' members get
  the PROXY header (the annotation `proxcloud.io/lb-proxy-protocol`; the portal says
  which mode, a portal of v0.11.0 leaves it to the annotation's `"true"`) and `VIP` otherwise. **With `VIP`, a client inside the cluster never
  reaches the balancer**: kube-proxy treats an address with that mode as one of the Service's own and sends a pod's or
  a node's connection to it straight to an endpoint. Such a client does not see an outage of the pair or a switch
  between its appliances, never meets the appliance's firewall, which is what holds clients from outside to
  `loadBalancerSourceRanges`, and proves nothing about the path from outside: test a Service from outside the
  cluster. With `Proxy`, kube-proxy installs no such rule, so in-cluster clients leave the cluster and
  come back through the pair like anyone else (seen by the backend as the worker's address, after the tenant
  network's gateway); that is what a backend that requires the PROXY header needs, and it means the Service's
  ClusterIP no longer works for that backend, which gets no header on the direct path.
- The answers become Events on the Service, one per change: `EnsuringLoadBalancer`, `EnsuredLoadBalancer` with the
  address, and a Warning with the gateway's reason (`UDPNotSupported`, `NoNodePort`, `TooManySourceRanges`,
  `IPFamilyNotSupported`, `QuotaExceeded`, `PublicNetworkUnavailable`, `TooLarge`, `ProtocolNotSupported`,
  `InternalNotSupported`, `InvalidAnnotation`; for the whole request `ControllerTooOld`, `ProjectNotEnabled`,
  `TooManyRequests`).
  `spec.loadBalancerIP` was ignored in v0.11.0 with a Warning `LoadBalancerIPIgnored`; from v0.11.1 the portal
  reads it, gives the Service that address when the cluster keeps it, and raises the same Warning when it does not
  ("Keeping a Service's address" below). From v0.11.1 it also says the Events of
  Kubernetes' own service controller, with their texts (`controllers/service/controller.go`): `UpdatedLoadBalancer`
  ("Updated load balancer with new hosts") each time the nodes behind a Service change, `UnAvailableLoadBalancer`
  (Warning, "There are no available nodes for LoadBalancer") while a Service has no node, `SyncLoadBalancerFailed`
  (Warning) while the portal's gateway cannot be reached, `DeletingLoadBalancer` and `DeletedLoadBalancer` around the
  finalizer's removal ("deleted" is said when the portal holds a state without the Service; its address leaves the
  appliances in the pass after). And the Events the portal's answer carries for the Service's annotations:
  `AnnotationNotSupported`, `InvalidAnnotation`, `LoadBalancerLbMethodUnknown`, `LoadBalancerIPIgnored`,
  `KeepAddressLimit`, each once while it stands.
  `LoadBalancerNotReady` (Warning) says why a Service is still building when the cluster's balancer reads `ERROR`: an
  appliance that could not be built, with the reason where the tenant can act on it (a quota, no capacity) or ask
  for it (the image of `config.lbImage` is missing) and that
  the portal tries again every five minutes, or appliances that did not become ready or refused the config, in the
  words of the balancer's `statusMessage`. The API log has the whole reason: `load balancer: an appliance could
  not be built`, with `err` and `cause`. A build that goes well is the two lines `building an appliance` and
  `appliance built`.
- It sends `ProxCloud-LB-Protocol: 2` (v0.11.0's controller: 1); a portal that needs a newer controller answers
  `ControllerTooOld`, and a chart bump gives the cluster the portal's image. The portal says its own protocol on
  every answer. A portal older than the controller (a portal rolled back) refuses a field it does not know with
  `400`; the controller then sends it the request of protocol 1, in the same turn and for that request only. It
  remembers nothing: every turn starts with the whole request, so the first request a portal that came back gets
  carries the annotations, the affinity and the selected nodes, and no Service is served a turn without them. The
  price is paid only while the portal is rolled back: a turn of a cluster whose Services use protocol 2 is two
  requests, and the old portal logs and audits the refused one each turn. Such a portal (v0.11.0, and the
  candidates before v0.11.1-rc.3) measures the whole body against the state's 64 KiB before it reads a field, so
  a state near that limit is answered `413` and not `400` once what that portal does not know comes on top: the
  Services that are being deleted, or the annotations of protocol 2. A controller later than v0.11.1's steps
  down on that `413` as on the `400`: first without the Services being deleted, then, for a portal that names an
  older protocol, with the request of protocol 1. The controller of v0.11.1 does not, and under such a portal
  with such a state every Service gets `TooLarge`, no change reaches the balancer and a Service that is being
  deleted stays `Terminating` until the portal is back. A `413` to a request with nothing to leave out is one
  request and is said as it is. A Service that asks for an internal
  balancer (below) is left out of that request and gets the Event `InternalNotSupported` from the controller: a
  portal of protocol 1 reads no annotation and would give it a public address. `-interval` is unchanged and the
  watch is off unless the chart asks for it, so this release's image runs under charts 0.1.17 and 0.1.18.

**Load balancers of a cluster's Services: UDP, affinity, annotations, and how it differs from OCCM.** OCCM is
the upstream cloud controller manager that tenants' charts for load balancer Services on a private cloud are mostly
written for (its repository is named in [the C4 change log](architecture/c4/CHANGELOG.md), 2026-11-23). A Service
is meant to behave here as it does with OCCM, under the product's own annotation names (the differences are listed
below): OCCM's names are **not** read, so a manifest written for it has its annotations renamed first (the table of
names closes this section). From v0.11.1 the
gateway speaks protocol 2, which only adds to protocol 1: per Service its annotations of the prefix
`proxcloud.io/lb-`, its `sessionAffinity` with the timeout, and the nodes its node selector picks; in the answer the
`ipMode` of the address and the Events to say on the Service. A controller of v0.11.0 sends none of this and is
served as before.

- **UDP needs a protocol 2 controller.** A Service with UDP ports, or with a TCP and a UDP port of one number (the
  listener's key is protocol and port; Kubernetes gives both the same node port), is served by the pair's LVS
  (`pve/lblvs.go`) on the Service's one address. It is served only for a controller that says protocol 2, which is
  the controller of this release's image: a cluster made before v0.11.1 keeps `UDPNotSupported` (its message now ends
  "For UDP, upgrade the cluster") until its owner moves it to the provider's chart version or the operator runs
  "Enable load balancer controller" again. That is deliberate: a Service that stood pending would otherwise get a
  public address, which is billed and counts in the quota, by the portal's upgrade alone. SCTP refuses the whole
  Service (`ProtocolNotSupported`).
- **`sessionAffinity: ClientIP`** keeps a client address on one node for
  `sessionAffinityConfig.clientIP.timeoutSeconds` (Kubernetes' default, three hours): a stick table in HAProxy for
  TCP ports, `persistence_timeout` in LVS for UDP ports. The table is each appliance's own: after a switch of the
  pair, and after an HAProxy reload, a client is balanced afresh.
- **`externalTrafficPolicy: Local`** checks every port's members, TCP and UDP, with an HTTP GET on
  `healthCheckNodePort`, which kube-proxy answers 200 only on a node that holds a pod of the Service. It narrows the
  members and keeps no client address: over UDP the node sees the appliance's tenant address, over TCP too unless
  the PROXY header is on (real source preservation would need the nodes' return path through the appliance; the
  load balancer OCCM drives has the same limit).
- **The UDP check for policy Cluster** is keepalived's `UDP_CHECK` with a ping beside it. It sends a datagram of
  random bytes to the node port every 5 s, which kube-proxy hands to some pod of the Service: an application that
  cannot take junk bytes sets `proxcloud.io/lb-enable-health-monitor: "false"`. A closed port is not seen under
  traffic (the node rate-limits its ICMP answers); a dead node is out in 10 to 12 s (the lab spike of 2026-11-22). A connection limit on a UDP port
  holds per node, not for the listener.

Annotations. A knob has one name, `proxcloud.io/lb-<knob>`, and no other name is read: the product defines its own.
What a knob does follows OCCM (v1.37.1, `loadbalancer.go`:61-107; the repository and the lines are named in
[the C4 change log](architecture/c4/CHANGELOG.md), 2026-11-23). The portal reads them
(`internal/cloud/lbgw/annotations.go`), so a new knob ships with the portal and needs no new controller. Two are
read by the controller, because they need the tenant's API: the node selector (the nodes' labels) and `tls-secret`
(the Secrets, "TLS from a Service's Secret" below).

| `proxcloud.io/lb-` | Values | Effect |
|---|---|---|
| `proxy-protocol` | `true` or `v2` = version 2, `v1` = version 1, `false` | PROXY header to the members of the TCP ports; `ipMode: Proxy` |
| `method` | `roundrobin`, `leastconn`, `source`, or `ROUND_ROBIN`, `LEAST_CONNECTIONS`, `SOURCE_IP` | the algorithm; anything else (`SOURCE_IP_PORT`) raises `LoadBalancerLbMethodUnknown` and balances round robin |
| `connection-limit` | 1 to 20000, `-1` = none | open connections per listener; per node on a UDP port |
| `timeout-client-data`, `timeout-member-connect`, `timeout-member-data` | 1000 to 86400000 ms | the three timeouts of the TCP ports; unset, the cluster balancer's hour of idle time holds |
| `x-forwarded-for` | `true` | the TCP ports become HTTP listeners that add `X-Forwarded-For` (appended: the last value is the balancer's, earlier ones come from the client and prove nothing); not added when the PROXY header is asked for too: the PROXY header holds and `InvalidAnnotation` says so (OCCM fails such a Service's sync) |
| `enable-health-monitor` | `true`, `false` | `false` = no health check; not obeyed, with an Event, for policy Local |
| `health-monitor-delay`, `-timeout`, `-max-retries`, `-max-retries-down` | 1 to 300 s, 1 to 300 s, 1 to 10, 1 to 10 | the check's interval, timeout, good checks to come up, bad checks to go down. A UDP port takes no "up" count (keepalived brings a node back at its first good check) and goes down after 2 bad checks at least |
| `node-selector` | `key=value, key` | only the nodes with every one of these labels are behind the Service; none = no member and `UnAvailableLoadBalancer`. Spaces around a term and around `=` are dropped. A term with `=` and no key (`=edge`) matches no node, so the Service has no member; an empty term (a trailing comma) is skipped. Before the controller of the release after v0.11.1 a term without a key was dropped, and a selector made only of such terms left every node behind the Service: such a Service has no member once the cluster's controller is updated |
| `keep-address` | `true`, `false` | `true`: when the Service goes, its address stays the cluster's, for a Service that names it in `spec.loadBalancerIP` ("Keeping a Service's address" below). A cluster keeps 5 addresses at most; with 5 kept, `KeepAddressLimit` says that this one will be given back |
| `internal` | `true`, `false` | `true` **refuses** the Service (`InternalNotSupported`): it never gets a public address |
| `tls-secret` | one to four names of Secrets, between commas | TLS ends on the balancer with the certificates of these `kubernetes.io/tls` Secrets of the Service's namespace; the first one answers a client that asks for no name |
| `tls-ports` | TCP ports of the Service, between commas | only these ports end TLS; unset, every TCP port does. A list that cannot be read is not obeyed (`InvalidAnnotation`) and every TCP port ends TLS |
| `backend-protocol` | `http`, `tcp` | what the nodes are spoken to in behind a port that ends TLS: HTTP with `X-Forwarded-For` and `X-Forwarded-Proto: https` (the default), or plain TCP |

**Keeping a Service's address.** A Service's public address goes back to the pool when the Service goes. With
`proxcloud.io/lb-keep-address: "true"` it stays the cluster's instead:

```yaml
metadata:
  annotations:
    proxcloud.io/lb-keep-address: "true"
```

- **When the Service goes** (it is deleted, stops being of type LoadBalancer, or is refused: a refused Service
  has no address), its address leaves both appliances and their firewall and is listed under "Kept addresses" on
  the cluster's page. A refused Service that is put right gets a kept address back only by naming it. It
  is still a public address of the project: **billed, and counted in the floating IP quota**, like the address of
  a Service.
- **What counts is the annotation as the Service carries it when it goes.** For a delete that is the object as it
  reads at the delete: the cluster's controller holds the Service by its finalizer and tells the portal what it says
  then, so `kubectl annotate` followed at once by `kubectl delete` keeps the address, with no wait in between, and
  removing the annotation just before the delete gives the address back. **Kept is the address the Service had**:
  a Service that goes before the balancer had an address for it (it was still pending, or refused) keeps none, and
  one that goes while the cluster keeps 5 already gives its address back (next point). The controller of v0.11.1
  does this. One of v0.11.0 sends no annotation at all and keeps no address, until the cluster is moved to the
  portal's controller ("Upgrade note for v0.11.1" below).
- **A cluster keeps 5 addresses at most.** With 5 kept, a Service that carries the annotation gets the Warning
  `KeepAddressLimit` while it stands, and its address is given back when it goes. Release one first.
- **A Service gets a kept address by naming it**: `spec.loadBalancerIP: 203.0.113.30`. It is taken when the
  Service gets its address, without a new address being allocated and without the quota being asked (the address
  is in it already). Without the annotation on that Service, the address goes back to the pool when it goes.
- **Any other `spec.loadBalancerIP` is not obeyed**: an address this cluster does not keep (another cluster's,
  another project's, a free one of the pool, one a Service of this cluster is on) or a text that is no IPv4
  address. The Service gets an address of the pool and one Warning `LoadBalancerIPIgnored`, in the same words
  whichever of these it was, before it has its address and after: the answer does not say whose an address is. A
  Service that already has an address keeps it whatever it names afterwards; one that then names an address the
  cluster does keep is told that an address is taken when the Service gets its address, not after. To move it onto
  a kept address, delete it and create it again.
- **A kept address is released** on the cluster's page (button "Release", the cluster action
  `RELEASE_LOAD_BALANCER_ADDRESS` with `{"address": "..."}`), or with the cluster. It returns to the pool, and its
  billing stops, once no appliance holds it, as a Service's address does. A released address cannot be asked for
  again.

This is what OCCM does with `keep-floatingip` and with a `loadBalancerIP` that names a floating address of the
project that nothing uses; where it differs is difference 9 below.

- A value that is not understood is not obeyed and named in a Warning Event `InvalidAnnotation`; the Service is
  served with the default. Refusing it would give its address back over a typing mistake.
- Every other annotation of the prefix `proxcloud.io/lb-` is named in **one** Warning Event `AnnotationNotSupported`:
  a name this portal does not know, such as `proxcloud.io/lb-flavor-id` or a knob of a later release. A tenant's
  annotation never picks a network or a flavor: the provider's `config.cluster.loadBalancer` does.
- **An annotation of any other prefix is not the load balancer's.** The controller does not send it, it counts
  toward no limit, and no Event speaks of it, whatever it is and however large. That holds for the annotations
  written for OCCM too: they are not obeyed and nothing says so.
- `proxcloud.io/lb-internal: "true"` **refuses** the Service (`InternalNotSupported`), so it never gets a public
  address: every address of the pair is public. For an address of the tenant network use
  `loadBalancerClass: proxcloud.io/internal` (MetalLB, default mode). The annotation guards an address, so **only
  a false value (`false`, `0`, `f`) or no annotation gives a public address**: a value that is neither true nor
  false (`"yes"`, an empty one, one of more than 256 characters) refuses the Service too, with `InvalidAnnotation`
  and the value in the Event. A Service that is served gives its address back when such a value is put on it.
- **A request for an internal balancer written for OCCM gets a PUBLIC address here.** OCCM's own annotation for it
  (the C4 change log of 2026-11-23 has its name in full) is an annotation of another prefix: it is not read, not
  refused and not spoken of, and a Service that carries only that one is served like any other, on a public
  address. Rename it to `proxcloud.io/lb-internal: "true"`, or set `loadBalancerClass: proxcloud.io/internal`,
  **before** the manifest is applied to a cluster here.
- **An annotation that cannot be read never costs a Service its address**, with the one exception above
  (`proxcloud.io/lb-internal`). A value of more than 256 characters is
  as if the annotation were not set, and the same Warning Event `InvalidAnnotation` names it. The controller sends
  such a value cut to 257 characters and does not obey a node selector that long either. The number of annotations
  is no limit: the ones the table knows are obeyed however many others there are, and `AnnotationNotSupported` names
  the first 32 of the others by name and counts the rest. So a Service that v0.11.0 served with such annotations
  left on it is served as before after the cluster's upgrade. The one annotation that takes an address back is the
  internal one, above.
- The same holds for two annotations that contradict each other: the forwarded-for header asked for next to the
  PROXY header. The Service is served and keeps its address, the PROXY header holds (v0.11.0 served it for
  `proxcloud.io/lb-proxy-protocol: "true"`), the forwarded-for header is not added, and `InvalidAnnotation` names
  the annotation. A value with more than 256 characters only because of the spaces around it is read without them.
- Only annotations of the prefix `proxcloud.io/lb-` are sent to the portal. Any other annotation of a Service,
  however large, is not in the request.

The seventeen places where a Service behaves differently than with OCCM, on
purpose:

1. **One pair per cluster.** All Services of a cluster share one appliance pair; each still has an address of its
   own, so a user sees what OCCM shows, one external IP per Service. The pair is built one appliance at a time. An
   address a Service shows answers, also while the second appliance could not be built yet (the platform tries again
   every five minutes; the balancer reads `DEGRADED` meanwhile, with no standby). On a network in a `simple` zone,
   whose traffic stays on its host, the first appliance goes to the host with most of the cluster's running workers,
   and is not built while no worker runs. The second one goes to the host of the first. See "One appliance of a pair" in
   [cloud-integration.md](cloud-integration.md).
2. **No objects of OCCM's load balancer.** Names, ids, tags, flavors and zones of load balancers, listeners and pools do not exist,
   so there is no annotation about them.
3. **Which Services are owned.** Class `proxcloud.io/lb`, and in default mode also no class; OCCM owns only
   Services without a class.
4. **The health check is on by default**; OCCM's is off (`create-monitor` false) unless asked for.
5. **Other defaults.** A check every 3 s, 2 good checks up, 2 bad ones down, and an idle timeout of an hour;
   OCCM: 5 s, 3 s timeout, 1 up, 3 down, and 50 s. The annotations set OCCM's figures.
6. **TLS.** OCCM's `default-tls-container-ref` names a container of its secret store, which does not exist here.
   Here `proxcloud.io/lb-tls-secret` names `kubernetes.io/tls` Secrets of the Service's own namespace. OCCM turns
   every port of such a Service, UDP too, into a listener that ends TLS; here only TCP ports end TLS, all of them
   or the ones `proxcloud.io/lb-tls-ports` names. Without the annotation a Service's TLS passes through a TCP port
   as before.
7. **`proxy-protocol: "true"` is version 2**, as v0.11.0 shipped it; OCCM's `"true"` is version 1. A manifest that
   is renamed says `v1` to keep version 1.
8. **A port without a node port refuses the Service** (`NoNodePort`); OCCM makes a pool without members.
9. **`spec.loadBalancerIP` is obeyed for an address the cluster keeps, and for no other.** OCCM takes any free
   floating IP of the project, creates the address when none exists and the cloud allows it, and fails the
   Service's sync when the address is in use. Here an address that is not kept by the same cluster is answered
   with `LoadBalancerIPIgnored` and the Service is served on an address of the pool. A kept address belongs to its
   cluster, not to the project: another cluster of the project cannot name it. And a kept address counts against a
   limit of 5 a cluster, which OCCM does not have.
10. **No shared balancer**: OCCM's `load-balancer-id` has no counterpart, each Service has its own address.
11. **`SOURCE_IP_PORT` balances round robin**, with the Event OCCM raises for a method it cannot set.
12. **The finalizer is `proxcloud.io/load-balancer`**; `service.kubernetes.io/load-balancer-cleanup` belongs to a
    cloud controller manager.
13. **No operator defaults file** for the method or the check's figures (OCCM's `cloud.conf`); the provider's
    config can gain them later.
14. **A node selector written `key = value` selects the nodes labelled `key=value`.** OCCM drops the spaces around
    a term only (`StringToMap`, `pkg/util/util.go`), reads the key as `key ` with its space, which no node has, and
    leaves the Service without a member. A selector that matches nodes with OCCM matches the same nodes here.
15. **The forwarded-for header asked for next to the PROXY header does not stop the Service.** OCCM fails the
    Service's sync: a balancer that exists stays as it was, a new Service gets none. Here a refused Service leaves
    the cluster's state and its address goes back, so the Service is served with the PROXY header alone and a
    Warning Event; a new Service with both annotations gets an address too.
16. **The annotations have the product's names.** Only `proxcloud.io/lb-<knob>` is read. OCCM's annotations are
    not aliases: on a Service here they do nothing and raise no Event, so a manifest written for OCCM is renamed
    by the table below before it is applied.
17. **OCCM's request for an internal balancer is not recognised.** A Service that carries only OCCM's
    internal-load-balancer annotation gets a **public** address here. The request has the product's name,
    `proxcloud.io/lb-internal: "true"`, which refuses the Service.

Renaming a manifest written for OCCM. The left column is OCCM's short key, the part of its annotation's name after
the `/`; the right column is the annotation to write instead. Values stay as they are unless the note says
otherwise.

| OCCM short key | Write instead | Note |
|---|---|---|
| `proxy-protocol` | `proxcloud.io/lb-proxy-protocol` | OCCM's `true` is version 1: write `v1` to keep it (`true` is version 2 here) |
| `lb-method` | `proxcloud.io/lb-method` | `ROUND_ROBIN`, `LEAST_CONNECTIONS` and `SOURCE_IP` are read as they are |
| `connection-limit` | `proxcloud.io/lb-connection-limit` | `-1` is no limit; otherwise 1 to 20000 |
| `timeout-client-data` | `proxcloud.io/lb-timeout-client-data` | |
| `timeout-member-connect` | `proxcloud.io/lb-timeout-member-connect` | |
| `timeout-member-data` | `proxcloud.io/lb-timeout-member-data` | |
| `x-forwarded-for` | `proxcloud.io/lb-x-forwarded-for` | |
| `enable-health-monitor` | `proxcloud.io/lb-enable-health-monitor` | the check is on by default here |
| `health-monitor-delay` | `proxcloud.io/lb-health-monitor-delay` | |
| `health-monitor-timeout` | `proxcloud.io/lb-health-monitor-timeout` | |
| `health-monitor-max-retries` | `proxcloud.io/lb-health-monitor-max-retries` | |
| `health-monitor-max-retries-down` | `proxcloud.io/lb-health-monitor-max-retries-down` | |
| `node-selector` | `proxcloud.io/lb-node-selector` | |
| `keep-floatingip` | `proxcloud.io/lb-keep-address` | at most 5 kept addresses a cluster; each is billed until it is released |
| the internal-load-balancer annotation | `proxcloud.io/lb-internal` | `"true"` refuses the Service; left under OCCM's name the Service gets a public address |
| `timeout-tcp-inspect` | none | nothing of a TCP stream is inspected here: leave it out |
| `default-tls-container-ref` | none; `proxcloud.io/lb-tls-secret` does its work | the value is not a container reference but the name of a `kubernetes.io/tls` Secret in the Service's namespace: put the certificate there (difference 6) |
| `load-balancer-id`, `load-balancer-address` | none | no shared balancer; `spec.loadBalancerIP` is obeyed for an address the cluster keeps only (difference 9) |
| the network, subnet, port, floating network and subnet, member subnet, class, flavor, availability zone, tag and hostname keys | none | the provider's `config.cluster.loadBalancer` decides these; leave them out |

A key with "none" written under the product's prefix all the same is named in `AnnotationNotSupported`.

#### TLS from a Service's Secret

```yaml
apiVersion: v1
kind: Service
metadata:
  name: shop
  namespace: web
  annotations:
    proxcloud.io/lb-tls-secret: shop-tls          # a kubernetes.io/tls Secret of namespace web
    proxcloud.io/lb-tls-ports: "443"              # port 80 stays as it is
spec:
  type: LoadBalancer
  ports:
    - {name: http, port: 80, targetPort: 8080}
    - {name: https, port: 443, targetPort: 8080}  # the pods speak HTTP: TLS ends on the balancer
```

- **What the Service gets.** Port 443 is an `https` listener: the balancer ends TLS (1.2 and 1.3, the suites of
  the project certificates, "TLS termination" in [cloud-integration.md](cloud-integration.md)) and speaks HTTP to the node port, adding
  `X-Forwarded-For` and `X-Forwarded-Proto: https`. With `proxcloud.io/lb-backend-protocol: tcp` it is a `tls`
  listener that speaks plain TCP to the node port (any protocol over TLS; add `proxcloud.io/lb-proxy-protocol` for
  the client's address). The forwarded-for annotation says nothing on a port that ends TLS. Nothing is encrypted
  again towards the nodes. With several Secrets the certificate is chosen by the name the client asks for (SNI),
  and the first Secret answers a client that asks for none or for a name no certificate holds.
- **Which Secrets a Service may name.** Secrets of its own namespace, by name: a value with a `/` or anything that
  is not a Secret's name is not read. Only Secrets of type `kubernetes.io/tls`, with `tls.crt` (the server's
  certificate first, then its intermediates) and `tls.key`. At most 4 a Service and 16 different ones a cluster,
  16 KiB each. As with an Ingress, **whoever may create or change a Service in a namespace can have any TLS Secret
  of that namespace served** on a public address, without the right to read Secrets: give the right to write
  Services in a namespace to those who may use its certificates.
- **What the controller reads, and with what right.** The controller runs on the platform cluster with the
  cluster's admin kubeconfig, so the tenant API would let it read every Secret; nothing in the tenant cluster's
  RBAC is changed or added for this. The limit is in its code and its tests: it reads a Secret only with a GET of
  one name (`GET /api/v1/namespaces/<the Service's namespace>/secrets/<name>`), only a name an owned Service's
  annotation gives, each turn; it never lists Secrets; a Secret of another type is read and dropped,
  neither hashed nor sent. From chart 0.1.19 it also watches each of these Secrets, to learn that it changed: one
  watch per name (`GET /api/v1/namespaces/<the Service's namespace>/secrets?watch=1&fieldSelector=metadata.name=<name>`),
  never a watch of a namespace's Secrets, at most 16 at a time (what a cluster's balancer holds), ended when no
  Service names the Secret any more. Nothing is read from that stream but an event's type and resourceVersion; the
  GET stays the one read. Its whole use of the tenant API is: list and watch Services and Nodes, patch a Service
  (the finalizer) and its status, create Events, get and watch these Secrets. An identity of its own with exactly
  those rights (`services` get, list, watch, patch; `services/status` patch; `nodes` get, list, watch; `events`
  create, patch; `secrets` get, watch) is a later hardening together with the CSI controller's; a controller given
  such an identity without `secrets get` serves every other Service and says `InvalidCertificate` ("may not be read
  by the cluster's load balancer controller") on the ones that name a Secret, and one without `secrets watch` sees
  a renewed Secret at the next resync, within 30 s.
- **What crosses to the portal.** Each turn, per Service, the Secrets' names and a SHA-256 of each one's
  certificate and key. The portal answers with the hashes it holds no certificate for, and the controller sends
  those Secrets once, in a second request of the same turn. A Secret that did not change is never sent again, and
  the portal cannot ask for a Secret no Service names. The request's 64 KiB is the state's; certificates that
  were asked for come on top.
- **What the portal does with it.** It checks the Secret exactly as a certificate uploaded to a project (the key
  fits the certificate; RSA of 2048 to 8192 bits, or ECDSA P-256 or P-384; at most five certificates that sign
  each other in order, none of them signed over SHA-1, MD5, MD2 or RIPEMD-160 unless it signed itself; no passphrase), seals chain and key with its encryption key into a row that belongs to the
  cluster's balancer (`lb_certificates`, owner `lbc:<clusterId>`; no project lists, names or deletes it, and
  another cluster with the same Secret has a row of its own), and keeps only the hash in the cluster's state
  (`lbGatewayState`). The appliances get it as a project's certificate: a file named by the chain's fingerprint in
  the root-only directory, before the config that names it, the standby first, the config checked and rolled
  back. The audit log names the Secret and the certificate's public fingerprint. Where a key rests is what
  [cloud-integration.md](cloud-integration.md) says of project certificates: the sealed row, the appliances' disks, and
  with them the portal's backups and a node-level backup of an appliance. A portal without an encryption key
  takes no certificate (`TLSNotAvailable`).
- **A Secret that changes.** The controller reads the Secret every turn, and a turn comes a second after the Secret
  changed (chart 0.1.19; within 30 s if its watch is down, every 10 s under an older chart), so a renewed certificate (by
  cert-manager, say) is a new hash: one upload, a new file on both appliances, one reload that drops no
  connection. The old file leaves the appliances after the new config is served, the old row a few minutes later.
- **A Secret that is deleted, or cannot be used.** A Service is never served without the TLS it asks for, and a
  missing Secret takes no certificate off a balancer. While the Secret is gone, of another type, without its two
  keys, too large, or refused by the check, a Service the balancer serves stays **exactly as it was served**, with
  the certificate it had (other changes to that Service wait too), and a Warning Event `InvalidCertificate` names
  the Secret and the reason. A Service that was never served gets no address and the same Event. A certificate
  the check refused is remembered by its hash and not sent again until the Secret changes. An expired certificate
  is served (that is the owner's choice) with a Warning Event `CertificateExpired`.
- **An annotation that is there and empty** (`proxcloud.io/lb-tls-secret: ""`, as a template that filled nothing
  in leaves it) is held the same way: the ports were meant for TLS, so they are not opened plain. A Service that
  was never served gets no address, one that is served stays as it was, and `InvalidCertificate` says that the
  annotation is empty.
- **Removing the annotation** makes the port a plain TCP port again at the next turn. That is the owner's word; a
  Secret that fails never does it, and neither does an empty value.
- **A portal rolled back to v0.11.0** ends no TLS and reads no annotation, so it would hand port 443 to the pods
  without TLS. The controller keeps a Service that asks for TLS out of what it sends to such a portal: the Service
  **loses its address** for as long as the portal is old (`TLSNotAvailable`) and gets a new one when the portal is
  upgraded again. Take the annotation off first if the address matters more than the TLS.
- A cluster made before v0.11.1 gets all of this when it is moved to the provider's chart version or given "Enable
  load balancer controller" again: the controller is the portal image's. No chart value and no tenant RBAC is new.
  The watch is what chart 0.1.19 adds: on 0.1.17 and 0.1.18 the same controller polls.

Not run on a lab: the watch, UDP from a Service, the affinity, the annotations, TLS from a Secret, the Events and the
step-down for an older portal are tested on fakes of the tenant cluster and of Proxmox, and against the HAProxy and
keepalived of both appliance images in containers. The one lab figure in this section is the spike's, where it is
named.

Modes. A **new** cluster gets the controller in **default** mode when every gate holds: this portal has the gateway's
store, a gateway URL (`PROXCLOUD_CSI_GATEWAY_URL`) and the controller image (`PROXCLOUD_LB_CONTROLLER_IMAGE`, the API's
own image: Compose sets it with `--cluster-gateway`, the installer chart with `api.csiGateway`), the Kubernetes
provider pins chart 0.1.17 or later, the workers are the project's own (not `sharedWorkers`), and the provider's
`config.cluster.loadBalancer` names a public network the project may use. Then MetalLB starts with
`loadBalancerClass: proxcloud.io/internal` (a private address of the tenant network on request) and a Service without
a class gets a public address of the product balancer. NGINX Gateway Fabric's data-plane Service has no class, so in
default mode each Gateway takes a public address, the first one building the pair. When a gate does not hold the
cluster is made as before (MetalLB alone) and the API log says which. An **existing** cluster keeps MetalLB as its
default: the operator's action below adds the controller in **class-only** mode, where only class `proxcloud.io/lb`
gets the product balancer and no MetalLB address moves (a Service's class cannot change while it is a LoadBalancer, so
moving a Service is a delete and a create, with a new address). Switching an existing cluster to default mode is not
offered, and nothing ever sets NGINX Gateway Fabric's class.

```sh
# Enable load balancer controller (class-only) on one existing cluster; again = a new credential and the portal's image
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  "$API/api/v1/admin/service/<kubernetesProviderId>/k8s-clusters/<clusterId>/load-balancer"
```

It pins the cluster to the provider's chart version in one Application apply (refused below 0.1.17, and with the
transition check of a chart bump), mints the credential and writes the Secret. Run again on a cluster that has a
controller it mints a new credential (the old token stops at once; the running controller reads the new one when the
Secret volume is updated, which the kubelet does at its next sync of the pod, up to a minute and a half later) and
sets the portal's image, keeping the cluster's mode. The controller's calls in between are refused (`401`, one log
line each on both sides, and the portal's audit of a refused credential): no Service changes and none is told, the
controller reads its token again at every turn, and only a refusal that lasts two minutes becomes the Warning
`GatewayRefused` on the cluster's Services (a controller before v0.11.1 said it at the first refused call). A gate that does not hold answers
`409` and names it. The image is set at create, at this action and at a chart bump (`bump-chart`, **Apply platform
update**), never by the provider sync: a portal upgrade restarts no controller, and a cluster on an older controller
keeps working while `/lb/v1` stays compatible. A cluster with a controller is never moved below chart 0.1.17. The
cluster's release revokes the credential (gateway side, above) and deletes the Secret with the cluster's others.

**What the consoles show.** The cluster's mode is read back off its values: `load_balancer` (`default` or
`class-only`, absent without a controller) on the tenant's cluster row, and `loadBalancer` per cluster in the
operator's list (`GET /admin/service/{id}/k8s-clusters`). The tenant's cluster page says which Services get a public
address, what the pair and each address cost, and in default mode that NGINX Gateway Fabric takes one address per
Gateway (the add-on dialog says so too); its cluster action `GET_LOAD_BALANCER` and the operator's
`GET /admin/service/{id}/k8s-clusters/{clusterId}/load-balancer` (`admin:service:read`) answer when the controller's
credential was minted and last used (`lastSeenAt`, written at most once a minute), the protocol of `/lb/v1` the
controller named at that call next to the portal's own (`controllerProtocol`, `protocol`; the gateway writes a
changed one at once, so a bumped cluster reads right with its first call), the certificates the cluster's Services
end TLS with (`certificates`: per row the id a listener names, the Secret, the subject, the names, both dates and
the public fingerprint; nothing of a key and not the Secret's hash) and the cluster's balancer row
(status, appliances, each Service's address and state, and the addresses the cluster keeps in `cluster.kept`;
none before the first Service), `null` without a controller. The tenant's page lists the kept addresses with a
"Release" button each (the cluster action `RELEASE_LOAD_BALANCER_ADDRESS`, after a confirmation); the operator's
dialog shows them and releases none.
No token is in it. The tenant's page reads the balancer's member health as the load balancer page does, shows each
port with its protocol (`443/HTTPS`, `53/UDP`), names the Secret of a port that ends TLS and when its certificate
expires (a warning from 30 days before), says under a UDP port what its check does not see, and, when
`controllerProtocol` is below `protocol`, says that the controller is the one of an earlier release, what it does not
serve and that the platform update on the page replaces it. The operator's dialog names the protocol and, for an older
controller, the bump or the rotation that replaces it. On the load
balancer pages the cluster's balancer is read-only: no listener, pool or **Delete**, a link to its cluster, and
**Replace appliances**. The operator's **Load balancer** dialog on the provider's clusters card runs the enable action
above, or a rotation on a cluster that has a controller.

**Upgrade note for v0.11.1: UDP and TLS from Services need the cluster on chart 0.1.19.** The platform BOM pins
chart 0.1.19 for new tenant clusters from v0.11.1 (`tenantCharts.kubernetes`, digest
`sha256:476950b5e841c9460c47960b1841ceac17998b5c06c7358c9966585f6602d5fa`, published by the tag
`proxmox-kamaji-cluster-v0.1.19`; the platform cluster `pc-platform` stays on 0.1.16, so no machine of the platform
moves). On an installed platform the move is **record only** from every previous BOM the build carries: the upgrade
run writes the version on the Kubernetes provider and touches no cluster, VM or balancer
(`TestPreviousBOMsMoveWithTheKubernetesBump`, named `TestPreviousBOMsMoveCertManager` before the 1.36.8 BOM, names the rows: from 0.11.0 and its two candidates the release and
`tenantCharts.kubernetes` 0.1.17 to 0.1.19, nothing else). What follows from it:

- **A cluster created after the upgrade** is on 0.1.19 with the portal's own controller image
  (`PROXCLOUD_LB_CONTROLLER_IMAGE`, which Compose and the installer chart set to the API's image of the same
  release): protocol 2 and the watch. It serves UDP ports, TLS from a Secret, the annotations and kept addresses
  from its first Service.
- **A cluster made before v0.11.1 changes in nothing by the portal's upgrade.** It keeps the controller image it
  was made with (protocol 1, a turn every 10 s): a Service with a UDP port stays `UDPNotSupported`, and no
  annotation but `proxcloud.io/lb-proxy-protocol` is read, so no TLS from a Secret and no kept address. Nothing
  that stood pending gets a public address, a bill and a place in the quota without its owner's action (K12 of the
  layer 4 plan).
- **It gets all of it by a move to the provider's chart**: the tenant's platform update on the cluster page, the
  operator's **Bump**, or "Enable load balancer controller" again (a rotation). Each sets the controller's image to
  the portal's in the same apply (`kamaji.Service.SetChartVersion`, `EnableLBController`), so the cluster is never
  on chart 0.1.19 with an image that does not know `--watch`. What actually serves UDP and TLS is that image
  (protocol 2); chart 0.1.19 adds the watch. A cluster moved to the provider's chart while the provider still
  names 0.1.17 or 0.1.18 (the upgrade run has not written the BOM yet) therefore serves them too, polling.
- **The bump rolls no machine and changes no balancer config**: 0.1.19 differs from 0.1.17 in the controller's
  argument, and in the keys of 0.1.18 (a node group's own pool and range, the sandbox add-on) that a tenant cluster
  does not set (the chart goldens of every values fixture, `internal/cloud/kamaji`). Not run on a lab.
- **Do not bump or re-enable a cluster while the portal is rolled back to v0.11.0**: its image exits at
  `--watch=true` (the upgrade notes of the change log).
- **Both consoles say which controller a cluster has** (`controllerProtocol` below).

The platform BOM pinned chart 0.1.17 from v0.11.0 (`tenantCharts.kubernetes`, record only on an installed platform: the
upgrade run writes it on the provider, so clusters created after it get the controller when every gate holds; the
platform cluster `pc-platform` stays on 0.1.16). On one lab that run took 39.6 s from the BOM `0.10.2-rc.1` to
`0.11.0-rc.1` (two record-only rows, nothing written on Proxmox), and a cluster created after it got chart 0.1.17
and its controller in default mode; no move to the BOM `0.11.0` itself was run. Tested: the reconcile against a fake tenant
API and the gateway client against a TLS server (`cmd/lb-controller`), the chart's renders (goldens for default mode,
class-only and off), the values, the Secret, the enable action and the bump (`internal/cloud/kamaji`), and the enable
action against Postgres with a fake management cluster, the token passing the real gateway handler
(`TestLBControllerEnable`). Not tested: the create path's mint end to end (its gates are, `TestKamajiLBGate`).

**Moving a cluster onto the CSI gateway.** A cluster made by an earlier release with `csiSharedStores` keeps the
tenant-side controller and its `csi@pve!<id>` token until an operator moves it, one cluster at a time:

```sh
# what it would do; changes nothing in the cluster
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  "$API/api/v1/admin/service/<kubernetesProviderId>/k8s-clusters/<clusterId>/csi-gateway?dryRun=true"
# do it
curl -X POST -H "Authorization: Bearer $ADMIN_TOKEN" \
  "$API/api/v1/admin/service/<kubernetesProviderId>/k8s-clusters/<clusterId>/csi-gateway"
```

It needs what a new cluster needs (the portal's gateway URL and CA, a listener certificate for that URL's host, the gateway token on the compute provider, the
project's own workers; the dry run too writes the token's rows on the cluster's pool and stores, or Proxmox would hide
the disks) and a Kubernetes provider pinned to chart 0.1.7 or later, which the cluster is bumped onto. The
portal reads the tenant API through the cluster's Kamaji admin kubeconfig, at the control plane's LoadBalancer
address: a cluster whose API allowlist leaves the portal out cannot be moved until it is added.

1. **Adopt.** The portal reads the cluster's PersistentVolumes of driver `csi.proxmox.sinextra.dev`, those of every
   other cluster of the provider, and the services cluster's own (Kamaji etcd, the registry and DBaaS use the same
   `vm-9999-pvc-` names on the same stores; this needs `list persistentvolumes` in `deploy/mgmt-cluster/rbac.yaml`, so
   apply it again on an existing site before migrating: `make upgrade` does not). A PV's disk enters the gateway's
   registry as the cluster's when that PV is the only one naming it, PVE lists it on one of the cluster's stores, it is
   attached to the cluster's workers and to nothing else, and no registry row holds it. Any other PV is refused with its
   reason: another PV names the disk too (a crafted PV, or a disk passed between clusters), the registry holds it for
   another cluster, another VM has it attached, no worker of the cluster has it attached, it is not on PVE, its name is
   not one proxmox-csi gives a volume, it is on another region or store, or some cluster's PVs could not be read (the
   disk could be theirs). A disk nobody else names is not proof it is the cluster's: a disk left by a deleted cluster or
   by another portal on the same PVE, or a services-cluster disk while its pod restarts, is named by nobody. So a PV whose
   pod is not running (scaled to 0, or no pod at all) is refused until the operator has checked the disk and names the
   PV in `?adoptDetached=<pv>,<pv>`; migrate while the cluster's pods run. A refusal stops the migration with 409 and the
   report; `?force=true` goes on without adopting them, and a pod of a refused PV cannot attach afterwards. `-pvc-` disks
   on the cluster's stores that no PV names, no row holds and no VM has attached are listed as `orphans`, never deleted.
   Adopted disks bill from now on (the PVE sync never counted them before) and are not checked against the project's
   quota.
2. **Switch.** The portal mints the cluster's gateway credential, writes `<id>-csi-gateway`, cuts `<id>-csi-config` down
   to the `csi-proxmox` namespace, and in one Application apply pins the provider's chart with the gateway values.
   CAAPH takes the tenant's controller to 0 replicas and the services-side controller takes over the same leases. Pods
   keep their volumes: their I/O does not pass through the controller. On the lab the switch took about 10 seconds.
3. **Clean up.** It waits up to a minute for the first call of the services-side controller to the gateway: until ArgoCD
   has rolled that out, the old controller attaches and detaches, with the old token. Without a call the answer has
   `switched: true`, both clean-up flags `false` and a `note`, and nothing is taken away: run the same call again once
   the cluster's `<id>-csi-controller` Deployment is Ready on the services cluster. After the call it
   deletes the tenant's `csi-proxmox/proxmox-csi-plugin` Secret (the resource set does not delete what it no longer
   carries), then revokes `csi@pve!<id>`. It then reads the PVs again: one the old controller made after
   the first read is listed in `late`, unadopted, and its pod cannot attach; run the migration again for it. (Before
   v0.17.0 the token was revoked right after the Application apply.) A cluster that is gone or being deleted, also when
   the delete lands during the call or a dry run, is a 404.

Running it again is safe: adopted rows stay, a switched cluster is not switched again, and a Secret or token already gone
counts as done. The cluster keeps its StorageClasses, so storage profiles renamed since do not stop the move or its
clean-up, and the clean-up does not depend on the chart the provider pins by then. Its CAPI token stays.

For an older cluster not yet moved, a disk is named after its PV alone, so the portal cannot tell whose it is: a PVC still
there when the cluster is deleted leaves its disk on the store, unbilled. Delete PVCs first. A cluster created without the gateway (which gets block volumes in place, above) has no proxmox-csi, no CSI token and no
`csi-proxmox` namespace, and `shared-file` is the default StorageClass if it has a dataset. Without a TrueNAS provider on
the project it has no StorageClass at all. A store per project would give real isolation on block volumes. It is not built:
such a store needs a ZFS dataset or RBD namespace per project, and we found no PVE API call that creates one.

**Taking the token back.** Upgrading does nothing to existing clusters made with `csiSharedStores` (or by a version
that always minted the token): they keep the plugin, its StorageClasses and a live token until they are moved or
deleted. A portal with the CSI gateway moves such a cluster onto it, volumes and all ("Moving a cluster onto the CSI
gateway" above). Without the gateway, to take one back, per cluster (`<id>` is the cluster id, `pveum user token list csi@pve` lists them):

1. In the tenant cluster, delete PVCs on those classes and wait for their disks to go. Afterwards the plugin can no longer detach or delete them: a pod that moves answers `proxmox API error 401` on attach, a disk left behind stays on the store unbilled, and a worker replaced while one is attached waits at `WaitingForVolumeDetach`.
2. On a PVE node: `pveum user token remove csi@pve <id>`. This is the step that closes the hole. PVE drops the token's ACLs with it, and a copy left in the tenant cluster is dead.
3. Remove the plugin. This takes chart 0.1.5 or later, because an older chart keeps the plugin with no StorageClass. A cluster from before this setting is on 0.1.4 or older and needs a **Bump** first: with the provider's `chartVersion` at 0.1.5 or later, Bump the cluster on the provider page. Then, on the management cluster:
   ```sh
   kubectl -n argocd patch application <id> --type=json -p '[{"op":"replace","path":"/spec/source/helm/valuesObject/proxmox/csi/storageClasses","value":[]}]'
   kubectl -n pc-<projectId> delete secret <id>-csi-config
   ```
   ArgoCD prunes the plugin's HelmChartProxy, CAAPH uninstalls it and its StorageClasses go, and `shared-file` becomes the default class if the cluster has one. The tenant's `csi-proxmox` namespace and the dead Secret in it stay until the tenant deletes them.

A later delete of the cluster finishes as usual: a token already gone counts as revoked. Keep the `csi@pve` user, even with no token left under it. A release asks PVE to delete that user's token for the cluster, and with the user gone PVE answers 403 to the portal's token. That does not count as revoked, so the release never finishes.

**RWX volumes.** `config.cluster.rwxGiB` gives each new cluster on a project with a TrueNAS provider one NAS dataset
of that size and the `shared-file` StorageClass (csi-driver-nfs, `ReadWriteMany`), the default class unless proxmox-csi
classes are offered. The dataset is an ordinary share of the project named `k8s-<clusterId>`: it bills as a share,
counts against the share quota, can be resized on the Shares page, and its export follows the project's addresses.
PVCs are subdirectories of it named after their PV, so `refquota` caps them together, not one by one, and a new PVC with an old name starts empty. They are mode `0777`, since the NAS squashes root and a non-root pod could not write otherwise. It is destroyed with the cluster, by the sweep after the delete cascade (30 minutes after the cluster was created at the earliest).
For the same reason the CSI controller deletes a PVC's directory as `nobody`: a directory a non-root pod created with mode `755` and filled cannot be removed, the PV stays `Released` with `permission denied` in its events, and its data counts against the `refquota` until the pod's user removes it or the cluster goes. Have such pods use `umask 000`, or empty the volume before deleting the PVC.
Workers reach it over their egress, so the NAS must see them under the project's addresses: no NAT on the way. A subnet
that leaves through its exit node's SNAT, the usual case on EVPN, arrives under a node's address. Where a
NAT cannot be avoided, the TrueNAS provider's `snatSources` keeps its address on the dataset's export, which gives up
isolation between every tenant behind that NAT (see "TrueNAS file shares" in `cloud-integration.md`). The isolation rules
drop tenant traffic to the nodes' management network, so a NAS with only an address there cannot be mounted at all:
`mountHost` must be an address tenants can reach.
Full-tier sites (ceph-csi CephFS) are not built yet.

### Worker firewall

**Status:** Protect passed on a one-worker cluster in the [v0.9.0 lab rounds](releases/v0.9.0.md#verified-on-a-lab).
Two workers, a new or replaced worker, and the provider-wide `config.cluster.workerFirewall` switch were not
verified in those rounds. Leave that switch off until the remaining lab checks pass. Use **Protect** on each
cluster and verify its worker protection before accepting outside tenants; repeat for each new cluster while the
switch stays off.

Without it a worker VM has no Proxmox firewall: CAPMOX clones it with a NIC that carries no `firewall=1` and no
`<vmid>.fw` exists. Every port of a worker (kubelet, NodePorts) is open to the project's networks and a worker can
send with any address of its vnet. Only the cluster isolation rules stand between it and other tenants.

With it a worker gets what a server gets (`pve/firewallsvc.go` `SecureVM`), adapted (`pve/workerfw.go`):

| Setting on the worker VM | Value | Why |
|---|---|---|
| VM firewall `enable`, NIC `firewall` | `1`, `1` on every NIC | PVE filters a NIC only with both, and with the datacenter firewall on |
| `policy_in` | `DROP` | default-deny inbound; the security group below opens what is needed |
| `policy_out` | `ACCEPT` | egress stays open, as for a server that is not set to `deny`: a worker opens every connection to its control plane itself, and the outbound filter is refused on a worker |
| `macfilter` | `1` | a worker sends with its NIC's MAC only. MetalLB layer 2 answers ARP with that MAC, so it passes |
| `ipfilter`, set `ipfilter-net0` | `1`; the cluster's 16 worker and 8 MetalLB addresses | see "IP filter" below |
| `dhcp` | `0` | CAPMOX gives static addresses |
| VM rules | one reference to the cluster's security group | nothing else is added, nothing a template brought is removed |

**The cluster's security group.** One ordinary security group of the project per cluster, display name
`k8s-<clusterId>`, made by the portal. It is also the switch: a cluster whose group exists is protected. Tenants see
it under Network → Security groups and on the cluster page, and may change its rules; removing a rule the cluster
needs breaks the cluster. A group that exists is never rewritten. What a tenant cannot do with it:

- create a group whose name starts with `k8s-` (400);
- delete the group of a cluster the project has (409; it goes with the cluster);
- attach a group named `k8s-…` to a server, by the attach action or at create (409): the cluster's release and
  **Remove the worker firewall** delete the group, and the server would lose those openings;
- attach any group to a worker row, or detach the cluster's group from it (409 *This server is a worker node of a
  Kubernetes cluster…*): another group would open the worker, or stay behind on a VM that CAPMOX replaces.

**A group named `k8s-…` from before 0.9.0.** The names were free in 0.8.x. Such a group is a cluster's only when the
rest of its name is the id of a Kubernetes cluster the same project has; the sync and the delete refusal look at
nothing else. So a tenant's `k8s-ingress` switches nothing on, keeps its rules and its servers, can be detached and
deleted, and can no longer be attached to another server (the 409 above goes by the name alone). A group a tenant
attached to a worker row under 0.8.x can be detached from it. If a tenant's old group has exactly the name
`k8s-<id of one of their clusters>`, it is that cluster's group: the first sync after the upgrade puts the firewall
on that cluster's workers with the tenant's rules. A cluster id ends in eight random hex digits, so this needs a
tenant who named a group after their cluster on purpose; look for such groups before the upgrade if in doubt.

What the group holds when it is made. Every rule is an inbound ACCEPT. "Workers" is the cluster's 16 reserved worker
addresses as the fewest CIDRs; "pool" is the Proxmox provider's `network.cidrPool`, of which the isolation rules
already drop every other tenant's part.

| # | Protocol, port | Source | Destination | For | Read from |
|---|---|---|---|---|---|
| 1 | UDP 8472 | workers | | Cilium VXLAN: all pod-to-pod traffic between nodes | chart `addons.yaml`: `routingMode: tunnel`, `tunnelProtocol: vxlan`; Cilium's default VXLAN port |
| 2 | TCP 4240 | workers | | Cilium health checks between nodes | Cilium system requirements (`cilium-health`) |
| 3 | ICMP | workers | | Cilium health pings | same |
| 4 | TCP 10250 | workers | | kubelet: `logs`, `exec` and metrics arrive from the konnectivity agent or metrics-server on another worker | see "Control plane" below |
| 5 | TCP 7946, UDP 7946 | workers | | MetalLB speakers' memberlist | MetalLB layer 2 (`speaker`), chart: MetalLB in every cluster |
| 6 | any | any | the 8 MetalLB addresses | LoadBalancer Services | chart: pool `tenant` = `proxmox.metallb.addresses` |
| 7 | TCP and UDP 30000 to 32767 | pool | | NodePort Services and `healthCheckNodePort`, from the project's own networks | Kubernetes default `--service-node-port-range` |

Not opened: the kubelet (10250) from anything but the cluster's workers, SSH, and every other port. A tenant who runs
a `hostNetwork` service that other nodes or servers must reach (a node exporter on 9100, for example) adds a rule for
it. Rules 1 to 5 are the same ports the sandbox workers' firewall opens between workers (`pve/sandboxfw.go`), which
runs on a lab with the same chart; rules 6 and 7 are new here.

**Control plane.** Nothing is opened from the control plane, because it never opens a connection to a worker. A
tenant control plane is Kamaji pods on the platform cluster. The kubelet and kube-proxy connect to the API address
(6443), and the konnectivity agent on each worker dials the konnectivity server (8132) and keeps that connection: the
API server's calls to kubelets, pods and webhooks come back through it. All of that is egress from the worker, which
is open, and PVE's firewall is stateful, so replies need no rule. The agent that carries a call may sit on another
worker than the kubelet it calls, which is rule 4. This is read from the sandbox pass (`sandboxfw.go`: "exec and logs
ride konnectivity, so nothing comes in for them") and Kamaji's defaults, not measured on a tenant cluster.

**IP filter.** `proxmox-firewall` applies the set to ARP as well as IP: a frame leaves only when its source address
(or ARP sender address) is in the set, and an ARP request comes in only when the address it asks for is in the set.
MetalLB layer 2 makes whichever worker holds a Service answer ARP for that Service's address, so **the cluster's
MetalLB addresses must be in every worker's set, or LoadBalancer Services stop answering.** They are: the set is the
cluster's whole reservation (`k8s:<clusterId>` in the address store), 16 worker addresses and 8 MetalLB addresses. So
a worker can send as another worker of its own cluster, or as one of its MetalLB addresses, and as nothing else on
the vnet (one exception: a tenant who attaches a public network to a worker row has `ipfilter-net0` rewritten by that
action, `cloud_network_pve.go`, until the next sync puts the cluster's set back). It is not pinned to its own /32 as a server is: the portal does not hand a worker its address (CAPMOX's
address pool does), and the Node object, which names it, is the tenant's to write. Pod traffic is not affected: with
VXLAN the outer source is the node address and traffic leaving the cluster is masqueraded to it.

**How the firewall gets onto a worker.** CAPMOX has no field for the NIC flag: the function that builds a machine's
NIC string takes model, bridge, MAC, MTU and VLAN tag and has no `firewall` parameter (read in its source,
`internal/service/vmservice/utils.go`; it rewrites `net0` only while the machine is being cloned and is not running).
So the chart cannot ask for it and no chart change is part of this. The portal writes it after the clone, as it does for sandbox workers:

1. The provider sync (every 15 minutes, `syncjob` → `project.ReconcileWorkerFirewalls`) looks for security groups
   named `k8s-<clusterId>` whose project has that cluster and, for each, at the project pool's VMs tagged
   `pc-k8s-<clusterId>`.
2. A worker that is **running** is brought in: IP filter set, group reference, options, and last `firewall=1` on the
   NIC. Until that flag is on PVE applies none of the rest, so a running worker is never filtered by half a firewall.
   A worker that is not running yet is left for the next pass, because CAPMOX rewrites `net0` until the first start.
3. A cluster without reserved addresses in the store is skipped: an empty filter would cut every worker off.

**The window.** A new or replaced worker therefore runs without the firewall from its first boot until the next
provider sync: up to 15 minutes, as open as every worker is today. It cannot be closed from the chart (no CAPMOX
field) and the portal is not told when CAPMOX starts a VM. A provider sync started by hand closes it at once.

**New clusters** (`config.cluster.workerFirewall: true` on the Kubernetes provider): the create makes the group
before the Application, and the sync brings each worker in as above. Not with `sharedWorkers`. Set it through the API
like `rwxGiB` (the form keeps keys it has no field for).

**Existing clusters are never changed by an upgrade or a sync.** The operator protects one cluster at a time:
**System → Cloud providers → the Kubernetes provider → Managed clusters → Firewall → Protect this cluster's workers**,
or

```sh
curl -s -X POST -H "$AUTH" "$API/admin/service/<kubernetesProviderId>/k8s-clusters/<clusterId>/worker-firewall"
curl -s        -H "$AUTH" "$API/admin/service/<kubernetesProviderId>/k8s-clusters/<clusterId>/worker-firewall"   # state, writes nothing
curl -s -X DELETE -H "$AUTH" "$API/admin/service/<kubernetesProviderId>/k8s-clusters/<clusterId>/worker-firewall" # take it off
```

Protect does this, in order:

1. Refuses, having written nothing, when the datacenter firewall is off, when the cluster has no reserved addresses in
   the store, when a MetalLB address in the cluster's values is not one of them, or when any Node reports an
   `InternalIP` that is not one of the reserved worker addresses (the filter would cut that node off).
2. Makes the group, then writes the firewall on every running worker.
3. Waits 15 seconds for the nodes' firewall to load, then watches for up to 40 seconds that every Node that was Ready
   renews its Lease in `kube-node-lease` (a kubelet does every 10 seconds; the node controller reads the same Lease to
   call a node Ready).
4. If a write failed or a Lease did not move, it switches the VM firewall off on every worker (`enable=0`, which
   stops all filtering), deletes the group and answers 409 with what happened. The request takes up to a minute.

**A Protect that is cut short.** The request runs for 55 seconds plus the Proxmox calls. A proxy in front of the API
with a shorter timeout (60 seconds is a common default) answers an error while the action goes on to its end: open
the dialog again, or `GET` the state, to see how it ended. If the API process itself stops during the watch, nothing
finishes it: the group and the firewall stay, unverified, and no later sync or Protect takes them off (a second
Protect sees a protected cluster and never goes back). The same holds when the way back in step 4 failed; the 409
says so. In both cases look at the nodes, and use **Remove the worker firewall** if one is not Ready.

Protect, Remove and the sync's pass run one at a time (a lock in the API process), so a sync cannot write on a worker
while a Protect is going back. With more than one API replica that lock does not reach the other replicas; the
Docker Compose install runs one.

**Remove** switches the VM firewall off on every worker (`enable=0`), takes the group reference off each and deletes
the group. It refuses with 409, having written nothing, when a worker VM is on a Proxmox node that is down (its
firewall cannot be written, and it would come back dropping everything with a reference to a group that is gone:
remove the firewall when the node is back or the worker has been replaced), and when another server of the project
references the group (possible only for a group from before 0.9.0; detach it there first). A write that fails
part-way leaves the group, so the cluster stays protected and the next sync puts the firewall back on every worker:
run Remove again.

What the watch proves and what it does not: it proves each worker still reaches its API server with its own address
through the filter, which is what keeps a Node Ready. It does not prove traffic between pods on different nodes or to
LoadBalancer addresses; check a workload after protecting, and use **Remove the worker firewall** if something is
wrong. On a cluster that is already protected, Protect only brings in workers that are not yet behind the firewall
and never takes the firewall off the others.

**Delete.** The cluster's release deletes the group after the workers are gone. A group that a server of the project
still references is left to the tenant as an ordinary group. A group delete that Proxmox refuses does not hold back
the cluster's token and addresses: those are released, and the release is run again for the group.

**Lab checks** (PVE 9.2 with `proxmox-firewall`). The [v0.9.0 lab rounds](releases/v0.9.0.md#verified-on-a-lab)
covered Protect on one worker: it stayed Ready, the kubelet port closed from a second tenant machine, and
NodePort and LoadBalancer still answered. Remove and cluster deletion cleaned up the rules. The remaining checks
include repeating those traffic checks across two or more workers:

1. Protect a running cluster with a workload under a `curl` loop from another pod and from outside: seconds lost while
   `firewall=1` is set on a live NIC and while the firewall first loads, with connections that were open before.
2. From a second VM on the tenant network: kubelet port 10250 of a worker is closed; a NodePort and a LoadBalancer
   address answer.
3. A worker cannot send with an address outside the cluster's reservation (`arping`/`hping` with a spoofed source).
4. A LoadBalancer Service keeps answering after its address moves to another worker (drain the announcing node).
5. `kubectl logs`, `exec`, `top` (metrics-server) and an admission webhook on another node than its caller work.
6. Replace a worker (scale down by one and up): the new VM gets the firewall at the next sync and the cluster stays
   Ready; measure the window.
7. `workerFirewall: true`, new cluster: it reaches Ready with every add-on, and the group exists before the first VM.
8. Does CAPMOX keep `firewall=1` on `net0` over its own reconciles of a running machine, and how long does the
   node's firewall take to pick up a new VM firewall (the 15 seconds above are a guess)?
9. Remove: traffic that was dropped passes again at once.
10. What PVE answers to the delete of a security group that a VM's firewall still references, and what
    `proxmox-firewall` does with a reference to a group that is gone. The code avoids both (it refuses the attach and
    checks before it deletes); the answer says how bad a miss would be.

**A create that fails.** Quota is checked first, so a create over it takes nothing. The marker secret is written before the create takes anything else. A failure releases the addresses, tokens and dataset at once, and if that release fails too (NAS or PVE down), the marker stays and the sweep retries it after the grace window. A release only reaches the NAS named by the cluster's share row, so a broken NAS holding nothing of the cluster blocks nothing. The exception is a cluster on a shared worker pool: its addresses are on every export of the project, so they stay reserved until the NAS takes them off.

**`sharedWorkers`.** For a site that will not give the portal token the right to mint tokens,
`config.cluster.sharedWorkers` (`pool`, `bridge`, `gateway`, `prefix`, `first`, `last`, `capiTokenId`, `csiTokenId`;
`secret.sharedCapiSecret`, `secret.sharedCsiSecret`) puts every cluster on one operator-run pool, network and
credential. **Tenants then share a network and a CSI token any of them can read, and workers neither sync nor bill.**
Their proxmox-csi runs in the tenant with that token and calls the PVE API at `pveApiUrl` (else the Proxmox provider's
`apiUrl`), so the shared bridge must reach it. Lab and evaluation only.

**CAPMOX pitfalls found on PVE 9.2.**

- `not authorized to access endpoint` (upstream issue #513): a manager-level credential
  (`capmox-manager-credentials`, `PROXMOX_URL`) **silently wins over every `ProxmoxCluster.credentialsRef`**
  (`pkg/scope/cluster.go`), so clones run under a token that was never meant for them. Keep the manager
  credential empty: `clusterctl init` with `PROXMOX_URL=""`.
- `no pid returned from agent exec command`: reading cloud-init's status needs `VM.GuestAgent.Unrestricted` on PVE 9,
  which is root in every guest of the pool. The chart sets `checks.skipCloudInitStatus`; the Node joining is the signal.
- A machine whose clone was in flight across a CAPMOX restart can end up "ready" while stopped and unconfigured. Delete
  the Machine and CAPI replaces it.
