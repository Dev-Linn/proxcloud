# 9. Managed-services platform: two provisioning paths, one lifecycle

## Status

Accepted, as amended on 2026-11-15 (owner decisions of 2026-11-14 and 2026-11-15),
2026-12-18 (the owner decision of 2026-12-04 behind
[A11](#a11-optional-stateful-platform-components)) and 2026-12-22 (the owner decisions of
2026-12-21 behind [A12](#a12-database-engines-as-optional-platform-components)), with
[A13](#a13-machine-groups-that-autoscale) for the machine counts.
The review that merges the amendments is the owner's sign-off. The platform ships since
v0.8.0 (`docs/managed-services.md`); not every rule in the Decision is implemented yet,
and [A11](#a11-optional-stateful-platform-components) and
[A12](#a12-database-engines-as-optional-platform-components) state which of their rules
are enforced in this build.

The Decision below is the proposal of 2026-11-14, kept as written. Where an amendment
changes a section, the section ends with a note, and
[Amendments (2026-11-15)](#amendments-2026-11-15) holds the decision in force, with the
later [Amendments (2026-12-18)](#amendments-2026-12-18) and
[Amendments (2026-12-22)](#amendments-2026-12-22) on top of it.

## Context

The portal alone (API, consoles, Keycloak, PostgreSQL) now installs with one command on a
single Docker host (`deploy/compose`). Managed Kubernetes, managed databases and sandboxes
need more: a Cluster API management cluster, one or more Kubernetes clusters on Proxmox
VMs, and the operators that run on them (Kamaji, CloudNativePG, MetalLB, proxmox-csi, the
sandbox stack).

Today only the Ansible installer builds that platform (`make install`, mode `split`,
stages 50 to 60). It works, but an operator who started from the one-host install has no
way to add managed services without the installer, and there is no defined answer to
these questions:

- Which versions of the platform components belong to a ProxCloud release?
- How is an upgrade ordered, checked and rolled back?
- What may a patch release change, and what needs a minor release?
- How do a site built by the installer and a site built from the portal stay the same
  thing to operate?

## Decision

### Two provisioning paths that converge

Both paths stay supported.

- **Installer path.** The operator provisions from a workstation with `make install`. It
  fits high-availability and larger sites.
- **In-platform path.** The operator presses "Enable managed services" in the operator
  console. A durable job in the portal provisions the platform.

Only the bootstrap differs: who creates the first VM and the first cluster. From the
moment ArgoCD runs and its Applications are applied, both paths share one specification
and one implementation:

- Both read the same platform bill of materials (below).
- Both end by installing the same ArgoCD Applications from the same pinned charts with
  the same values schema. Neither applies a chart outside ArgoCD after bootstrap.
- Both write a `PlatformInstallation` record in the portal: BOM version, the version of
  every component, cluster endpoints, node groups, and which path provisioned it.
- A site built by the installer shows the same status and upgrade screen in the console.
  A site built from the portal can be upgraded with `make upgrade`. The button and the
  make target run the same ordered plan and the same preflight.

*Amended: sites built before this lifecycle stay observe-only
([A9](#a9-existing-installer-sites-stay-observe-only)).*

### Seed cluster

A single k3s VM is the long-lived management cluster ("seed"). It runs Cluster API, the
Proxmox provider (CAPMOX) and ArgoCD, and no tenant workload. It creates and manages one
or more workload clusters. Each workload cluster's autoscaler asks the seed to scale its
node groups.

The seed's etcd is snapshotted to the NAS on a schedule. If the seed is lost, the workload
clusters keep running but cannot scale, repair nodes or upgrade until the seed is restored
on a fresh VM from the node template.

*Amended: the seed's image and pool ([A2](#a2-seed-vm-from-a-native-template-in-its-own-pool)),
its ArgoCD and cert-manager ([A4](#a4-seed-argocd-and-cert-manager)), which Cluster API
manages what ([A5](#a5-the-workload-cluster-keeps-its-own-argocd-and-tenant-cluster-api)),
its backup and restore ([A7](#a7-seed-backup-by-a-pve-backup-job)).*

### Cluster layout is the operator's choice

The operator chooses one of:

- **Shared:** one workload cluster with a node group per service (`system`, `kamaji`,
  `dbaas`, `sandbox`). Each group is its own MachineDeployment with labels and taints, and
  each service is pinned to its group.
- **Separate:** one workload cluster per service.

*Amended: the first milestone builds the shared layout without a `sandbox` group, and the
sandbox's shape is open until the third milestone
([Scope of the first milestone](#scope-of-the-first-milestone),
[open points](#open-points-for-the-implementation)).*

### One version source: the platform BOM

Every ProxCloud release ships `platform-bom.yaml`. It lists the exact version of every
component, never a range or `latest`:

- k3s, cert-manager, Cluster API core and kubeadm providers, CAPMOX, ArgoCD;
- the workload cluster's Kubernetes version and the published node template digest;
- Kamaji, CloudNativePG and the other database operators, MetalLB, proxmox-csi, the
  sandbox charts, the sandbox registry;
- each chart pinned by OCI digest.

The installer's `versions.yml` is generated from this file, or a test keeps the two equal.

A component version changes only through a ProxCloud release. The release is tested end to
end on a lab before its tag is pushed.

*Amended: digests of charts in HTTP repositories, verification by CI, development BOMs
([A6](#a6-chart-digests-verified-by-ci-until-a-mirror-exists)); a `feature` names one of a
closed list (`sandbox`, `objectstore`, and since 2026-12-22 `db-mariadb`, `db-mysql`,
`db-valkey`), and `BOM.Validate` checks the placement, chart source and `stateful` flag of
each feature's components
([A11](#a11-optional-stateful-platform-components),
[A12](#a12-database-engines-as-optional-platform-components)).*

### Delivery: Helm through ArgoCD

Every component is an ArgoCD `Application` whose source is the pinned OCI Helm chart. The
values come from Secrets and ConfigMaps that the provisioning path writes, so no Git
repository is needed.

- Stateless components sync automatically and self-heal.
- Stateful components (database clusters, Kamaji datastores, CSI) are never pruned
  automatically and sync in explicit waves.

*Amended: values inline ([A1](#a1-helm-values-inline)), the Cluster API providers
([A3](#a3-cluster-api-providers-by-a-clusterctl-job)), the seed's ArgoCD
([A4](#a4-seed-argocd-and-cert-manager)). A component with `stateful: true` is applied with
prune off; the flag is how a component says so
([A11](#a11-optional-stateful-platform-components)).*

### Upgrade

1. A new ProxCloud release is deployed. The portal compares its BOM with the installed one
   and shows the component differences.
2. A preflight job must pass before anything changes:
   - each component's allowed upgrade paths (no skipped versions);
   - deprecated or removed APIs still in use, checked against the target versions;
   - the Cluster API contract;
   - fresh backups;
   - cluster health.
3. The upgrade runs in ordered waves, each gated on health, with pause and resume:
   cert-manager, Cluster API core, CAPMOX, ArgoCD, the workload cluster's Kubernetes
   version (rolling), then the operators.
4. Stateless components can be rolled back to the previous BOM. Stateful operators and
   Kubernetes itself are forward-only, as upstream; the preflight and the backups protect
   them.

*Amended: the order of step 3 ([A10](#a10-upgrade-order-is-the-boms-wave-order)).*

### Compatibility rules

- A **patch** release may change component patch versions only: no CRD storage-version
  change, no Kubernetes minor, no operator minor.
- A **minor** release may change component minors, and the workload cluster's Kubernetes
  version by one minor.
- A breaking component change (a CRD removal, a Cluster API contract change, a datastore
  migration) needs an explicit migration step in its BOM entry and a lab upgrade test from
  the previous minor.
- The portal supports the platform BOM of its own minor and the one before. The portal is
  always upgraded first and the platform after.

### Tenant resources

Tenant Kubernetes clusters and database instances are upgraded by their owners from the
portal, within the versions the BOM's operators support. A platform upgrade never changes
a tenant cluster's Kubernetes version or a database's major version.

## Consequences

- An operator can start with the one-host install and add managed services from the
  console, without the installer.
- The provisioning logic of installer stages 50 to 60 has to exist a second time, in the
  portal's job. The shared specification (BOM, Application set, upgrade plan, preflight)
  limits the duplication to the bootstrap.
- ArgoCD becomes a required component of every managed-services site.
- Every component bump needs a ProxCloud release, including security patches of a single
  operator. Patch releases have to stay cheap.
- The seed is a single VM. Losing it stops scaling and repair until it is restored, so its
  backup and restore need a tested runbook.
- Supporting two platform versions per portal minor adds test combinations.

*Amended: [Consequences of the amendments](#consequences-of-the-amendments).*

## Amendments (2026-11-15)

The owner decided these on 2026-11-14 and 2026-11-15, or they follow from those decisions,
after the design of the in-platform path ("P3: Enable managed services") was checked
against the code. Each amendment says
what changes in the Decision and why. Everything else above stands.

### A1. Helm values inline

**Change.** An Application carries its non-secret Helm values inline
(`spec.source.helm.valuesObject`). Secret values never appear in an Application: the
provisioning path writes them into a Secret, and the chart refers to that Secret by name.
This replaces "the values come from Secrets and ConfigMaps that the provisioning path
writes".

**Why.** ArgoCD has no Helm values source that reads a Secret or a ConfigMap. Its sources
are inline values and values files in the chart or in a Git repository, and a Git
repository is ruled out. The Kubernetes and Databases providers already build their
Applications this way (`kamaji.BuildApplication`, `dbaas.BuildApplication`), so tenant and
platform Applications have one shape.

### A2. Seed VM from a native template in its own pool

**Change.** A seed the portal builds (`seed.mode: vm`) is a full clone of the published
native OS image (`proxcloud-vm-ubuntu-2604`), not of the Kubernetes node template. The BOM
pins the image by digest, and the portal imports it through Template updates like a node
image. The VM lives in a new pool, `proxcloud-seed`, and is created with the platform's
CAPI token `capmox@pve!capi`. The portal token and `csi@pve` have NoAccess on that pool.
The workload clusters' VMs stay in `proxcloud-system`, where the installer puts them. This
replaces "restored on a fresh VM from the node template" and the open point's "cloud-init
from the published node template".

On the installer path the seed is the mgmt k3s VM that stage 25 clones from a vendor base
template into `proxcloud-system` (`pc.pve.system_pool`). It stays there when the installer
provisions through the portal's API in the second milestone (`seed.mode: existing`), and
`csi@pve!csi` holds `ProxCloudCSI` there, `VM.Config.Disk` included. The pool fence does
not apply to installer seeds until they are moved into `proxcloud-seed`, which the design
leaves to adoption (design §6).

**Why.** The native image is 6 GiB against 20 GiB and carries no kubeadm or kubelet units
next to k3s's own. The seed holds admin rights over every platform cluster, so it must be
out of reach of the workload's CSI token, which needs `VM.Config.Disk` on
`proxcloud-system` and which the providers' service account on the workload can read. A
pool of its own keeps that token off the seed's VM: it cannot read or change the VM's
configuration. Creating the seed with the portal token would need rights for that token on
the pool, `VM.GuestAgent.Unrestricted` among them, which would give the portal root on the
seed.

**Limit.** The pool fences the seed's VM, not its disk. The disk is a volume on the boot
store, which is also the store of the `std` StorageClass, and `csi@pve!csi` keeps
`ProxCloudCSI` on `/storage/<boot>`. That role holds `Datastore.Allocate`, and PVE's
volume check accepts any volume on a store for a principal with `Datastore.Allocate` there,
whoever owns the volume; that is how proxmox-csi attaches its `vm-9999-pvc-*` volumes
(`docs/proxmox-permissions.md`: it "opens every disk on it"). Whoever holds the CSI token
can therefore attach the seed's disk to a workload VM and read the k3s datastore, the
server CA key, the secrets-encryption key, the CAPI token and the portal's service-account
token. The first milestone accepts this ([A8](#a8-risks-accepted-for-the-first-milestone)).
The fix is a boot store for the seed, and a backup store for its backups
([A7](#a7-seed-backup-by-a-pve-backup-job)), where `csi@pve` holds nothing.

### A3. Cluster API providers by a clusterctl Job

**Change.** On the seed and on each workload cluster, the Cluster API providers are
installed by a `clusterctl` Job, run as an ArgoCD Sync hook of a new pinned chart of ours,
`proxcloud-platform`. Its image, `proxcloud-clusterctl`, is built by GitHub Actions with
clusterctl and kubectl built from upstream source pinned by sha256 and the provider
manifests of the BOM baked in as a local repository; the BOM pins the image by digest. The Job installs only the providers
that are missing, does nothing when the installed set equals the BOM, and refuses when an
installed provider has another version: provider upgrades come with the upgrade run.

**Why.** It is the tool and the provider inventory installer sites already have
(`clusterctl init` in stage 50), so both paths stay one thing to operate. The image digest
pins every provider manifest, and nothing calls GitHub at run time. The
cluster-api-operator would add a component and an inventory that installer sites do not
have.

### A4. Seed ArgoCD and cert-manager

**Change.** The seed's ArgoCD is the one component installed outside an Application,
because it is what applies them: a k3s `HelmChart` resource that the portal creates through
the Kubernetes API, never a file in the k3s manifests directory. cert-manager on the seed is
an Application pinned by the BOM, in the shape installer stage 40 uses today, and runs
before the Cluster API Job. Stage 40 moves its HelmChart from the manifests directory to the
API when the installer converges, so both paths own the seed's ArgoCD and cert-manager the
same way.

**Why.** k3s re-applies every file in its manifests directory at each start, which would
undo an upgrade made through the API. cert-manager is a Cluster API prerequisite; as an
Application the BOM pins and upgrades it like every other component, and `clusterctl` does
not install its own when one exists.

### A5. The workload cluster keeps its own ArgoCD and tenant Cluster API

**Change.** The seed's Cluster API manages the platform's workload clusters only. A
workload cluster that runs Kamaji or the database operators has its own ArgoCD and its own
Cluster API (core, kubeadm bootstrap, the Kamaji control plane, CAPMOX, IPAM and the Helm
add-on provider), as the services cluster of an installer site has today. Tenant Kubernetes
clusters and databases are Applications of that ArgoCD and Cluster API objects of that
cluster. The seed's ArgoCD installs the platform components into the workload cluster; the
seed itself runs Cluster API, CAPMOX, ArgoCD and cert-manager, and nothing of a tenant.

**Why.** The Kubernetes and Databases providers (`internal/cloud/kamaji`,
`internal/cloud/dbaas`) create tenant Applications and Cluster API objects in the cluster
they are registered with, next to Kamaji and CloudNativePG. Keeping that keeps where the
providers create tenant objects, and their registration model (one provider row per
service, as installer stage 60 writes it), unchanged. The providers gain configuration for
node-group placement and the database egress fence, and the registered bodies carry it
(design §4.2 and §4.4). Tenant objects never reach the seed, so its set of components
stays small and fixed, and a lost seed does not stop tenant clusters from scaling or
repairing.

### A6. Chart digests verified by CI until a mirror exists

**Change.** The BOM records an exact version and a digest for every chart: for a chart in
an OCI registry its manifest digest, for a chart in an HTTP Helm repository the `digest` of
that version in the repository's `index.yaml`. ArgoCD still pulls by version. A GitHub
Actions job (`bom-verify`) pulls every chart and image of the BOM anonymously at every BOM
change and at the release tag, and fails on any difference. A version that is not exact
(Kamaji's `0.0.0+latest`) or a digest not yet known (`pending`) is allowed only in a BOM
whose release ends in `-dev`; the release gate on the tag refuses both. Our packages
`proxmox-kamaji-cluster`, `database-cluster`, `proxcloud-platform` and
`proxcloud-clusterctl` are, like everything public, built and published by GitHub Actions
only. Since 2026-11-16 all four are published and public on GHCR (`bom-verify` reads them
anonymously), so pulls need no credentials. This replaces "each
chart pinned by OCI digest" and qualifies "never a range or `latest`" for development
BOMs.

**Why.** The installer pulls cilium, cert-manager, MetalLB, CloudNativePG and Kamaji from
HTTP Helm repositories (`services-platform.sh`), which serve no OCI digest. That is the
installer's choice, not always an upstream limit: cert-manager's install guide calls its
OCI chart, `oci://quay.io/jetstack/charts/cert-manager`, the source of truth and its HTTP
repository a legacy one that updates hours later. Wherever upstream publishes a chart in an
OCI registry, the BOM may take it from there and record its manifest digest. The installer
installs Kamaji as chart `0.0.0+latest`, pinned by image tag only. ArgoCD's target revision
for a chart is a version, and the portal cannot look up third-party digests
(`internal/templateupdates` talks only to our GHCR organisation). Until a mirror under our
GHCR organisation serves the checked charts, a chart changed upstream behind the same
version is caught by CI, not at pull time; that gap is stated, not hidden. The flow that
publishes that mirror, `ghcr.io/mutex-solutions/charts-mirror`, exists since 2026-11-16
(`docs/ci-release.md`, "Chart mirror"), and since its first publication that day the BOM
takes all nine third-party charts from it at an exact version and manifest digest, Kamaji
included. ArgoCD still pulls by version, so a version replaced in the mirror is caught by
CI, not at pull time.

### A7. Seed backup by a PVE backup job

**Change.** The seed is backed up as a whole VM by a Proxmox VE backup job to the site's
backup storage. The console prints the one root command that creates the job and says
that it cannot see whether a job exists. *(Corrected on 2026-11-17: this said "and shows
attention until a backup job covers the seed"; the page reads no backup jobs from Proxmox,
so it shows no attention for a missing one.)* Restoring the seed means restoring that VM
backup, over the same VMID, after the protection the seed carries is taken off: Proxmox
refuses a restore over a protected VM (seen on a lab on 2026-11-17; the restore itself has
not been run). This replaces "the seed's etcd is snapshotted to the NAS on a schedule" and
"restored on a fresh VM from the node template".

**Why.** k3s sends etcd snapshots off the VM only to S3-compatible storage, which would make
an object store a prerequisite of managed services. A VM backup keeps the k3s token, the
server CA, the datastore and the Cluster API state together, so a restored seed answers
with the certificate the portal pins. Creating a backup job needs `Sys.Modify` on `/`
together with backup rights on the seed: the CAPI and CSI tokens hold no `Sys.Modify`, and
the portal token holds nothing on the seed's pool, so the operator runs the command as
root. etcd snapshots to an object store can follow if a site needs them.

### A8. Risks accepted for the first milestone

**Change.** Managed Kubernetes keeps `ProxCloudKubeMint` (`Permissions.Modify`) for the
portal token on `/storage`, `/sdn/zones` and `/nodes`, and `ProxCloudKubeToken`
(`User.Modify`) on `/access/groups/proxcloud-kube`, a group that holds `capmox@pve` and
`csi@pve` and no one else. *(Corrected on 2026-11-16: this said `ProxCloudKubeMint`
(`User.Modify Permissions.Modify`) on `/access/groups`, `/pool`, `/storage`, `/sdn/zones`
and `/nodes`; see "Correction" below.)*
The portal token itself has NoAccess on both platform pools. As accepted on 2026-11-15, a
stolen portal token could grant a role on `/pool` to a principal it can mint a token for,
and that grant reached the platform pools for every principal without a row of its own
there *(no longer possible: the `/pool` row is gone, see "Correction")*. The first milestone
narrows this: the token rows of `capmox@pve!capi` are narrowed from `/pool` to the two
platform pools, those of `csi@pve!csi` from `/pool` and `/storage` to
`/pool/proxcloud-system` and `/storage/<boot>`, and `capmox@pve` and `csi@pve` get explicit
user rows on the platform pools (in PVE the more specific path wins). The rest is accepted
for the first milestone. The lab measures which principals a stolen token could still
raise, and whether PVE lets it mint a token for `root@pam`, and
`docs/proxmox-permissions.md` records the result.

The `csi@pve!csi` row on `/storage/<boot>` keeps `Datastore.Allocate` on the store that
holds the seed's disk, so the CSI token can reach that disk
([A2](#a2-seed-vm-from-a-native-template-in-its-own-pool), "Limit"). That is accepted for
the first milestone too.

**Correction (2026-11-16).** The risk accepted above was described as a role on `/pool`
for "a principal it can mint a token for". The grant reached further than that sentence
says. PVE takes `User.Modify` on `/access/groups` itself for every user of the cluster,
whatever its groups, and only on `/access/groups/<group>` for the members of one group
(`PVE::RPCEnvironment`, the `userid-group` check). The lab drill of 2026-11-16
(`pve-manager/9.2.26`) confirmed it: with the grant as written here the portal token
created an API token for `root@pam` (`POST /access/users/root@pam/token/…`, HTTP 200),
privilege separated and without an ACL row, and the same for `capmox@pve` and
`proxcloud@pve`. A token without privilege separation, which for `root@pam` is full root,
was not tried; by the PVE source the same grant allowed it before `libpve-access-control`
9.2.1 (2026-11-13) and is refused from that version on. Minting for `root@pam` was neither
described nor accepted here, so the owner decided on 2026-11-16 to close it before the
release:

- `User.Modify` moves to its own role on `/access/groups/proxcloud-kube`. The portal token
  creates and deletes tokens for `capmox@pve` and `csi@pve` only; for `root@pam`, its own
  user and every other user PVE answers 403, and it cannot add a user to the group.
- `ProxCloudKubeMint` loses `User.Modify`, and its row under `/access` is gone, so the
  token holds no `Permissions.Modify` there.
- The setup script and installer stage 10 remove exactly the rows the earlier versions
  wrote on `/access/groups`; the preflight (`mint-scope`), the connection test and stage 10
  report a site that still holds them.

- `ProxCloudKubeMint` also leaves `/pool` (same day, from the review of the change above).
  The product writes two rows on pools, `ProxCloudCAPI` on the tenant pool and
  `PVETemplateUser` on `pc-templates`, and PVE accepts those from a caller with
  `Pool.Allocate` that holds the role's privileges on that pool itself, which
  `ProxCloudPlatform` on `/pool` gives the portal. `Permissions.Modify` on `/pool` only
  served a stolen token: any role on `/pool` itself, for any principal, and through it
  `ProxCloudCAPI` on both platform pools for a token minted under `capmox@pve`. That path,
  accepted above, is closed on nodes with `libpve-access-control` 9.2.1 or later, which
  managed Kubernetes now requires: before that version a token without privilege separation
  for `capmox@pve` reaches the same pools through the group grant.
- A second portal token on the same cluster keeps working while the grant moves: the role
  loses `User.Modify` only when no other principal holds it on `/access/groups`, and the
  script and stage 10 name the ones that do.

What stays accepted for the first milestone: `Permissions.Modify` on `/storage`,
`/sdn/zones` and `/nodes`, with which a stolen portal token writes any role there for
itself or for any other principal (on `/storage` that is `Datastore.Allocate` on the boot
store and so every disk on it, the seed's included), and the power to delete or expire the
tokens of `capmox@pve` and `csi@pve` and to disable those two users. Neither the grant on
the group nor a cluster create without the `/pool` row has run on a lab yet;
`docs/proxmox-permissions.md` has the drill results and the re-drill that is still to run.

**Why.** The structural fix as first written, scoping the mint grant to a parent pool of
the tenant pools (nested pools in PVE), renames every tenant pool and is a change of its
own *(not needed for pools any more: the 2026-11-16 correction removes the `/pool` row
without it; the rows on `/storage`, `/sdn/zones` and `/nodes` have no such way out)*. Sites whose
tenant workers run in the shared mode (`kamaji.ClusterDefaults.Shared`) need no mint grant
at all. `docs/proxmox-permissions.md` already says that a stolen portal token can grant
itself anything on those paths; this amendment makes the acceptance explicit and bounds it
to the first milestone. The workload's proxmox-csi needs `Datastore.Allocate` on the store
of the `std` StorageClass to attach its volumes, and the first milestone has one boot store
for the platform (design §8.5). A store of the seed's own is a change of its own.

### A9. Existing installer sites stay observe-only

**Change.** Sites the installer built before this lifecycle existed are recorded in the
portal with their versions and shown in the console, but they are not upgraded through this
lifecycle, neither by the button nor by `make upgrade`. Their Helm-built services clusters
are not migrated in place to Applications; they join fully when rebuilt. Sites the
installer builds after it provisions through the portal's API are full members from the
start. This narrows "a site built by the installer shows the same status and upgrade
screen".

**Why.** On those sites the components were applied with Helm, not as Applications of a
pinned BOM. Moving them in place needs its own migration and lab test; recording them gives
status now without that risk.

### A10. Upgrade order is the BOM's wave order

**Change.** Step 3 of the upgrade runs the components in the BOM's wave order, cluster by
cluster: on the seed its ArgoCD, cert-manager, the Cluster API providers (one component,
the clusterctl Job of [A3](#a3-cluster-api-providers-by-a-clusterctl-job)), then the
workload cluster's Kubernetes version (rolling); then the workload cluster's components in
their waves. Install uses the same order. This replaces "cert-manager, Cluster API core,
CAPMOX, ArgoCD, the workload cluster's Kubernetes version (rolling), then the operators":
the seed's ArgoCD moves first.

**Why.** The seed's ArgoCD applies cert-manager and the Cluster API Job
([A4](#a4-seed-argocd-and-cert-manager)), so install needs it first, and the upgrade runs
the same wave executor as install (design §1 and §7). Upgrading it first also means every
later component is synced by the ArgoCD version its BOM was tested with. The BOM's wave
numbers are then the only place the order is written. The upgrade run itself comes with
the first release that changes the BOM.

### Scope of the first milestone

These owner decisions set the scope. Apart from the sandbox, they do not change a decision
above.

- The in-platform path comes first, behind a flag that stays off until the path has run on
  a lab. The installer provisions through the portal's API in the second milestone.
- Layout: shared only, one workload cluster with the groups `system`, `kamaji` and `dbaas`.
  The separate layout comes later; the data model holds a list of clusters from the start.
- The sandbox's shape is decided in the third milestone, so the `sandbox` group of the
  shared layout above is open until then (see the open points).
- On a Docker Compose portal there are no tenant block volumes (no CSI gateway listener)
  and no database backups. The console lists both in a note on the ready installation's
  card. *(Corrected on 2026-11-16: this said "shows both as warnings"; the page shows an
  informational note, not a warning.)*

### Consequences of the amendments

- Every site runs Cluster API twice, on the seed and on each workload cluster, both from the
  same clusterctl image.
- The operator creates the seed's backup job; the console prints the command and cannot see
  whether the job exists. *(Corrected on 2026-11-17: this said "the console warns until it
  exists".)*
- A chart changed upstream behind the same version is caught by CI, not by ArgoCD, until
  the mirror exists.
- The mint-grant escalation stays open in the first milestone, documented and measured.
  *(Corrected on 2026-11-16: on `/pool`, `/storage`, `/sdn/zones` and `/nodes`. Minting a
  token for a user other than `capmox@pve` and `csi@pve` is closed, see
  [A8](#a8-risks-accepted-for-the-first-milestone).)*
- The CSI token can reach the seed's disk through the shared boot store in the first
  milestone, documented.

## Amendments (2026-12-18)

The owner decided A11 on 2026-12-04 as the lifecycle rule behind optional stateful
platform components, with object storage as the first. The checks below are what
`internal/platformlife` does in this build; a rule that needs a later release, or has no
caller yet, says so. Each amendment says what changes in the Decision and why. Everything
else above stands.

### A11. Optional stateful platform components

**Change.** A component marked with a `feature` is optional: it stays in the BOM, and
`BOM.Validate` checks the rule of its feature. Declaring a feature in the BOM does not by
itself enable it for any installation or upgrade: `BOM.For` keeps a feature's components
only when the settings ask (`Spec.enabledFeatures`: placement `shared` with
`spec.sandbox` selects `sandbox`; an enabled `spec.objectStore` block selects
`objectstore` together with the services gateway it fronts), and in an upgrade `Classify`
records a new component of our own chart marked with a feature as an added row,
rendered only when the settings ask, while refusing any other added component. The
closed feature list is `sandbox` and
`objectstore`, and `Validate` refuses any component with a feature outside it. A later
feature extends the list only through a release, never through a BOM. (Extended on
2026-12-22 by [A12](#a12-database-engines-as-optional-platform-components) with
`db-mariadb`, `db-mysql` and `db-valkey`.)

What `Validate` enforces, per feature rather than per `stateful` flag:

- **Charts.** The chart-source checks apply to the two `objectstore` components and to
  the `sandbox` feature, not to `stateful: true`. Both stores must use the chart `rustfs`
  from the chart mirror (`ghcr.io/mutex-solutions/charts-mirror`), pinned like every
  chart ([A6](#a6-chart-digests-verified-by-ci-until-a-mirror-exists)). The `sandbox`
  component must be a chart of our own package under `ghcr.io/mutex-solutions/`, never
  from the mirror. There is no chart rule keyed on `stateful`: in the shipped BOM
  `pc-platform` is `stateful: true` on our own chart `proxmox-kamaji-cluster`, and
  `proxmox-csi` and `kamaji-etcd` are `stateful: true` on mirror charts. The services
  gateway is checked where it is declared, not by a feature: it must be named
  `services-gateway` with the pinned chart `proxcloud-services-gateway` from our chart
  repository (`ghcr.io/mutex-solutions/charts`), a stateless workload application in the
  `system` group without a feature or static values, in a dedicated namespace no other
  workload component uses, and in a wave after both stores. The shipped BOM carries
  neither a store nor the gateway yet.
- **Paired components.** `objectstore` is both of its components or neither:
  `objectstore` and `objectstore-internal`, each a stateful workload application in the
  `system` group and in a dedicated namespace, with distinct namespaces and the same
  chart pin. A store named by that name without the feature, or only one of the pair, is
  refused, and no other workload component may share either namespace. The design intent
  is that the internal store holds the platform's own backups and is not published; with
  `spec.objectStore` enabled the platform registers the internal store as the
  platform-managed database backup store (one bucket `cnpg-backups-<projectId>` and one
  limited user per project, scoped to that bucket), and the gateway values name both store
  namespaces.
- **Groups.** The stateful feature of this build, `objectstore`, requires the workload
  `system` node group. The `sandbox` component leaves `group` empty, which is the
  `system` group; its chart places its pods itself. Today no stateful feature adds a node
  group; the `sandbox` feature does add groups (`sandbox` in the platform cluster when
  shared; `sandbox` and `sandbox-system` in the `pc-sandbox` cluster it builds when
  separate). The workload groups the BOM accepts are `""` (system), `all`, `system`,
  `kamaji` and `dbaas`. **Capacity.** The Check row `capacity` counts the selected
  optional stateful components of the `system` group (`PlannedMemoryMiB`,
  `statefulComponentMiB` per component) on every system node, like the store pair's
  storage in `checkStoreCapacity`: the pods may share a node, on `system` or on any other
  group. An unselected feature's components count nothing.
- **Prune off.** A component with `stateful: true` is applied with ArgoCD prune off
  ([Delivery](#delivery-helm-through-argocd) says the same; `render.go` renders
  `automated.prune` from `!c.Stateful`, and off for `kamaji-crds` too, which holds no data
  but the CRDs of every tenant control plane). `stateful: true` is set today on `pc-platform`,
  `proxmox-csi` and `kamaji-etcd`, and required on both stores. An upgrade never removes
  a component, stateful or not: `Classify` refuses every component removal. A Remove
  deletes the platform cluster's Application and Cluster API objects on the seed, the
  seed VM, and the recorded volumes of the platform's own components, stateful ones
  included (`remove.go` `deleteVolumes`, `stages.go` `removeSeed`). Applications that
  `Applications()` builds from BOM components carry no ArgoCD resources finalizer, so a
  plain delete does not cascade; the separate sandbox cluster's Application carries it
  from render, and the sandbox's off run adds it to the sandbox Application before
  deleting it (`sandbox_run.go`).

**Removing or disabling.** The decision for when object storage ships: removing or
disabling a stateful feature is refused while its service holds data — a Remove, an apply
and a save that turns the feature off — unless the operator approves the loss explicitly,
confirming "delete the data" after a backup of their own. A Remove is refused while
anything is recorded of a store, also of an enabled pair a run completed
(`storeRefusal`; `v0.16.0` let that Remove through). Otherwise the refusal
applies to an installation with store records and no enabled pair, or with an incomplete
claim journal: a save or a run start answers
`409 object_store_preserved`, the plan blocks with that code, the preflight returns a
failing row with it, and a run checkpoint or a running step stops with it. A typed
Remove confirmation (`remove <name>`) does not override it. The approval is the explicit
field `deleteData: "delete the data"` (`ConfirmDeleteData`, `DeleteDataApproval`), any
other value refused with `400 invalid_delete_data`: on a save it turns an enabled store
block off to a bare disabled block (and changes nothing else); on a run start it lets a
Remove, or an apply whose settings no longer enable the store pair, pass the block, and
that run deletes the recorded store volumes, the store Applications (with ArgoCD's
resources finalizer) and the store records — its component rows, volumes and claim
journal (`dropStoreRecords`) — at stage `cluster`. A saved block that no run built holds
no data and needs no approval: `StoreHeldBy` proves that from the persisted status and
secrets under the run lock, and a save may then take the block back, change it and enable
it again. Without that proof a save that leaves the block out is refused, never answered
with the block kept. The approval never enables, resizes
or manages a store: an apply whose settings keep the pair enabled is still refused; a Remove with the approval
deletes the data. This build deletes no
store volume on a save and provisions no store; it only disposes of records a build with
the store provisioned left. The BOM still offers no way to select object storage
without a store declaration, and the shipped BOM declares none.

**Why.** Optional stateful features (the object store first, later features after it) add
data that no upgrade, prune or Remove may lose silently, and each needs the same rules.
One validation, `BOM.Validate` (run when the BOM is loaded), refuses a feature outside
the list, a stateless or wrongly placed data store and a chart from the wrong source
before any run applies the BOM; the store-block refusals stop a save, a plan or a run
that would touch recorded storage. The services gateway fronts the feature's published
endpoints, so it is not a feature itself: `Validate` requires it alongside both stores,
in a later wave and in its own dedicated namespace, and `BOM.For` renders it only when
the stores are selected and it is declared. No setting selects object storage in this
build.

**What ships.** The declaration rules of `Validate` (`bom.go`) are on `main` since #934
and #951, and the refusals on an installation with a store block
(`objectstore_preserve.go`, `job.go`, `store.go`, `plan.go`, `preflight.go`,
`runner.go`) since #940 and #961. This build adds the lifecycle rule around them:
feature selection from the settings (`Spec.enabledFeatures`, `BOM.For`), the "delete the
data" approval (`ConfirmDeleteData`, `DeleteDataApproval`; `deleteData` on the
installation save and on a run) with the approved cleanup of store records
(`objectstore_off.go`), and the `system` group memory count in `PlannedMemoryMiB`. Prune
off for `stateful: true` is older, in the renderer. The checks the store PRs added for a
live site have no caller in this build yet — gateway chart values (#952), store storage
capacity (#953), pending and bound store claims (#955, #956) and the claim-journal match
(#961) — and are exercised by unit tests only. The shipped BOM
(`deploy/platform/platform-bom.yaml`) declares no stateful feature: its only `feature` is
`sandbox`. No installation can select `objectstore` from the shipped BOM, and the store's
provisioning run path, its admin settings and its Check rows ship with the release that
offers object storage.

## Amendments (2026-12-22)

The owner decided A12 on 2026-12-21 as the lifecycle rule for the database engines
beyond PostgreSQL. As for A11, what the amendment states is what the release that
implements it enforces; a part that ships later says so. Everything else above stands.

### A12. Database engines as optional platform components

**Change.** Database engines beyond PostgreSQL — FerretDB, MariaDB, MySQL (Percona
Server) and Valkey (beta) — are offered as optional components of the platform, not as
part of the database chart's assumptions. The closed feature list of
[A11](#a11-optional-stateful-platform-components) gains three names: `db-mariadb`,
`db-mysql` and `db-valkey`. Each is the engine's operator component, installed by Argo
CD on the workload cluster from the BOM like every other component:

- **One feature per operator.** `db-mariadb` (chart `mariadb-operator`), `db-mysql`
  (chart `ps-operator`, the Percona Operator for MySQL) and `db-valkey` (chart
  `valkey-operator`). FerretDB has no operator component and no feature: its frontend is
  a plain Deployment the `database-cluster` chart renders over a CloudNativePG backend,
  which the BOM already carries, so offering FerretDB is a catalog setting only.
- **Placement.** Operator components run on the `dbaas` node group, in the namespaces
  the `database-cluster` chart's per-database NetworkPolicy allowlists
  (`mariadb-operator`, `ps-operator`, `valkey-operator-system`; an operator installed
  elsewhere is silently cut off from the database pods it manages). They are not
  `stateful: true`: they hold no data of their own, so Argo CD prune stays on; the
  databases they manage are tenant resources with their own state.
- **Charts.** All three are third-party charts taken through the chart mirror
  (`ghcr.io/mutex-solutions/charts-mirror`), pinned like every mirror chart:
  `mariadb-operator`, `ps-operator` (the Percona chart repository) and
  `valkey-operator` (chart repository `https://valkey.io/valkey-helm/`, repository
  `valkey-io/valkey-helm`, whose `valkey-operator` chart is what
  `deploy/charts/database-cluster/templates/valkey/valkey.yaml` already targets; the
  operator repository `valkey-io/valkey-operator` ships no chart). The `valkey-helm`
  repository is licensed BSD-3-Clause at its root, and the mirror refuses a manifest
  entry whose `licence` is not Apache-2.0 or MIT (`LICENCES` in
  `.github/scripts/charts_mirror.py`, `docs/ci-release.md` "Licences of the mirrored
  charts", the manifest header). So the decision includes extending the mirror's
  licence rule to BSD-3-Clause (a permissive licence that allows redistribution of the
  unchanged chart) in the same pull request that adds the `valkey-operator` manifest
  row: `LICENCES`, the manifest header and the licence table of `docs/ci-release.md`
  change together, and the row carries `licence: BSD-3-Clause`. The Valkey engine stays
  behind the catalog's beta gate (`EngineOffer.Beta` with `BetaAck` on create).
- **Selection.** The installation's database engine setting (`Spec.Databases`) selects
  which engines an installation offers; `BOM.For` keeps an engine's operator component
  only when its feature is selected, and `ProviderBodies` writes the databases
  provider's engine catalog from the same setting. PostgreSQL is always offered.
- **Upgrade class.** In an upgrade, an operator component a release adds is recorded
  with class `added`, rendered only on an installation whose settings ask for its engine
  (the `Classify` feature-add path extended to third-party operator charts); for every
  other installation it changes nothing. Later versions of an operator chart move only
  through the allow-listed third-party chart move of a release that lists the old
  version in `upgradeFrom` — never through a values or BOM edit on a site. A component is
  never dropped by an upgrade.

**Mirror rule.** The chart mirror's manifest (`deploy/platform/charts-mirror.yaml`) and
`test_charts_mirror.py` keep the mirror in step with the BOM in both directions: every
third-party chart the BOM uses needs a manifest entry, whether the BOM pins it from the
mirror or from its upstream repository (`https://`, as `rustfs` does today), and no
manifest entry may name a chart the BOM does not use. A new database operator chart
therefore follows the documented three-step procedure of `docs/ci-release.md`, "A new
chart in the mirror":

1. **Manifest pull request.** The PR that first uses the operator carries the chart's
   manifest row (upstream `repo` and index `digest`) and, in the same change, pins the
   BOM's operator component to the chart's upstream repository and index digest. No
   manifest row is added ahead of the BOM that uses it: a row the BOM does not use fails
   the mirror test. A mirror chart is never `pending`; the BOM holds the real upstream
   pin until the mirror serves the chart.
2. **Tag.** After the PR merges, an owner tags the merge commit on `main`
   `charts-mirror-v<n>`; the run publishes the chart once to `ghcr.io/mutex-solutions/charts-mirror`
   and records its manifest digest.
3. **Pin pull request.** A follow-up PR moves the BOM's operator component to the mirror
   repository with that manifest digest. The upgrade planner refuses a component whose
   chart repository changes (`Classify` in `internal/platformlife/plan.go`: "the
   component's ... chart source ... changed") and a same-version change of digest ("the
   same chart version with another digest"). So the pin PR does not by itself reach a
   site that installed the operator from the upstream pin: it reaches only installations
   built after it unless the planner learns that move. The decision is that it does: the
   release that carries the pin PR also adds an allow-listed upstream-to-mirror move to
   `Classify` (an operator chart named in the allow-list, same chart name and version,
   repository changed from its upstream to `ghcr.io/mutex-solutions/charts-mirror`, digest
   changed to the mirror's manifest digest of that version — the same chart content,
   checked by the release's chart comparison), and names it in the release notes like the
   chart-version move. A site on the upstream pin then takes the operator from the mirror
   on that upgrade; a site upgraded after the pin already has it.

The same three steps apply to every database operator chart (the `valkey-operator` row
only after the licence rule of the Charts bullet is extended), and the operator's version
moves afterwards only as a new version of a mirrored chart (the allow-listed third-party
chart move above).

**Platform backups and the policy marker.** Every offered engine that can write to an
S3-compatible store backs up to the platform's internal object store (the
`objectstore-internal` component of [A11](#a11-optional-stateful-platform-components))
when `spec.objectStore` is enabled, with the same per-project isolation PostgreSQL has:
one versioned bucket per project (`<base>-<projectId>`), and a project backup user
whose policy reaches only that project's bucket. The backup policy marker on a
platform-managed database's Application becomes one generic marker
`platform-db-v1` instead of the PostgreSQL-only `platform-postgresql-v1`. The platform
accepts **both** markers as platform-managed: databases stamped with the old
`platform-postgresql-v1` stay managed on restore-source checks, retention and schedule
writes, and the console projection, exactly as before; the old marker is not rewritten
on existing rows. The databases provider's backup gate (a platform-managed store on a
PostgreSQL-only catalog) is lifted, and each engine's restore checks what its operator
demands (a FerretDB source and target on the same FerretDB version — the same matched
frontend/backend image pair, `engineVersion`; MariaDB point-in-time recovery only with
more than one instance). Valkey has no object-store backup in this
release and is offered without platform-managed backups.

**Limits of the first offering.** MySQL (Percona Server) is offered with one instance
under the operator's `unsafeFlags.mysqlSize` override (group replication wants three
nodes), has no `MANAGE_ACCESS` (ps-operator serves no user/database CRDs), and restores
in two phases (the chart creates the cluster, then applies a `PerconaServerMySQLRestore`
against it). MariaDB restores point-in-time only with more than one instance. FerretDB
restores from the same FerretDB version (its matched image pair). Valkey supports
users-only `MANAGE_ACCESS` and no backup/restore. The price rules for every engine
already exist in the seed.

**Removing or disabling.** Unlike the object store, an engine is no stateful feature the
platform itself holds data for: a save that turns an engine off is allowed when no
database of that engine exists, and refused while one does. The refusal is checked at
the installation save in the admin handlers against the databases known to the
installation; a save that would switch off an engine with live databases is refused and
the check row says which engine and how many databases keep it on. The save is not the
only gate: the database engine catalog still offers the engine on the site until the
apply renders the new provider body, so a database of that engine can be created after
the save and before the operator is removed. The upgrade run therefore re-checks the same
rule at apply start, in the plan, in preflight and in the run checkpoints, and fails
with a blocking check row (engine and count) while any database of that engine exists,
like the objectstore refusals of [A11](#a11-optional-stateful-platform-components);
deleting an operator's Application or CRDs while a database of that engine exists would
delete tenant data. Removing a database is the customer's action first. Once no database
of the engine is left:

- the run removes the operator's Application the way the sandbox and objectstore off
  runs do (`sandbox_off.go`, `objectstore_off.go`): it patches the Argo CD resources
  finalizer onto the Application, deletes it, and waits until Argo CD has deleted what
  the Application deployed — an Application dropped from the render is not deleted by
  itself, and without this step the operator would stay installed and self-healing on the
  seed (with no resources finalizer, deleting an Application deletes nothing it made);
  the run goes on to the remaining waves only when the Application is gone. The operator's
  CRDs are removed with its release only when they namespace no live database, and never
  while one exists; the run reports what it left behind.

This off step, with its refusals, lands with the code that ships the engines.

**Installer path.** The console-managed path is the only path on which the new engines
ship. The installer (`60-register.yml`, `services-platform.sh`) keeps installing
CloudNativePG and barman-cloud and registering the PostgreSQL-only engine catalog,
unchanged; it installs no database operator beyond CloudNativePG and registers no catalog
entry for another engine. The operator documentation says so, and an installer site
that wants another engine is expected to be operated through the console path.

**Why.** Every engine already has chart templates and price rules, but only
CloudNativePG was in the BOM, so a console site could neither install, upgrade nor
observe the other operators: hand-installed operators were outside the upgrade plan and
outside the preflight. Making each operator an optional BOM component brings them under
the same selection, upgrade, health and backup rules as the rest of the platform, and
keeps a site without a particular engine from running its operator. One generic backup
marker serves every platform-backed engine; accepting the old marker keeps
already-stamped PostgreSQL databases managed across the release. The refusal to switch
off an engine with live databases is the data-loss rule of A11 applied to engine
operators, without the "delete the data" approval: engine data is tenant data removed
one database at a time.

**What ships.** The decision and the three feature names are recorded here; the BOM
components, the `Spec.Databases` setting, the provider catalog, the generic backup marker,
the save-time and run-time refusals and the operator off step ship with the release that
offers the engines, as the BOM rows and code that pin each operator, the mirror licence
rule extension and manifest row, the pin PRs that publish the third-party charts, the
planner's upstream-to-mirror move for the pin PR, the backup changes and the admin
settings land. Until that release the shipped BOM declares none of `db-mariadb`,
`db-mysql`, `db-valkey` and the installer path is as above.

### A13. Machine groups that autoscale

**Change.** The number of machines of a group is no longer always the settings'. A group may
carry a minimum and a maximum, and the upstream cluster-autoscaler sizes its
MachineDeployments between them. The cluster chart renders one autoscaler per cluster beside
that cluster's Cluster API objects: the platform cluster's on the seed, the separate sandbox
cluster's on the platform cluster. The BOM pins it through the chart's version; it is no BOM
component of its own.

**What follows for the lifecycle.**

- **The run owns the bounds, not the count.** An autoscaled MachineDeployment is rendered
  without a replica count, so no apply and no self-heal undoes a scaling. Wherever a run
  compared the machines with the settings it compares them with the live size.
- **A replacement of the machines stops the autoscaler.** The run orders the units; a machine
  that is added meanwhile takes the room the next step counted on. The pause is a value of
  the Application, as every other state of the cluster is, so ArgoCD keeps it. It ends with
  the last unit and not with the run: the components of the next stages may need a machine.
- **A tenant made during such a run does not hold it.** It may need a machine that only the
  stopped autoscaler adds.
- **The autoscaler is never taken away again.** Only a start of it frees a node that an
  interrupted removal left cordoned.
- **The plan blocks what a later pass would have to repair.** The platform has no pass
  between applies, so a maximum below what a node runs is refused and not worked off. So is
  a maximum the nodes have no memory for: what is accepted is held on the Proxmox provider
  against every other placement, so a growing group and a customer's server never race for it.
- **A replacement of the machines covers every machine.** A node that left a group before its
  machines are gone refuses the roll, which has no step for them.
- **Settings an older console does not know are kept**, as for `spec.sandbox`: absent means
  "keep", and off is said.
- **A release needs the provider build that checks a VM's identity before it deletes it**
  (`images.capmox` `v0.9.2-pc.2`): `BOM.Validate` refuses a release BOM whose cluster chart
  autoscales with an older one.

**Why not an autoscaler of our own.** Adding a machine for a waiting pod, and finding a
machine whose pods fit elsewhere, is the scheduler's own logic run on a model of the
cluster. The upstream project runs exactly that code for Cluster API.

**Limits.** Control plane machines and groups with a GPU keep a fixed size. The platforms of
the installer path are fixed templates and are not covered.

## Open points for the implementation

Resolved on 2026-11-15, except the sandbox's shape, which stays open until the third
milestone. Each original question is kept, followed by its answer and where the detail
is. "Design" is the P3 design of the in-platform path ("Enable managed services"); the
files it names land with its implementation.

- The exact schema of `platform-bom.yaml` and of `PlatformInstallation`.

  **Answer.** The BOM is `deploy/platform/platform-bom.yaml`, `schemaVersion: 1`: the
  release; the Kubernetes version and node image (package, tag, digest); the seed image and
  k3s (version, binary and install script by sha256); the clusterctl image; the Cluster API
  providers of the seed and of the workload; the tenant charts the providers pin; and one
  entry per component (name, cluster, wave, install kind, namespace, chart with version and
  digest, node group, stateful, `upgradeFrom`). The API image embeds it,
  `internal/platformlife` parses and validates it, and the installer reads the same file.
  `PlatformInstallation` is a portal document (collection `platformInstallation`) with a
  spec (layout, PVE API address, storage, network, seed, clusters and node groups, node
  image) and a status (phase, installed BOM, seed, clusters, components, volumes,
  providers); its credentials sit in a separate collection that no route returns. Design
  §3.1 to §3.3.
- Whether the shared upgrade plan is a Go package the installer calls through the API, or
  a data file both sides interpret.

  **Answer.** A Go package, `internal/platformlife`, called through the admin API by the
  console and by the installer, as stage 60 already calls the API. The BOM is the only data
  both sides read, and a test keeps the installer's `versions.yml` equal to it. The plan
  needs live state (Application health, Cluster API conditions, the clusterctl inventory)
  that the portal reads, a second interpreter in Ansible would drift, and the portal is
  always upgraded first, so its interpreter is the newest. Design §0 and §7.
- How the seed VM is bootstrapped without SSH (cloud-init from the published node
  template) and how its first credentials reach the portal.

  **Answer.** Image and pool: [A2](#a2-seed-vm-from-a-native-template-in-its-own-pool). The
  clone gets a NoCloud CD, `pcplat-<id>-g<n>.iso`, with k3s pinned by sha256, a server CA
  the portal generated, and a one-shot bootstrap manifest whose bootstrap token lives 3
  hours and can read one ServiceAccount token Secret. Cloud-init applies it once and then
  disables itself. The portal holds the token and the CA certificate before the VM boots:
  it pins TLS to that CA from the first call, waits for `/readyz`, reads and stores the
  ServiceAccount token, deletes the bootstrap objects, then ejects and deletes the CD.
  Nothing calls back from the seed and no command runs in the guest. Design §4.2 (stages 3
  to 5), §4.3 and §5.
- The sandbox cluster as a node group of a shared cluster: gVisor nodes and their network
  isolation rules need their own review.

  **Answer.** Open: the owner decides the sandbox's shape in the third milestone, and the
  first milestone has no `sandbox` group. The design recommends against gVisor workers
  joining the shared cluster as a node group: they would share the CNI overlay and the API
  server with kamaji-etcd and the databases. It recommends a Kamaji-hosted sandbox cluster
  whose control plane runs in the `kamaji` group, with its gVisor workers in their own
  pool, vnet and firewall, as installer stage 55 builds it today. That shape needs
  per-group address ranges first. Design §8 and its question 1.
