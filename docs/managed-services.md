# Managed services from the operator console

How an operator builds, repairs and removes the platform that tenant Kubernetes clusters and tenant
databases run on, from the operator console (System → Managed services, `/platform`). The decisions
are in [ADR 0009](adr/0009-managed-services-platform-lifecycle.md); the routes are in
[api.md](api.md#managed-services-platform--apiv1adminplatform); the Proxmox roles and ACL rows are in
[proxmox-permissions.md](proxmox-permissions.md#managed-services).

> ## Status
>
> **Most of this page is not verified on a lab.** The code is covered by unit tests,
> renderer goldens, runner tests against a fake Proxmox and a fake Kubernetes API, and a mocked
> console. The install finished on one lab Proxmox VE cluster, on builds of main; what was run
> there and what was not is in [Not verified on a lab yet](#not-verified-on-a-lab-yet). It is off
> by default. v0.8.0 is the first release that carries it; one install was made on its published
> images (a lab, 2026-11-18) and one on those of the candidate v0.9.0-rc.2 (the same lab,
> 2026-11-19), none on those of v0.8.1, v0.8.2, v0.9.0, v0.9.1, v0.10.0, v0.10.1 or v0.10.2: see [Not implemented yet](#not-implemented-yet).
> The upgrade from 0.16.1 to builds of 0.17 and to its candidate, and one install of such a build, ran on test sites
> ([Upgrade between BOMs](#upgrade-between-boms)).

Code: `internal/platformlife` (the installation model, the preflight, the runner and its stages, the
renderers), `internal/platform/admin/platform.go` (the routes), `internal/cloud/pve/access.go` and
`setupscript.go` (the identities script), `deploy/platform/platform-bom.yaml` (what is installed),
`web/admin/src/pages/platform` (the page).

## 1. What it is

With the switch on, the console builds one **platform** on a Proxmox VE cluster:

- a **seed**: one VM in pool `proxcloud-seed` running k3s, with ArgoCD, cert-manager, Cluster API
  and CAPMOX. It builds the platform cluster and keeps its components at the versions of the BOM;
- a **platform cluster** (`pc-platform`, called the workload cluster in the code): a kubeadm
  cluster of VMs in pool `proxcloud-system`, with one control plane machine (or three on one node,
  [Presets and the control plane count](#presets-and-the-control-plane-count)) and three node groups:
  `system` (the platform's own components), `kamaji` (the control planes of tenant Kubernetes
  clusters) and `dbaas` (tenant databases). Every group but `system` is tainted, and each machine
  carries its group as the label `node-restriction.kubernetes.io/proxcloud-node-group`;
- the components of `deploy/platform/platform-bom.yaml`, each an ArgoCD Application on the seed.
  On the seed: `argocd` (a k3s HelmChart), `cert-manager`, `capi` and `pc-platform` (the cluster
  itself, from the chart `proxmox-kamaji-cluster` in `controlPlane.kind: kubeadm` mode). On the
  platform cluster: `cilium`, `cert-manager`, `metallb`, `argocd`, `cnpg`, `proxmox-csi`,
  `capi-tenant`, `kamaji-crds`, `kamaji-etcd`, `kamaji` and `platform`;
- two providers, `<name> Kubernetes` (`kamaji`) and `<name> Databases` (`dbaas`). Who gets them is a
  setting (`spec.tenants.attach`, from v0.9.0): every project, new projects only, or none. An
  installation saved before v0.9.0 has no such setting and means none, as before:
  `attachToNewProjects: false` and no project attached. The Kubernetes provider offers the BOM's
  Kubernetes version once its node image is published ([what a tenant can use](#what-a-tenant-can-use-after-the-install)).

The work is done by a durable job of the API (`platform.run/v1`). It holds a lease, writes its
intent before every effect on Proxmox or Kubernetes and the result after it, and each stage first
looks at what exists. A run therefore goes on after an API restart, and **Retry** continues from
what is there.

### What each controller may use

A controller that keeps the objects of all customers in memory grows with their number, and is killed at a limit made for
an empty cluster (#1094). Every controller of the BOM was checked on 2026-12-24 for that: the render of its chart or
manifest, and what it caches.

| Controller | Limit it ships with | What it keeps | What the platform sets |
|---|---|---|---|
| `kamaji` | 200m CPU, 100 MiB | Caches for every tenant cluster | 1 CPU, 1 GiB, in the BOM ([why](#a-kamaji-and-etcd-move)) |
| Cluster API provider for Proxmox (`capmox-system/capmox-controller-manager`), on the seed and on the platform cluster | 500m CPU, 128 MiB | Every Secret of its cluster, Helm releases included. v0.9.2 also keeps one connection to Proxmox open for each look at a cluster ([upstream 958](https://github.com/ionos-cloud/cluster-api-provider-proxmox/pull/958), [974](https://github.com/ionos-cloud/cluster-api-provider-proxmox/pull/974)) | **512 MiB**, by the run. The CPU stays: it works on one machine and one cluster at a time |
| Cluster API provider for Kamaji (`kamaji-system/capi-kamaji-controller-manager`), platform cluster | 500m CPU, 128 MiB | Every Secret of the platform cluster, Helm releases included ([upstream 453](https://github.com/clastix/cluster-api-control-plane-provider-kamaji/issues/453)) | **512 MiB**, by the run. The CPU stays: one control plane at a time |
| Cluster API provider for addresses (`capi-ipam-in-cluster-system`), both clusters | 500m CPU, 128 MiB | The pools, and one claim and one address for each machine. It may not read Secrets | Nothing: 44 MiB with 2,000 machines |
| Cluster API core, kubeadm and Helm providers, `cert-manager`, `cnpg`, `barman-cloud`, `metallb`, `argocd`, `cilium`, `proxmox-csi`, `mariadb-operator`, `kamaji-etcd`, the controller of the sandboxes | No limit | | Nothing: only the machine's memory bounds them |
| Node autoscaler | 1 GiB, no CPU limit (our chart) | The pods of the cluster it scales | Nothing |
| `services-gateway`, sandbox proxy | 256 MiB, no CPU limit (our charts) | Open connections, no objects | Nothing |
| Sandbox node agent | 64 MiB, no CPU limit (our chart) | The statistics of its own node | Nothing |
| RustFS stores | 2 GiB, no CPU limit (set by the run) | No objects of Kubernetes | Nothing |

Measured with upstream's images on a local k3s, with 10,000 Secrets of 4 KB (as 400 clusters with 25 each) and 2,000 addresses:
after a restart the provider for Proxmox needed 124 of its 128 MiB, and 149 MiB when it was given 512; the one for Kamaji
needed 104 MiB. Larger Secrets, as Helm releases are, need more. Upstream reports the one for Kamaji killed at 128 MiB with 883 Secrets
of about 39 MB, and at about 160 MiB when it was given 512 (453). It reports the one for Proxmox killed at **256 MiB**, with 1,236
Secrets of 87 MB as JSON (958). So 256 MiB is not enough for it either. Both reports were open on the day of the check.

The limits of the two providers are in no chart: they come with the provider manifests in the clusterctl image, which are
applied once. So the run raises them on the Deployments (`providerRoom` in `internal/platformlife/capmox.go`), on the seed
at the start of stage 7 and on the platform cluster in stage 9, on a new platform and at every upgrade or apply. Each of
the two then starts one new pod ([what that stops](#two-controllers-that-restart-once)). The run raises every limit under 512 MiB, also one you
set. A larger one stays, and so does one you removed. The installer does the same
in stage 50, but only where the limit is still upstream's 128 MiB. When a pod is `OOMKilled` at 512 MiB, raise it by hand; no run lowers it:

```sh
kubectl -n capmox-system set resources deploy/capmox-controller-manager -c manager --limits=memory=1Gi
```

### This path or the installer

| | Console (this page) | Installer, `proxcloud.mode: split` ([install.md](install.md#split-mode-managed-kubernetes-and-databases)) |
|---|---|---|
| Starts from | A running ProxCloud with a saved Proxmox provider, for example the [Compose install](../deploy/compose/README.md) | A site inventory, a management host with SSH, a root-equivalent Proxmox credential in the vault |
| Root on Proxmox | Once, by hand, for the identities script. ProxCloud stores no root credential | Held by the installer for the whole install |
| Management cluster | The seed VM, built by the job | The mgmt k3s cluster the installer builds |
| Node images | The BOM's two images, imported through [template updates](template-updates.md) | Templates you build first (`images/k8s-node-template.sh`) |
| Tenant block volumes (proxmox-csi) | Through the CSI gateway, when its listener is on (Compose: `--cluster-gateway`, asked for when managed services are turned on; Helm: `api.csiGateway`, [three values](managed-k8s.md#9-how-a-cluster-lands-on-proxmox)). The install makes the gateway's Proxmox token | Through the CSI gateway |
| Database backups | When `spec.objectStore` is enabled: to the platform's internal store (one bucket `cnpg-backups-<projectId>` and one limited `cnpg-backup-<projectId>` user per project, the user scoped to that bucket) through the platform-managed backup block, given to every backup-capable engine ([gaps for mysql and mariadb](managed-dbaas.md#what-mysql-and-mariadb-still-lack)); otherwise none (the database provider is registered without a backup store) | To the installer's object store |
| Object storage | Off by default: when `spec.objectStore` is enabled on a BOM that declares the store components, the two RustFS stores and the services gateway serve `s3.<site>` path-style ([managed-object-storage.md](managed-object-storage.md)) | The installer's RustFS VM (stage 45) |
| Sandboxes | From v0.12.0, when the settings ask for them ([Sandboxes on the platform](#sandboxes-on-the-platform)): the built-in templates of the release, no sandbox registry, no custom templates. On a lab (v0.12.0-rc.3): `shared` through live sandboxes and its off; `separate` up to `register`, its fence and its off | Yes ([managed-sandbox.md](managed-sandbox.md)), with the sandbox registry and custom templates |
| Lab evidence | What ran is in [Upgrade between BOMs](#upgrade-between-boms) and [Not verified on a lab yet](#not-verified-on-a-lab-yet) | See [install.md](install.md) and [managed-k8s.md](managed-k8s.md) for what ran |

Use the console path for a site that was not installed by the installer and wants tenant Kubernetes
and databases without a management host. Use the installer when you need database backups to a store
outside the platform, or sandboxes with a registry of their own, custom templates and an
egress address of their own, or when the site is already an installer site.

The two paths do not meet in this release. A site whose services cluster the installer built is not
shown or adopted by the page, and the installer does not write an installation record
([Not implemented yet](#not-implemented-yet)). Do not run both on one Proxmox cluster without
reading [section 3](#3-proxmox-identities): they share the pool `proxcloud-system` and the token ids
`capmox@pve!capi` and `csi@pve!csi`.

## 2. Prerequisites

| Needed | Detail |
|---|---|
| The switch | `PROXCLOUD_PLATFORM_ENABLED=true` and `PROXCLOUD_TEMPLATE_UPDATES_VM_ENABLED=true` on the API, read at start. On Compose: `./proxcloud-up.sh install --managed-services`, which sets both ([Compose README](../deploy/compose/README.md#optional-features)). With the first off, the installation routes answer `404 platform_disabled` and the page shows only the command. With only the second off, the page and its settings work, the `flags` check fails and no run starts (`409 platform_disabled`). |
| An encryption key | `PROXCLOUD_ENCRYPTION_DEFAULT_KEY`. Without it the token secrets cannot be stored (`409 no_encryption_key`). The Compose install generates one. |
| A Proxmox provider | Saved, with its connection checks passing (Platform setup, steps 1 and 2). One installation per Proxmox provider; the page shows the installation of the first one. |
| A GitHub integration | System → Integrations. Template updates finds and downloads the two images through it. |
| Permissions | `admin:service:read` to read the page, `admin:service:manage` for every button, the Check and the two kubeconfig downloads included. |
| A platform network | A free IPv4 network from /8 to /29, a gateway and one to three DNS servers. It must not overlap the provider's tenant address pool (`cidrPool`), a sandbox network or a public network. Either an existing bridge on every node used, with an optional VLAN tag on the machines' NICs (mode `bridge`), or, on a one-node site, a network ProxCloud makes and the node routes (mode `routed`): [The platform network: bridge, VLAN tag or routed](#the-platform-network-bridge-vlan-tag-or-routed). |
| Routes | The API (on Compose: the API container) reaches the Proxmox API, the seed address on 6443, the cluster's API address on 6443, and while `spec.objectStore` is enabled: the store gateway's address on 443 (tenant S3) and on its admin ports 9443 (tenant admin) and 9444 (internal admin), by the name `s3.<site>` (the API host's resolver must answer it, and the gateway certificate verifies for it; `spec.objectStore.caCert` supplies the CA when it is not from a public CA; [network and DNS](managed-object-storage.md#network-and-dns)); the admin ports admit only the admin sources (`spec.objectStore.adminSources`, default `spec.seed.apiSources`) in both the chart's admin Service `loadBalancerSourceRanges` (MetalLB allow-shared-ip on the gateway address) and HAProxy's `src` ACL, so tenants never reach them. The seed and the cluster machines reach the Proxmox API URL you enter, `github.com` and `raw.githubusercontent.com` (at first boot the seed downloads the k3s binary from the first and the k3s install script from the second, both checked by sha256; GitHub redirects a release download to another host of its own, which must be reachable too and is not named in the BOM) and the registries of the BOM (`ghcr.io`, which serves every chart: ours and the third-party ones of the chart mirror, `ghcr.io/mutex-solutions/charts-mirror`; and the image registries those charts pull from). Tenant networks must reach the load balancer range and nothing else of the platform network. |
| Storage | A boot store that takes VM disks on every node used; an ISO store that is local to each node and takes ISOs (default `local`); an import store with `import` content on every node an image goes to (default: the provider's `importStorage`). The import store must not be the boot store: the portal token holds `PVEDatastoreAdmin` on the import store, which reaches every disk on it ([section 10](#10-security-boundaries)). The API refuses settings that name the same store for both; the form says so before it saves when you type the same store in both fields. An empty import store takes the provider's `importStorage`, so it is refused too when that is the boot store. The import store of the settings and the provider's `importStorage` must be one store: the script of step 2 is written for the store of the settings, and the `privileges:kubemint` check reads the provider's ([when the provider's import store is the boot store](#when-the-providers-import-store-is-the-boot-store)). |
| Capacity | The smallest machine is 2 cores, 4 GiB of memory and a 20 GiB disk; give the control plane [6 GiB](#memory-of-the-control-plane). The smallest layout (seed, control plane, one machine per group) is five VMs. The review step adds up cores and memory per node, with the one more machine an update of the control plane makes and with one more of each group, next to the memory Proxmox reports as free on that node; the Check row `capacity` counts as the machines are counted when they are cloned ([Presets and the control plane count](#presets-and-the-control-plane-count)). |
| Root on one node | Once, for one pasted command: [the root command of step 2](#the-root-command-of-an-installation). It makes what only root can (roles, users, tokens, ACL rows, pools) and hands the two token secrets back in one line. The cluster firewall rule for the Proxmox API, the blocked networks and a new tenant zone without DHCP are no longer root steps: the install and the save of the settings do them with the portal token ([What ProxCloud does with the portal token](#what-proxcloud-does-with-the-portal-token)). |
| A router for a VLAN tenant zone | Only when the provider's tenant zone is a `vlan` zone. Proxmox gives a VLAN no gateway, no DHCP and no SNAT: a tenant network there is a bare layer 2 segment, and ProxCloud writes and reports it so (`dhcp: false`, `snat: false`; asking for either is a `400`). The site's own router must hold the first address of each tenant subnet (the `gateway` the network shows; servers and cluster workers get it as their default route) on that VLAN, route it to the load balancer range and to whatever else tenants may reach, and keep tenants apart. Without it a worker on such a network never reaches its control plane and the cluster stays `PROGRESSING`. An EVPN zone needs none of this. |
| A path from tenants to the platform network | Tenant cluster workers and database clients open TCP connections to the platform network. On a node that translates tenant traffic (a `simple` tenant zone, or an exit node of an EVPN zone) and also runs a platform machine, that connection is dropped unless the node itself routes the platform network. A one-node site with a `simple` tenant zone and the platform network on a VLAN behind the site's router is this case; a platform network of mode `routed` is not. The Check warns (`tenant-path`) and the install goes on, and **Test the tenant path** opens the path from a tenant network once the platform is installed: [The path from tenants to the platform](#the-path-from-tenants-to-the-platform). |
| A tenant network zone without DHCP | Only for tenant Kubernetes clusters, not for the install or for databases: a cluster's nodes get fixed addresses, so its network must be in an EVPN or a VLAN zone, or in a `simple` zone without a DHCP server. With a provider whose default zone (`config.network.defaultZone`) is a `simple` zone that ProxCloud created with DHCP, which is its default, a cluster create on its networks answers `400 Worker nodes need a network without DHCP (an EVPN or VLAN zone, or a simple zone without a DHCP server)`. The Check reads the zone in Proxmox, warns (`tenant-network`) when it has DHCP, and the install goes on; change the provider's default zone before you offer clusters ([managed-k8s.md](managed-k8s.md)). Not affected: a Kubernetes provider with shared workers (`cluster.shared`), which uses no tenant network, and a `simple` zone without DHCP. Such a zone is made in one of two ways: by hand in Proxmox before the first tenant network (a zone that exists is used as it is), or by ProxCloud when the zone's config says so, `"zones": {"<id>": {"kind": "simple", "dhcp": false}}` (from v0.8.1; it applies to a zone that does not exist yet, and an existing zone is never changed). Networks of such a zone answer `dhcp: false` and get no DHCP range; servers, cluster nodes and load balancers there get addresses the platform assigns. The key is refused on a zone of another kind (`400`, naming the key). The setup wizard keeps a zone's other keys when you change its kind there, so take `"dhcp"` out of the zone's config (Cloud providers) before you change such a zone to VLAN or EVPN. The key is not verified on a lab. A `simple` zone does not connect Proxmox nodes: on a site with several, each cluster on it runs on one node and is lost with it, so use an EVPN or a VLAN zone there ([managed-k8s.md](managed-k8s.md#one-proxmox-node-in-a-simple-zone)). |
| The datacenter firewall | On, with the provider's isolation rules written by a provider sync once the installation is saved: the Check verifies that tenant traffic to the seed, the API address and the node range is dropped. Saving the settings adds those addresses to the provider's blocked networks. With the firewall on, a node drops what does not come from its own network, so the seed and the platform machines need a rule to reach the Proxmox API: the install writes it (`pve-api-rule`). The rule names the platform machines' own addresses: [a site whose router translates them](#when-a-router-translates-the-platform-network) needs a rule of its own. |

The page also warns when the job scheduler is off, in three places with one text: **Before you
start**, the Check (row `scheduler`: a warning while the scheduler is off, ok while it runs) and the
ready card.
With it off:

- no project is deleted: a delete, with the grace period or "Delete now", is refused with a `409` that
  says so, and nothing is changed (up to 0.11.1 a delete with the grace period was accepted and stayed
  scheduled; such a project stays scheduled, and can be cancelled, until the scheduler runs);
- the state of tenant clusters, databases and servers is refreshed only when an operator runs a
  provider sync;
- no usage is charged and no bill is made.

It does not block an install, and nothing on this page turns it on, because it also starts charging
usage on a timer: set prices first. The command, on the ProxCloud host of a Compose install
([Compose README](../deploy/compose/README.md#optional-features)):

```sh
./proxcloud-up.sh install --scheduler
```

On another kind of install, set `PROXCLOUD_JOBS_SCHEDULER_ENABLED=true` for the API.

The images a run imports (stage 2) are not smoke-tested automatically: the tests would clone beside
the build. Start the smoke test of an image from Template updates when the run has ended, before you
publish it ([template updates](template-updates.md)).

### VM id 9999 and the CSI volumes

proxmox-csi names every volume it creates `vm-9999-pvc-<uuid>`: 9999 is the plugin's default
`controllerVmID`, and neither the platform cluster nor a tenant cluster changes it. The platform's own
volumes carry these names (Kamaji etcd, the registry, every managed database), and so do the volumes
of tenant Kubernetes clusters. No VM 9999 is needed for this, and ProxCloud creates none. But to
Proxmox a disk named `vm-9999-…` belongs to VM 9999, whether that VM's config names the disk or not.

When a guest of your own has the id 9999 (on the first production site it was the owner's template),
the Check warns with the row `csi-vmid`, and so does **Test connection** on the provider's page. The
install goes on: the platform works either way. What must never be done on such a site:

- **Never destroy VM 9999 with "Destroy unreferenced disks owned by guest" ticked**
  (`qm destroy 9999 --destroy-unreferenced-disks 1`). Proxmox then also destroys the disks with a
  matching VM id on all enabled storages, which are the CSI volumes.
- Before you remove or move VM 9999 for any other reason, read `qm config 9999`: it must name no
  `vm-9999-pvc-` disk. A disk rescan (`qm disk rescan`) lists disks named after a VM as that VM's
  unused disks, and a plain destroy removes the unused disks of the config too.

The safe way is to leave VM 9999 as it is, and to give no new guest that id. This release does not change
the id the plugin uses. ProxCloud asks Proxmox for the lowest free id when it creates a VM, so on a
cluster with many guests, or with a datacenter `next-id` range that reaches 9999, a server of a tenant
can get it. Its own delete of a VM sets `destroy-unreferenced-disks`, except for a VM with id 9999:
that one is destroyed without the flag, so the CSI volumes stay.
Not tried on a lab: the two commands above against a VM 9999 with CSI volumes present, and the two
warnings against a real cluster (their tests use a fake Proxmox API). What the commands do is stated
from the `qm` manual (`--destroy-unreferenced-disks`: "destroy additionally all disks not referenced in
the config but with a matching VMID from all enabled storages"; `qm disk rescan`: "update disk sizes
and unused disk images"). The warning was added after the production acceptance of v0.8.0 found the
owner's template on that id.

### The path from tenants to the platform

Tenants open connections to the platform network: a tenant cluster's workers to their API address
(port 6443 on an address of the load balancer range), a tenant's servers to a managed database. On
one layout that path is closed for TCP although every range and firewall rule is right, and
nothing but the Check row `tenant-path` says so before a tenant finds it. Found on the first
production site (v0.8.0, 2026-11-18, one node): the control plane was ready in under a minute and
no worker ever joined.

**The rule.** A tenant's TCP connection to a platform address is dropped when both hold:

1. a Proxmox node translates it (SNAT). In a `simple` zone that is the node the tenant's VM runs
   on, for a network with outbound internet. In an EVPN zone it is an exit node. In a VLAN zone no
   node translates: the site's router does.
2. the translated packet enters the same node again through a bridge, because the platform machine
   that owns the destination address runs on that node and the way from the node to the platform
   network goes over something else (the site's router).

The node's connection tracking for bridges then sees the returning packet as a second connection
with the same reply as the first, and drops it. The Proxmox nftables firewall (`nftables: 1` in the
host firewall options) turns that tracking on for every bridge of the node, with or without
`firewall=1` on a NIC. A connection from the node itself or from the LAN passes; a tenant's TCP
connection never does (by the source UDP is not dropped; not tested). On the production site the
counters `insert_failed` and `drop` of `conntrack -S` grew by the same number with every attempt.
For the older iptables firewall Proxmox's SDN writes a rule of its own for this case; whether a
node on that firewall is free of the problem was not tested.

| Tenant zone | The platform machine that owns the address is on | Result |
|---|---|---|
| `simple`, one node, platform network a VLAN behind the site's router | the same node | **broken** (seen on the production site) |
| `simple`, several nodes | the tenant VM's node | **broken**. On another node it works, but the API address and a load balancer address move between the platform machines' nodes, so after a failover it breaks for other tenants |
| EVPN with SNAT on an exit node | the exit node | broken by the same rule; on another node it works. Not tested |
| VLAN zone, the site's router translates | any node | works: the node translates nothing (lab: workers joined on a VLAN zone) |
| any zone, the platform network routed by the node itself (the node holds its gateway) | the same node | works: the packet never leaves the node. Not tested |

The mechanism is stated from the kernel and Proxmox sources and fits the production counters and
captures; it was not reproduced on a lab, and the hook that drops was not captured.

**What you see when it is wrong.**

- A tenant cluster's control plane becomes ready and its endpoint answers from your workstation.
  The workers' VMs run and the node group stays at "The machine runs but has not joined the
  cluster" (`not_joined`); after 15 minutes it needs attention.
- On such a worker (console, or the guest agent), cloud-init's `kubeadm join` ended with a timeout
  on the API address, `https://<address>:6443`. From a tenant server on the same node
  `curl -k -m 5 https://<address>:6443/healthz` times out; the same command on the node answers.
- A tenant server cannot open a managed database's port, while the database reads healthy.
- On the node, `conntrack -S` shows `insert_failed` and `drop` growing during each attempt.

**Workers that did not join must be replaced.** `kubeadm join` runs once, at the first boot. A
worker that timed out stays "not joined" after the path is repaired. Replace it: the tenant
reduces the node group's count by one and raises it again. A count below one is refused, so a
group cannot go to zero and back: it is one such cycle per dead worker, and a group of one is
raised by one first and reduced once the new worker is ready (this needs quota for one more
worker). On the production site two dead workers of a group of two were replaced by 2 → 3 → 2,
twice: both times the scale-down removed a machine without a node, never a ready worker. Which
machine goes is Cluster API's choice ([managed-k8s.md](managed-k8s.md), scale-down); only that
order was run.

**What the Check reads.** The row `tenant-path` reads the provider's default zone in Proxmox (its
kind, the nodes a `simple` zone is limited to, an EVPN zone's exit nodes; for a zone that does not
exist yet, what the provider's config says), the nodes the settings place the platform's control
plane and node groups on, and whether such a node routes the platform network itself: the platform
bridge is a vnet of a `simple` zone with a subnet whose gateway is the platform gateway, or the
node's saved network configuration holds the platform gateway on that bridge. It **warns** when a
node that translates also hosts a platform machine and does not route the platform network, and
when Proxmox could not be read. It never fails, because it opens no connection: an `ok` row is not
proof that the path is open. Where the platform bridge is a vnet of a VLAN zone the warning names the
[node leg command](#the-path-from-tenants-to-the-platform) and the one SNAT rule that a node needs when it has a
connected address and tenant traffic leaves on that bridge directly, and it stays after either: the row cannot see
them. It does see a leg that was added by hand and that the next network reload removes, except where the
bridge has any other `iface` stanza on the node ([below](#an-existing-vlan-site-without-direct-egress-add-a-dedicated-leg)), and says so.
(Proxmox reports `error <bridge>` for that vnet, and also for an IPv6 address from a router advertisement and for a
connected address added with `ip addr add`.) It also warns on a node that routes the platform VLAN on a VLAN
interface of its own (the gateway on `vmbr0.140`, say): the row does not read that interface, and
by the rule above that layout should work (not tested). For a platform network of mode `routed`
the row is `ok`: before the install because the install makes the network with the gateway on the
node, after it because the row finds that vnet and its subnet.

**Test the tenant path.** The row reads; this test connects. It is a button in step 3 of an
installed platform (`POST …/installations/{id}/tenant-path-probe`), never part of **Check**,
because it writes to Proxmox and costs one VM clone and two SDN applies (each a network reload on
every node). While network changes are paused it is refused (`409 tenant_leg`): its applies would
remove the leg that it tests. What it does, with the portal token:

1. From the ProxCloud host it tries port 6443 and 5432 on the first 32 addresses of the load
   balancer range: a tenant cluster's API, a managed database. What opens is a target. With no
   target it stops (`409 no_target`) and creates nothing: make one database or cluster first.
   When a cluster API (6443) answers, only cluster APIs are targets: a managed database with
   `allowedCidrs` that admit the ProxCloud host and not the test network drops the test's
   connection, which looks like a closed path. With databases only, a `failed` says so.
2. It makes a network `tenant-path-probe` in the provider's default tenant zone, a free /28 from
   the end of `cidrPool`, with SNAT, as a tenant's network with outbound internet has it (in a
   VLAN zone Proxmox writes no SNAT, as for tenants).
3. On the node you choose (the control plane's node when you choose none; it must host a platform
   machine) it clones an Ubuntu or Debian image into the pool `pc-templates` as
   `pc-probe-<installation id>`, puts it on that network with a fixed address (the one after the
   gateway, over cloud-init) and starts it. The image is resolved as a tenant's server create
   resolves one, in the provider's catalog, from the copy on that node, and it must be this
   portal's own: a template that Template updates imported for this provider, or one the
   provider's `config.templates` names with its VM id. An import counts only when it finished
   and the template now at its node and VM id still has the import's name and source digest
   (the tag `pc-src-…`): Proxmox gives the VM id of a failed import, or of a template deleted by
   hand, to the next VM. Ubuntu before Debian, then the newest build (the `pc-v-` stamp,
   compared across images: a later build of Ubuntu 24.04 is taken before an earlier build of
   26.04). A published template in `pc-templates` that is neither is never cloned: on a Proxmox
   cluster that several portals share it can be another party's. The clone's disk goes to the
   store a tenant server's disk goes to on that node (the provider's default storage profile;
   without one, the template's own store). Without such an image on that node the test stops
   before step 2 (`409 no_os_template`, which names the published templates it did not take):
   import and publish one under Template updates. With the scheduler off nothing is published by
   itself. A site whose published images were all built outside Template updates (tagged by the
   image pipeline) gets this refusal until it imports one. Naming a template in
   `config.templates` with its VM id and node also satisfies the test, but it is not a setting
   of the test only: such an entry replaces the discovered image of that slug in the tenant
   catalog, with its copies on other nodes, so on a site with several nodes every tenant server
   of that image is then created from that one template on that one node. Prefer the import; pin
   only on a site with one node, or where that is what you want for tenants as well. The answer of the start and the result name the image, its template, the node and the
   store (`image`, `template`, `node`, `storage`).
4. Through the guest agent it opens one TCP connection to each target (at most 8) and one to the
   platform cluster's own API address, each with a 5 second limit.
5. It stops and destroys the VM, deletes the network and applies SDN: after a pass, after a
   failure, and after its 8 minute limit. What it could not remove is listed with the command to
   run. The next test first removes what an earlier one left (a ProxCloud restart in the middle of
   a test leaves the VM and the network until then). A test cut off that way reads as `error`
   12 minutes after its start, with what it may have left, and the button works again. The
   cleanup destroys a VM only when it has the test's name, is in `pc-templates`, is no template
   and carries the tag `pc-probe`; a VM with the name and without the tag (a clone cut off before
   it was tagged, or not the test's at all) is listed and left, and the next test does not start
   until you removed it. In a zone with a DHCP server Proxmox gives the VM's NIC an address of
   the range by itself, which the test does not use, and may keep that mapping on the node after
   the VM is gone (a line in `/etc/dnsmasq.d/<zone>/ethers` and in
   `/var/lib/misc/dnsmasq.<zone>.leases`). ProxCloud can neither read nor remove those files, so
   the result names them (`notes`) with what to delete; they do no harm while no other network
   uses that /28.

The result, read with `GET` on the same path:

| State | Meaning |
|---|---|
| `passed` | Every target opened from the tenant network (a refused connection counts: the address answered), and the platform's own API address did not answer, as the isolation rules want |
| `failed` | A target the ProxCloud host opens did not answer from the tenant network: the path is closed on that node (when only port 5432 was tried, a database's `allowedCidrs` can give the same result, and the message says so). Or the platform's own API address answered: tenants reach what the isolation rules should keep from them (see the Check row `isolation`) |
| `error` | The test could not be done (the clone failed, the guest agent never answered, the limit passed): nothing is known about the path |

One test covers one node. The path depends on the pair of nodes (where the tenant's VM runs,
where the platform machine that holds the address runs), so on a site with several nodes test
each node that hosts a platform machine, and again after a load balancer address moved. The test
is refused during a run of the installation (`409 run_active`), while another test runs
(`409 probe_running`), before the first install (`409 not_installed`: nothing listens yet), and
when the provider's default zone is a VLAN zone (`409 vlan_zone`: no node translates there, and a
test network would need its own VLAN and gateway on your router; test from a tenant's server).
The last test is kept (`GET …/tenant-path-probe`) until the next one. **Remove** deletes it with
the recorded status, and an install starts without one, so a platform installed anew answers
`404 no_probe` until its own first test (up to v0.9.0 it answered the removed platform's verdict,
which was about other machines; found on a lab on 2026-11-19, the fix is not run on a lab).
**Not verified on a lab:** no lab run of the test has ended with a verdict. Its one lab run
(2026-11-19, a `simple` zone with DHCP) ended `error`: the test then took the first published
Ubuntu template in slug order, which was a template of 2026-11-06 that this portal had not
imported, cloned it onto that template's own store, and waited for an address from the zone's
DHCP that never came (the guest agent answered, the NIC had no IPv4 address, and the zone's
dnsmasq logged no request; why was not determined, the VM is gone). Since then the test takes
only an image of this portal's own, clones it to the provider's disk store and gives the VM a
fixed address, so it no longer depends on a DHCP answer. That is covered by tests against a fake
Proxmox API and was not run on a lab; the lab test that would show it: with the simple zone as
the default zone and a tenant cluster running, start the test on a node that also holds a
template this portal did not import, and expect `image` to name the imported one and the state
`passed` or `failed`, not `error`. Its first lab verdict is to be the reproduction of the
production finding (`run-1` lab test "reproduce": expected `failed` from the node that holds the
address with a `simple` tenant zone, `passed` from another node).

**A new one-node site: let the node route the platform network.** Choose **Routed by the node**
in step 1 (`spec.network.mode: routed`) and ProxCloud makes the network at the install:
[The platform network: bridge, VLAN tag or routed](#the-platform-network-bridge-vlan-tag-or-routed).
The same network made by hand also works with mode `bridge`: a vnet of a `simple` SDN zone with
one subnet whose gateway is the platform gateway and with SNAT ticked (Datacenter → SDN in
Proxmox, then Apply), entered as the platform bridge. SNAT is for the platform machines' own way out: the node translates what they send
through its uplink, so the answers from the internet (image pulls during the install) come back
to the node. Without SNAT the site's router must have the route below; a route on the ProxCloud
host alone then leaves the platform machines without a return path from the internet and the
install fails at its image pulls. Proxmox puts
the gateway address on the node, so a tenant's packet is routed inside the node and is not
translated on the way (the zone's SNAT rule only matches what leaves through the node's uplink).
Consequences:

- The platform sees a tenant's real address. A database's `allowedCidrs` then hold tenant subnets,
  not the node's address ([managed-dbaas.md](managed-dbaas.md)).
- Everything outside the node (the ProxCloud host, your workstation) needs a route "platform
  network via the node's address", on the site's router or, with SNAT on the subnet, on the host
  itself: without it the API container reaches neither the seed nor the cluster's API address,
  and the run fails.
- It is a layout for **one node only**: a vnet of a `simple` zone is a separate network on each
  node, and the platform bridge must be one layer-2 segment
  ([What no check reads](#what-no-check-reads)).

The layout is not run anywhere yet: not on a lab, not on a production site.

#### An existing VLAN site with a directly connected platform bridge: SNAT only

If the node already has a connected IPv4 address on the platform bridge, look up the route **for forwarded tenant
traffic** to the load balancer range. Use a tenant source and its incoming vnet; a lookup for the
node's own traffic is not enough. If the lookup shows direct egress on the platform bridge
(e.g. `dev platform0` with no `via`), add only a source NAT rule. Match the provider's tenant
`cidrPool`, the load balancer range and the outgoing bridge; translate to the node's existing
address on that bridge. Use your own values in place of these documentation examples:

```sh
ip route get 192.0.2.100 from 198.51.100.10 iif tenant0
```

**Apply.** On each relevant node, first confirm direct egress to the load balancer destinations
and inspect existing NAT rules (`iptables -w -t nat -S POSTROUTING`). If a rule you already manage
does the same translation, verify it rather than adding another. Otherwise, as root, insert this
specific rule before broader NAT rules. Use a comment unique to this rule on the node.

```sh
iptables -w -t nat -C POSTROUTING -s 198.51.100.0/24 -o platform0 -m iprange \
    --dst-range 192.0.2.100-192.0.2.119 -m comment --comment proxcloud-tenant-lb-snat \
    -j SNAT --to-source 192.0.2.2 2>/dev/null || \
iptables -w -t nat -I POSTROUTING 1 -s 198.51.100.0/24 -o platform0 -m iprange \
    --dst-range 192.0.2.100-192.0.2.119 -m comment --comment proxcloud-tenant-lb-snat \
    -j SNAT --to-source 192.0.2.2
```

**Verify.** Repeat the forwarded route lookup, check that the exact rule is present and its comment
appears once, then test a connection from a tenant machine to a service in the load balancer range.

```sh
iptables -w -t nat -C POSTROUTING -s 198.51.100.0/24 -o platform0 -m iprange \
    --dst-range 192.0.2.100-192.0.2.119 -m comment --comment proxcloud-tenant-lb-snat \
    -j SNAT --to-source 192.0.2.2 && \
iptables-save -t nat | grep -Ec -- '--comment "?proxcloud-tenant-lb-snat"?([[:space:]]|$)'  # expect 1
```

**Persist.** The manual rule is lost at reboot; do not assume it survives an SDN Apply. Put the
guarded apply command above on one `post-up` line in the `iface` stanza for the bridge holding the
node's platform address (`platform0` in this example). Put the guarded delete command below on one
`post-down` line in the same stanza: keep the `if` through `fi` on one line, with `;` before `fi`,
and leave out the count command. Use the bridge's existing stanza in `/etc/network/interfaces`
if it is defined there. If Proxmox SDN defines it, a file of your own under `/etc/network/interfaces.d/`
can carry the hooks for that bridge only if ifupdown2 merges the stanzas on your node. The node's
address must be in such a file too: a reload removes one that was added with `ip addr add`. A reload
can interrupt connectivity, and the hook arrangement is not lab-verified. After a reboot or SDN
Apply, use the **Verify** steps above. The node leg command below is not for this setup: it stops on
a node that has a connected address on the platform bridge.

**Undo.** Remove both hooks if you installed them, then remove the exact runtime rule and check
that its comment no longer appears. If you find a duplicate of this exact rule, run the guarded
delete again and recheck. Do not flush the chain.

```sh
if iptables -w -t nat -C POSTROUTING -s 198.51.100.0/24 -o platform0 -m iprange \
    --dst-range 192.0.2.100-192.0.2.119 -m comment --comment proxcloud-tenant-lb-snat \
    -j SNAT --to-source 192.0.2.2 2>/dev/null; then
    iptables -w -t nat -D POSTROUTING -s 198.51.100.0/24 -o platform0 -m iprange \
        --dst-range 192.0.2.100-192.0.2.119 -m comment --comment proxcloud-tenant-lb-snat \
        -j SNAT --to-source 192.0.2.2
fi
iptables-save -t nat | grep -Ec -- '--comment "?proxcloud-tenant-lb-snat"?([[:space:]]|$)'  # expect 0
```

This rule covers only the platform's load balancer range. With `separate` sandbox placement, the
sandbox proxy has its own address outside that range. If tenant traffic to that address needs
the same correction, verify its route separately and use a separate matching rule for that address,
which the node leg command does not add: it stops on such a node.

One QA site observed that this single rule was enough; do not add a duplicate address or policy
route when the direct route already exists. The database sees the translated bridge address:
customers add it to their database's allowed networks as a `/32` (for example `192.0.2.2/32`),
using each applicable address supplied by the operator. See [Managed databases](managed-dbaas.md).

#### An existing VLAN site without direct egress: add a dedicated leg

If either prerequisite above is missing, run the node leg command. The node gets an
address of its own on the platform bridge, its *leg*, and sends tenant traffic for the platform
network out through it. The packet then no longer passes the router and never enters the node a
second time. **Node leg command** in step 3 of the page makes the command for your site; the API
answers the same text:

```
GET /api/v1/admin/setup/proxmox-script?installation=<installation id>&leg=<address, or empty>
```

1. Choose a free address of the platform network for the node: not the gateway, the seed or the API
   address, and outside the node range and the load balancer range. A node that has a leg already
   keeps it: leave the address empty. For a **new** leg first add `<leg>/32` to the `allowedCidrs` of
   the databases that tenants use: from then on the platform sees the leg as the source of every
   subnet of the tenant pool, **also of subnets with SNAT off**, and a list that holds only a tenant's
   own subnet shuts that tenant out. With the leg allowed, every tenant of the site passes that
   filter: the database's password and TLS separate them ([managed-dbaas.md](managed-dbaas.md)).
2. Paste the command into a root shell on **every node that translates tenant traffic and can host a
   platform machine or a managed database**, each with an address of its own. For an EVPN zone that
   is every exit node.
3. **Test the tenant path**, and replace the workers that did not join (above).

The API refuses the command (400, with the reason) where it does not belong: the network mode is
`routed` or has a VLAN tag, the platform bridge is no vnet of a VLAN zone, the provider's default zone
is a VLAN zone (and no tenant's network is left in another one), or the address is outside the network or used by the installation. The command itself
stops and changes nothing when:

- the main routing table uses the platform bridge. A node with a connected address there gets no leg. When the
  route lookup of [SNAT only](#an-existing-vlan-site-with-a-directly-connected-platform-bridge-snat-only) shows
  that tenant traffic leaves on that bridge directly, the one SNAT rule is what it lacks. A leg added
  without `noprefixroute` looks the same: remove its route from the main table and run the command again. Any
  other route over the bridge the command names;
- the kernel setting `arp_ignore` is neither 0, 1 nor 3. The larger of `net.ipv4.conf.all.arp_ignore` and
  `net.ipv4.conf.<bridge>.arp_ignore` counts. With 2 the node answers for an address only to machines in the
  address's own subnet, and the leg is a `/32`: a leg made by hand as a `/24` works there and the same leg as a
  `/32` cuts the tenants off. The command does not change the setting. Do not raise it later either;
- `/etc/network/interfaces` does not read every file of `/etc/network/interfaces.d`
  (`source /etc/network/interfaces.d/*`);
- the address is in use, by another machine (also that of a leg which a reload has taken away) or on
  another interface of the node;
- the node has another leg, the bridge holds an address that no rule and no leg file calls a leg, or they
  name different ones;
- `/etc/network/interfaces` or another file of `/etc/network/interfaces.d` holds a leg or a part of one: the leg's
  address, a policy rule from the tenant pool to the platform network, the routing table 140, or the rule priorities
  1400 and 1401. It names the file and the lines. Take out only lines that are the leg. A line that the node needs for
  something else must get another table or priority first. A rule for the node's own traffic to the platform network
  is no part of a leg, and the command leaves it alone;
- the address on the bridge expires (`valid_lft` of `ip addr show` is not `forever`): the leg would go with it;
- a leg file (`zz-proxcloud-tenant-leg` or `pc-tenant-leg`) holds a line that the command does not know as a part
  of one leg of this bridge, platform network and tenant pool: an IPv6 address, a route of your own, a `post-down`
  line. The command replaces the whole file, so such a line would be lost at the next reload or reboot. It names
  the lines: move them to a file of another name, below a line `iface <bridge>` of their own. Without that line
  every reload fails and drops them;
- the rule priorities 1400 and 1401 or the routing table 140 hold anything but the leg's own rules and route, or any
  other policy rule uses table 140, also while that table is empty: the leg's route would take that rule's traffic.

It adds the leg's own address, route, rules and SNAT rule and configures nothing anew, so what else is on
the bridge or on the port under it stays as it is. Two runs at once wait for each other, and the second
finds the leg of the first.

What it does, here for the bridge `plat140`, the network `192.0.2.0/24` and the tenant pool
`198.51.100.0/24` (`cidrPool`), with the address left empty. Take the command for your site from the
page: these values are examples.

<!-- generated: GET /api/v1/admin/setup/proxmox-script?installation=<id>&leg= -->
```sh
# ProxCloud: the leg of this node on the platform network, for the traffic of tenants.
# Paste into a root shell on the node. Safe to run again.
bash -c "$(cat <<'NODE_LEG'
set -eu
PC_BR='plat140'; PC_NET='192.0.2.0/24'; PC_POOL='198.51.100.0/24'; PC_ASKED=''
PC_F=/etc/network/interfaces.d/zz-proxcloud-tenant-leg # beside the file "sdn", which every SDN apply writes anew
PC_OLD=/etc/network/interfaces.d/pc-tenant-leg # a file written by hand, from the docs before v0.17
stop() { echo "STOP: $*. Nothing was changed."; exit 1; }
fail() { echo "NOT IN PLACE: $1. Tenants may be cut off: run this command again"; exit 1; }
have() { ip -4 -o addr show dev "$PC_BR" | awk '{print $4}'; }
bare() { sed 's,/.*,,' | sort -u; }
rule() { ip -N rule show pref "$1" | sed 's/^[0-9]*:[[:space:]]*//; s/[[:space:]]*$//'; }
num() { local IFS=.; set -- $1; echo $(((10#$1 << 24) + (10#$2 << 16) + (10#$3 << 8) + 10#$4)); }
host() { local n=$(($(num "$1") - $(num "${2%/*}"))); [ $n -gt 0 ] && [ $n -lt $(((1 << (32 - ${2#*/})) - 1)) ]; }
# all that must hold before a change, from what the node says now. PC_WAS: the addresses of the bridge; PC_HAS: the leg this node has or had
look() {
  local says f a c d x
  [ -d "/sys/class/net/$PC_BR/bridge" ] || stop "this node has no bridge $PC_BR"
  a=$(cat /proc/sys/net/ipv4/conf/all/arp_ignore "/proc/sys/net/ipv4/conf/$PC_BR/arp_ignore"); a=$(echo "$a" | sort -n | tail -n 1)
  # with 2 the kernel answers only a sender of the address's own subnet, and a /32 has none; with 8 it answers nobody
  [[ $a == [013] ]] || stop "arp_ignore is $a on $PC_BR (the larger of net.ipv4.conf.all.arp_ignore and net.ipv4.conf.$PC_BR.arp_ignore), so this node would not answer for the leg, which is a /32, and tenants would be cut off. This command does not change the setting: set both to 0 or 1 if your site allows it, then run this again"
  grep -Eq '^[[:space:]]*source[[:space:]]+/etc/network/interfaces\.d/\*[[:space:]]*$' /etc/network/interfaces || stop "/etc/network/interfaces does not have the line: source /etc/network/interfaces.d/*"
  a=$(ip -4 route show table main dev "$PC_BR"); c=$(ip -4 route show table main proto kernel dev "$PC_BR")
  [ -z "$c" ] || stop "the main routing table uses $PC_BR: this node has a connected address there and gets no leg. If tenants do not reach the platform, look up the route of their traffic first (docs/managed-services.md, \"SNAT only\"): only when it leaves on $PC_BR with no router between is one SNAT rule what is missing. (A leg added without noprefixroute looks the same: remove its route, then run this again)"
  [ -z "$a" ] || stop "the main routing table has a route over $PC_BR: $(echo $a). This command is made for a bridge without one. If nothing needs that route, remove it and run this again"
  a=$(ip -4 -o addr show dev "$PC_BR" dynamic | awk '{print $4}')
  [ -z "$a" ] || stop "$PC_BR has an address that expires (valid_lft): $(echo $a). A leg must stay: make the address permanent, then run this again"
  PC_WAS=$(have); PC_HAS=$(echo "$PC_WAS" | bare)
  [ "$(echo "$PC_HAS" | grep -c .)" -le 1 ] || stop "$PC_BR has more than one address: $(echo $PC_HAS)"
  # what says that an address is a leg: a leg file, or the rule of a leg made by hand, which stays when a reload takes the address away
  says=$(rule 1401 | sed -nE "s,^from ([0-9.]+) to $PC_NET lookup 140$,\1,p")
  for f in "$PC_F" "$PC_OLD"; do
    [ -e "$f" ] || continue
    # this command replaces the whole file, so every line in it (d) must be one that it knows as a part of the one leg (a) that the rule 1401 names. x: the others
    d=$(sed -E 's/[[:space:]]+/ /g; s/^ //; s/ $//; /^(#|$)/d' "$f")
    a=$(echo "$d" | sed -nE "s,^post-up .*ip rule add pref 1401 from ([0-9.]+)(/32)? to $PC_NET lookup 140( .*)?$,\1,p" | sort -u | paste -sd ' ' -)
    c="ip addr (add|replace) $a/(32|${PC_NET#*/}) dev $PC_BR( noprefixroute)?|ip route (add|replace) $PC_NET dev $PC_BR( scope link)? src $a table 140"
    c="$c|ip rule (del|list) pref 140[01]|ip rule add pref 1400 from $PC_POOL to $PC_NET lookup 140|ip rule add pref 1401 from $a(/32)? to $PC_NET lookup 140"
    x="-s $PC_POOL -d $PC_NET -o $PC_BR -j SNAT --to-source $a"
    c="($c|iptables( -w)? -t nat -[CIA] POSTROUTING( 1)? $x|grep -q [.]|true)( 2>/dev/null)?"
    c="($c|[{] echo '[*]nat'; echo '-D POSTROUTING $x'; echo '-I POSTROUTING 1 $x'; echo COMMIT; [}] [|] iptables-restore -w -n)"
    x=$(echo "$d" | grep -vxE "auto $PC_BR|iface $PC_BR( inet (manual|static))?|address $a(/32)?|post-up $c( ?(;|&&|[|][|]?) ?$c)*" || true)
    [ -n "$a" ] && [ -z "$x" ] && echo "$d" | grep -q '^iface ' && echo "$d" | grep -qE '^(address|post-up ip addr) ' ||
      stop "$f is not one leg on $PC_BR for $PC_POOL to $PC_NET${x:+. Not a part of it: $(echo "$x" | sed 's/.*/"&"/' | paste -sd ' ' -)}. This command replaces the file. If those lines are something else, move them to a file of another name there, below a line \"iface $PC_BR\" of their own: without that line every reload fails and drops them. If they are the leg in other words, or if the file is not for this platform, move the whole file out of /etc/network/interfaces.d. Then reload nothing and run this again"
    says="$says $a"
  done
  says=$(echo $says | xargs -n 1 | sort -u)
  [ "$(echo "$says" | grep -c .)" -le 1 ] || stop "the leg files and the rule 1401 name more than one address: $(echo $says)"
  [ -n "$PC_ASKED$says" ] || [ -z "$PC_HAS" ] || stop "$PC_BR has the address $PC_HAS and nothing says that it is a leg: enter it as the address if it is"
  PC_HAS=${PC_HAS:-$says}
  [ -z "$says" ] || [ "$says" = "$PC_HAS" ] || stop "$PC_BR has the address $PC_HAS, but the leg file or the rule 1401 names $says"
  # kept, whatever it is: tenants' databases may name it
  PC_LEG=${PC_ASKED:-$PC_HAS}
  [ -n "$PC_LEG" ] || stop "this node has no leg yet: enter a free address of $PC_NET"
  [ -z "$PC_HAS" ] || [ "$PC_HAS" = "$PC_LEG" ] || stop "$PC_BR has the address $PC_HAS, not $PC_LEG"
  host "$PC_LEG" "$PC_NET" || stop "$PC_LEG is not a host address of $PC_NET"
  a=$(ip -4 -o addr show to "$PC_LEG" | awk '{print $2}' | grep -vxF "$PC_BR" || true)
  [ -z "$a" ] || stop "this node has $PC_LEG on $(echo $a) already"
  # an active line of another file that is a part of a leg, however it is spaced: the leg's address, a rule from the tenants to this network,
  # table 140, the priorities 1400 and 1401. A rule of the node itself to this network is none
  c="[[:space:]]+"; a="$PC_LEG|from$c$PC_POOL$c(.*$c)?to$c$PC_NET|to$c$PC_NET$c(.*$c)?from$c$PC_POOL|(lookup|table)${c}140|(pref[a-z]*|prio[a-z]*|order)${c}140[01]"
  a=$(grep -HsE "^[[:space:]]*[^#[:space:]](.*[^0-9.])?($a)([^0-9.]|$)" /etc/network/interfaces /etc/network/interfaces.d/* | grep -v -e "^$PC_F:" -e "^$PC_OLD:" -e 'ip -6 ' | sed -E 's/:[[:space:]]*/: /; s/.*/"&"/' | paste -sd ' ' -)
  [ -z "$a" ] || stop "a leg, or a part of one, is written in another file too: $a. If these lines are the leg, take them out of the file (or move the file out of /etc/network/interfaces.d when it holds nothing else), reload nothing, and run this again. If this node needs one of them for something else, keep it: this command works only when that line uses another address, table and priority"
  PC_R0="from $PC_POOL to $PC_NET lookup 140"; PC_R1="from $PC_LEG to $PC_NET lookup 140"
  # also a rule that finds nothing in table 140 today: it would find the leg's route
  a=$(ip -4 -N rule show); a=$(echo "$a" | sed -E 's/[[:space:]]+/ /g; s/ $//' | grep -E '^140[01]:| lookup 140( |$)' | grep -vxF -e "1400: $PC_R0" -e "1401: $PC_R1" || true)
  [ -z "$a" ] || stop "the rule priorities 1400 and 1401 or the routing table 140 are used by something else (ip rule): $(echo $a)"
  # of all tables: a read of table 140 alone fails for a table without a route as it does for one that cannot be read
  a=$(ip -N -4 -o route show table all) || stop "the routes of this node could not be read"
  a=$(echo "$a" | sed 's/$/ /' | grep ' table 140 ' | grep -vxE "$PC_NET dev $PC_BR table 140( proto [0-9]+)?( scope 253)? src $PC_LEG( linkdown)? *" || true)
  [ -z "$a" ] || stop "the routing table 140 is used by something else: $(echo $a)"
  # the leg's SNAT rule goes before every other rule. Before a wider one that is right. A rule that spares some tenant traffic on this bridge
  # from NAT, or gives it another source, would end. x: the rules for another interface (041 is the exclamation mark), and those that end nothing, left out
  PC_SNAT="-s $PC_POOL -d $PC_NET -o $PC_BR -j SNAT --to-source $PC_LEG"
  a=$(iptables -w -t nat -S POSTROUTING) || stop "the NAT rules of this node could not be read"
  x='$1 == "-A" { for (i = 4; i < NF; i++) if ($i == "-o") { o = $(i + 1); if ($(i - 1) == "\041" || o == br || o ~ /[+]$/) continue; next } print }'
  a=$(echo "$a" | awk -v br="$PC_BR" "$x" | grep -E ' -j (ACCEPT|RETURN|SNAT|MASQUERADE|NETMAP)( |$)' | grep -vxF -e "-A POSTROUTING $PC_SNAT" |
    grep -vxE -e "-A POSTROUTING( -s [0-9./]+)?([^-]* -o [^ ]+)? -j (MASQUERADE|SNAT --to-source [0-9.]+)( --random(-fully)?)?" | sed 's/.*/"&"/' | paste -sd ' ' - || true)
  [ -z "$a" ] || stop "this node has NAT rules of its own that can match tenant traffic on $PC_BR, and the leg's rule would come before them at every network reload: $a. If nothing needs them, delete them where they are written and run this again. If this node needs them, this command is not made for it"
}
free() { # whenever the bridge has no address: that of a leg which comes back was free for anybody, and so it was during a wait
  [ -z "$PC_WAS" ] || return 0
  arping -V 2>&1 | grep -q iputils || stop "the package iputils-arping is needed to see whether $PC_LEG is free"
  arping -q -D "$@" -I "$PC_BR" "$PC_LEG" || stop "$PC_LEG is in use on $PC_BR"
}
umask 022
look; free -c 2 -w 3
# the lock of ifupdown2, to the end: a reload that runs already would take the address away again, and neither a reload nor
# another run of this command may start before the leg is whole. What was read before the wait is read again
exec 9>>/run/network/.lock
flock -w 120 9 || stop "a network reload, or another run of this command, has not ended"
look; free -c 1 -w 1
PC_ROUTE="$PC_NET dev $PC_BR( proto [a-z]+)?( scope link)? src $PC_LEG( linkdown)?[[:space:]]*"
# the SNAT rule goes to the first place at every reload, in one step: the hook of another interface may have put a wider
# rule before it. No backslash in the file: ifupdown2 makes a space of it
cat > /etc/network/.proxcloud-tenant-leg.new <<LEG
# Written by the ProxCloud node leg command. The address is a /32 of its own stanza: a reload keeps it.
iface $PC_BR
    address $PC_LEG/32
    post-up ip route replace $PC_NET dev $PC_BR src $PC_LEG table 140
    post-up ip rule add pref 1400 $PC_R0 2>/dev/null || true
    post-up ip rule add pref 1401 $PC_R1 2>/dev/null || true
    post-up iptables -w -t nat -C POSTROUTING $PC_SNAT 2>/dev/null && { echo '*nat'; echo '-D POSTROUTING $PC_SNAT'; echo '-I POSTROUTING 1 $PC_SNAT'; echo COMMIT; } | iptables-restore -w -n || iptables -w -t nat -I POSTROUTING 1 $PC_SNAT
LEG
mv /etc/network/.proxcloud-tenant-leg.new "$PC_F"
# only now: one of the two files is there at every moment. The old one is kept, where no reload reads it
if [ -e "$PC_OLD" ]; then mv --backup=numbered "$PC_OLD" /etc/network/pc-tenant-leg.replaced; fi
# a leg made by hand: the same address as a /32 first, then its old form goes, so the address and its route never go away.
# Not while another address is there: the kernel can delete it with the old form, as a secondary of the same network
echo "$PC_WAS" | grep -qxF "$PC_LEG/32" || ip addr add "$PC_LEG/32" dev "$PC_BR" || fail "the address"
if [ "$(have | bare)" = "$PC_LEG" ]; then for a in $PC_WAS; do [ "$a" = "$PC_LEG/32" ] || ip addr del "$a" dev "$PC_BR" || true; done; fi
sed -n 's/^ *post-up //p' "$PC_F" | bash || true # what a reload runs
[ "$(have | xargs)" = "$PC_LEG/32" ] || fail "the address ($PC_BR has $(echo $(have)))"
ip -4 route show table 140 | xargs | grep -qxE "$PC_ROUTE" || fail "the route"
[ "$(rule 1400)" = "$PC_R0" ] && [ "$(rule 1401)" = "$PC_R1" ] || fail "the two rules"
[ "$(iptables -w -t nat -S POSTROUTING 1)" = "-A POSTROUTING $PC_SNAT" ] || fail "the SNAT rule, as the first one of POSTROUTING"
[ -n "$PC_HAS" ] || echo "New: the platform sees $PC_LEG as the source of all tenant traffic that takes this leg, also from subnets with SNAT off. The allowedCidrs of the databases must hold it."
echo "The leg $PC_LEG on $PC_BR is set up and stays over network reloads and reboots. This command opens no connection: now test the path from a tenant (docs/managed-services.md, \"Test the tenant path\"). A rule of this node with a priority below 1400 (ip rule) can still send tenants another way, and so can a NAT rule that is put before the leg's later. If this node has such rules of its own, test again after the next network reload."
NODE_LEG
)"
```

**Why a file, and why this one.** Every network reload takes an address off the bridge that is in no
file, also when nothing changed. Proxmox reloads the network at **every SDN Apply, every Apply
Configuration on a node's network page and every reboot**, and ProxCloud applies SDN whenever a
customer creates or deletes a network. A leg added with `ip addr add` is therefore lost at the next
one, and every tenant cluster and database of the site loses the platform at once. The command writes
the address as `address <leg>/32` into `/etc/network/interfaces.d/zz-proxcloud-tenant-leg`: a reload
then leaves it alone, and a reboot brings it back.

**A leg you made by hand: run the command, with the address empty.** It keeps the address, so the
`allowedCidrs` of the databases stay valid, and it takes the old form over without a moment in which
the path is closed: the new address, route and rules are there before the old ones go. It does so under
the lock of Proxmox's network reload. A reload that runs already takes a leg made with `ip addr add` away
first: the command lets it end, looks whether the address is still free and puts it back, which cost the
tenants two to five seconds in our tests. A reload that somebody starts while the command makes its change
(well under a second) ends with `Another instance of this program is already running`: apply again.

- **A leg made with `ip addr add`** (the commands of this page before v0.17). ProxCloud sees it and
  pauses network changes on the site until the command has run: creating and deleting networks and
  **Test the tenant path** are refused, and nothing that runs is touched. The operator console says so
  on the provider's page. `config.network.applyGuard: "off"` on the provider switches the pause off;
  the next network change then cuts every tenant off the platform.
  **ProxCloud does not see such a leg when anything else configures the bridge too**: any other `iface plat140`
  stanza, in `/etc/network/interfaces` or in any file of `/etc/network/interfaces.d`, whatever its name or place (for
  an IPv6 address, say). Proxmox shows the state of one stanza only, and then it is not the one with the fault. So
  nothing pauses, the Check and the installer say nothing, and the next network change removes the leg. On the node
  `grep -rnE 'iface\s+plat140' /etc/network/interfaces*` shows every stanza. Proxmox's own is in the file `sdn`. If
  there is any other, you must run the command before anything applies the network. If the leg goes at a network change
  of ProxCloud all the same, the console says so within some minutes
  ([below](#after-a-network-change-the-test-of-the-path)).
- **The file `/etc/network/interfaces.d/pc-tenant-leg`** (the persistent form of this page before
  v0.17, or one you wrote yourself). If you wrote it, run the command: it writes its own file and moves
  yours to `/etc/network/pc-tenant-leg.replaced`, which no reload reads. When your file holds more than the
  leg, the command stops and names those lines (above). **The
  console cannot see this form**, so nothing reminds you. The form of the docs loses single
  connections at each reload, because it deletes and adds the address again.
- **The same lines in a file of another name, or on a `dummy` interface of your own** (the other form of
  this page before v0.17). The command stops and names the file: beside the command's file its lines
  would delete and add the rules at every reload. Move the file out of `/etc/network/interfaces.d`,
  reload nothing, and run the command again.
- **A leg that a reload has taken away already.** The rules are still there and name the address: the
  command, with the address empty, puts the same one back, unless another machine uses it now.

**The pause without a leg: an IPv6 address from a router advertisement.** Proxmox reports
`error <bridge>` for such an address on the platform bridge as it does for a leg made by hand, and
ProxCloud cannot tell the two apart, so it pauses network changes for either. A node takes no such
address by default: Proxmox's network reload turns IPv6 forwarding on for the bridge, and the kernel
then ignores router advertisements. It takes one where the router of the platform VLAN sends them and
the node has `net.ipv6.conf.all.accept_ra = 2`. `ip addr show dev plat140` on the named node tells: a
leg is an `inet` line, this address an `inet6` line with `dynamic`. On a node that needs a leg (above)
run the command, which ends the pause too. On any other node switch IPv6 off for that bridge, as root.
It reloads nothing, holds over reloads and reboots, and leaves the IPv6 of the machines on the VLAN
alone (`accept_ra = 0` for the bridge does not hold: the next reload sets it back):

<!-- node leg: no IPv6 on the bridge -->
```sh
echo 'net.ipv6.conf.plat140.disable_ipv6 = 1' > /etc/sysctl.d/90-plat140.conf
sysctl -p /etc/sysctl.d/90-plat140.conf
```

**The pause without a leg: a connected address added by hand.** A node that needs
[SNAT only](#an-existing-vlan-site-with-a-directly-connected-platform-bridge-snat-only) has an address on the
platform bridge and a route over it in the main table. When that address was added with `ip addr add`, Proxmox
reports `error <bridge>` too, and the node leg command does not help: it stops, because such a node gets no leg. Write
the address into a file, as root on the node. The file only describes what the node has already: it reloads nothing,
ends the pause, and the address then stays over reloads and reboots. Use your bridge, address and prefix length:

<!-- node leg: a connected address in a file -->
```sh
printf 'iface plat140\n    address 192.0.2.2/24\n' > /etc/network/interfaces.d/zz-platform-address
```

ProxCloud looks for a leg only where a node may need one, on the sites that the command is made for: a
site whose tenant zone is a VLAN zone is not paused for the state of its platform bridge. (One
exception: another provider's installation, with another kind of tenant zone, names a bridge of the
same name.)

**The other reasons for a pause.** A node that runs an older SDN configuration, where Proxmox does not
say whether a leg was added by hand; a node that does not answer; a network edit of a node, or an SDN
edit, that somebody saved and did not apply. The provider's page names the node or the object and what
to do ([api.md](api.md) has the rules).

The installer asks before it applies SDN too (`make add-node`, and an installer run that creates or changes the
sandbox network) and stops with the reason. It looks for a leg on one bridge only, `services.network.bridge` of its
settings, which `mode: split` uses. On an installer site whose platform was made on this page that setting is empty
as a rule: the installer then finds unapplied edits and **no leg**, so run the node leg command before
`make add-node`. It also misses a leg on a bridge that has any other `iface` stanza (above). **Proxmox's own pages do not ask at all**: run the command before you apply anything there.

**A site whose services cluster the installer built (`mode: split`).** The portal knows no installation there
([This path or the installer](#this-path-or-the-installer)). It does not look for a leg, so a customer's new network
still removes one that was added by hand, and the page shows no node leg command. Take the command from above, put
your own values into its line `PC_BR=…` (`PC_BR` is `services.network.bridge`, `PC_NET` the platform network as
`192.0.2.0/24`, `PC_POOL` is `network.cidr_pool`; `PC_ASKED` stays empty for a leg that the node has), and run it
before the next network change. It is for the layout described above only: the bridge is a vnet of a VLAN zone, and
the tenants' zone is not a VLAN zone. When the leg goes at a customer's network change all the same, the provider's page
says so ([below](#after-a-network-change-the-test-of-the-path)).

Once the command has run, Proxmox shows the state of the leg's file for the platform vnet, not that of
the vnet's own definition. A fault of the vnet itself on that node (its VLAN port is missing, say) then
shows neither on Proxmox's SDN page nor to ProxCloud: `ifquery -c plat140` on the node prints both.

**Measured** with the ifupdown2 of Proxmox (3.3.0-1+pmx14), in containers and in a test VM with bridge
connection tracking on, not on a Proxmox node:

| Leg | Network reloads |
|---|---|
| made with `ip addr add` | lost at every reload; without it 0 of 3 connections opened |
| the file `pc-tenant-leg` of the earlier docs | 3 of 6,075 new connections failed in 8 reloads, the slowest took 4.0 s |
| the command's file (in a container) | 0 of 5,630 failed in 8 reloads, the slowest took 0.019 s |

Taking over a leg made by hand failed no connection in 6 runs. CI runs the command against that
ifupdown2 (`TestNodeLeg`). Not run: a real SDN Apply and a real reboot of a Proxmox node with the
command's file, several nodes with a leg each, and a tenant subnet with SNAT off (the address its
database sees before and after).

**To know.**

- The rules select tenant sources only and the main routing table gets no route, so the node's
  own traffic, the LAN and your other VMs keep their paths.
- The command checks that the leg is set up, not that a tenant's packet takes it. A policy rule with a priority
  below 1400 that matches tenant traffic (`ip rule`) can send it another way, and the path then stays closed. So
  **Test the tenant path**, or connect from a tenant's server, after every first run.
- The platform sees the leg's address as the source of every tenant that comes over it, also of subnets with SNAT off: a
  database's `allowedCidrs` must hold it (`192.0.2.2/32`), where they held the node's address or
  the tenant's subnet before.
- That holds while no wider SNAT rule comes before the leg's. The command puts the leg's rule first, and every network
  reload puts it first again, also when the hook of the port under the bridge has just inserted a wider one. (A
  connection that a tenant opens between the two hooks can fail.) A rule that is inserted **later** still wins: by a
  service, or at every reload by the hook of an interface that comes up after the bridge. Tenants are then cut off, or
  the platform sees another address. On a node with NAT rules of your own look after a network reload:
  `iptables -w -t nat -S POSTROUTING 1` must end with `--to-source <leg>`. Then test the tenant path once more.
- A NAT rule of your own that lets some tenant traffic on this bridge pass without NAT, or with another source, would no
  longer apply. The command stops and names such rules when they stand in `POSTROUTING`. It does not look into chains that
  `POSTROUTING` jumps to, and a rule you add later loses its place at the next network reload.
- One platform bridge per node: the file's name, the routing table 140 and the rule priorities 1400 and
  1401 are fixed, so a second installation with another platform bridge gets no leg on the same node.
- Another address: undo the leg first, then run the command with the new one. Databases whose
  `allowedCidrs` name the old address must be changed too.
- A platform network on a plain Linux bridge is not covered by the command.
- A tenant zone made by hand with Proxmox's `dedicated-vrf` option looks routes up in a table of its
  own and passes the leg by. ProxCloud makes no such zone.
- The path may be closed when the command ends with `NOT IN PLACE`: run it again.

Undo, as root on the node. It reads its values from the command's file, removes the leg's own address,
route, rules and SNAT rule (every copy of it) and nothing else, needs no reload, and closes the path of the tenants on that
node. It removes the file first. When it would take somebody else's rule or route along, when the file is not
exactly as the command wrote it or cannot be removed, or when the node's addresses, rules or routes cannot be read, it
stops, says why and changes nothing. When a part of the leg cannot be removed after that, it ends with `NOT COMPLETE`
and the commands that are left to run.
It does not bring `pc-tenant-leg.replaced` back:

<!-- node leg: undo -->
```sh
bash -c "$(cat <<'NODE_LEG'
F=/etc/network/interfaces.d/zz-proxcloud-tenant-leg
stop() { echo "STOP: $*. Nothing was changed."; exit 1; }
# not while the command or a network reload runs
exec 9>>/run/network/.lock
flock -w 120 9 || stop "the command or a network reload has not ended"
[ -e "$F" ] || stop "no leg file of the command on this node"
# the bridge, the leg, the tenant pool and the platform network, as the command wrote them
TEXT=$(sed -E 's/[[:space:]]+/ /g; s/^ //; s/ $//; /^(#|$)/d' "$F")
set -- $(echo "$TEXT" | sed -n 's/^iface //p; s,^address \(.*\)/32$,\1,p; s/.* pref 1400 from \(.*\) to \(.*\) lookup 140 .*/\1 \2/p')
SNAT="-s $3 -d $4 -o $1 -j SNAT --to-source $2"
# every line, or the file is not this command's to remove
[ "$TEXT" = "iface $1
address $2/32
post-up ip route replace $4 dev $1 src $2 table 140
post-up ip rule add pref 1400 from $3 to $4 lookup 140 2>/dev/null || true
post-up ip rule add pref 1401 from $2 to $4 lookup 140 2>/dev/null || true
post-up iptables -w -t nat -C POSTROUTING $SNAT 2>/dev/null && { echo '*nat'; echo '-D POSTROUTING $SNAT'; echo '-I POSTROUTING 1 $SNAT'; echo COMMIT; } | iptables-restore -w -n || iptables -w -t nat -I POSTROUTING 1 $SNAT" ] ||
  stop "$F is not as the command wrote it. Move the lines that are yours to a file of another name there, below a line \"iface $1\" of their own. If a line of the leg is missing or changed, move the whole file out of there. Then run the node leg command, which writes its file anew, and this again"
# before any filter: a read that failed is not an empty one
RULES=$(ip -N rule show) && ADDRS=$(ip -4 -o addr show) && ROUTES=$(ip -N -4 -o route show table all) || stop "the rules, addresses or routes of this node could not be read"
# "ip rule del" also takes a rule that has a further condition (fwmark, iif)
like() { echo "$RULES" | grep "^$1:" | grep -F "from $2 to $3 " | grep -E ' lookup 140( |$)' | grep -vE "^$1:[[:space:]]+from $2 to $3 lookup 140[[:space:]]*$"; }
[ -z "$(like 1400 "$3" "$4"; like 1401 "$2" "$4")" ] || stop "a rule of priority 1400 or 1401 differs from the leg's by a condition only. Delete or move it first"
# with the last address of a bridge the kernel drops every route over it, and with an address the routes that name it. The leg's own: the
# kernel's local route of its address, and the one in table 140
OVER=" src $2 "; [ "$(echo "$ADDRS" | awk -v br="$1" '$2 == br {print $4}')" != "$2/32" ] || OVER=" dev $1 "
MORE=$(echo "$ROUTES" | sed 's/$/ /' | grep -vxE "(2|local) $2 dev $1 table 255 proto 2 scope 254 src $2 *|$4 dev $1 table 140( proto [0-9]+)?( scope 253)? src $2( linkdown)? *" | grep -F -e "$OVER" -e " src $2 ")
[ -z "$MORE" ] || stop "other routes would go with the leg's address. Delete or move them first: $(echo $MORE)"
rm -f "$F" || stop "$F could not be removed, and the next network reload would bring the leg back"
# from here on nothing stops half way: what fails is named
LEFT=
try() { "$@" || LEFT="$LEFT
  $*"; }
try iptables -w -t nat -D POSTROUTING $SNAT
# every copy: a file from before the command may have added one at each reload
while [ -z "$LEFT" ]; do
  NAT=$(iptables -w -t nat -S POSTROUTING) || { LEFT="
  iptables -w -t nat -D POSTROUTING $SNAT # again and again, until it says that there is no such rule"; break; }
  echo "$NAT" | grep -qxF -e "-A POSTROUTING $SNAT" || break
  try iptables -w -t nat -D POSTROUTING $SNAT
done
try ip rule del pref 1400 from "$3" to "$4" lookup 140
try ip rule del pref 1401 from "$2" to "$4" lookup 140
# the address and the route went with the bridge, if it is gone
if [ -d "/sys/class/net/$1" ]; then try ip route del "$4" dev "$1" src "$2" table 140; try ip addr del "$2/32" dev "$1"; fi
[ -z "$LEFT" ] || { echo "NOT COMPLETE: the file is removed, but these commands failed. Run each again, unless what it removes is gone already (ip rule, ip route show table 140, ip addr, iptables -t nat -S):$LEFT"; exit 1; }
NODE_LEG
)"
```

For every other site (several nodes, tenants and platform machines on the same nodes) the layout
without a node in the path is the VLAN tenant zone with your own router (the row above).

#### After a network change: the test of the path

For 12 minutes after each network change that ProxCloud applies, it looks every minute whether the workers of the
tenant clusters still report to their API servers. They do that over the path from tenants to the platform every few
seconds. When not one worker on a Proxmox node reports any more, and at least one stopped in the 10 minutes after the change while its
server runs, the provider's page shows the red row **Tenants may be cut off from the platform** with the node and what
to do, the setup status names it in its step for networks, the audit log gets one **TENANT_PATH_LOST** event and the
API log one error line with `alert=tenant_path_lost`. It ends when a worker on that node reports again, or when no
worker is left there, with one **TENANT_PATH_RESTORED** event. To stop, restart or replace a silent worker, or to reboot
the node, does not end it: the row stays until a worker there reports. This needs no installation record and does not read the
node's network, so it also covers what the pause cannot see: a leg on a bridge with another `iface` stanza, a leg in a
file, and a site whose services cluster the installer built. Its limits:

- It tells you after the path is lost, about one to two minutes later. It does not prevent the loss and repairs nothing.
- It needs a tenant cluster with a running worker on the node. A site that has databases only is not tested: use **Test the
  tenant path**.
- A node on which some workers still report is not named, also when one tenant's workers have stopped. The machines of the
  separate sandbox cluster do not count: they stand on the platform network and need no leg.
- One worker that is alone on its node and fails or is shut down by itself within 10 minutes of a network change looks the
  same.
- When no worker is left on the node, the row still stays while any worker of a tenant cluster has no server that ProxCloud
  finds, because it may come back on that node. Remove or repair that worker.
- It looks only while the Proxmox provider is enabled with its compute service on. A row that was red stays as it was until
  then. The workers of a disabled Kubernetes provider are not read: while one is disabled, a red row clears only when a
  worker on that node reports.
- Applies that ProxCloud does not make are not followed by the test: those of the installer and those on Proxmox's own pages.
- The jobs of the scheduler must be on (`PROXCLOUD_JOBS_SCHEDULER_ENABLED`).

Not run on a lab: tested against a fake Proxmox and a fake management cluster.

### The platform network: bridge, VLAN tag or routed

`spec.network.mode` says where the platform network comes from. It is part of the network block,
which is fixed after the first successful install. A settings record saved before the field
existed has no mode and means `bridge`, exactly as before.

**`bridge` (the default): an existing bridge.** The bridge (a Linux or OVS bridge, or an SDN vnet
you made) exists on every node the settings place a machine on, is one layer-2 segment across
them, and your router routes the network. The Check row `bridge` looks for it on each of those
nodes.

**A VLAN tag on a bridge (`spec.network.vlan`, 1 to 4094, mode `bridge` only).** Every NIC on
the bridge is tagged: the seed's (`tag=<n>` in its `net0`) and every platform machine's
(`networkDevices[].vlan` of the Cluster API provider, which Proxmox also writes as `tag=<n>`). So
a VLAN needs no bridge or vnet of its own, no SDN object and no SDN Apply; your switches and
router must carry and route the VLAN, which no check reads.

- It needs cluster chart `proxmox-kamaji-cluster` 0.1.14 or newer, the first that reads the tag.
  The platform's BOM names the chart: with an older one the Check row `spec` fails and says so,
  and nothing is rendered untagged. The BOM of this build names a newer one
  (`deploy/platform/platform-bom.yaml`), so a new install can tag. An installation on an earlier BOM
  (0.8.x, chart 0.1.13) is refused a tag; its network is fixed anyway.
- For a tagged NIC Proxmox checks `SDN.Use` on `/sdn/zones/localnetwork/<bridge>/<tag>` (on
  `/sdn/zones/<zone>/<vnet>/<tag>` when the bridge is a vnet). The identities script grants the
  CAPI token its role on `/sdn/zones` with propagate, which reaches that path; the Check row
  `privileges:capi` reads the tag's own path, because a row of the token's own below `/sdn/zones`
  would replace what is passed down.
- An installed platform cannot get a tag: the network is fixed, and the tag is part of every
  machine's template.
- Not verified on a lab: the whole tag path (the privilege was read in Proxmox's code, not tried),
  and a tag on a bridge that is not VLAN-aware.

**`routed`: a network ProxCloud makes and the node routes. One Proxmox node only.** The bridge
field names a vnet that does not exist yet (a lower-case letter, then letters and digits, at most
8). The name must not be an interface of any node (`vmbr1`, `bond0`, `eno1`: the pattern admits
them): a vnet of that name would write a second configuration for the interface at the SDN Apply
and could cut the node or its VMs off. The Check row `bridge` and the run read every node's
network list and refuse such a name before anything is written; a node that does not answer
refuses it too. Whether Proxmox itself refuses it is not known (no lab test). The network must
also be a range no node is in: the row `network` fails when it overlaps a node's management
network or any address a node holds, other than the gateway itself. At the start of stage 3 the run makes, with the portal token and under the lock that
serializes every SDN change of the site:

| Object | What |
|---|---|
| SDN zone `pcplat` | `simple`, without a DHCP server, limited to the seed's node. Made once; a zone of that id of another kind stops the run |
| vnet `<bridge>` | In that zone, with the alias `proxcloud-platform:<installation id>`. A vnet of that name with another alias is never used or changed: the Check row `bridge` and the run refuse it (`platform_network_refused`) |
| subnet `<network>` | With the gateway of the settings, which Proxmox puts on the node, and **SNAT on** |
| SDN Apply | Before the seed is cloned. An Apply reloads the network configuration on every node of the cluster. The run applies once; when the node does not list the vnet among its bridges at a later attempt (the first Apply failed, or ProxCloud restarted before it), **Retry** applies again and creates nothing twice |

Why this layout: a tenant's packet to the platform is routed inside the node and never translated
on the way, so the rule of [The path from tenants to the platform](#the-path-from-tenants-to-the-platform)
does not apply, and the platform sees the tenant's real address.

- **SNAT is on, and that is not a setting.** It is the platform machines' way out: the node
  translates what they send through its uplink, so image pulls work without a route on your
  router. It only matches traffic that leaves through the uplink: not tenants' traffic to the
  platform, not the machines' calls to the Proxmox API on the node. A connection from a platform
  machine to an address that your router sends back into the same node through a bridge would meet
  the rule of the section above (not tested; nothing the platform does needs such a connection).
- **The route your site needs.** Everything outside the node reaches the platform network only
  through the node: the ProxCloud host (the seed's API, the cluster's API address, the load
  balancer range) and your workstation. Add the route "the platform network via the node's
  address" on your router, or on the ProxCloud host and each workstation
  (`ip route add 10.90.0.0/24 via <the node's address>`). No check can read it before the seed
  exists: without it stage 4 ends with `seed_api_unreachable`. Incoming connections are not
  translated, so the seed's API sources (`apiSources`) name the ProxCloud host's own address, as
  for a bridge.
- **The Proxmox API URL** is the node's own address, `https://<node address>:8006`, as for a
  bridge. A platform machine's call to it is delivered on the node itself. With the datacenter
  firewall on, the node must still accept port 8006 from the platform network
  ([What no check reads](#what-no-check-reads)).
- **The isolation rules are the same.** The seed, the API address and the node range must be in
  the provider's blocked networks and the load balancer range outside them; the cluster firewall
  drops tenant traffic to the blocked ones as it is forwarded between the vnets.
- **Several nodes.** A vnet of a `simple` zone is a separate network on each node, so the API
  refuses mode `routed` unless the seed, the control plane and every node group are on one node
  (`400 invalid_installation`), and it stays refused when you later add a node to a group: a
  platform installed in this mode stays on its node. A site that wants the platform on several
  nodes uses mode `bridge` (for tenants there: the VLAN tenant zone with your own router, or the
  node leg command on each node).
- **Remove** deletes the subnet and the vnet after the seed, and the zone when no other vnet is in
  it, and applies SDN. It finds the vnet by its alias, not by the settings, so the vnet of a draft
  whose install failed and whose settings were then renamed or switched to mode `bridge` goes too.
  A vnet that is not the installation's stays. While the installation's vnet exists under one
  name, an install that names another is refused (`platform_network_refused`).

Mode `routed` is **not verified on a lab**: its tests use a fake Proxmox API. Not known until it
ran: that Proxmox forwards between a tenant vnet and this vnet with the nftables firewall on, that
the seed boots and pulls through the SNAT, that a tenant cluster's workers join, that the node
lists an applied vnet among its bridges for the portal token (when it does not, every attempt of
stage 3 applies SDN once more, which changes nothing applied), and whether Proxmox refuses a vnet
named like an interface.

### What no check reads

The checks of step 3 do not see the following. Each one shows only in stage 4, 7 or 9, so look
before the first run:

- **The seed reaches the Proxmox API URL.** Until stage 7 only the ProxCloud host calls Proxmox.
  CAPMOX calls it from the seed, with the seed's address on the platform network as the source.
  With the datacenter firewall on, a node accepts port 8006 only from its `management` IP set
  (by default the node's own network): add the platform network to it, or enter a URL the platform
  network reaches. A URL that is not reached ends stage 7 with `capmox_auth_failed` after 10 minutes.
- **Memory on each node for CAPMOX's scheduler.** CAPMOX clones a machine only when its memory fits
  into the node's total memory minus the configured memory of every VM its token sees on that node,
  running or stopped (the seed and the platform's other machines). A machine that does not fit ends
  stage 7 with `machine_failed` and CAPMOX's text.
- **One layer-2 segment for the platform bridge across the nodes.** The cluster's API address is
  announced by ARP from the control plane's node. A bridge that is a separate NAT network on each
  node (no port between the nodes) leaves the machines of the other nodes unable to join.
- **Space on the boot store for full clones.** Every machine is a full raw clone of its disk size.
  A ZFS store without `sparse` reserves the whole size for each.
- **Disk latency.** The seed (k3s with embedded etcd) and the control plane write to etcd. An fsync
  that takes seconds makes k3s exit and start again (seen on a lab: writes of 6.2 and 6.9 s), and
  can cost the control plane its leader: with a write of 19.5 s kube-vip gave up the API address
  five times and the controllers lost their leases with it. Put the boot store on disks that sync
  in milliseconds (etcd asks for a 99th percentile under 10 ms). The load is highest in stage 7:
  CAPMOX clones the machines of all node groups at the same moment, as full clones on the store the
  seed's and the control plane's disks are on, and nothing in CAPMOX v0.9.2 or in the cluster chart
  spaces them out. A seed that restarts then is tried again by the run (see
  [How long-running states look](#how-long-running-states-look)); a store that cannot take the
  clones of every group at once next to a running etcd is too slow for this path. From cluster
  chart 0.1.12 kube-vip tries to renew its lease for 40 seconds before it gives up the API address
  (lease 60 s, renew deadline 40 s, retry 5 s). Its client cuts every request at 10 seconds, so
  the address is kept when one try in those 40 seconds gets through in under 10: a stall of about
  half a minute is survived, an etcd whose every write takes over 10 seconds is not. Chart
  0.1.11 gave up after 10.
- **The MTU of the platform network.** Cilium tunnels pod traffic between the machines at the
  machines' MTU. When the bridge's real path MTU between two nodes is below 1500 (the bridge is
  itself carried by an overlay), set the settings' MTU to it.
- **The provider's region.** The Proxmox provider must name its region (`config.region`), or hold
  exactly one: the region becomes a label of every machine and the storage plugin's configuration.

Platform setup and the Dashboard show an optional step `managed` after Go live
(`GET /api/v1/admin/setup/status`). It only reports the installation's phase and links to the page;
Go live never waits for it.

## 3. Proxmox identities

The portal token cannot create users or roles or grant itself the rows below, and it must hold
nothing on the seed's pool; ProxCloud asks for no root password. Step 2 of the page shows one command
to paste into a root shell on one node:

```
GET /api/v1/admin/setup/proxmox-script?installation=<installation id>[&tokenId=<portal token>]
```

It is the [portal token script](proxmox-permissions.md#portal-token-script) followed by the
managed-services block, made for the stores of the saved settings and the provider's token id, without
`gpu`. Because the provider is saved, the portal token exists already: the first lines of the output
report it as existing, which is expected. Do not remove it; the saved provider uses its secret.
What the command does with the two platform tokens is in
[The root command of an installation](#the-root-command-of-an-installation). The same script without
an installation (`?managedServices=true&bootStorage=<store>&isoStorage=<store>`) is unchanged: it
prints each secret once and marks no token. The block:

- creates the roles `ProxCloudCAPI`, `ProxCloudCSI`, `ProxCloudKubeMint` and `ProxCloudKubeToken` when
  missing and appends their privileges (a re-run adds privileges and removes none, with one
  exception below);
- creates the pool `proxcloud-seed` (`proxcloud-system` and `pc-templates` come from the portal
  token part);
- creates the users `capmox@pve` and `csi@pve` and one privilege-separated token each,
  `capmox@pve!capi` and `csi@pve!csi`, and prints each secret once;
- creates the group `proxcloud-kube` and puts those two users in it: they are the only users the
  portal token may create and delete tokens for;
- writes the ACL rows of `pve.ManagedACLs`: the CAPI token on `/pool/proxcloud-system` and
  `/pool/proxcloud-seed` (not `/pool`), the CSI token on `/pool/proxcloud-system` and the boot store,
  `NoAccess` on `/pool/proxcloud-seed` for `csi@pve` and for the portal user and token, and
  `ProxCloudKubeToken` (`User.Modify`) for the portal user and token on
  `/access/groups/proxcloud-kube`, and `ProxCloudKubeMint` (`Permissions.Modify`) on `/storage`,
  `/sdn/zones` and `/nodes`, not on `/pool`. The full list and the reasons are in
  [proxmox-permissions.md](proxmox-permissions.md#managed-services);
- removes what an earlier version of this script wrote and this one no longer does: the
  `ProxCloudKubeMint` rows of the portal user and token on `/access/groups` and on `/pool`, and
  `User.Modify` in that role. On `/access/groups` that privilege let the portal token create an API
  token for every user of the cluster, `root@pam` included; on `/pool` the role let it write any
  role on every pool. Nothing else is removed, and on a new site these lines change nothing. When
  another portal token of the cluster still holds the role on `/access/groups`, the script leaves
  `User.Modify` in the role, so that token keeps working, and ends with `NOT FINISHED` and the
  list: run the script for each token named
  ([more than one portal token](proxmox-permissions.md#an-existing-site));
- ends with `pveum user token permissions` for both tokens on both platform pools.

**The token ids are fixed.** `PUT …/installations/{id}/credentials` refuses any id but
`capmox@pve!capi` and `csi@pve!csi`, and any secret that is not a UUID. The secrets are write-only:
they are sealed with the encryption key in the collection `platformSecret`, no route returns them,
and an installation shows only which ids are stored. To replace one, paste a new one.

### The root command of an installation

The command of step 2 (`?installation=<id>`) differs from the script above in three ways. None of
them was run on a Proxmox node ([Not verified on a lab yet](#not-verified-on-a-lab-yet)).

**It marks the two tokens.** A token it makes gets the comment `proxcloud:<installation id>`
(`pveum user token add … --comment`).

**It stops on a token that is not the installation's.** The ids `capmox@pve!capi` and `csi@pve!csi`
are fixed, so a token of that id may be there already and may be in use by something else (the first
production site had a `capmox@pve!capi` of an older Cluster API setup). Before it changes anything
the command reads both tokens. One that exists, does not carry this installation's comment, and
whose secret ProxCloud does not hold, stops it:

```
STOP: the token capmox@pve!capi exists on this cluster and was not made for this ProxCloud installation (pi-0a1b2c3d).
Something else may use it, so this command does not touch it. Look at what it may do (pveum acl list | grep capmox@pve)
and at who uses it. When nothing does, remove it and run this command again:
  pveum user token remove capmox@pve capi
Nothing was changed.
```

It never deletes or changes such a token: removing it is your decision and your command. A token
whose secret ProxCloud already holds (a site set up before tokens were marked, or with the secrets
entered by hand) is the installation's: the command adds the comment to it and goes on.

"Holds" means that the stored secret opens the token now. When the page asks for the command,
ProxCloud makes one read (`GET /version`) with each stored secret. Proxmox answering `401` means the
token was removed, or removed and made again for something else: the command then stops on it as on
any token it did not make. When Proxmox does not answer, or answers anything else, no command is
given (`502`), because a guess either way is wrong: try again. That Proxmox answers `401` to the
old secret of a token made again under the same id is assumed, not tried on a lab.

**It prints no secret.** The secrets of the tokens it made go into one line, printed last, also
when a later step of the command fails:

```
Paste this one line into step 2 of the Managed services page. It carries the new token secrets: treat it as a password.
PC-ENROLL:MTpwaS0wYTFiMmMzZDoxNzk1MDAwMDAwOjExMTExMTExLTEx…
```

The line is `PC-ENROLL:` plus base64 of `1:<installation id>:<unix time on the node>:<capi secret>:<csi secret>`;
a token the command kept has an empty field. base64 is an encoding, not encryption: whoever reads
the line reads the secrets. Paste it into **The PC-ENROLL line the command printed** and press
**Store the secrets** (`PUT …/credentials` with `{"enroll": "<line>"}`). The page checks the line
before it sends it (the whole line, of this installation, two token secrets or one), and the API
checks again:

| Answer | When |
|---|---|
| `400 invalid_enrollment` | Not such a line (cut short, a bare secret, another version), or a line of another installation. The answer does not quote the line |
| `400 enrollment_clock_ahead` | The node printed the line with a clock more than five minutes ahead of the portal's. Nothing is stored: stored, that time would make every line printed after the clock was set right a replay. Set the node's clock (`timedatectl`), then run the command again |
| `409 enrollment_replayed` | The line was stored before, or a newer one was: nothing changes. This is what keeps an old line from putting back the secret of a token that was made again since. "Newer" is the time the node printed the line, so two nodes whose clocks differ by more than the time between two runs can refuse a good line: run the command again |

Running the command again changes no token and prints "No token was made, so there is no line to
paste". A token it made earlier whose secret ProxCloud does not hold (the line was lost) is named with
the command that removes it: Proxmox shows a secret once. The two fields under **Enter the two
secrets by hand instead** remain for a token made another way.

The next step, not built: a command that sends the secrets to the portal itself
(`curl … | sh` with a short-lived single-use code). It needs a route without a session, a code store,
and a node that reaches the portal's URL over TLS; the pasted line needs none of them.

### What ProxCloud does with the portal token

Four hand steps of the first production installs are done by the product, each with a privilege the
portal token already holds ([proxmox-permissions.md](proxmox-permissions.md)). No new privilege.

| What | When | Privilege | Detail |
|---|---|---|---|
| The cluster firewall rule for the Proxmox API | Stage 3 of an install, before the seed is cloned, and every apply; **Remove** deletes it. On an installed platform whose firewall does not hold the rule (one installed by 0.8.x, or a rule deleted or changed by hand) the plan of step 4 names it before the run writes it: entry `pve-api-rule`, kind `site` | `Sys.Modify` on `/` (as for the isolation rules) | One rule: `in ACCEPT tcp`, source the seed's address and the node range (as CIDRs; not the load balancer range), destination the host of the Proxmox API URL of the settings when it is an address (no destination for a name), the URL's port, comment `proxcloud:pve-api:<installation id>`. A rule with that comment that differs (the settings changed, or it was disabled by hand) is replaced; no other rule is read or touched, and the `management` IP set is not used. It is written with the datacenter firewall on or off. It is written in mode `routed` too: the node holds the gateway of the vnet, but the firewall's default management set is the network of the node's own address only (read in the Proxmox documentation, not tried) |
| The provider's blocked networks | Every save of the settings | none on Proxmox: it is the provider's own config. The next provider sync writes the `DROP` rules with `Sys.Modify` | The seed's address, the API address and the node range, as the exact CIDRs that no entry of `blockedCidrs` covers yet; never the load balancer range. What a save added is recorded beside the list (`config.network.platformBlockedCidrs`), and a later save takes off exactly the recorded entries that the settings no longer need (a corrected address or range), never an entry you wrote. The answer of the save names what was added and what was taken off (`siteChanges.blockedCidrs`, `blockedCidrsRemoved`), the page shows both, and the audit event of the save carries them. Three limits. A provider sync writes a narrower set of `DROP` rules only on a provider with a project; on one without, rules already written for a removed entry stay, and the `isolation` row names them for deletion by hand ([The isolation check and the provider sync](#the-isolation-check-and-the-provider-sync)). **Remove** takes nothing off: the record stays, and the next install needs the same addresses fenced. And the save compares with `blockedCidrs` only, not with the nodes' management networks, which it does not read: an address that a management network already covers gets an entry all the same (harmless; a site that passes the `network` row cannot have its load balancer range there) |
| A new tenant zone without DHCP | Every save of the settings | none at the save; `SDN.Allocate` when the zone is made, as before | When the provider's default zone is a `simple` zone, its config says nothing about DHCP and Proxmox has no such zone yet, the zone's config gets `"dhcp": false`, so the first tenant network creates the zone without a DHCP server. A zone that exists is never changed, and a config that says `"dhcp": true` stays. When the zones cannot be read nothing is written and the answer says so (`siteChanges.problem`) |
| The CSI gateway's token | Stage 10 of the first install when the gateway listener is on; later **Turn on block volumes**, **Check and repair** and **New token** on the provider's page. Its row on a project's pool is written with the project's first cluster | `User.Modify` on the group of `csi@pve`, `Permissions.Modify` on `/storage`, `Pool.Allocate` with the privileges of `ProxCloudCAPI` on the pool | `csi@pve!gateway-<8 hex>`, with rows on the stores of the profiles that hold boot disks and on the pools of projects with a cluster, nothing else ([proxmox-permissions.md](proxmox-permissions.md#the-csi-gateway-token)). Its secret is in the provider's encrypted secret alone. Not verified on a lab |

**When `capmox@pve!capi` or `csi@pve!csi` already exists** and the script is the one without an
installation, `pveum user token add` fails, the script prints
`The token … exists already: its secret was printed when it was created.` and goes on with the
ACL rows. Proxmox does not show a secret again. Either paste the secret you kept, or remove that
token (never the portal token) and run the script again:

```sh
pveum user token remove capmox@pve capi
pveum user token remove csi@pve csi
```

Removing a token ends its secret for everything that uses it. On a site where the installer's
services cluster uses the same two tokens, that cluster's CAPMOX and proxmox-csi stop working until
they get the new secrets. Paste the existing secrets instead where they are kept. On an installer
site that is `inventory/<site>/generated/token-capi` and `generated/token-csi`, in any mode, but
only for a token stage 10 created itself (the token did not exist when stage 10 first ran) or whose
secret is in the vault (`capi_token_secret`, `csi_token_secret`). Only `split` mode fails when the
two files are missing. A token that existed before the installer ran, or was made by hand or by
this script, is in no file: its secret is wherever the output was kept, and nowhere on Proxmox.

**Run the script again** after changing the boot store or the ISO store in the settings: the rows on
`/storage/<boot>` and `/storage/<iso>` are written for the stores in the query. The script does not
remove the rows of the old stores, nor any other row: one an older setup gave the two tokens on
`/pool` or `/storage` stays, and the `token-scope` check of step 3 fails on it until it is removed by
hand.

### When the provider's import store is the boot store

A provider set up with `importStorage` equal to the boot store of the settings (one store for
everything) cannot be installed as it is. With the import store left empty the save is refused,
naming a store you did not type. With another import store in the settings only, the save passes,
but the script writes `ProxCloudKubeMint` on that store alone, `privileges:kubemint` fails on
`/storage/<the provider's store>`, and running the script again does not change that. Do this
instead:

1. Pick a second store with `import` content on the seed's node and on every node of the node
   groups (`pvesm set <store> --content <its content>,import` adds it).
2. Set the provider's `importStorage` to that store (`config.importStorage`; **Import store** in the
   console's setup).
3. Leave the import store of the settings empty, or type the same store, and save.
4. Run the script of step 2 again. It now carries `importStorage=<that store>`.
5. Remove the rows the provider's first script wrote on the boot store. The script does not, and
   while they stay the portal token still holds `Datastore.Allocate` on every platform disk:

   ```sh
   pveum acl delete /storage/<boot> --roles PVEDatastoreAdmin --users proxcloud@pve --tokens 'proxcloud@pve!platform'
   pveum acl delete /storage/<boot> --roles ProxCloudKubeMint --users proxcloud@pve --tokens 'proxcloud@pve!platform'
   ```

   The second line is for a site where an earlier managed-services script ran with the boot store
   as `importStorage`. Use the provider's token id if it is not `proxcloud@pve!platform`.

A site with a boot store such as `local-lvm` and `local` for ISOs and imports is not affected: the
ISO store may be the import store.

The mint grant (`ProxCloudKubeToken` and `ProxCloudKubeMint`) gives the portal token more than it had: read
[the mint grant in M1](proxmox-permissions.md#the-mint-grant-in-m1) before running the script.

## 4. The setup steps

The page shows **Before you start** (the switch, the provider, template updates, the GitHub token,
the scheduler) and four numbered steps. Steps 2 to 4 open once the settings are saved.

### Step 1: Settings

Saving keeps a draft (`POST` or `PUT /installations`). Nothing is created on Proxmox until
**Install**.

| Field | Rule |
|---|---|
| Name | Lower-case letters, digits and dashes, at most 40. The two providers are named after it. |
| Proxmox API URL | `https://` with a host: the Proxmox API as machines on the platform network reach it. CAPMOX and the tenant clusters' providers use it. |
| Boot store, ISO store, import store | Storage ids. The ISO store defaults to `local`; an empty import store takes the provider's `importStorage`. The import store may not be the boot store; if the provider's `importStorage` is, an empty field is refused as well ([what to do](#when-the-providers-import-store-is-the-boot-store)). |
| Network | Where it comes from: an existing bridge (`mode: bridge`, the default; with an optional VLAN tag, 1 to 4094) or a vnet the install makes and the node routes (`mode: routed`, one node only; the bridge field then names the new vnet). Then the IPv4 network (/8 to /29), gateway, one to three DNS servers, optional MTU (1280 to 9000). [The three forms](#the-platform-network-bridge-vlan-tag-or-routed). |
| Seed | Node, address, cores, memory and disk; up to 8 SSH public keys (optional, for emergencies: ProxCloud never uses SSH); 1 to 16 IPv4 networks that may reach the seed's API (`apiSources`), at least the address ProxCloud reaches it from. Not a tenant, sandbox or public network: read **The seed API sources** below the table first. |
| Start from | A preset: **Homelab**, **Standard** or **Custom**. It fills the nodes, counts and sizes below and nothing else; every field stays editable, and what is saved is the fields ([Presets and the control plane count](#presets-and-the-control-plane-count)). |
| API address | The cluster's API endpoint, held by kube-vip on a control plane machine. |
| Node range | `first-last`: the addresses Cluster API gives the machines. It must hold every machine, one more for the control plane's rolling update (so 2 addresses for one control plane machine, 4 for three), and one more per group and node. |
| Load balancer range | `first-last`: the MetalLB pool tenants reach (tenant cluster APIs, database addresses). It must be outside the provider's blocked networks and the nodes' management networks. |
| Control plane | Node, size and the number of machines: 1 (the default) or 3, all on that one node. From 1 to 3 can be saved on an installed platform; once a run has built three, 3 to 1 is refused. Three need a platform release whose cluster chart is 0.1.14 or newer, which this release's is: on an installation of an older one (0.8.x, until it is upgraded) the save refuses 3 (`400`), and the field says why. |
| Node groups | Exactly `system`, `kamaji` and `dbaas`. For each: 1 to 16 nodes, a count of at least one machine per chosen node (at most 64), and a size. One MachineDeployment is made per group and node. |
| Tenants: who gets managed Kubernetes and databases | `spec.tenants.attach`: `all` (the projects that exist and every new one), `new` (new projects only) or `none` (you attach the providers later). The form preselects `new` on a site that has projects, so that nothing changes for tenants who are already there, and `all` on a site with none; when the projects cannot be counted it preselects `new`. Can change after the install. [What a run does with it](#what-a-tenant-can-use-after-the-install). |
| Access: ArgoCD address and operator networks (optional) | `spec.access.argocd` `{address, sources[]}`: both or neither. The address is one IPv4 inside the load balancer range, the sources 1 to 16 IPv4 networks, never `/0`. With them the platform cluster's ArgoCD answers at `https://<address>` for those networks after the next apply. Can be set, changed and cleared after the install. [What it does and who can reach it](#an-address-for-the-platform-clusters-argocd). |

The gateway, the seed address, the API address, the node range and the load balancer range must not
share an address. The page checks these rules before saving; the API checks them again and adds what
only it can read (overlap with `cidrPool`, sandbox and public networks, for the platform network and for
the seed API sources).

**The seed API sources.** Tenants must not reach the seed. So the save is refused when a source overlaps
the provider's `cidrPool`, one of its `sandboxCidrs` or a public network:
`spec.seed.apiSources … overlaps public networks …: tenants must not reach the seed` (or `overlaps cidrPool`,
`overlaps sandboxCidrs`). Of a public network the whole range counts, also the addresses customers never
get. The installation's own sandbox range is not compared: do not enter an address of it. If the ProxCloud
host has only an address on a public network, give it a second one before you save:

- **On the platform network** (mode `bridge`): an address the settings use for nothing else, so not the
  gateway, the seed, the API address or one in a range of the settings. It needs no route. Enter it as `/32`.
- **On another network** that is none of the three: the host must reach the platform network from that
  address (not tested). Enter it as `/32`.

Fixed after the first successful install (`409 fixed_fields`): the name, the network, the seed's node
and address, the API address, the control plane's node and the set of node groups. Sizes, counts, the
nodes of a group, the ranges, the stores, the SSH keys, the API sources and the ArgoCD address with
its operator networks can change; **Apply this release** applies them.

The control plane's node is fixed because every control plane machine is on it: another node means
each of them made anew on that node, which no lab has run. To move it, remove the installation and
install again. An installation on which a build of main before this rule saved another control
plane node, without applying it, cannot be put back through the API either, and its next apply
would build the control plane on the saved node: put the node back before you upgrade, or the
stored record needs a correction by hand. A group's nodes are not fixed. A node you add gets machines of the group. A node you
take away loses its machines of the group at the next apply: a volume on a store that is local to
that node stays there, and a pod that uses it does not start on another node. The API cannot refuse
that safely, because it does not record on which nodes a run built machines; it changes a group's
nodes only when the request names them. Not run on a lab.
The provider of an installation never changes. No route deletes a draft.

A save is refused during a run (`409 run_active`), and when someone else saved since the page read
the settings (`409 rev_conflict`: the page reads them again).

### When a router translates the platform network

The cluster firewall rule the install writes (`proxcloud:pve-api:<installation id>`) accepts TCP to
the Proxmox API port from the seed's address and the node range, to the API host of the settings.
It matches a packet only when the node sees those addresses as the source. That holds when the
platform network reaches the node untranslated: the node routes it (mode `routed`), or your router
forwards it without NAT.

When the router between the platform network and the node translates that traffic (masquerade or
SNAT toward the nodes' network), the node sees the router's address. The rule is then in place and
matches nothing, and the Check row `pve-api-rule` still reads `ok`: it reads the rule, not the
traffic. With the datacenter firewall on, add a rule of your own for the translated address
(Datacenter, Firewall, Add: direction in, action ACCEPT, protocol tcp, destination port the API
port, source the router's address on the nodes' network), or stop translating that path. ProxCloud
does not write or check that rule. A router's address inside the nodes' own network is usually
accepted already, because Proxmox's default management set is that network (read in Proxmox's
documentation, not tried).

Found on a lab on 2026-11-19, where a router masquerades the platform network: the rule was
written, the row read `ok`, and every call arrived from the router's address. Whether the rule
takes effect on an untranslated path with a firewall that drops was not run on a lab.

### Presets and the control plane count

**Presets.** "Start from" at the top of step 1 fills the form. A preset is not stored: the saved
settings name every node, count and size, and an apply never asks which preset they came from.
A preset is a start for a new installation: on an installed platform the page does not offer it,
because it would change every machine's size and so replace every machine.

| Preset | Control plane | Seed | Node groups | Platform network |
|---|---|---|---|---|
| **Homelab** | 1 machine, 2 cores, 6 GiB | 2 cores, 4 GiB | one machine per group, 2 cores, 4 GiB, the `dbaas` one 4 cores, 8 GiB; everything on the seed's node | While no bridge is named: `routed`, vnet `pcplat0` ([why](#the-path-from-tenants-to-the-platform)), in the page on a site with one node, through the API when every machine of the spec is on one node (the API does not count the site's nodes). Otherwise unchanged |
| **Standard** | 3 machines on one node, 2 cores, 6 GiB each; 1 when the release builds one, or when the page reads less free memory on the node than three need | 2 cores, 6 GiB | two machines per group, 4 cores, 8 GiB; on a site with several nodes each group on two nodes | unchanged |
| **Custom** | nothing is filled in | | | |

The sizes are the form's own: Homelab is the smallest machine the API takes, except the control plane,
which needs [6 GiB for an upgrade](#memory-of-the-control-plane) (4 GiB up to v0.16, in both presets and in the form), and the `dbaas`
machine, which also holds the operators of the [database engines](#database-engines-beyond-postgresql)
(2 cores and 4 GiB up to v0.16). The one `kamaji` machine of Homelab, with 2 cores, is for a few customer clusters: look at its
CPU usage [before an upgrade](#how-to-upgrade). A saved installation keeps its sizes. Standard is what the form has
always started from. Disk sizes are left as they are (30 GiB for the seed and the control
plane, 40 GiB for a group machine).

The API takes the same choice as `preset` (`homelab`, `standard`, `custom`) next to `spec` on a
create, or on an update of an installation that is not installed yet. On an installed platform the
API refuses `homelab` and `standard` (`409 fixed_fields`), as the page switches them off, and a
spec that leaves out the control plane or the node groups keeps the stored ones: nothing is filled
from a preset or a default on a platform that runs. Up to this fix the API took a preset there and
put its node, sizes and counts where the spec named none (found on a lab on 2026-11-19; the fix is
covered by tests, not run on a lab). On a draft a preset fills only what the spec leaves out: a value the caller gives always stays,
a node nobody names is the seed's, and the answer carries the whole spec. `standard` through the API
asks for three control plane machines where the installation's release builds them and for one
where it does not; it does not read the node's memory, so the Check row `capacity` then says
whether the node has room.

**How many control plane machines.** The count is the platform cluster's own control plane, not a
tenant's and not the seed. One is the default.

Three machines give:

- an API that keeps answering when one control plane VM is lost, stopped or replaced, and during an
  update of the control plane, which with one machine has a gap.

A lost control plane machine is not replaced by itself: the chart's MachineHealthCheck covers the
node groups, not the control plane. Replacing one by hand (deleting its Machine on the seed, after
which Cluster API makes a new one) was not run on a lab.

Three machines do **not** give protection against the loss of the Proxmox node or of its disk. All
three are on one node and on one store: the cluster chart pins the control plane's machine template
to a node, CAPMOX v0.9.2 has one template for the whole control plane, and Proxmox moves a clone to
another node only when the template and the new disk are on shared storage. A spec that names
several nodes for the control plane (`controlPlane.nodes`) is refused with that reason, also on a
site with shared storage: this release does not build it. Three etcd members also write three
times to the one store. On a store where a single write can take seconds (the guide's
[What no check reads](#what-no-check-reads) records one of 19.5 s) three may be less stable than one.

**The node needs memory for one machine more than the count.** A rolling update makes the new
machine before it removes an old one. CAPMOX refuses a clone when the node's memory, less the
configured memory of every VM and container on it, running or not, is smaller than the machine
asks for, and it never tries that machine again. A node that holds exactly its machines therefore
installs and then fails its first update for good. The Check row `capacity` fails before the first
install when a node has no room for its machines and the control plane's one more. A node group's
update makes one more machine of the group on each of its nodes as well; the row counts those too
and only **warns** when they do not fit. An upgrade that replaces the machines takes one unit at a
time and decides per unit, when its plan is read, whether the node has room for one more machine
of that unit or the machine is deleted first
([The platform cluster's machines](#the-platform-clusters-machines)); every other upgrade replaces
no machine (it stops with `unexpected_rollout` if it would). So the sum of all spares is never
needed at once, and not at the install. Homelab therefore passes the row on a node with 32 GiB that can be
reserved (three machines of 4 GiB, the `dbaas` one of 8 GiB, the control plane's of 6 GiB and its spare), with a
warning below 48 GiB. On a node with less, set the `dbaas` machine back to 2 cores and 4 GiB: that
is enough for PostgreSQL databases and small for another engine's operator and proxies beside them.

**Changing the count.** From 1 to 3 on an installed platform: set it in step 1, save, and press
**Apply this release**. The run adds two machines and replaces none (the count is not part of the
machine template), and its stage 7 waits until all three run. Step 4 lists the count as a change
(`controlPlane.replicas: 1 → 3`). Where the control plane's node has no room for four machines
(three and the one more of an update), the save is still accepted, the Check row `capacity`
**fails**, step 4 shows that row's message with the numbers and **Apply this release** is off; an
apply started through the API stops at its first stage (`preflight_failed`) before it changes
anything. Free the memory or go back to 1, which is allowed for as long as no run built three. Do not combine it with an upgrade:
an upgrade run that finds a changed control plane stops with `unexpected_rollout`. A 3 that was
saved and not applied goes back to 1: the rule reads what a run built, not what is saved. Stage 7
records the count in the installation's status (`status.clusters[].controlPlaneReplicas`) just
before it hands three to the cluster, also when that run then fails; from then on 3 to 1 is
refused (`409 fixed_fields`): Cluster API would take two etcd members out one after the other, with
two members left one slow or lost member stops etcd, and no lab has run that step. A platform a
run built with three goes back to one only by Remove and a new install. On a platform whose
release builds one machine, 3 is refused at the save (`400 invalid_installation`), so it cannot be
stored where every apply would then fail.

#### Node autoscaling

**Run once on a test site, for the group `dbaas`,** from 3 to 5 machines on three Proxmox nodes. Turning it on took about a minute, cut
open connections once, and took webhooks and the metrics API of a customer cluster with one replica away for 21 seconds. When a database
did not fit, a machine was asked for after about 90 seconds and took the database about 5 minutes after its create. The machine was removed
again 12 minutes after the database was deleted. On another test site under load it was turned on for `dbaas` and then for
`kamaji`. The first run also replaced customer API servers, and the API of one cluster did not answer for about 39 seconds. In the second no request failed.
Of 63,147 records that were written and read back none was missing. The group `system` and the sandbox groups did not run with it: for them, and for a `kamaji` group that grows or shrinks by itself, the renders, the plan and the run are covered by tests, and the chart by tests against the real Cluster API and autoscaler without Proxmox.

Each group of the platform cluster (`system`, `kamaji`, `dbaas`) and each sandbox group takes an optional `autoscale`
object beside its size: `spec.clusters[].nodeGroups[]`, `spec.sandbox` (the machines that run sandboxes) and
`spec.sandbox.system`.

```json
{"name": "dbaas", "nodes": ["pve1", "pve2"], "count": 2, "cores": 4, "memoryMiB": 8192, "diskGiB": 40,
 "autoscale": {"enabled": true, "min": 2, "max": 6}}
```

Machines are added when pods do not fit and removed when they are not needed. The autoscaler of the platform cluster runs
on the seed. The autoscaler of the separate sandbox cluster and of each customer cluster runs on the platform cluster. If
the seed is down, the platform cluster keeps running but does not scale. Nothing changes for a group until it is turned
on, and a platform that never turned one on renders what it rendered before.

- **While it is on, `count` is not read.** Off is the explicit `"enabled": false`. A `PUT` for an installed platform that
  leaves the object out keeps the stored one, because a console from before the field drops it.
- **`min` is at least one machine per chosen Proxmox node**, so no node that holds volumes of the platform is left
  without a machine. `max` is at most 64. Both are split evenly over the nodes, as `count` is. **Choose a maximum that is a multiple of the
  number of nodes**, above all for `dbaas` (the first of the known limits below).
- **Addresses are checked at the maximum**, with the one more machine per node of an update: too few in `nodeRange` or in
  the sandbox range refuse the settings (`400 invalid_installation`).
- **Memory is checked at the maximum, and then held.** A node must have room for its share of the maximum, or the Check
  row `capacity` fails and with it the plan. The row counts what the node uses or every VM the platform's or the portal's
  token sees, whichever is more, what is kept for protected servers that fail over to the node, and what customers'
  clusters and servers that are still being built hold there. When any of that cannot be read, a new maximum is refused.
  Larger machines at the same maximum count as a new one: what is compared is memory. At the start of stage 7 the run
  asks for the room once more and writes the memory between the minimum and the maximum on the Proxmox provider
  (`config.reservedPlatformMemory`, MiB per node). It does both under the lock that every server and cluster placement on
  that provider takes. A machine of the minimum that does not run yet, on a node that is new to the group, holds its memory
  too. A group of switched off sandboxes keeps its memory until its machines are gone. When a customer took the room since stage 1, the run stops with `capacity_short` and has changed
  nothing of the platform cluster. From then on the portal places no server, no cluster and no failover copy there: the
  maximum is held on the hosts, also against other customers. That memory is not sold twice, so a large maximum costs
  room. What a lower maximum or a smaller machine gives back is free at the end of the run. A machine of the minimum that
  does not run on its node by then, because another node has one more or the autoscaler has yet to add it, stays held until
  the next apply, also once it runs. What can still take the room:
  a VM made outside the portal, a server that is resized, and a server an operator migrates to that node.
  Once built, or when the maximum gets lower, a node without the room only
  warns. Without a group that autoscales nothing of this is read or said. A save of the provider keeps what a run holds.
- **It needs a platform whose BOM names cluster chart 0.2.0 or newer.** Before that the save is refused: upgrade the
  platform first.

**Turning it on, or changing it.** Save, read the plan's row `autoscale/<group>` in step 4, and press **Apply this
release**. No machine is replaced, unless the machines get another size. The plan blocks, and stage 1 of a run stops with `preflight_failed` and nothing
changed, in these cases:

| Blocked | What to do |
|---|---|
| A node runs more machines of the group than its share of the new maximum. Cluster API would cut them at once, whatever runs there. Other `nodes`, or the same in another order, give each node another share too, at the same maximum | Lower the minimum first, wait until the autoscaler has removed what is not needed, then lower the maximum. With other nodes a larger maximum does it as well |
| `kamaji`: a customer cluster is on a chart older than 0.2.0, whose control plane cannot state the memory it needs | Apply the platform update on that cluster first |
| `kamaji`: the control planes do not fit the group at its maximum. Counted are the pods of all of them and, once more, those of the largest (the message names the sum), machine by machine at nine tenths of its memory, 640 MiB and 140 thousandths of a core each, and 256 MiB for each of three etcd members. Checked when the group is turned on, when its maximum changes and when its machines get smaller | Raise the maximum, or add machines to a group of a fixed size. Larger machines also help, but the apply replaces those that run: with one machine every customer API is away meanwhile |
| A node has no room for its share of a new maximum (`capacity`, above) | A lower maximum, smaller machines, or free memory on the node |
| The seed or the platform cluster did not answer, so what runs is not known. Only where a group is turned on or gets other bounds or nodes: every other apply, also one that repairs the platform cluster while the `kamaji` group still waits for its control planes, and a Retry in the middle of a replacement of the machines, asks for nothing here | Read the plan again |

**New limits stop the autoscaler for a moment.** When an apply lowers a maximum or gives a group other nodes, the run
first pauses the autoscaler of the platform cluster and counts the machines again: one added in that moment would be cut,
or could never be removed again. It starts it again as soon as ArgoCD has synced the new limits, and also when the run
ends before that. What counts as lower is read from the MachineDeployments, so the limits of a run that failed after ArgoCD had synced them count too. The machines of a node that left a group are then drained and removed. The run waits for that, and its
message names what still drains. The separate sandbox cluster does the same with a node taken out of one of its groups:
a sandbox that runs there is lost, and the plan says so, for a group of a fixed size in the row `nodes/<group>`. It has no such pause: change its limits while it is not growing.

**What each group does when it is turned on, and what stays on its machine.**

- **`system`.** With object storage each of the two stores restarts once. From then on a machine with a store is not
  removed. ArgoCD, cert-manager and the operators may be moved. Its machines answer for the load balancer addresses, and
  one that is added can disturb every address for some seconds
  ([which machines answer](#which-machines-answer-for-the-addresses)). A machine added to another group does not, when
  `system` has two or more.
- **`kamaji`.** Each tenant API server is replaced by one that states the memory it needs, one after the other;
  without that the group would never grow. The old one leaves the load balancer before it stops
  ([how](#three-members-of-etcd)). A machine is removed only when no tenant API server runs on it, and never one with a
  member of `kamaji-etcd`.
  Turning it on does not restart `kamaji-etcd`: its pods got the mark with the etcd move of this release. New clusters get
  the request from the start (`config.cluster.controlPlaneRequests` of the Kubernetes provider, which the run writes). Until
  the last one is replaced the group grows and does not shrink. One that does not come up within 30 minutes holds nobody
  back: the run goes on with the next one and succeeds, its last stage names the clusters that are left, and the next apply
  tries them again: it waits up to 30 minutes for those once more. Such a cluster serves with its old API servers, and no
  other change of them takes effect until an apply has replaced them. Until then the group does not shrink. The control plane
  of a separate sandbox cluster gets the same request in stage 9, where Kamaji replaces its API server without the steps
  above; when that cluster was built with a chart before 0.2.0 it moves to the BOM's, which replaces the pods of its control
  plane once and none of its machines. Requests to its API can fail for some seconds then. The plan's row says it.
- **`dbaas`.** A machine with an instance of PostgreSQL, FerretDB or Kafka is not removed, whatever the database's size and
  chart. Neither is one with a MariaDB of one instance, or any MySQL or OpenSearch, from database chart 0.6.2 on; the plan
  names the databases on an older chart. A Valkey of one instance is not marked and may be moved. So the group gives up
  only machines without such databases. The autoscaler waits up to 30 minutes for a pod to stop.
- **Sandbox groups.** A new machine takes sandboxes after about 25 to 45 minutes, so these groups wait longer before
  they remove one (60 minutes). A machine with a running sandbox is not removed, whenever the sandbox was started;
  functions are moved. The run writes the maximum on the Proxmox provider (`config.sandbox.maxMachines`), and a create
  that no machine has room for then waits for one. No sandbox runs on the machines of `spec.sandbox.system`: they hold
  the sandbox proxy and the cluster's own components. When a group of the separate sandbox cluster is turned on, that
  cluster moves to the BOM's cluster chart as above.

**A machine whose node stopped answering is not removed**, above the minimum either (`scale-down-unready-enabled` is off):
a broken path from the machines to the API would otherwise cost healthy ones. It stays until it answers again or an
operator deletes it, as in a group of a fixed size. A machine with a pod of `kube-system` that has no disruption budget may
stay up to an hour longer than the times above.

**Known limits.**

- **An instance can wait although the group is below its maximum.** The instances of a database with three of them go to different Proxmox
  nodes, so each node needs a machine of `dbaas` with room. A maximum that is no multiple of the number of nodes gives some nodes fewer
  machines: 5 over three nodes is 2, 2 and 1. An instance that needs the node with the smaller share waits, because no machine can be added
  there. Seen on a test site. Raise the maximum to a multiple of the number of nodes, 6 in this example.
- **A restart of the autoscaler can add one machine too many.** It does not remember which machines it asked for: when it
  restarts while a machine is still starting and pods still wait, it adds one more, never above the maximum. It restarts
  when a group is switched on or off, at the end of a pause, with a new Kubernetes minor, and when its pod is moved. The
  same can happen while the first machine of a new sandbox group is still fenced off. The machine leaves when it is not
  needed. Seen with the autoscalers for Kubernetes 1.36 and 1.37, not with 1.35.
- **A cluster without a single Ready node does not grow** (`scale-up-from-zero` is off, for the same reason: the first
  machine of a new cluster would get a second one beside it). Every group has a minimum, so there is always a machine that
  Cluster API makes.
- **The memory limit of an autoscaler is 1 GiB** (`autoscaler.resources` of the cluster chart). What it uses follows the
  number of pods in its cluster, and was not measured on a large one.

**Turning it off** (`"enabled": false` with the `count` you want) spreads the count evenly over the nodes. Cluster API
then chooses which machines leave, without regard to what runs on them. The console fills in the number that runs now
(`live.groups` of `GET …/installations/{id}?live=1`). The autoscaler itself stays installed and scales nothing: only its
start frees a node that an interrupted removal left cordoned.

**What a run does with a group that scales.** It takes the live size for what is right: at least the minimum must run, and
the group must have settled at the size the autoscaler gave it. A machine that failed above the minimum is a note, because
the autoscaler removes it after 25 minutes (45 on the sandbox groups); at the minimum it ends the run as before. An
upgrade that replaces machines stops the autoscaler first
([The platform cluster's machines](#the-platform-clusters-machines)).

| Record | What it says |
|---|---|
| `status.clusters[].autoscale` | Per group that autoscales, or once did, what the last run built: `min`, `max`, the `nodes` they were split over, and for `kamaji` `ready` once every tenant API server states its memory |
| `status.clusters[].autoscaler` | The cluster has had such a group, so its autoscaler stays |
| `status.sandbox.autoscale`, `.autoscaler` | The same two for the separate sandbox cluster; a shared group is one of the platform cluster's |
| `status.sandbox.count`, `.systemCount` | The maximum of a group that autoscales, else its count |

**Not covered.** Control plane machines, groups with a GPU, and the services and sandbox clusters the installer builds
(`mode: split`): those are fixed templates. Customer clusters on such a site do autoscale
([managed-k8s.md](managed-k8s.md)).

#### Sandboxes on the platform

**Sandboxes (`spec.sandbox`) are offered from v0.12.0, and built only when the settings ask for
them.** The BOM of v0.12.0 is the first that names the sandbox chart (`proxcloud-sandbox` 0.1.0,
marked `feature: sandbox`) and a cluster chart for the platform that gives a node group a pool, an
address range and DNS servers of its own (`proxmox-kamaji-cluster` 0.1.19). A spec without the
block means "no sandboxes": such an installation plans and renders what it did before, and a run
makes no pool, ACL row, token, machine, Application or provider for sandboxes. The save answers
`400 invalid_installation` ("the platform's BOM … has no sandbox chart"), and the Check's `spec`
row says the same, on a platform whose BOM names no sandbox chart: every platform an earlier
release installed, until its [upgrade](#upgrade-between-boms) to this release's BOM. The answer
names the release to upgrade to, and the page shows no Sandboxes block on such a platform. On an
installed platform a PUT without the block keeps the stored one, so a console from before the
block never switches sandboxes off: off is the explicit `placement: off`. It is not the field
`layout`, which is about the two services of today and takes `shared` only.

**What an operator does.** None of these steps has run on a lab
([Not verified on a lab yet](#not-verified-on-a-lab-yet)); the release candidate's drill is the
first run.

1. **Before.** The two root scripts have run in their current form
   ([section 3](#3-proxmox-identities)); sandboxes need no new role, no new privilege and no row
   added by hand ([proxmox-permissions.md](proxmox-permissions.md#sandboxes-on-the-managed-platform)).
   What they must have granted is what the Check's `sandbox` row reads: the portal token holds its
   platform role on `/pool` with propagate (it makes pool `proxcloud-sbx`, writes the one ACL row
   of `shared` there and the VM firewall of its machines) and `Sys.Modify` on `/` (the cluster
   firewall's groups and IP sets); for `separate` also `User.Modify` on
   `/access/groups/proxcloud-kube` (it mints `capmox@pve!pc-sandbox`). A site set up by an older
   script runs both again as root; nothing else is fixed by hand. The **datacenter firewall is
   on** (the row fails without it: no VM firewall filters a packet while it is off), and the **job
   scheduler** runs (`PROXCLOUD_JOBS_SCHEDULER_ENABLED`; see below what else it starts).
2. **Addresses and a name.** One free aligned CIDR inside the platform network for the sandbox
   machines (`nodeRange`: room for them and for one more per node while a machine is replaced),
   one address for sandbox-proxy (`proxyAddress`), and a
   DNS name whose wildcard `*.<domain>` resolves to that address where clients are. Where a router
   translates the platform network, it forwards TCP 443 of a public address to `proxyAddress`.
3. **The settings.** In step 1 of the page (a new installation, or **Settings** of a ready
   platform), under **Sandboxes**, choose **Shared node group** or **Separate sandbox cluster**
   and fill the machines, the range, the proxy address and the domain. A preset fills the
   machines of a block that is switched on and never switches one on. `shared` prints what it
   gives up, in full, and is saved only with the tick under that text
   (**What `shared` gives up**, below).
4. **Check and plan.** The Check adds the row `sandbox` (the pool, its rights, no VM of
   another's in it, the datacenter firewall, the proxy address free in the cluster). Its row
   `scheduler`, which every Check has (ok while the scheduler runs), says while it is off what
   sandboxes lose without it. The `capacity` row counts the sandbox machines and one spare per
   node; it fails for machines no run has placed yet that do not fit. The plan lists the row
   `sandbox` (the machines per node, how many sandboxes a machine of that size holds, and for
   `shared` that the storage plugin's pods are replaced once, below), `sandbox-pool` and
   `sandbox-access` (the ACL row, or the token).
5. **Install or Apply.** The run builds the machines, syncs the sandbox chart and registers the
   provider "\<name> Sandboxes", **disabled**. No other machine of the platform cluster is
   replaced: the run's rollout check lets through the new group's templates and nothing else.
6. **Wait for the fence.** See [the sandbox provider](#the-sandbox-provider) for expected timing.
   **Check the release gates** on the Ready card reads the four gates without changing anything.
7. **Go live.** Add a price rule for sandbox minutes to the price plan (**System**, **Price
   plans**, resource type `sandbox`; the Platform setup defaults add none, see below). Then, on
   the provider's page under **Cloud providers**, choose a status other than Disabled and save:
   the save is refused while a gate does not hold, while the scheduler is off, or while no rule
   prices sandbox minutes. Attach the provider to projects as the two others.
   The self-signed certificate of `*.<domain>` is on the Ready card for clients to trust.

**What a tenant sees.** Nothing until the provider is live and attached to the tenant's project.
Then the project has the Sandboxes service of the installer path
([managed-sandbox.md](managed-sandbox.md)): the native API and the E2B-compatible one, the
templates `base`, `code-interpreter-v1`, `python` and `mcp-gateway` at the images this release
pins, and each sandbox at `https://<port>-<id>.<domain>` behind the run's certificate, which the
tenant's client must trust (`SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`) until an operator's own
certificate can be stored. A first start of a template the machines did not pull ahead waits for
its pull (measured in the spike: about two minutes for `base` on a new machine, three seconds
after). Not there: custom templates and the sandbox registry, the other built-in templates of
the installer path (the GPU one among them), waking a paused sandbox through the proxy (pause and
resume are held on every path,
[managed-sandbox.md](managed-sandbox.md#current-saved-lifecycle-admission-boundary)), and an
egress address of the sandboxes' own. On `shared` the provider reads "reduced isolation" on the
Ready card.

**The gates before outside tenants.** The four release gates must hold at the save that sets the
provider live, and they are read again before every create. They are necessary and not
sufficient: before a site with outside tenants goes live, the lab drill of the release must have
shown the fence from inside a sandbox machine (items 3 to 7 of
[Not verified on a lab yet](#not-verified-on-a-lab-yet)), the placement must be `separate` unless
the text on `shared` was read and accepted for that site, the router must restrict who reaches
the proxy address, and a real invoice must have shown the sandbox line
([billing.md](billing.md)).

**Limits that stay.** The pool name `proxcloud-sbx` and the token name `capmox@pve!pc-sandbox`
are fixed, so two portals on one Proxmox cluster cannot both build sandboxes (the platform's own
`capi` token has the same limit). The provider sync fences every VM it finds in the pool, also
one another hand put there: it is closed, never opened, and the `sandbox` row names it. A sandbox
machine resized in place only warns on capacity, as every other group does. When the `shared`
ACL row is deleted by hand, the rows `machines` and `boot-store` degrade and the `sandbox` row
warns until the next apply writes it again.

```json
"sandbox": {
  "placement": "shared",
  "nodes": ["pve1"], "count": 1, "cores": 2, "memoryMiB": 4096, "diskGiB": 40,
  "nodeRange": "192.168.140.64/28",
  "dns": ["1.1.1.1"],
  "proxyAddress": "192.168.140.150",
  "domain": "sbx.example.org",
  "tls": {"mode": "selfsigned"},
  "system": {"nodes": ["pve2"], "count": 1, "cores": 2, "memoryMiB": 4096, "diskGiB": 30}
}
```

| Key | Meaning |
|---|---|
| `placement` | `shared`: a node group `sandbox` of the platform cluster. `separate`: a cluster of its own, `pc-sandbox`, whose control plane runs as pods on the `kamaji` group. `off`: no sandboxes; nothing else of the block is read. |
| `nodes`, `count`, `cores`, `memoryMiB`, `diskGiB` | The machines that run sandboxes, with a node group's bounds (2 cores, 4096 MiB, 20 GiB at least). |
| `nodeRange` | The machines' own addresses: **one aligned IPv4 CIDR** inside the platform network (`192.168.140.64/28`, not first-last). It holds neither the gateway, the seed, the API address nor an address of `nodeRange` or `metallbRange`, and it has an address for every sandbox machine and one more per node. |
| `dns` | Up to three resolvers of the sandbox machines; none takes the platform network's. |
| `proxyAddress` | Where sandbox-proxy answers. `shared`: an address of `metallbRange` (not ArgoCD's). `separate`: a host address of the platform network outside every range, which the sandbox cluster's own MetalLB announces. |
| `domain` | A sandbox answers at `https://<port>-<id>.<domain>`. |
| `tls.mode` | `selfsigned` (also what an absent block means): the run makes one server certificate for `*.<domain>` (five years; replaced by an apply in its last 30 days, see "The certificate" below), keeps its key sealed and shows the certificate in `status.sandbox.certificate`. `secret`: the operator's certificate, stored first on the installation's page (or `PUT …/certificates/sandbox`); the save refuses `secret` while none is stored for `*.<domain>`, see "Your own certificate" below. |
| `system` | `separate` only, and required there: the machines for sandbox-proxy and the sandbox controller, which never share a machine with a sandbox. |

**How many sandboxes a machine holds.** By CPU a machine of n cores holds about n-1 sandboxes of
one vCPU: the node's own pods ask for about one core. A machine of 2 cores holds ONE (measured on
a node of 2 vCPU on 2026-11-21, where an idle sandbox took 35 to 50 MiB of memory). Take 4 cores
or more for several; the plan's `sandbox` row says the figure for the size chosen. The presets
fill a block the settings hold and never add one: Homelab `shared` with one machine of 2 cores,
4 GiB and 40 GiB (one sandbox: what a lab of 5 GiB nodes has room for), Standard `separate` with
two machines of 4 cores, 8 GiB and 40 GiB and a system machine of 2 cores, 4 GiB and 30 GiB.

**The range and the provider.** The provider fences the range as a sandbox network
(`config.network.sandboxCidrs`), and its isolation refuses a sandbox network that overlaps the
tenant pool or a blocked network. It answers that refusal to every network create of every tenant,
so one bad range would break tenant networks provider-wide. The save and the Check's `network` row
therefore refuse a range that overlaps `cidrPool`, a public network, an entry of `blockedCidrs` or
a management network, and a provider that already names another sandbox network. The save never
adds the range to `blockedCidrs`, and the Proxmox API rule never names it as a source.

**What a run writes.** In stage `cluster`, before the platform cluster's Application names the
pool: the Proxmox pool `proxcloud-sbx` and what opens it, both written by the portal token with the
rights the setup scripts gave it for tenant pools
([proxmox-permissions.md](proxmox-permissions.md#sandboxes-on-the-managed-platform)). `shared`: one
ACL row, `capmox@pve!capi` with `ProxCloudCAPI` on `/pool/proxcloud-sbx`; the group is then built
like the three others, with its machines in that pool, addresses from `nodeRange`, the taints
`proxcloud.io/sandbox` and `proxcloud.io/unsecured` in place of the group taint, and the
proxmox-csi node plugin kept off it. The plugin's DaemonSet tolerates every taint, so what keeps
it off is a node affinity, written only while the group exists: adding the group, and switching
it off, changes the DaemonSet, and Kubernetes replaces the plugin's pod on every other machine
of `pc-platform` once, one machine at a time (16 seconds for four machines on the lab). A volume
that is mounted stays mounted; a pod that mounts or unmounts one in those seconds waits. The
plan's row `sandbox` says so. `separate` changes nothing of it. In stage `workload-platform` the
run writes the Secret
`sandbox-system/sandbox-proxy-tls` and then syncs the sandbox chart (Application
`pc-platform-sandbox`), which installs runsc on the group's nodes and puts sandbox-proxy on the
`system` group. `separate`: a token `capmox@pve!pc-sandbox`, minted as a tenant cluster's with the
sandbox pool, the template pool, the platform's boot and ISO stores, `/nodes` and the platform
network's vnet in its scope; after the last wave the namespace `pc-sandbox` on the platform
cluster, the Secret `pc-sandbox-pve` with that token, and the Application `pc-sandbox` (the tenant
cluster chart, with the sandbox chart as its add-on). The stage waits until every machine of the
cluster is Running, for up to 60 minutes from its first look at them (the time stage `cluster`
gives a machine), and then for up to 20 minutes more until the sandbox chart inside the cluster
has made its two identities. A new sandbox machine takes sandboxes only once the
provider sync has written its VM firewall and taken the `unsecured` taint off.

**How `pc-sandbox` comes up.** Its control plane is hosted, so the two node groups are all the
nodes it has, and both join with a taint: `proxcloud.io/unsecured` on every machine, and
`proxcloud.io/sandbox-system` on the system group. Cilium's agents and `node-setup` tolerate every
taint. Cilium's operator does not by itself, and it has to run first: it registers Cilium's CRDs,
no agent starts and no node becomes Ready without them, and the sandbox chart is refused without
them. The run therefore sets the cluster chart's `ciliumOperatorTolerations` to the two taints
(cluster chart 0.1.20), and `ciliumOperatorNodeSelector` to the system group's label
`node-restriction.kubernetes.io/proxcloud-system`: the operator starts on the system machine
while it is still tainted, and is never scheduled on a sandbox machine, before the fence or
after it. Its ClusterRole reads the Secrets of every namespace, and a kubelet can ask for the
token of a pod on its node, so it stays off the machines that run tenants' code, as sandbox-proxy
and the agent-sandbox controller do
([managed-sandbox.md §4.5](managed-sandbox.md#45-what-a-compromised-worker-can-reach-here) has the
table of what runs where). MetalLB's controller is held to the system group by the same label
(`proxmox.metallb.controllerNodeSelector`, with that group's taint to tolerate): it may rewrite
its own webhook's configuration, and from a sandbox machine that would bring every Secret that
is written. Everything else waits for the fence, as it should: CoreDNS, MetalLB,
konnectivity's agent, sandbox-proxy and the agent-sandbox controller are scheduled once stage
`register` has stored the kubeconfig and a provider sync has taken the `unsecured` taint off
([fence timing](#the-sandbox-provider)). Until then `kubectl logs` and `exec` on `pc-sandbox`
answer "No agent available". A platform whose BOM names a tenant cluster chart before 0.1.20
(v0.12.0-rc.1 and v0.12.0-rc.2 name 0.1.19) is refused `placement: separate` at the save: under
that chart the cluster never comes up.

**A build of `separate` that fails** leaves what it made: the pool, the token, the Application
and, if it got that far, the machines, running and joined. Until a run has registered the cluster
and a provider sync has fenced them, **those machines have no VM firewall**. No sandbox can start
on them (the `unsecured` taint stays, the sandbox provider is disabled or absent, and "live" is
refused), and the isolation rules of the sandbox range, which the run writes before any machine
exists, hold for them as for every sandbox machine: nothing from that range reaches a blocked
network of the provider. What those rules do not cover stays open to the machines: a private
address that is in no blocked network, which only the VM firewall would close, and the internet.
Nothing ends that state by itself. **Retry** once the cause is gone, which
goes on with the same machines, or set `placement: off` and apply, which deletes them with the
token and the pool. Do not leave a failed build standing.

**After a build of `separate` that failed under v0.12.0-rc.2.** The cluster keeps chart 0.1.19, so
no apply repairs it. In this order: set `placement: off` and apply (the machines, the token, the
pool and the Application go); upgrade the platform to a release whose BOM names chart 0.1.20;
then set `separate` again. The upgrade alone does not work: it is an apply, and stage 1 of every
apply stops on the Check's `spec` row while `separate` is stored. `shared` does not work either:
the placement of a cluster a run has begun only goes to `off` (`409 fixed_fields`). If the upgrade
was tried first, it has begun: the apply after the `off` then finishes it and removes the cluster
in the same run.

**Changing it.** Nodes, count, sizes, `dns` and `domain` change with an apply. Fixed once a run
built it (`409 fixed_fields`): `placement`, which goes only to `off`, `nodeRange` and
`proxyAddress`. From `shared` to `separate`: `off`, apply, then `separate`. With `off` the run
deletes the Application (the sandbox chart's with everything it deployed, or the cluster's with
its machines), the group, and once the pool holds no VM the ACL row or the token and the pool.
**Remove** deletes `pc-sandbox` before anything of the platform cluster, because its machines
need the platform cluster's Cluster API and Kamaji, and the access and the pool at the end.

**Upgrades.** The sandbox chart is the one component an upgrade adds to an installed platform
(plan class `added`): it is rendered only for settings that ask for it, so for every other
installation the move changes nothing of it. **An existing platform gets nothing of sandboxes
until its operator asks.** The ProxCloud upgrade to v0.12.0 leaves the platform on its BOM, where
the block is refused and the page shows none. The platform's own upgrade to the 0.12.0 BOM
([What this release moves](#what-this-release-moves-and-what-it-refuses)) has two rows for it,
the cluster chart from 0.1.16 to 0.1.19 and the sandbox chart as `added`, and builds nothing: no
machine is replaced (every object the cluster chart renders for a platform of 0.10.1 to 0.11.1 is
the same under 0.1.19), nothing is written on Proxmox, and no Application of the sandbox chart is
made. Asking is then a save of the block and an apply, as on a new installation: that apply
makes the pool and its access, adds the sandbox machines beside the existing groups, syncs the
sandbox chart and registers the provider disabled. A `shared` group rolls with the platform cluster's
machines as its last unit, and every sandbox on a replaced machine ends. An upgrade that replaces
the machines is refused while the group is asked for and not built (build it first, or leave the
block out until the upgrade is done), and **while `separate` exists or is asked for**: no run
upgrades `pc-sandbox` in place. Set `placement: off` and apply, make the upgrade, then set
`separate` again: the cluster is built new. Its cluster chart stays the version it was built with.

**What `shared` gives up.** Said in full, because it is the one choice here that changes what a
tenant's own workloads are exposed to. The install page prints the same list and saves `shared`
only with a tick under it.

Code that escapes gVisor in `shared` is root on a machine of the cluster that runs kamaji-etcd
(the datastore of every tenant's Kubernetes control plane), every tenant's API server,
CloudNativePG and every tenant database, ArgoCD and the tenants' Cluster API controllers. From
there:

- **The pod network is open to it.** The machine is a Cilium peer: it must exchange VXLAN with
  every platform machine, and it can send frames with any source identity to any pod. Cilium's
  network policies do not stop that. What protects the targets is their own authentication: client
  certificates on kamaji-etcd, passwords on the databases, tokens on the API servers.
- **The Cilium agent's credential on that machine** may list and watch pods, services, endpoints,
  nodes and every network policy of the cluster, and create and update CiliumIdentity and
  CiliumNode objects. Peers build their tunnel map from CiliumNode objects, so a forged one for
  another node pulls that node's pod traffic to the escaped machine: traffic between pods that is
  not encrypted with both ends authenticated can be read and forged, not only disturbed. By default
  the credential reads Secrets in `cilium-secrets` only.
- **The other credentials on the machine:** the kubelet's (held to its own Node and the Secrets of
  the pods bound there by NodeRestriction), the network guard's service account (it may read every
  pod's spec and every node's stats) and kube-proxy's.
- **No egress address of its own.** Sandboxes leave under the site's public address: abuse from a
  sandbox is abuse from your address.
- **What still holds:** the VM firewall of the machine (below) keeps the Proxmox API, the seed, the
  management networks, tenant networks and every address of the platform network that is not a
  machine of the cluster closed to it, and pins it to its own address. Of the cluster's own
  machines it reaches the pod tunnel, the health port, ICMP and the Kubernetes API port, nothing
  else. The portal's two identities on the cluster are narrowed by admission policies (below).
- **The portal token.** It holds its platform role on the sandbox pool, so a stolen portal token
  reaches a node of the platform cluster through a sandbox machine's console, guest agent or disks,
  where on `proxcloud-system` it holds `NoAccess`.
- **The object stores are reachable on the pod network.** When `spec.objectStore` is enabled, the
  two RustFS stores (the tenants' and the platform's internal one) run as pods on the `system`
  group of the platform cluster. An escaped sandbox as above reaches them on the pod network; the
  ingress fence admits only the gateway, the admin sources and (on the internal store) the database
  namespaces, and the stores' own authentication (generated root keys, per-project keys and bucket
  policies) is what protects them ([managed-object-storage.md](managed-object-storage.md)).

`separate` limits the same escape to the sandbox cluster: other tenants' sandboxes on it, its own
control plane's API and the internet. `shared` is the homelab choice: one operator, no outside
tenants, too little memory for a second control plane and a system machine. For a site with
outside tenants it is allowed, with this text read, the provider shown as "reduced isolation" on
the Ready card, and the release gates still required.

#### The sandbox provider

**What a run writes on the Proxmox provider.** In stage `cluster`, before a sandbox machine
exists, the run writes on the installation's Proxmox provider, in one write:

- `config.network.sandboxCidrs`: the one entry `nodeRange`. In the same step the run writes the
  provider's isolation rules for it itself (tenant networks to and from the range, the range to
  the blocked and management networks, and for `shared` the ACCEPTs of the machines' own cluster)
  and reads them back from the cluster firewall before it makes a machine. It does not wait for a
  provider sync, so it works with the scheduler off and on a site with no project. It takes the
  site's SDN lock for it, the one a provider sync and a tenant's network change take; while that
  lock is held the stage waits. Every apply asserts the set again and writes nothing when it is in
  place.
- `config.sandbox`: `pool` (`proxcloud-sbx`), `nodes` (`[nodeRange]`), `dns`,
  `unsecuredMinAgeMinutes` (20), and what the platform network adds: `platformInstallationId` (the
  owner), `mode`, `bridge` and `vlan` (where the machines' NIC is: no vnet is looked up), and
  `deny` (the platform prefix, so that a platform network that is not RFC 1918 is as closed to a
  sandbox machine as one that is). `shared` adds `peers` and `kubeletSources`, both the cluster's
  `nodeRange`, and `controlPlane` (the API address and port 6443). `separate` adds `loadBalancers`
  and `proxy` (the proxy address, port 443).

In stage `register` it adds `secret.sandboxKubeconfig` (sealed): the identity
`proxcloud-sandbox-firewall` of the sandbox chart, which may read and patch Nodes, read the
RuntimeClass and ask the API server one dry-run question as a node identity (the NodeRestriction
gate), and nothing else. Until then the sync writes no VM firewall and logs that the kubeconfig is
missing, and every sandbox machine keeps its `unsecured` taint.

One provider fences one sandbox pool and one sandbox network. A `config.sandbox` that is not this
installation's (the installer's sandbox cluster has no owner key) is never overwritten: the save
and the Check's `network` row say so, and a run stops at `sandbox_refused` before it makes a
machine. Remove that sandbox cluster and its settings first.

**The VM firewall of a sandbox machine (layer 1).** The provider sync fences every VM of pool
`proxcloud-sbx`, and no other: a machine of the platform cluster is never selected, whatever its
bridge or tag. Both policies are DROP and every rule is an ACCEPT, so a missing rule closes more.

| | `shared` | `separate` |
|---|---|---|
| Cilium tunnel (UDP 8472), health (TCP 4240), ICMP | both ways with the sandbox range and the platform cluster's `nodeRange` | both ways inside the sandbox range |
| Kubernetes API | TCP 6443 to the API address, and to every address of the cluster's `nodeRange` | TCP 6443 and 8132 (konnectivity) to the control plane's address of `pc-sandbox` |
| Kubelet (TCP 10250) | from the cluster's `nodeRange` | inside the sandbox range |
| MetalLB memberlist (7946) | none | inside the sandbox range |
| sandbox-proxy | none: it runs on the `system` group | TCP 443 to the proxy address, from any source |
| DNS | UDP and TCP 53 to `dns` | the same |
| Internet | TCP on every port but 25, UDP and ICMP, to everything outside the private, CGNAT and link-local ranges, the platform prefix, the nodes' own addresses, the management and blocked networks and the tenant pool. No other IP protocol | the same |

- TCP 6443 to the whole `nodeRange` in `shared`: the Cilium agent, kube-proxy and the network
  guard reach the API through the `kubernetes` Service, which kube-proxy rewrites inside the VM to
  a control plane machine's own address before the VM firewall sees the packet. Which addresses
  are control plane machines changes with every roll.
- The proxy address takes any source in `separate`: there is no entry appliance on a managed
  platform, so a client's own address arrives. The address must not be reachable from a network
  you do not want sandboxes served to; that is your router's rule.
- **Mail.** Outbound TCP 25 is closed at the machine, on top of the sandbox chart's policy that
  closes it for every sandbox pod: a tenant gets submission (TCP 587, and 465) to a relay of its
  own, and no direct SMTP to a mail exchanger. v0.12.0-rc.1 left 25 open from the machine itself.
- The IP filter of each machine admits its own address once its Node has reported it (and in
  `separate` the proxy address, which any machine of the sandbox cluster may announce). A sandbox
  machine cannot answer for the API address, a platform machine or a MetalLB address.

**The cluster firewall around the sandbox range (layer 0).** The provider's isolation rules name
the range as a sandbox network: `FORWARD DROP` and `IN DROP` from the tenant pool to it, and from
it to the tenant pool and to every blocked and management network. The API address and the
cluster's `nodeRange` are blocked networks (the Check's `isolation` row requires it), so in
`shared` that DROP names the very machines a sandbox machine belongs to. Above it the rule set
therefore holds, for `shared`, exactly what the VM firewall opens toward the cluster and nothing
else, each as one `FORWARD ACCEPT` from the range:

| Rule | To | Why |
|---|---|---|
| TCP 6443 | the API address | the kubelet's and the join's endpoint |
| TCP 6443 | the cluster's `nodeRange` | the `kubernetes` Service, after kube-proxy's rewrite |
| UDP 8472 | the cluster's `nodeRange` | Cilium's tunnel |
| TCP 4240 | the cluster's `nodeRange` | Cilium's health check |
| ICMP | the cluster's `nodeRange` | Cilium's health check |

- **Where these rules apply.** A cluster `FORWARD` rule sees every packet a node routes. On a node
  where `net.bridge.bridge-nf-call-iptables` is 1 it also sees every frame bridged between two
  guests of one bridge: Proxmox's legacy firewall sets that switch, and a node moved to nftables
  keeps it until its next boot. On a node where it is 0, traffic between two guests of the
  platform bridge never reaches these rules, and the VM firewall alone decides. The rule set is
  written to be right in both cases. v0.12.0-rc.1 wrote the DROP without the ACCEPTs: on a node
  with the switch on, a shared sandbox machine could open no new connection to its cluster.
- **Both layers come from one list** in the code, so a port opened in the VM firewall and
  forgotten here cannot happen. Everything else stays dropped at both layers: every other port of
  the API address and of the cluster's machines (kubelet, etcd, ssh), the seed, the portal's VM,
  the gateway, the Proxmox nodes and the rest of the management network, and the tenant pool.
- **What layer 0 does not hold.** A private address that is in no blocked network of the provider
  (the MetalLB range, which tenants must reach; another site's networks) is not named by the
  DROP: there the VM firewall alone closes it, for both placements.
- **The resolvers are not opened at layer 0.** The VM firewall opens UDP and TCP 53 to `dns`;
  the isolation rules have no ACCEPT for them. Name resolvers that are in no blocked and no
  management network (a public resolver, as the lab's drill did): a resolver inside one, the
  platform network's gateway for instance, is dropped wherever layer 0 sees the query, which is
  always when a node routes it and, between two guests of one bridge, on a node with the switch
  on. No check reads this yet.
- **The kubelet** is reached from the cluster's `nodeRange`. No rule of layer 0 has that range as
  a source, so nothing is needed for it.
- **`separate` needs no ACCEPT.** Its control plane is a pod of the platform cluster's `kamaji`
  group, published as a LoadBalancer Service at an address of the platform cluster's MetalLB
  range, API on TCP 6443 and konnectivity on TCP 8132. That range is no blocked network, so no
  DROP names it. The platform cluster's own API address and machines are not that machine's
  cluster: they stay dropped at both layers. The `fence` gate checks this from the rule list (see
  the gates below).
- A NIC that is not on the platform bridge with the platform's VLAN tag gets an empty filter.

**The portal's identities on the cluster.** The sandbox chart makes two service accounts and the
run stores a kubeconfig for each: `proxcloud-sandbox` on the sandbox provider and
`proxcloud-sandbox-firewall` on the Proxmox provider. Both name the same API server (the gates
refuse otherwise): the platform cluster's API address with `shared`, the control plane of
`pc-sandbox` with `separate`, whose admin kubeconfig the run reads once from the Secret Kamaji
keeps and stores nowhere.

With `shared` the portal's identity holds, cluster-wide, only namespaces, RoleBindings, the right
to bind one ClusterRole (`proxcloud-sandbox-namespace`) and a read of Nodes. Everything else (pod
reads, logs, exec, Sandbox objects, network policies, quota) it holds only in a project namespace
`sb-<projectId>` where it has bound that role, which it does when it creates the namespace.
Admission policies of the chart hold it to `sb-*` namespaces labelled as a tenant's, to that one
role and to itself, hold the firewall identity to Nodes of the sandbox group, and hold every pod
of a tenant namespace to the gVisor RuntimeClass with no host access. The portal lists across
projects namespace by namespace there. A stolen token then reads, execs and writes inside `sb-*`
namespaces only. From sandbox chart 0.2.3 it also lists the pods of `sandbox-system`, its own
namespace (Role `proxcloud-sandbox-prepull`: `list` on `pods` and nothing else), which image
adoption reads ([managed-sandbox.md §6.3](managed-sandbox.md#63-built-in-images-and-adoption));
under 0.2.2 and older the cluster refuses that read and no template is adopted. With `separate`
the identities are the installer's cluster-wide ones: that cluster runs sandboxes alone.

**The provider.** Stage `register` creates "\<name> Sandboxes" after the two tenant providers,
**DISABLED**: envd on with `domain`, the templates `base`, `code-interpreter-v1`, `python` and
`mcp-gateway`, each with the image this ProxCloud release pins by digest
(`deploy/templates/images.yaml`), the portal's default limits, an egress cap of 100 Mbit/s, the
abuse check in `alert` mode, rotation off, no sandbox registry, `mode` and
`proxmoxServiceId`. `spec.tenants.attach` is applied to it as to the two others, and recorded
apart (`status.sandboxAttach`): "all projects" waits while the provider is disabled, and that wait
does not make the next apply attach the two others again. A later apply adopts the row and keeps
what you changed (name, status, templates, limits); it writes the kubeconfig, `mode` and `domain`
again, which follow the settings. The pinned
images move with a ProxCloud release and no other way: the template update job of the installer
path does not run here. The sandbox machines pull `base` and `code-interpreter` ahead; a first
start of another template waits for its pull.

**Going live.** A run never sets the provider live. On its page under **Cloud providers**, choose
a status other than Disabled and save: the save runs the release gates and is refused while one
does not hold. The Ready card reads the same gates without changing anything (**Check the release
gates**).

| Gate | Holds when | On a `shared` cluster |
|---|---|---|
| `noderestriction` | the API server refuses a node identity a `node-restriction.kubernetes.io/` label on its own Node | the same |
| `isolation` | the cluster firewall holds the isolation rules for `nodeRange`, exactly as written | the same, with the five ACCEPTs of the machines' own cluster. With a bridged platform network those rules see routed traffic, and on a node with `net.bridge.bridge-nf-call-iptables` at 1 also the frames between two guests of the bridge; where they do not, the VM firewall is what holds inside the network |
| `fence` | every Node that may take a sandbox is a VM of the sandbox pool whose firewall reads back as written, pinned to the Node's address; and no `FORWARD` rule of the cluster firewall, read top down, drops what the VM firewall opens toward the machines' own cluster before an ACCEPT lets it through. The gate computes that from the rule list and names the rule; it does not probe a machine | first the RuntimeClass `gvisor` must select exactly the sandbox group (`node-restriction.kubernetes.io/proxcloud-node-group: sandbox`) and tolerate `proxcloud.io/sandbox` alone; then only that group's Nodes are asked. A class changed by hand fails the gate |
| `network-guard` | Cilium leaves the CNI config to the network guard and its heartbeat is fresh, on every schedulable node | on the sandbox group's Nodes alone, by the label a kubelet cannot set |

The age gate starts at the Kubernetes Node object's `metadata.creationTimestamp`. At 20 minutes
the Node is eligible for the next successful provider sync, which verifies its VM firewall and
address pinning before clearing `unsecured`. Sync runs every 15 minutes, so with healthy scheduled
syncs expect about 20–35 minutes from Node creation. Delayed or failed syncs and a firewall or
address mismatch can take longer; there is no hard deadline. A manual provider sync can pick up
an eligible Node sooner; checking the release gates only reads. Time measured from VM creation
also includes the time before the Node object exists. The gates are checked again, cached for
a minute, before every sandbox create.

**The job scheduler.** The sync that fences a sandbox machine, takes its taint off and puts it
back on a machine that lost its fence runs on the scheduler
(`PROXCLOUD_JOBS_SCHEDULER_ENABLED`), as do the minutely sandbox read and the abuse check. One
operator sync (`POST /api/v1/admin/job/external-service/sync`) fences once, and nothing watches
afterwards. So a platform's sandbox provider is refused "live" while the scheduler is off
(`409`), the Check's `scheduler` row says so while the settings ask for sandboxes, and the Ready
card repeats it. That `409` names the scheduler and, in the same answer, every release gate that
does not hold with its reason (or says that none fails), so turning the scheduler on is not
followed by a second refusal you could not see coming. The same switch starts charging usage. The
installer's sandbox providers are not asked for the scheduler.

**The price of a sandbox minute.** The price plan that the Platform setup defaults create has no
rule for sandboxes: it prices servers and their traffic, volumes, addresses, images, snapshots
and protection, and nothing adds a sandbox rule later. A resource that no rule matches is charged nothing, and no log
line or bill says so. So a platform's sandbox provider is refused "live" (`409`, in the same
answer as the scheduler and the gates) until an enabled public price plan that bills the provider
has a rule of resource type `sandbox`. Add it under **System**, **Price plans**:
[pricing-rate-card.md](pricing-rate-card.md) lists the default plan's rates per vCPU and per GB
per minute: CPU + RAM at the default price decided on 2026-11-28, GPU and snapshot at
placeholders; a rule at 0 gives sandbox minutes away
knowingly. A plan that is scoped to single billing profiles is not counted, and a rule deleted
later is noticed at the provider's next save, not before. The installer's sandbox providers are
not asked: check their price plan yourself ([managed-sandbox.md](managed-sandbox.md), Billing).

**Switching sandboxes off.** The save of `placement: off` is refused (`409
sandbox_provider_live`) while the sandbox provider is not disabled, and so is the run: every
running sandbox would end without notice. Such a run ends `failed` with `sandbox_refused` at its
first stage, has changed nothing, and leaves the installation in the phase it had. Disable the
provider, let its sandboxes end, then save and apply. A disabled provider is still read every
minute for the projects that have a sandbox on it, so each one is ended and archived when it
ends. Once the machines are gone and the pool is empty, the run takes the sandbox provider's
placement away (below, "What an off does to the projects attached to the sandbox provider"), then
takes `config.sandbox`, the
`sandboxCidrs` entry and `secret.sandboxKubeconfig` off the Proxmox provider, writes the
provider's isolation rules without the range (its DROPs and ACCEPTs go, the tenant pool's stay;
read back before anything else is recorded), deletes the pool's firewall groups and IP sets from
the cluster firewall, then the ACL row or the token and the pool. The Check's `isolation` row is
`ok` right after it, with no provider sync, also on a site with no project. Rules of another owner
in the cluster firewall are never rewritten or removed; a rewrite puts this provider's rules on
top of the list, in a fixed order, so the others move down as a block.

An apply is never stopped at its first stage by an `isolation` row that differs only in what names
the installation's own sandbox range (a run cancelled between its two writes, or rules a release
candidate left to a provider sync): the row is then a warning that names the range, and the run
writes the rules itself. Every other cause of that row still stops a run, the one that switches
sandboxes off included: a blocked network the rules do not drop, a disabled rule, the datacenter
firewall off, a sandbox network that is not the installation's. The sandbox provider row stays, disabled and
without its identities, and is adopted when sandboxes come back; a Remove disables it with the two
others, and a new install does not give it its status back.

**What an off does to the projects attached to the sandbox provider.** Nothing detaches a project:
it stays attached to the disabled provider row, and is attached to the same row again when
sandboxes come back. No route detaches a project from a provider in this release.

- *While the off runs* (from the apply until the last sandbox machine is gone) the provider still
  has a placement. A sandbox that still runs is ended when the read sees it gone; one the read
  could no longer ask about (the identity goes with the sandbox chart) is ended once the pool is
  empty, at its timeout or at `offSince`, whichever came first, so its charge can run on for the
  minutes the off takes. A project
  delete that comes in this window waits: its teardown asks the cluster, and a cluster that
  refuses or does not answer keeps the project `DELETE_IN_PROGRESS` with the error in the API log
  (`teardown: delete sandbox namespace and templates`), until the off is over.
- *When the pool is empty* the run takes the provider's identities off the row
  (`secret.kubeconfig`, `secret.rotationKubeconfig`, `secret.proxyWakeToken`) and writes
  `config.sandbox.offSince` with the time. From then on the provider has **no placement**: it
  holds nothing on any cluster. A Remove does the same, and so does the off that cleans a build
  that failed. A rotation kubeconfig or a wake token that was set on the row by hand is not given
  back by the next build: set it again.
- *A provider with no placement* is never asked. The sandbox read, a suspension and the project
  teardown end and archive the sandbox rows that are left on it, each at its timeout if that came
  first, else at `offSince`, and the charge ends there. A project attached to it is deleted like
  any other, at the next deletion sweep. Setting the provider live is refused: it has no cluster.
- *What "no placement" is, exactly:* the mark `config.sandbox.offSince` and no
  `secret.kubeconfig`, both. A provider with a kubeconfig is asked, whatever its cluster answers:
  401, 403 or no answer fails the read, the suspension and the teardown with that error, because
  the namespace may still run a tenant's code. Do not clear a kubeconfig by hand to get a project
  deleted while sandbox machines exist; switch sandboxes off. A kubeconfig stored by hand on a
  row that carries the mark is a placement again, across a restart of the API too, until the next
  off takes it away. A save of the provider from the admin console writes back the
  `config.sandbox` block the page loaded, the mark included. A save from a page that was loaded
  before the off writes the block without the mark: the row then has neither half, its calls
  fail with `secret.kubeconfig is required`, and the next start of the API writes the mark again.
- *When sandboxes are built again* stage `register` adopts the row: the mark goes, a new
  kubeconfig is stored, the mode and the domain follow the build, and the operator's name,
  templates, limits and attach policy stay. A project attached before has no namespace on the new
  placement until its first sandbox create; its read answers "no sandboxes" until then.
- *A site that ran the off of v0.12.0-rc.2* (a release candidate) has the row with a kubeconfig
  that answers 401 and no mark. The API repairs it when it starts: a DISABLED sandbox provider
  without the mark, of an installation whose `status.sandbox` is empty or that is gone, gets the
  write above with the time of that start, and the API log says so once per provider. The next
  deletion sweep finishes every project that was stuck. A provider whose installation records
  built sandboxes is never touched by this, and neither is a row that carries the mark already.

The off of `shared` also deletes what neither ArgoCD nor Cluster API takes away, in this order,
and waits for each:

1. The namespaces `sb-<project>` and `fn-<project>` of the sandbox provider's projects on the
   platform cluster, while the sandbox chart still runs (its controller takes its objects away,
   and the portal's identity goes with the chart). Every running interval of the provider's
   functions is ended in the records before the first delete, and the records are kept. The
   platform's own identity deletes them, not the portal's. A namespace is deleted only when it
   carries the product's labels for that provider (`app.kubernetes.io/managed-by: proxcloud`,
   `proxcloud.io/tenant: "true"`, `proxcloud.io/service: <the provider's id>`) and its name is
   `sb-` or `fn-` plus the project its `proxcloud.io/project` label names. A namespace of
   another provider and any namespace without those labels are never deleted. The stage waits
   with "deleting N sandbox and function namespaces of projects". A namespace that is still being deleted
   after five minutes is named in the API log (`a project's sandbox namespace is still being
   deleted`) and the run goes on: a namespace ends when its last pod is confirmed gone, and a pod
   on a machine that no longer answers is confirmed only when that machine is deleted, which
   step 4 does.
2. The sandbox chart's Application, with everything it deployed. While ArgoCD deletes, the run
   asks it to look at the Application again (`argocd.argoproj.io/refresh`), so that the deletion
   can end when the last object is gone and not at ArgoCD's next look by itself (that wait was
   minutes on the lab without the ask; with it, it has not been measured yet). The same holds
   for the Application of `pc-sandbox` with `separate`.
3. The four definitions of agent-sandbox on the platform cluster (`sandboxes.agents.x-k8s.io`
   and `sandboxclaims`, `sandboxtemplates`, `sandboxwarmpools` of
   `extensions.agents.x-k8s.io`), which a deleted Application leaves behind. Each one goes only
   when no object of its kind is left in any namespace, because deleting a definition deletes
   its objects. A definition with objects is **kept**, the run goes on, and the API log names it
   (`a sandbox definition is kept`). To remove it afterwards, with the platform cluster's admin
   kubeconfig (the Secret `pc-platform/pc-platform-kubeconfig` on the seed; the page's platform
   kubeconfig only reads): `kubectl get sandboxes.agents.x-k8s.io -A`, delete what it lists,
   then `kubectl delete crd sandboxes.agents.x-k8s.io`. The run knows the four by their names
   and takes them for the sandbox chart's: nothing on a definition says who installed it. An
   agent-sandbox installed by hand on the platform cluster shares them, and loses each one that
   holds no object.
4. The group's MachineDeployment; Cluster API deletes the machines.
5. When no MachineDeployment, MachineSet or Machine of the group is left: the group's machine
   template and bootstrap template on the seed (`pc-platform-sandbox-<node>-<hash>`; they carry
   Helm's keep policy, as every group's do), then its address pool (InClusterIPPool
   `pc-platform-sandbox`). The address provider refuses the pool's delete while an address of
   it is claimed; the run waits that out.
6. Then the sandbox provider's placement and the access on Proxmox, as above.

Afterwards the Application `pc-platform` reads Synced and Healthy again: the pool was the one
object it would have had to prune, and it never prunes. Switching sandboxes on again builds
all of it new. `separate` leaves none of this: its definitions are inside `pc-sandbox`, and its
pool and templates are in the namespace `pc-sandbox`, which goes with the cluster, and so do the
projects' namespaces, which are inside `pc-sandbox`.

**The certificate.** With `separate` the run writes `sandbox-system/sandbox-proxy-tls` inside
`pc-sandbox` as soon as its control plane answers. The certificate is self-signed for
`*.<domain>`; the Ready card offers it for download, and a client adds it to its trust store
(`SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS` for the JavaScript SDK). `*.<domain>` must resolve to the
proxy address where clients are: a DNS zone, a resolver entry on a workstation, or a wildcard
service that maps a name to the address it contains.

It is one server certificate, not a certificate authority: sandbox-proxy serves it as it is, and
the file a client trusts is that same certificate, for `*.<domain>` and `<domain>`. A client
built on OpenSSL, Go or Node accepts nothing else that was signed with its key. A client built on
rustls (the E2B Python SDK from 2.36.0 on) does not read that mark on a certificate it is told to
trust and accepts whatever the key signs. The key is in the Secret
`sandbox-system/sandbox-proxy-tls`: give the file to the programs that call sandboxes, not to a
system-wide trust store. It lives **five years**, and **nothing renews it but an apply**:
a run makes a new one when it finds the stored one within 30 days of its end, made for another
domain, or of the shape 0.12.0-rc.1 and rc.2 made (marked as an authority, which the E2B Python
SDK from 2.36.0 on refuses from a server). The plan says so beforehand with the row
`sandbox-certificate`. A platform that gets no apply in that time serves the certificate until
it ends, and every client refuses it from then on: look at the plan before the five years are
over. A new certificate is a new file: sandbox-proxy reads it within a few minutes without a
restart and sandboxes keep running, but **every client must fetch the new file** from the Ready
card, and its calls to a sandbox fail at the TLS handshake until it has. A file of 0.12.0-rc.1 or
rc.2 must leave the client's trust store then: it is an authority's certificate, and a client
that still trusts it accepts whatever its key signed.

**Your own certificate** (`tls.mode secret`). Store it on the Managed services page, under
Sandboxes, or with `PUT /api/v1/admin/platform/installations/{id}/certificates/sandbox`
([API](api.md)): the server's certificate for `*.<domain>`, its intermediates, and its key
without a passphrase. The upload is refused, and the stored certificate stays, when the
certificate has expired or is not valid yet, when the first certificate is an authority's, when
it does not name the hosts under the domain, or when the key does not belong to it. The key is
sealed with the data key in the installation's record and leaves it only into the Secret
`sandbox-system/sandbox-proxy-tls`, which only sandbox-proxy mounts, on the system machines. Then
choose "Yours" (or save `tls.mode: secret`): the save is refused while no certificate for the
domain is stored. The next apply checks it again (one that has expired since stops the run, and
the proxy keeps the certificate it serves), writes it into the Secret, and takes the self-signed
certificate out of the record and `status.sandbox.certificate`: clients trust your issuer, and
the Ready card offers no file. To replace it, store the new one and apply: only the Secret
changes, sandbox-proxy reads it within a few minutes without a restart, and sandboxes keep
running. Nothing renews it: store the next one before it ends. Switching sandboxes off removes it
from the record, and so does a Remove. Back to `selfsigned`, the next apply makes a new
self-signed certificate. Tested in CI against PostgreSQL and fake clusters; not verified on a lab.

**Not in this release's code:** waking a paused sandbox through sandbox-proxy (no wake URL is
set); a sandbox registry, custom template builds and template updates on the managed platform; a
Check that an address of the platform network outside the MetalLB range is free (the `sandbox`
row reads the platform cluster's Services only); the scheduler split into sandbox jobs and
charging.

**Lab tests owed** (nothing of this section was run on a lab):

1. Install from Homelab on a one-node site and from Standard on a site with three nodes; the
   review's totals and the `capacity` row against what the nodes show.
2. A platform with three control plane machines on one node: stop one control plane VM and time
   until the API address answers again; a disk load on the store while watching kube-vip for
   "lost leadership"; the same with `vipLease` 60/40/5 and 15/10/2.
3. From 1 to 3 on a ready platform by an apply: two machines added, none replaced, stage 7 waits
   for three.
4. A node with room for the count and not for count + 1: the `capacity` row fails before the
   install; with the row ignored on a scratch cluster, a control plane rollout whose surge machine
   gets `VMProvisionFailed`, to confirm what the row is there to prevent. A node with room for the
   machines and not for a group's spare: the row warns, the install passes, and a change of that
   group's size shows what happens to the refused machine (whether worker repair replaces it).
7. From 1 to 3 where the apply fails after stage 7 recorded three: what the operator can do, since
   3 to 1 is then refused.
8. From 1 to 3 saved on a ready platform whose control plane node has no room for four machines:
   the plan lists `controlPlane.replicas` 1 to 3 and blocks with the row's numbers, the Check row
   `capacity` fails, an apply through the API fails `preflight_failed` at stage 1 with no machine
   made; back at 1 the Check is as before. And with room: the change is listed, nothing blocks.
5. The `capacity` row's count against CAPMOX's own (`cannot reserve ... of memory on node ...`) on
   a node with stopped VMs, containers and templates.
6. Out of this release, for the one that spreads the control plane: one template on a shared
   store, `allowedNodes` of three nodes and `storage` a shared store, and etcd's write times there.

#### Functions on the sandbox machines

**Offered from 0.13.0 with placement `shared`, and off until the settings tick them. Run on a lab
through the product with `shared` on v0.13.0-rc.1 and v0.13.0-rc.2; `separate` was not
([release notes of v0.13.0](releases/v0.13.0.md)).** Functions need sandbox chart 0.2.0 or newer, and the BOM of 0.13.0 pins 0.2.2 (0.2.0 has
the function objects; 0.2.1 is the first whose `sandbox-proxy` drains when it stops; 0.2.2 the first
that holds a request while a function's only instance restarts): a new
installation, and a platform an upgrade has moved to that BOM, are taken `spec.sandbox.functions`.
On a platform still on an older BOM the save refuses the block with `enabled: true` ("pins sandbox
chart 0.1.0, which has no functions", and names the upgrade to make first), the Check's `spec` row
says the same, and a run that finds the block in a record all the same stops in stage `cluster` with
`sandbox_refused` before it writes anything. Without the tick a run builds nothing of functions, on
any BOM: the upgrade moves the chart and nothing else ([The upgrade that brings the
chart](#the-upgrade-that-brings-the-chart)). What follows has run against fakes and as renders only.
This release offers functions with placement `shared` only: `enabled: true` with `separate` is
refused at the save, by the Check's `spec` row and by a run, because `separate` was never built on a
lab within its memory limit, so the upgrade of the sandbox chart inside `pc-sandbox` and a rebuild
that deploys the functions again are not verified. What this section says of `separate` is what a
run builds once a release offers it.

Functions are serverless functions from container images: one Deployment per function, under
gVisor, on the machines sandboxes run on (`shared`: the node group `sandbox` of the platform
cluster; `separate`: `pc-sandbox`). They answer at `https://<name>-<6 hex>.<domain>` on the proxy
address, under the sandboxes' certificate, through the same `sandbox-proxy`. There is no second
cluster, address, certificate or DNS name.

**The settings.** `spec.sandbox.functions`:

| Key | Meaning |
|---|---|
| `enabled` | Build the function side. `false`, or no block, builds none of it. |
| `portalURL` | The portal's API as `sandbox-proxy` reaches it, `https://host[:port]`. Empty: the save fills in the API's own base URL (`PROXCLOUD_SELF_API_BASE_URL`) and stores it. Plain `http` is refused: the proxy sends a bearer token there. With `separate` the host is an IPv4 address outside `nodeRange`, the cluster's `metallbRange` and the proxy address. |
| `portalCA` | PEM certificates the proxy trusts the portal by, for a portal whose certificate no public authority signed. Public data. With `separate` the portal's certificate must name the address in `portalURL`. |

**The portal's certificate.** The proxy verifies the certificate the portal serves at `portalURL`
for the URL's host, with its image's roots and `portalCA`. The save and the Check's row
`functions-portal` (also stage 1 of every apply) open one TLS connection there from the API and
refuse `enabled: true` while that certificate does not verify; a portal that does not answer the
API is a warning only, since the proxy reaches it from the sandbox system machines. Give the
portal a certificate that names the host and set `portalCA` to the certificate that signed it
when no public authority did. On a compose portal that is TLS mode `acme-http` or
`acme-dns-cloudflare`, or mode `internal` with the site CA `portal-ca.crt` as `portalCA`
([deploy/compose/README.md](../deploy/compose/README.md)). A compose portal in mode `internal`
that no `install` or `upgrade` of the current script has touched yet still serves Traefik's
default certificate, which names none of the portal's hosts and changes at every restart: no
`portalCA` verifies it, so run one first.

A PUT whose `spec.sandbox` names no `functions` keeps the stored block, so a console from before
functions does not switch them off; `enabled: false` is the explicit off.

**What a run adds to the sandboxes it builds.**

1. *The wake token.* 32 random bytes. The run keeps it sealed with the installation's other
   secrets, writes it as Secret `sandbox-system/sandbox-proxy-wake` (key
   `PROXCLOUD_FUNCTION_WAKE_TOKEN`) on the cluster that runs the sandbox chart, and in stage
   `register` stores it as `secret.functionWakeToken` of the sandbox provider. It is in no
   Application, no value of a chart, no message of a run and no answer of a route. It is the bearer
   `sandbox-proxy` sends to `<portalURL>/api/v1/internal/functions` to wake a function and to
   report activity. It is not the sandbox wake token: `secret.proxyWakeToken` is never written on a
   platform's sandbox provider, which is one of the two things that keep autoResume refused there.
   Nothing else writes `secret.functionWakeToken`: the provider API refuses the key in a create or
   an update (`400`), so a token cannot be set on a provider by hand.
2. *The chart's values.* `functions: {enabled: true, wakeURL, portalCA, wakeTokenVersion}`, in the
   Application `pc-platform-sandbox` (`shared`) or in `addons.sandbox.values` of the Application
   `pc-sandbox` (`separate`). The block is rendered only after the token's Secret is on that
   cluster: the proxy reads the token when it starts. With `separate` that means the cluster's
   Application is applied a second time once `pc-sandbox` answers, and the add-on is upgraded in
   place. `wakeTokenVersion` is the id of the run that minted the token (`status.sandbox.functions.
   tokenVersion`); the chart puts it on the proxy's pods, so a new token replaces them.
3. *With `separate`, one address in the fence.* `sandbox-proxy` runs there on fenced machines. The
   run adds `portal: {address, port}` to `config.sandbox` of the Proxmox provider, and the provider
   sync opens that one address and TCP port in the VM firewall of the sandbox pool's machines and
   in the isolation rules. It is open to every machine of the pool, not only to the proxy's; a
   function or sandbox pod is still held by the chart's egress guardrail, which denies private
   ranges and the platform network. A portal on a public address is reachable from a function pod
   as from the internet at large, and its internal routes answer 401 without the token. With
   `shared` nothing is opened: the proxy runs on the system group, outside the fence.

The provider's own `functions` block (limits, idle time, `enabled`) is the operator's, on the
provider's page. A run never writes it, and tenants get functions only once it is enabled there.

**The token is minted once.** The first apply that builds functions mints it; every later apply
keeps it and, when nothing else of the sandboxes changes, renders the sandbox chart as before, so
`sandbox-proxy` is not replaced. That matters because a replacement cuts every stream open through
the replaced replica (a terminal, a long command, a WebSocket) once its pod stops. To replace the
token (a leak, or your own schedule) start an apply with `rotateFunctionWakeToken: true`
([api.md](api.md)): the run mints a new token, and the proxy's replicas are replaced one at a time
to read it. A Retry of that run keeps the token it minted. The provider takes the new token in
stage `register`, after the chart's wave, so a run that fails before the proxy is replaced leaves
functions as they were. Between a replica's start with the new token and stage `register` that
replica's wakes and reports are refused: a request it holds for a sleeping function is answered
503 for that time. A run that fails after it wrote the new Secret and before the proxy was replaced
leaves one more case: a replica that restarts for another reason reads the new token, which the
provider does not hold yet; Retry ends it. The plan has the row `sandbox-functions` only when
functions are switched on or off or `portalURL` or `portalCA` changes; the last two also replace
the proxy's replicas one at a time.

**What an escape reads.** Code that escapes gVisor on a sandbox machine reads, through the
kubelet's credential, the Secrets of the pods bound to that machine: the environment secrets and
registry logins of every function with an instance there, of every tenant. With `shared` it is
also what the section above says of the platform cluster. The cluster's copy of those Secrets is
not encrypted in etcd; with `separate` that etcd is the Kamaji datastore on the platform cluster.

**Machine rotation.** With `separate` a running function instance holds a rotation of the sandbox
machines back as a sandbox does (the rotation's message says "sandboxes"). With `shared` a
rotation does not wait for function instances: they end with the machine, and their Deployment
starts them again.

**Switching off.**

- *Functions off, sandboxes stay* (`enabled: false`): refused while the sandbox provider's own
  functions block is on (`409 functions_block_on`): a project could create a function while the run
  takes the function objects away, and it would be left with nothing to run, stop or delete it.
  Switch the block off on the provider's page first. Refused as well while the sandbox provider
  holds a function record, at the save (`409 functions_exist`); the run refuses both again
  (`sandbox_refused`, nothing changed), because the role and the policies the functions'
  Deployments need go with the chart's function objects. A project deletes its own functions; they
  stay deletable with the provider's functions block off. Then the run renders the chart without
  the objects, and the token goes from the provider, the cluster, the sealed secrets and the status.
- *Sandboxes off* (`placement: off`), which is also how `pc-sandbox` is rebuilt for another
  Kubernetes version: allowed with the sandbox provider DISABLED, as before. The function records
  stay. Before the cluster's Application is deleted the run ends every running interval of every
  function in the portal's records, so none is billed while its cluster is gone; when sandboxes
  are built again with functions, the portal deploys the functions again from its records.
- *Remove*: the same ending of intervals, right after the providers are disabled and before
  anything of a cluster is deleted, also when the platform cluster no longer answers.

A run reads and ends the function records through the portal's own functions API; a run that had
no read of them would refuse each of the three for a platform on which a run built functions.

##### The upgrade that brings the chart

The BOM of 0.13.0 differs from the BOM of 0.12.0 in the release line and in the sandbox chart,
0.1.0 to 0.2.2 (`upgradeFrom: ["0.1.0", "0.2.1"]`). What the upgrade plan shows depends on the installation:

| Installation on the BOM of 0.12.0 | Rows of the move |
|---|---|
| No sandboxes | `release`, record only. Nothing of the chart runs there, so it has no row |
| `shared`, built | `release`, record only; `workload/sandbox` 0.1.0 to 0.2.2, class `chart`, stage `workload-platform`, wave 4: the Application `pc-platform-sandbox` moves to the new version |
| `separate`, built | `release`, record only; `workload/sandbox` 0.1.0 to 0.2.2, class `chart`, stage `workload-platform`: the run writes the new version into `addonCharts.sandbox.version` of the Application `pc-sandbox`, and the add-on controller upgrades the release inside `pc-sandbox` in place |

No plan has a machines row or a roll row, so the move is not refused for a `separate` cluster. An
installation whose settings ask for sandboxes that no run has built has no chart row either: the
apply installs the chart at the new version. A platform on the BOM of the candidate 0.13.0-rc.1
(chart 0.2.1) has the same rows, with `workload/sandbox` from 0.2.1: only the image of
`sandbox-proxy` differs, with functions and without, and the replicas the move stops are those of
0.2.1, which drain.

- **What the new chart changes.** With no functions asked, chart 0.2.2 renders what 0.1.0 rendered
  but for the Deployment `sandbox-proxy`: its image, and its drain (a `preStop` sleep of 5 s,
  `DRAIN_TIMEOUT=120s`, a grace period of 135 s). The values a run writes for the chart are the
  same under both BOMs. Its two replicas are replaced once, one at a time, with both kept serving.
  node-setup's DaemonSet is the same bytes, so no sandbox machine restarts containerd and running
  sandboxes stay. The platform cluster's own chart stays at 0.1.19 and renders the same machines.
- **The first replacement still cuts open streams.** The replicas this move stops are those of chart
  0.1.0, which do not drain: a stream open through one (a terminal, a long command) is cut about
  20 seconds after that replica is stopped, a WebSocket as early as the stop itself, and a new
  connection can be refused for under a second. On a lab the move from 0.1.0 to 0.2.0, done by hand, cut 4 of 4 open
  streams, and the move from 0.12.0 to 0.13.0-rc.1 (chart 0.2.1) through an upgrade run cut 8 of 8, 20 s after
  their old replica stopped. The move from 0.13.0-rc.1 to 0.13.0-rc.2 (chart 0.2.1 to 0.2.2) replaced the proxy once,
  one replica at a time, with its drain: streams of 60 s 8 of 8 whole, streams of 200 s cut 125 s after their
  replica's delete. From then on a replaced
  replica lets the requests it holds finish for up to 120 s
  ([managed-sandbox.md §4.1](managed-sandbox.md#41-sandbox-proxy)).
- **Functions stay off.** The move builds nothing of functions: no wake token, no Secret
  `sandbox-proxy-wake`, no `functions` block in the chart's values, no record, and the run asks the
  portal nothing about functions. The tick comes after it, as an apply of its own with the one plan
  row `sandbox-functions`. With `separate` the tick stays refused after the move.

Tests: `TestSandboxChartMovePlansByPlacement` (the three plans as files,
`internal/platformlife/testdata/upgrade/0.12.0-to-0.13.0-sandbox-*`),
`TestSandboxChartMoveReplacesOnlyTheProxy` (both charts as published, rendered with a run's values),
`TestUpgradeMovesTheSandboxChart` (the run, then the tick). With `separate`, the add-on's upgrade
in place inside `pc-sandbox` is **not verified on a lab**.

### Step 2: Proxmox identities

[Section 3](#3-proxmox-identities). Paste the command into a root shell on one node, then paste its last
line (`PC-ENROLL:…`) into the page and press **Store the secrets**
([The root command of an installation](#the-root-command-of-an-installation)).

### Step 3: Check

`POST …/preflight` reads Proxmox with the portal token and the two stored tokens and changes nothing.
**Install** runs the same checks as its first stage.

| Check | Fails when | What to do |
|---|---|---|
| `flags` | Template updates are off, or no GitHub integration is saved | `--managed-services`; save a GitHub token |
| `spec` | The saved settings break a rule, for example an import store that is the boot store. Or they name a VLAN tag and the platform's BOM names a cluster chart older than 0.1.14, which cannot tag a NIC | Correct step 1 and save. For the tag: a bridge or vnet that carries the VLAN untagged, until a release whose BOM names chart 0.1.14 |
| `control-plane-memory` | Never. Present, as a **warning**, while the settings give a control plane machine less than 6 GiB: it installs, and [no upgrade starts](#memory-of-the-control-plane) | Before the install: 6 GiB or more in step 1. On an installed platform an apply replaces the machine for it |
| `kamaji-cpu` | Never. A **warning** when a machine of the group `kamaji` used more than half of its cores in the last hour, by Proxmox's own record: an upgrade can then take the API of customers' clusters on it away ([why](#how-to-upgrade)). The message names each machine with its use and its cores. Also a warning when that cannot be read; absent until a machine of the group has run for half an hour | Before an upgrade: more machines or more cores for the group, with an apply |
| `bridge` | Mode `bridge`: a node the settings place a machine on has no bridge or vnet of that name, or did not report its networks. Mode `routed`: Proxmox already has a vnet of that name that the installation did not make, or a node has an interface of that name, or a node's interfaces could not be read. On an installed platform (the network is fixed and the machines run on it) the same finding is a **warning**, so that no apply stops on a read that went wrong | Correct the bridge or the nodes in step 1; apply a vnet you made (Datacenter, SDN, Apply). Mode `routed`: name another vnet |
| `network` | The platform network overlaps a tenant, sandbox or public network, a seed API source overlaps one of these, the load balancer range is inside a blocked or management network, or a node did not report its networks | Correct the network or, for `spec.seed.apiSources … overlaps …`, the seed API sources in [step 1](#step-1-settings) |
| `isolation` | The seed, the API address or part of the node range is in no blocked or management network, or the cluster firewall's isolation rules are not the ones a sync writes | Press **Save settings** in step 1: the save adds the CIDRs the message names to the provider's blocked networks. By hand: add them to **Networks tenants must not reach** on the provider's page (`blockedCidrs`). The message lists the smallest ranges that are missing; one network that covers them does the same (`10.90.0.0/26` for a seed on `.5`, an API address on `.10` and nodes on `.20` to `.60`), as long as the load balancer range stays outside it. Then **Run a provider sync, then check again**: with the installation saved (step 1), the sync writes the provider's rules whether or not it has a project. Check that the datacenter firewall is on. Five messages name a cause no sync of a provider without a project repairs: `cidrPool … overlaps the management network …` (choose another `cidrPool`), `rules … are for another pool`, `rules … drop … to …, which this provider's cidrPool, blockedCidrs and sandboxCidrs do not`, `rules … have an ACCEPT …` or `have no ACCEPT …` and `rules … are not this provider's set …, and a project's rules for cidrPool … are in place` (another portal or provider shares the rules: give this provider its own `poolPrefix`; the provider's own older rules: delete them under Datacenter > Firewall and sync). ([More](#the-isolation-check-and-the-provider-sync)) |
| `tenant-network` | Never. It reads the provider's default zone in Proxmox and **warns** when the zone has DHCP, when it does not exist yet and is configured as a `simple` zone without `"dhcp": false` (ProxCloud then creates it with DHCP), or when the zones could not be read: a tenant Kubernetes cluster create on a network of such a zone is refused with a `400` (not on a Kubernetes provider with shared workers, `cluster.shared`, which uses no tenant network). The row is `ok` for a zone without DHCP and absent when the provider names no zone | Nothing for the install or for databases. Before tenants create clusters: give the provider an EVPN or a VLAN zone as its default zone, or a `simple` zone without DHCP (Cloud providers, `config.network.zones` and `defaultZone`; [Prerequisites](#2-prerequisites)) |
| `tenant-path` | Never, and absent when the provider names no zone. It reads the layout and **warns** when a node that translates tenant traffic (a `simple` default zone: the node of the tenant's VM; an EVPN default zone: its exit nodes) also hosts a platform machine and does not route the platform network itself, or when Proxmox could not be read: a tenant's TCP connection to the platform network is then dropped on that node, tenant Kubernetes workers never join and tenants cannot reach managed databases. It opens no connection: `ok` is not proof, and the warning stays after the node leg command was run or a SNAT rule was added. It names a node whose leg was added by hand and is lost at the next network reload. It is `ok` for a platform network of mode `routed`. **Test the tenant path** below the rows opens the path on an installed platform. For a VLAN default zone that test is refused (`409 vlan_zone`), so the row names what to do instead: `curl -k -m 5 https://<a tenant cluster's API address>:6443/healthz` from a tenant's server | Nothing for the install. Before tenants create clusters or databases, and at once when it names a leg added by hand: a layout of [The path from tenants to the platform](#the-path-from-tenants-to-the-platform): the node leg command of step 3, the [one-rule option](#an-existing-vlan-site-with-a-directly-connected-platform-bridge-snat-only) where it applies, or a routed network on a new site |
| `csi-vmid` | Never. It **warns** when a guest of the cluster has VM id 9999, the id proxmox-csi names its volumes after, or when that could not be read | Nothing for the install. Never destroy VM 9999 with "Destroy unreferenced disks owned by guest" ([VM id 9999 and the CSI volumes](#vm-id-9999-and-the-csi-volumes)) |
| `sandbox` | Present while the settings ask for sandboxes. The portal token lacks, on `/pool/proxcloud-sbx`, `Pool.Allocate` or a privilege of `ProxCloudCAPI` (it holds them through its platform role on `/pool`), or with `separate` the mint role on the platform's boot or ISO store, `/nodes` or the platform network's zone or vnet; the provider's `poolPrefix` is the start of the pool's name; or the pool holds a VM without this installation's tag. The datacenter firewall is off (Proxmox then enforces no VM firewall, so no sandbox machine is ever opened to sandboxes); a LoadBalancer Service of the platform cluster other than `sandbox-system/sandbox-proxy` holds `proxyAddress`. A warning when the ACL row of a built `shared` group is gone. A sandbox pool or sandbox network of another owner on the provider fails the `network` row, and the `capacity` row warns for small `kamaji` machines while a `separate` cluster is not built (its control plane takes about 0.6 GiB there) | Run the managed-services script again as root on a node (it names no sandbox pool: it restores the rows of the portal token that these rights come from); move the foreign VM to another pool; an apply writes a lost row again; switch the datacenter firewall on (Datacenter, Firewall, Options), after reading what else it puts in force; choose a free address |
| `functions-portal` | Present while `spec.sandbox.functions` is enabled. The certificate the portal serves at `portalURL` does not verify for the URL's host with the system's roots and `portalCA`, as `sandbox-proxy` would verify it: a compose portal in TLS mode `internal` fails here until it serves the certificate of its site CA and `portalCA` is that CA. A **warning** when the API got no certificate from there | Give the portal a certificate that names the host (compose TLS mode `acme-http` or `acme-dns-cloudflare`, or `internal` with its site CA `portal-ca.crt`), and set `portalCA` to the certificate that signed it when no public authority did ([The portal's certificate](#functions-on-the-sandbox-machines)) |
| `capacity` | Before the first install, when a node has less memory than the settings place on it; absent while the CAPI token is not stored. It reads the nodes and their VMs with the CAPI token and counts as CAPMOX counts before each clone: the node's memory less the configured memory of every VM that is not a template and every container on it, running or not (this installation's own machines are part of the plan and are not counted twice). Against that it puts the seed, the control plane machines plus one, and each group's machines on the node, and on each system node the selected optional stateful components of the `system` group (512 MiB each), and on each `dbaas` node the operator of every engine in `spec.databases.engines` (256 MiB each): the one more is what a rolling update of the control plane makes before it removes an old machine. A node that holds those and not one more machine of each group on it as well **warns** and does not stop the install. On an installed platform a finding about what a run already placed **warns**, and so does a node whose memory could not be read; the row **fails** there when the settings ask for more control plane machines than a run built and their node has no room for them (the message names both counts), and when a node has no room for a group's maximum ([autoscale](#node-autoscaling)) that takes more memory than a run has built, or its memory or VMs cannot be read then. What the autoscaler runs above a minimum counts as taken. A VM the CAPI token cannot see is not counted, so `ok` is the scheduler's answer, not a promise that the node has the memory free | Smaller or fewer machines, one control plane machine in place of three, other nodes, or free memory on the node (a stopped VM counts with its configured memory). Then save and check again |
| `credentials` | A token secret is not stored | Run the root command of step 2 on a node and paste the `PC-ENROLL` line it prints |
| `machines` | Never, and absent while the installation has no VM. It reads the installation's VMs with the CAPI token and **warns** with one line per VM that is stopped or that does not start when its node boots (`onboot` off) or that the token could not read (the others are still listed, and an apply still sets `onboot` on them), or when the pools could not be read | A stopped VM: start it in Proxmox, or `qm start <vmid>` as root on its node ([After a Proxmox node reboots](#after-a-proxmox-node-reboots)). `onboot` off: **Apply this release** sets it at the end of stage 7, or `qm set <vmid> --onboot 1` |
| `privileges:capi`, `privileges:csi`, `privileges:kubemint` | The CAPI token, the CSI token or the portal token lacks a privilege on a path; the message names both. For a VLAN tag or a routed network `privileges:capi` also reads `SDN.Use` on the path of the machines' NIC (`/sdn/zones/localnetwork/<bridge>/<tag>`, `/sdn/zones/pcplat/<vnet>`) | Run the script again. `privileges:kubemint` reads every path a tenant cluster's token gets a row on, not `/storage` and `/sdn/zones` alone: a line on `/storage/<store>` or `/sdn/zones/<zone>` means a row of the portal's own on that path hides the mint role, and the script adds the role next to each such row ([why, and what the row gives](proxmox-permissions.md#a-row-of-the-portals-own-on-a-store-or-a-zone)); until then a cluster create that uses the path answers `409`, and, as for every failed row, an install or apply run stops at its first stage (`preflight_failed`). A site that had such rows before v0.8.1 passed this row then and fails it after the upgrade: run the script again before the next run. A row the portal's user holds through a group is not found by the script; the same section gives the row to add. On the provider's `importStorage`, when the settings name another import store, the script does not write that row ([what to do](#when-the-providers-import-store-is-the-boot-store)) |
| `mint-scope` | The portal token holds `User.Modify` or `Permissions.Modify` on `/`, `/access` or `/access/groups` (a stolen portal token can then create an API token for any user of the cluster, `root@pam` included) or `Permissions.Modify` on `/pool` (it can then write any role on every pool). A site set up before the group `proxcloud-kube` holds `ProxCloudKubeMint` on `/access/groups` and `/pool`. Or: `capmox@pve` or `csi@pve` is not in the group `proxcloud-kube`, and Proxmox refuses every token create or delete for it | Run the script again: it grants `ProxCloudKubeToken` on `/access/groups/proxcloud-kube`, puts both users in the group and removes the old rows ([the commands](proxmox-permissions.md#an-existing-site)). If it still fails on a privilege, another row grants it: `pveum acl list \| grep -F '<the portal user>'` on a node, then `pveum acl delete <path> --users <user> --roles <role>` (or `--tokens`) for a row on `/`, `/access`, `/access/groups` or `/pool` with a role other than `ProxCloudPlatform`. For a user outside the group the message gives the line: `pveum user modify <user> --groups proxcloud-kube --append 1` |
| `token-scope` | `capmox@pve!capi` or `csi@pve!csi` holds a privilege on `/pool`, `/storage` or `/vms` as a whole, which reaches every tenant's VMs or disks. The script writes no such row; an older setup may have, and the script removes none | Run the `pveum acl delete` command the message gives, as root on one node, then check again. When the portal token cannot read the row (one on `/`, for example) the message gives `pveum acl list` to find it: the row to remove is one on the named path itself, or on a parent of it (`/` included) with propagate 1, with a role other than `NoAccess`. The list is not empty on a site the script set up, and its rows on the platform pools and stores and on `/` without propagate stay. When no listed row is such a row, remove none: the token was made without privilege separation and holds its user's rights (the users keep `/pool` and `/storage`): run `pveum user token modify <user> <token name> --privsep 1` (`capmox@pve capi`, `csi@pve csi`), then the script again. Leave the tokens' rows on the platform pools and on the boot and ISO stores |
| `pool-fence` | The portal token holds a privilege on `proxcloud-system` or `proxcloud-seed`, or the CSI token on `proxcloud-seed` | Run the script again with the provider's token id: it writes the `NoAccess` rows on both pools, and a missing row is the usual cause (the portal token's `/pool` rows pass down to them). Only if the check still fails, remove the row granted to that user or token on `/pool/proxcloud-system` or `/pool/proxcloud-seed` itself. Do not remove its `/pool` rows: every tenant operation needs them |
| `iso-store-visibility` | The CAPI token sees an ISO store other than the one in the settings. CAPMOX puts each bootstrap ISO on the first ISO store its token sees | The message names the stores seen and, for each row of the token that reaches another ISO store, the command that removes it (`pveum acl delete <path> --tokens 'capmox@pve!capi' --roles <role>`, as root on one node); run them and check again, and `privileges:capi` must stay ok. A row the portal token cannot read is found with `pveum acl list \| grep -F 'capmox@pve!capi'`: it is on the other store's path or on a parent of it with propagate 1 (no listed row is such a row: the token lacks privilege separation, see `token-scope`). Or change the ISO store and run the script again. When the extra store is the boot store, the message gives no command: the token needs its row there, so name another boot store or take `iso` out of its content (the `boot-iso` row) |
| `boot-iso-grant` | `capmox@pve` may not upload and delete on the ISO store | Run the script again |
| `boot-iso` | The ISO store is shared, takes no ISOs, or is not the only ISO store of the boot storage | Name a node-local ISO store |
| `placement` | A node an image goes to lacks the import store with `import` content or the boot store | Change the nodes or the stores |
| `boot-store` | Proxmox has no storage of the boot store's name, or it takes no disk images. It **warns** when the store also holds disks of VM ids that are not the platform's (tenant servers, VMs of your own, or volumes a deleted VM left), or when its content could not be listed: `csi@pve!csi` holds `Datastore.Allocate` on the whole boot store and its secret is readable inside the platform cluster ([section 10](#10-security-boundaries)). The disks are listed with the CSI token, the only one that sees them all, and the platform's own machines are told apart with the CAPI token, so before both tokens are stored the row says the disks are not read yet. The ids it names are those in the volumes' names (`vm-<id>-*`), not guests: an id that no VM or container of the cluster holds (asked with `GET /cluster/nextid?vmid=<id>`, which answers for every guest whatever the token may read) is named with "no VM has this id: a leftover volume", and such a volume can be deleted by hand once you know whose it was (found on a lab on 2026-11-19: `vm-129-cloudinit` read as "VM 129"; the mark is not run on a lab). Not counted: the installation's own machines, the templates of the pool `pc-templates`, CSI volumes (`vm-<id>-pvc-*`). A VM of that pool that is no template is counted like any other VM: a clone that kept its template's pool, a VM put there by hand, and the VM of a template smoke test or of a tenant path test while it runs (up to this fix every member of the pool was skipped, so such VMs were not listed; found on a lab on 2026-11-19, the fix is not run on a lab) | A missing store: name an existing one in step 1 (`pvesm status`). No disk images: `pvesm set <store> --content <its content>,images`, which the message spells out. The warning: a store of its own for the platform, on ZFS `zfs create <pool>/pcplat && pvesm add zfspool pcplat --pool <pool>/pcplat --content images,rootdir --sparse 1`, then name it in step 1 and run the root command of step 2 again. The install works without it |
| `seed-backup` | Never. Present once the installation has a seed VM. `ok` with the archive's time and store when the portal sees a `vzdump` archive of the seed VM younger than 24 hours. On most stores it cannot see one: Proxmox lists a VM's backups only to a token that holds `VM.Backup` on that VM or `Datastore.Allocate` on the store, and answers the others with a shorter list, not an error; the portal token is kept off the seed VM on purpose. The portal therefore sees the seed's archives on the provider's import store (with its own token) and on the platform's ISO store (with `capmox@pve!capi`) only. For every other backup store the row says that the portal **cannot see** backups of the seed VM there, never that none exist, and names what to look for in Proxmox; it is then `ok` (for information), and a **warning** while an upgrade that replaces the seed's k3s waits to be started. It also **warns** when it could read every backup store of the node and none holds an archive younger than 24 hours ([The seed's k3s](#the-seeds-k3s)) | Back the seed VM up. Where the portal cannot see the archive, look for it in Proxmox, and confirm it when you start such an upgrade |
| `argocd-access` | Present while the settings name an ArgoCD address. It **fails** on an address outside the load balancer range or on operator networks the settings refuse (the `spec` row says the same). It **warns** when an operator network contains the address of a Proxmox node, with the address and the network, when the nodes' networks could not be read, and when a stored operator network has host bits (`192.168.50.5/24`: Kubernetes 1.36 refuses it on a new Service; the row names the form to save). `ok` otherwise, with the address and the networks | Name operator networks no node is in, or clear both fields. On a site where tenant traffic leaves under the node's address (SNAT) a tenant VM arrives from that address, so a network that contains it lets every tenant reach the ArgoCD login page ([who can reach it](#an-address-for-the-platform-clusters-argocd)) |
| `pve-api-rule` | Never. `ok` before the first install (the install writes the rule) and when the rule is in place; it **warns** on an installed platform whose rule is missing, changed or disabled, or when the cluster firewall rules could not be read. The message spells the rule out and says when the datacenter firewall is off. The row reads the rule, not the traffic: the rule's sources are the addresses of the seed and the platform machines as the node sees them, so on a site whose router translates the platform network on the way to the node (NAT) the row is `ok` while the rule matches nothing ([what to add](#when-a-router-translates-the-platform-network)) | Nothing before the install. Installed: **Apply this release** writes the rule again, and so does an upgrade run; the plan of step 4 lists the rule while it is missing (`pve-api-rule`, kind `site`) |
| `images` | A BOM image is on the template update blocklist | A new installation: install a newer ProxCloud release. An installed platform stays on its release and its images, and no release moves it to other images yet (see [Upgrade between BOMs](#upgrade-between-boms): a BOM with other images is refused): the message says which case applies, and an apply that must import that image stays blocked |
| `block-volumes` | Never. `ok` when tenant clusters get block volumes, and before the first install when the gateway listener is on (the install makes its Proxmox token). It **warns** when the listener is off, its certificate is for another host, the provider has no gateway token, Proxmox refuses it or it lacks rights, no storage profile can be a StorageClass (none holds boot disks, or none has a usable id), and when a cluster's controller has not called for 15 minutes or more. While the listener is off, before the first install and when a controller does not call, the message lists the addresses the platform's nodes call from | Nothing for the install and the databases. For block volumes: the message names the command or the button ([section 9](#9-limits-on-the-compose-install), [managed-k8s.md](managed-k8s.md#9-how-a-cluster-lands-on-proxmox)) |

A check that cannot be read fails. A warning fails nothing: the page then says "No check failed" with the
number of warnings and not "Every check passed", the answer's `ok` stays `true`, and a run's first stage
lists the row as an item in state `warn` and goes on.

#### Optional stateful components: feature selection and the delete-data approval

**The lifecycle rule of a stateful feature is in this build, and the shipped bill of materials declares the
`objectstore` feature's components. A platform whose settings do not enable `spec.objectStore` renders none of them,
and an upgrade adds them (class `added`) to an installed platform only as components that render with that setting.**
ADR 0009
([A11](adr/0009-managed-services-platform-lifecycle.md#a11-optional-stateful-platform-components)) is the rule.
Three pieces are in this build:

- **Feature selection from the settings.** Which optional components of the release's BOM an installation renders
  follows the settings (`Spec.enabledFeatures`, `BOM.For`): placement `shared` with `spec.sandbox` selects the
  `sandbox` component; an enabled `spec.objectStore` block selects the two `objectstore` components and the
  `services-gateway` that fronts them. An unselected feature's components and the gateway are left out of the
  render. The shipped BOM (`deploy/platform/platform-bom.yaml`) declares the two `objectstore` components and
  `services-gateway`, so an enabled store block selects all three and the run provisions them; a BOM without them
  (a release before the one that pins them) still refuses an enabled block.
- **Capacity.** The Check row `capacity` adds the selected optional stateful components of the `system` group to
  each system node's planned memory, `statefulComponentMiB` (`512` MiB) for each component, on every node of the
  group (they may share a node). An unselected component adds nothing; the shipped BOM counts the pair only with
  `spec.objectStore` enabled.
- **The "delete the data" approval.** A save or an apply that would drop a recorded store block, and a Remove while
  anything is recorded of a store (an enabled pair a run completed included), is refused with `409 object_store_preserved` unless the operator confirms with `deleteData: "delete the
  data"` (`DeleteDataApproval`, any other value `400 invalid_delete_data`), after a backup of their own. On a save of
  an installation whose stored block is enabled, `deleteData` turns it off to a bare `{"enabled":false}` block and
  nothing else: an approval never enables, resizes or otherwise changes a pair. A saved block that no run built needs
  no approval: a save takes it back or changes it
  ([managed-object-storage.md](managed-object-storage.md#what-an-operator-enables)). On a run start (`POST …/runs`,
  recorded as `deleteData` on the run and in the audit entry), `deleteData` lets a Remove, or an apply whose
  settings no longer enable the store block, go past the refusal:
  - a Remove deletes the recorded store volumes with the CSI token, like every recorded volume;
  - an apply deletes the store Applications on the seed (`pc-platform-objectstore`,
    `pc-platform-objectstore-internal`, `pc-platform-services-gateway`) with ArgoCD's resources finalizer, deletes
    the recorded store volumes with the CSI token, and drops the store records (its component rows, volumes and
    claim journal) at stage `cluster`, before the rest of the reconcile;
  - for an apply whose settings keep the store pair enabled the approval changes nothing: a completed pair needs
    none, and an incomplete claim journal is refused with it too. `part: "seed"` does not take the approval.
  The runner asks again at every start and resume, so a Remove that an earlier portal started without the approval
  stops. A save deletes no store volume. The admin page sends `deleteData` with a Remove, after
  the operator typed the phrase; with a save or an apply it is the API field.

What object storage offers an operator and a tenant is in [managed-object-storage.md](managed-object-storage.md).

The run path for an enabled store block is in `internal/platformlife/objectstore_run.go`: the two RustFS stores and
the services gateway render as BOM components (`objectstore`, `objectstore-internal`, `services-gateway`) only with
`spec.objectStore` enabled; the backup plugin (`barman-cloud`, plugin-barman-cloud 0.8.1 in `cnpg-system`) is a
component of every installation, in the same wave as cnpg, and an upgrade adds it to an installed platform (class
added, no database restarts); the ingress fence is applied once Cilium's wave has synced (its CRD exists), and the
pair's data claims (through the claim receipts and the journal, after the `std` StorageClass is checked against the
boot storage) and the root-credential Secrets are written once proxmox-csi's wave has synced (its `std` StorageClass
and the namespaces exist), all before the wave that applies the store Applications; a missing CRD or StorageClass
waits instead of failing; generated root credentials (both stores) are sealed in `platformSecret` and written only
as Kubernetes Secrets (`<component>-root`). There is no shared backup user: the portal creates one limited user per
project on the internal store when that project's first database needs a backup (see "Database backups only with
object storage" below), and its secret key is sealed in `dbaasBackupCredential`, never in a project namespace other
than the project's own per-database backup Secrets. The gateway chart (0.2.0) serves TLS on the gateway
address for tenants on 443 and for the portal's admin API on 9443 (tenant store) and 9444 (internal store); its
second Service `gateway-<release>-admin` shares the gateway address through `metallb.io/allow-shared-ip`, admits only
`s3.adminSources` in `loadBalancerSourceRanges`, and HAProxy denies other sources again with a `src` ACL. Two Cilium
ingress-fence policies admit only port 9000 from the admin sources, the host and the gateway namespace on both
stores, plus namespaces labelled `proxcloud.io/platform-role: dbaas` on the internal store. The portal process itself, in the register stage, proves it reaches the internal store's admin frontend with the store's root credential over `https://s3.<site>:9444` (`client.CheckRustFS`, idempotent; the outcome is `status.storeBootstrapDone`); no shared bucket is created (each project's backup bucket and user are made per project later), then creates or adopts a `rustfs` provider whose `s3Endpoint`
is `https://s3.<site>` and `adminApiUrl` is `https://s3.<site>:9443` (with `config.caCert` from
`spec.objectStore.caCert` when set) and applies `spec.tenants.attach` to it. An adopted row also takes the body's
`secret.adminAccessKey` and `secret.adminSecretKey` (sealed): after a Remove the store's generated root keys are new,
and the row would otherwise keep the old ones. A `rustfs` row whose live connection check fails (the gateway, its TLS
or admin port not answering yet, or the admin key refused) waits for the next look (`ErrObjectStoreUnavailable`); a
row clash is `provider_conflict`. What the portal host must resolve and reach for these calls, the DNS record and
what the Check rows show when it is missing are in
[managed-object-storage.md](managed-object-storage.md#network-and-dns).

The gateway's certificate source is `spec.objectStore.tls.mode` (default `internal`; the gateway chart
renders the cert-manager objects per mode, and the run reconciles the rest):

- `internal` (default): the chart renders a SelfSigned Issuer `s3-selfsigned`, the CA Certificate `s3-ca` (Secret
  `s3-ca`, isCA, 10 years), the CA Issuer `s3-ca-issuer` and the serving Certificate `s3-gateway` in the gateway TLS
  Secret (`tlsSecretRef`, or the fixed name `s3-gateway-tls` when `tlsSecretRef` is empty). A run reads the CA's
  public certificate from `s3-ca` and records it in `status.objectStore.tlsCa`/`tlsCaSum`; the admin settings show
  its short sum and a **Download CA** link (`GET …/object-store-ca`). Every client of `https://s3.<site>` must trust
  that CA in this mode. The portal's own calls to `s3.<site>` (the register stage's admin-frontend check on the
  internal store, `client.CheckRustFS`; the tenant admin calls on `https://s3.<site>:9443` and `:9444`; the S3
  leg of the `rustfs` provider row's connection check on `https://s3.<site>`; and the console's bucket object
  reads and writes with a project's keys) verify the gateway certificate; the `caCert` the rustfs provider row
  takes is the other consumer. Other portal clients (a tenant's own SDKs, the functions proxy) are outside the
  portal and must be given the CA separately.
- `upload`: the operator uploads the certificate and key under Certificates (`PUT …/certificates/s3-gateway`,
  checked for the exact host `s3.<site>`), and each apply writes them into the gateway's TLS Secret after the
  component sync (unconditional, so a switch from a cert-manager mode rewrites what ArgoCD pruned). Leaving upload
  keeps the stored certificate; it is re-checked at every apply (expiry stops the run).
- `acme-dns-cloudflare`: the chart renders an ACME Issuer `s3-acme` with an inline DNS-01 Cloudflare solver and the
  serving Certificate `s3-gateway`; the Cloudflare API token is stored sealed, write-only, through
  `PUT …/store-acme-token`, and the run writes it as Secret `s3-acme-cloudflare` (key `api-token`) in the gateway
  namespace (deleted when leaving acme mode). The ACME account's contact email is required (`tls.acmeEmail`).
  `acme-http` is not offered: the gateway address is a private pool address, the chart has no port 80 listener and a
  LAN site has no public route; DNS-01 is the only ACME path for a private address. A future DNS provider adds an
  `acme-dns-<provider>` mode, one validation arm and one chart branch; the staging-server toggle is left for later.

The chart's `cert-reload` sidecar runs the same digest-pinned HAProxy image (checked for `/bin/sh`, `sha256sum`,
`sleep`, `pidof`, `kill`), shares the process namespace and mounts, checksums `server.pem`, `server.pem.key` and
`haproxy.cfg` every 30 s and sends `SIGUSR2` to the HAProxy master process (master-worker mode `-W`) on a change, so
a cert-manager renewal or an operator upload is picked up without a restart. A mode change is allowed on an enabled
store block (once a run built the stores only the `tls` sub-object may change; every other field diff is
`object_store_preserved`): the
plan has an `object-store-tls` row `old mode → new mode`; returning to `internal` after another mode mints a new CA,
so clients that pinned the old one must re-import it. The `object-store-tls` Check row reports the mode and state
(warn-only, like `certificates`), and `object-store-tls-acme` in acme mode shows a solver failure's reason and
message verbatim. The Check rows report that nothing is in the way of
the stores' claims before the first enable (`object-store-claims`), both stores
Ready, that the admin sources overlap no tenant, sandbox or public network, whether the portal reached the admin frontend with the root credential, the
system nodes' free space (omitted once the run recorded store inventory), and a warning that there is no copy
outside the host. A BOM that declares no store components still refuses an enabled block; the shipped BOM declares
them (`objectstore` and `objectstore-internal` on the upstream-pinned `rustfs` chart 1.0.7, with
`images.rustfs` as the digest-pinned RustFS server image the renderer writes into `image.rustfs.repository` and
`image.rustfs.tag`, and `services-gateway` on the `proxcloud-services-gateway` chart). The chart mirror manifest
(`deploy/platform/charts-mirror.yaml`) lists `rustfs` 1.0.7; once the mirror publishes it, the BOM components move to
`ghcr.io/mutex-solutions/charts-mirror/rustfs` with the run's manifest digest.

#### Database engines beyond PostgreSQL

**This release installs an engine's operator and nothing more: the databases provider still offers PostgreSQL only.**
The first engine is MariaDB. PostgreSQL's operator (CloudNativePG) is part of every platform.

`spec.databases.engines` names the engines the platform runs an operator for, today `mariadb`. A spec without the
block, or with an empty list, renders what it rendered before. The settings page has the tick **Sell MariaDB** for it, which stays
off, with the reason, while the release's BOM cannot sell the engine: that needs its operator and a database chart of 0.7.0 or
newer.

| Engine | Component, chart and feature | Namespace |
|---|---|---|
| `mariadb` | `mariadb-operator` 26.10.2 from `https://helm.mariadb.com/mariadb-operator`, feature `db-mariadb` | `mariadb-operator` |

- **Where it runs.** On the node group `dbaas`, beside the databases, in the one namespace the database chart's
  NetworkPolicy lets in. MariaDB's is two Deployments, the controller and its admission webhook, and the CRDs; the
  webhook's certificate comes from the platform's cert-manager. The Check row `capacity` counts 256 MiB for each
  operator on every `dbaas` node.
- **Order and health.** It is in the last wave of stage `workload-platform`, so an operator that does not come up
  stops the run after every other Application of the platform cluster is applied. What the run does after the waves
  waits with it: the separate sandbox cluster, the object store's certificate and the later stages. Once a run has
  finished installing the operator, an upgrade also waits for its Deployments between waves and between the machines of
  a roll, as it does for CloudNativePG and Kamaji. An upgrade that is the first to install it waits for it in its own
  wave only.
- **On an installed platform.** Save the engine, then **Apply this release**: the plan has one row of class `added`.
  A platform whose BOM is older than the operator is refused the engine at the save and in the Check, with the release
  to upgrade to first. The upgrade itself lists the operator as `added` and installs it only where the settings ask.
- **An operator of your own.** When the engine's namespace or the CRD of its databases (`mariadbs.k8s.mariadb.com`) is
  on the platform cluster before a run took the engine on, the run stops (`component_unhealthy`) before it applies any
  component of the platform cluster: ArgoCD would overwrite the objects of an operator installed by hand, and two
  operators would work on the same databases.
- **It stays.** `status.databaseEngines` names the engines a run took on, written before the first Application. A save
  that drops one of them is `409 fixed_fields`: this release has no step that removes an operator, and deleting its
  CRDs would delete every database of the engine. A PUT without `spec.databases` keeps the stored engines.

Run in tests against fake clusters. The pinned chart with the rendered values came up on a local kind cluster with a
tainted node (both pods Ready, the certificate issued, the webhook refusing an invalid MariaDB object); **no platform
run with an engine has been made on a lab.**

#### Container registry

**No release offers this yet.** The platform run can build the registry of the chart
[`proxcloud-registry`](../deploy/charts/proxcloud-registry/README.md), and the plan, the Check and the settings know it, but
this release's BOM does not name the chart: a save that turns `spec.registry` on is refused with that reason, and the
settings page does not show it.

`spec.registry` gives each project a place for images at `<host>/<project id>/…`:

| Field | What | After the registry is built |
|---|---|---|
| `enabled` | On or off | Cannot be switched off in this release |
| `host` | Its DNS name, such as `registry.<site domain>`. It is in the name of every image | Fixed |
| `address` | One free IPv4 address of the load balancer range | Fixed |
| `sizeGiB` | The volume of the images, on the boot storage | Fixed in this release, from the moment the volume is there |
| `defaultQuotaGiB` | What one project may store, 10 without the field, at most half of `sizeGiB` | Can change |
| `portalURL`, `portalCA` | The portal's API as the registry reaches it, `https://host[:port]`, and the certificate it trusts the portal by when no public authority signed it. The save fills in `PROXCLOUD_SELF_API_BASE_URL` | Can change; the registry restarts |
| `tls` | `{mode: acme-dns-cloudflare, acmeEmail}` or `{mode: upload}` | Can change |

`host`, `address` and `sizeGiB` become fixed step by step: the size when a run has recorded the volume, the other two when
the registry's provider is registered. Before that a wrong name, address or size can be corrected and applied again. For
another size the run deletes the claim that still waits for its volume; ArgoCD makes the new one.

One host belongs to one registry. A save is refused while the registry provider of another installation has the name, also
when a Remove left that provider disabled: delete it under Cloud providers first.

- **What it needs.** One free address, one DNS name, a publicly trusted certificate and 512 MiB of memory on each `system`
  machine (the Check row `capacity` counts it). No new permission on Proxmox. An apply replaces no machine and restarts no
  pod of a customer.
- **The certificate has to be publicly trusted.** Laptops, CI machines and the nodes of every cluster pull here, and each
  would need a private CA. `acme-dns-cloudflare` renews by itself and works for a private address too. It uses the Cloudflare
  token stored for the registry (`PUT …/store-acme-token` with `use: "registry"`), else the one of the S3 gateway. A token of
  the registry's own can be replaced, not taken away again.
- **With `upload` no token is needed.** Save the block with its `host` and `enabled: false`, store the certificate
  (`PUT …/certificates/registry`; one of a private CA is refused), then save it with `enabled: true`. You upload each
  renewal, and the next apply writes it. On a change to `upload` the run deletes the objects that renewed the certificate before it writes yours: ArgoCD
  prunes nothing of a component with a volume, and cert-manager would write over yours.
- **DNS.** Clients inside must get the inside address, the nodes of customers' clusters and the sandbox machines among them.
  A site that forwards the registry from the internet needs both answers.
- **The volume** has a storage class of its own, `std-registry`, with a limit of 100 MB/s and 1000 operations a second, so
  that pushes do not slow the control planes on the same storage. A class cannot be changed, so a run records what it built
  with, and keeps to it when `spec.storage.boot` or these figures change later. The figures are not measured under load yet.
- **Where functions are on**, the run also opens the firewall of the sandbox machines for the registry's address, port 443,
  one machine after the other. Meanwhile the [release gate](managed-sandbox.md#36-release-gates-how-the-portal-checks-each)
  takes a machine that still has the rules from before: they are the same rules without this opening, so functions and
  sandboxes start all the while. On a site without functions no sandbox machine is touched. The opening stays when functions are
  switched off later, and goes with the machines. The isolation rules of the cluster firewall do not change.
- **When it does not come up.** Its wave is one of the last, so every other component is applied by then. The message
  carries cert-manager's own reason for a certificate that does not come, for example a token that does not reach the zone.
  In stage `register` the first run waits until the portal reaches the registry and the registry reaches the portal; the
  other providers are registered before that. On a later apply a registry that does not answer is a warning in that stage, so
  an upgrade ends without it.
- **A namespace `registry` or a class `std-registry` of your own** stops the run (`component_unhealthy`) before it applies
  any component of the platform cluster. So does a registry that a run built and the portal's database does not know, after a
  restore from an older backup: the message says so, and nothing is changed. The Check says both before the apply. A volume in
  a namespace that no run made is never recorded, so a Remove leaves it.
- **There is no copy of the images outside the host.** Object storage and its deletion do not touch them: switching object
  storage off with the delete-data approval leaves the registry's volume, record and certificate as they are.

The Check has these rows while the settings ask for a registry. Only the first three can fail, and only before it is built.
The row `spec` fails too, also later: without a certificate or token for the registry, and when the certificate you uploaded
has ended. No save and no apply passes then until you upload a new one or change to the other way.

| Check | Says |
|---|---|
| `registry-namespace` | **Fails** when a namespace `registry` or a class `std-registry` is there that no run made |
| `registry-address` | **Fails** when another Service has the address |
| `registry-space` | **Fails** when the volume does not fit the storage with 15 % left free. **Warns** when the volumes of the registry and of both object stores, each at its full size, are more than the storage has |
| `registry-dns` | **Warns** when the name does not resolve to the address |
| `registry-ready`, `registry-tls` | Asks the registry over HTTPS. **Warns** when it does not answer, does not reach the portal, or serves a certificate that does not verify or ends within 30 days |
| `registry-volume` | How much of the volume is in use. **Warns** with less than 20 % free, of the space or of the number of files (inodes), and says which. Below 10 % no new push begins; one that runs may finish |
| `registry-copy` | Always a **warning**: no copy outside the host |

Run in tests against fake clusters, with the chart of this tree rendered from the run's values. **No platform run with a
registry has been made on a lab.** By hand, on a Proxmox VE 9.3 test site, a claim of `std-registry` was bound and mounted, a
second pod was refused, and the speed limit was on the disk.

#### The isolation check and the provider sync

The rules are the provider's own: `DROP` from the tenant pool (`cidrPool`) to itself and to the
blocked and management networks, with the comment `proxcloud:isolation` (pool prefix `pc-`) or
`proxcloud:isolation/<poolPrefix>`. They do not depend on any project, and two things write them:
a provider sync (the scheduler's, **Run a provider sync, then check again**, or
`POST /api/v1/admin/job/external-service/sync`), and the first tenant network before it goes live.
A third writer exists for one case: a platform run that adds or removes its sandbox range writes
the set for the provider's new config itself, in the form a network create has (none of the
refusals below), because nothing else would until some sync
([The sandbox provider](#the-sandbox-provider)).

A sync writes them without a project only for a provider that has a managed-services installation,
in any phase, the saved draft of step 1 and a `removed` installation included, and only with `PROXCLOUD_PLATFORM_ENABLED=true`.
For every other provider the sync does what it did before: a project's sync writes the rules, and
a provider with no project gets no firewall request at all. So the order is: save the installation
(step 1), run a provider sync, then check. Saving never waits for this check: step 1 reads the
provider's settings only, not the firewall.

A provider sync skips a provider whose status is `DISABLED`, in every part and without a log line,
so no sync writes or repairs its rules. The check's message then starts with `the provider is
disabled`: enable the provider under **Cloud providers**, run a provider sync, then check again.

That provider-level part of the sync, the one that needs no project, has no tenant waiting for it
and none of its own to protect. It only ever adds `DROP`s, and only to a set that no project's sync
maintains: it refuses in the cases below, logs
the reason as a warning on every cycle, and the check gives the same sentence. A sync that skipped
this part because the SDN lock was busy or could not be read says so in the log too and tries again
on the next cycle.

- **A node did not report its networks.** The missing node may be the one whose management network
  the pool overlaps, and the `DROP` to its network would be missing. Nothing is written until every
  node answers. A tenant's network create is not held up by this, as before.

- **`cidrPool` overlaps a management network of the nodes.** With no tenant yet those rules would
  only cut the nodes off each other. Choose another `cidrPool`. A project's sync and a network
  create still write the rules for such a pool, as before.
- **The rules in place are for another pool.** The rules carry the pool prefix only, so two portals
  with the same prefix (`pc-` is the default), or two providers of one portal on the same cluster,
  share one rule set, and whoever writes replaces the other's `DROP`s. A provider with no project
  therefore leaves rules for another pool alone: give it its own `poolPrefix`. The same message
  appears after a `cidrPool` change on a provider with no project. No sync applies the new pool
  then: delete the provider's rules (the ones with its comment) under Datacenter > Firewall and run
  a provider sync, or let its first tenant network rewrite them.
- **The rules in place drop something this provider's set does not.** Same pool, but a blocked
  network, a sandbox network or a management network in the rules is in none of this provider's
  `DROP`s (an equal or a wider network covers it). The other portal or provider with the same prefix
  may depend on that `DROP`, so nothing is removed and nothing is written: give this provider its
  own `poolPrefix`. A set that keeps every `DROP` in place and adds some is written, unless one of
  the next two cases applies. The same
  message appears when `blockedCidrs` or `sandboxCidrs` of a provider with no project was narrowed:
  the wider rules stay until they are deleted by hand as above, or until a project's sync rewrites
  them.
- **The rules in place accept other sandbox endpoints.** The `ACCEPT` rules for the sandbox
  endpoints (registry, build bucket, portal wake) carry the same comment and sit above the sandbox
  `DROP`s. When the ones in place are not exactly this provider's, nothing is written: removing one
  would cut the other portal's or provider's sandbox network off its endpoint, and adding one would
  open an address that its rules drop. Give this provider its own `poolPrefix`. The same message
  appears when the sandbox endpoints of a provider with no project changed, or when one of its
  `ACCEPT` rules was deleted by hand: delete the provider's rules as above and run a provider sync.
- **A project's rules for the pool are in place and the set is not this provider's.** A project's
  sync writes the provider-wide set on every cycle, whatever is in place. So while the cluster
  firewall holds a project's `ACCEPT` rules (`proxcloud:isolation:<project>`) with a source in this
  `cidrPool`, the provider-level part changes nothing, neither a wider set nor a missing or
  disabled rule. If the project is this provider's, its own sync has already written the set in
  the same cycle and this case does not show. If it is a project of another portal or provider
  with the same prefix, a write here would be undone at that project's next sync and done again,
  on every cycle, with the other's sandbox gate failing in between and its projects' `ACCEPT`s
  deleted and added again each time: give this provider its own `poolPrefix`. A project of another
  prefix on the same `cidrPool` gives the same message (an `ACCEPT` does not say whose project it
  is): delete this provider's rules as above and run a provider sync, which writes a missing set.
  Not seen: a portal or provider with the same prefix and pool whose projects have no network yet.
  The two then replace each other's set on every cycle until its first tenant network.

A provider that has projects still rewrites the rules from its projects' sync and at a network
create, whatever is in place, as before this check existed: two such providers with one prefix
replace each other's rules every cycle, and the check of the one that lost says so.

While no rule of this provider exists and no tenant network exists on the whole Proxmox cluster, the
check passes and says that the next provider sync or the first tenant network writes them. A vnet does not
say which portal made it. So on a cluster that a second portal shares, the other portal's tenant
networks end that case and the check fails with `0 in place, N wanted` until one provider sync has
run; the saved installation is enough for it, no project or tenant network is needed.

### Step 4: Review and install

Shows the release and its components (`GET /platform/bom`; for a platform that stays on the
release that installed it, that release's: `GET /platform/bom?sha256=<installed>`), what is created (one seed VM, one
control plane and the worker machines, the two providers), the cores and memory per node, and for an
installed platform the plan (`GET …/plan`). **Install** (later **Apply this release**) starts a run
(`POST …/runs {kind: apply}`). You can leave the page; the run goes on.

A saved change of the cores, memory or disk of the platform's machines has a row of its own, with both
sizes and what the replacement stops: `controlPlane.size`, and `size/<group>` for a node group. The
apply replaces those machines one by one (stage 7; stage 9 for the machines of a separate sandbox cluster). `controlPlane.size` also
gives [the effects measured on test sites](#memory-of-the-control-plane). The row compares the settings with what the last
run applied, read from the seed: when the seed does not answer it is left out. While an upgrade is
under way there is none, because an upgrade makes no such change (`unexpected_rollout`).

The plan of an installed platform also names what the run writes on the Proxmox site outside the
platform's clusters. An upgrade that replaces the seed's k3s lists three such entries for the seed
VM ([The seed's k3s](#the-seeds-k3s)). Every plan can have the entry `pve-api-rule` (kind `site`, stage `seed-vm`): the
[cluster firewall rule for the Proxmox API](#what-proxcloud-does-with-the-portal-token), listed when the
route reads the cluster firewall and does not find the rule as the settings name it. That is the
case on a platform installed by 0.8.x, which never had the rule, and after the rule was deleted or
changed by hand. The entry spells the rule out; the run adds that one `ACCEPT` rule (and replaces
a rule with the same comment that differs) and touches nothing else in the firewall. It is in the
apply's list and in the upgrade's, since both runs write it, and it never blocks. When the
firewall rules cannot be read the entry is left out and the Check row `pve-api-rule` says so.
Found on the production upgrade of 2026-11-19 (0.8.0 to 0.9.0): the run wrote the rule and the
plan had not named it. The entry is not seen on a lab yet.

For a platform on another release than this ProxCloud's, the step also shows the move to this
release: **Upgrade to release X** with every change and what it does, or "The platform stays on
release Y" with the reasons, or "The upgrade to release X has not finished"
([Upgrade between BOMs](#upgrade-between-boms)).

### After the install

A ready installation shows one card. What it shows was read on a lab once (2026-11-18, the build
`dev-03bc9f3` of main on a platform installed by v0.8.0), at the API and with `kubectl` 1.35.10: the
four addresses and the two provider rows against the installation, the platform kubeconfig and the
two ArgoCD commands on both clusters. The page itself was not opened in a browser on the lab, and
the row "Offers no Kubernetes version yet" was not seen (the lab's provider offers one).

**Endpoints.** Four addresses, all on the platform network:

| Row | From | What answers there |
|---|---|---|
| Seed API | `status.seed.apiServer` | The seed's k3s, `https://<seed address>:6443`. The seed's firewall lets in only the seed API sources of the settings |
| Platform cluster API | `status.clusters[0].endpoint` | The cluster's API, `https://<API address>:6443` (kube-vip) |
| Load balancer range (MetalLB) | `spec.clusters[0].metallbRange` | The addresses of pool `services`: tenant database endpoints. Tenants reach them |
| Node range | `spec.clusters[0].nodeRange` | The platform's machines |

**Providers.** The two rows stage 10 registered, each with a link, and what a tenant cannot use
yet. The page reads this from the provider rows (`GET /admin/service`) and the installation. The
next section says what each line means and what its button does.

#### What a tenant can use after the install

A green install was not usable by a tenant up to v0.8.2: the Kubernetes provider offered no
version, so every cluster create was refused with "this provider offers no Kubernetes version yet",
and neither provider was attached to a project. On the first production install an operator typed
the version into the provider and attached both providers by hand. From v0.9.0 the install does
both, as far as it safely can. None of it is verified on a lab.

**The Kubernetes version.** A tenant cluster's workers are clones of a node image template, one per
Proxmox node, which the provider names per version in `config.cluster.versions`
(`"1.35.10": "pve1=9212,pve2=9213"`, [managed-k8s.md](managed-k8s.md)). The install imports the
BOM's node image on every node the platform cluster uses (stage 2), but it does not publish it:
Template updates publishes only a copy whose smoke test passed, and a run's imports are not
smoke-tested, because the tests would clone beside the build. That gate is kept. So:

- Stage 10 of every apply, and `POST …/kubernetes-version`, read the templates of the Proxmox
  cluster. When a node image of the BOM's Kubernetes version is **published on every node the
  platform cluster uses**, they add that version to the provider with the line Template updates shows
  for it (the newest published copy per node, including nodes the platform does not use). The
  stage's item `kubernetes-version` says what it found.
- A version the provider already names is yours. It is never overwritten and never removed, whatever
  it names, and other versions stay as they are. To change the line of a version you set, edit it on
  the provider's **Connection** tab.
- A run offers a version **once**. The installation records each version that was offered
  (`status.kubernetesOffered`), by a run or by `POST …/kubernetes-version`. When you delete that
  version from the provider afterwards, to stop offering it for new clusters while its template
  stays for the clusters that exist, an apply leaves it deleted; the stage's item says that the
  version was offered before. To offer it again, call `POST …/kubernetes-version` or copy the line
  from **Publish on all nodes** into the provider.
- *When you upgrade ProxCloud on a site that stays on a 0.8.x BOM:* the first apply after the
  upgrade adds the BOM's Kubernetes version to the provider when the provider does not name it and
  a node image of it is published on every node the platform cluster uses. That includes an image
  you published only to test it. Withdraw such a copy before the apply, or delete the version from
  the provider after it: it is then not added again.
- While no copy is published, the ready card says so under the Kubernetes provider, lists each node
  with the state of its copy (not imported, imported and waiting, smoke test running or failed and
  why, published), and offers one button, **Test, publish and offer Kubernetes <version>**. It runs
  [Publish on all nodes](template-updates.md) for the BOM's image, one smoke test or import at a
  time, on every node of the provider, and then calls `POST …/kubernetes-version`. Keep the page
  open: leaving it pauses, and the button goes on from where it stopped. It stops at the first step
  that fails and shows that node's message. A failed smoke test is not repeated by the button: run
  it again from the copy's row in Template updates.
- The smoke test needs the provider's smoke-test network (`config.templateSmoke`,
  [template-updates.md](template-updates.md)). Without one the node's line reads "Smoke test not
  started" with the reason; set the network on the Proxmox provider and press the button again.
- The version is written once the platform's own nodes publish the image. On a Proxmox cluster with
  more nodes, a copy published later on another node is not added to a version the provider already
  names: copy the line from **Publish on all nodes** into the provider, or let the card's button
  finish before it offers (it does: it offers only after the last node).

**The attachment.** `spec.tenants.attach` is applied by stage 10 through the paths an operator uses
by hand, and each change is in the audit log with the admin who started the run as its author and
the installation in its metadata:

| Choice | The attach policy of both providers | Projects that exist |
|---|---|---|
| `all` | on (`config.attachToNewProjects: true`) | One bulk attach per provider with scope "all" ([cloud-integration.md](cloud-integration.md)): audit action `BULK_ATTACH`. Its progress and its failed projects are on the provider's **Projects** tab. A run does not wait for it |
| `new` | on | untouched |
| `none`, or no setting | off | untouched |

A choice is applied **once**: stage 10 acts only when the setting differs from the one it applied
last (`status.tenantsAttach`). So an apply never attaches again a project you detached, and never
turns back on a policy you turned off; to have a run act again, change the setting. The choice is
recorded only when **both** providers took it. When one did and the other could not (a warning, see
below), the next apply applies it to both again: with `all`, a project you detached from the first
provider in between is attached again by that apply. The object storage provider has a record of its
own (`status.objectStoreAttach`): enabling object storage on a platform that runs attaches that
provider alone, by the same choice.

Saving `all` needs the permission `admin:project:update` besides `admin:service:manage`, as the bulk
attach on the provider's **Projects** tab does (`403` otherwise); the built-in roles ADMIN and
SUPER_ADMIN hold both. A run that has no requester is in the audit log as the system, with the run
in the entry's metadata (`requestedBy`). A run never
detaches a project: `none` after `all` turns the policy off and leaves every project attached. An
installation from before v0.9.0 has no setting, and its providers stay exactly as they are. When a
provider is disabled, a bulk attach of more than 5000 projects would be needed, or the attach fails
(the database, the start of the bulk attach), the stage's item `attach:<provider id>` says so as a
warning, the providers stay registered, the run still ends ready, and the next apply tries again. The card says which choice the settings hold and whether it is applied yet.

**The job scheduler.** One line under the providers says what tenants miss while it is off, with the
command ([Prerequisites](#2-prerequisites)).

**What a first tenant still needs.** With a project attached to both providers and a version
offered, the customer console's cluster form needs a name and a flavor. The rest has defaults:

- *Network.* A cluster's nodes need a network of the project without DHCP. The form preselects the
  project's network when exactly one is not listed with DHCP, offers **Create a network for this
  cluster** when the project has none (the network the Networks page makes with its defaults), and
  marks networks listed with DHCP; they stay selectable. The mark is the form's guess: it reads the
  stored network (the zone's DHCP and a DHCP range on the subnet together, as of the last sync),
  while the API decides on the zone alone and refuses with "Worker nodes need a network without
  DHCP". So in a zone with DHCP a network made without a range is not marked and its create is
  refused, and the form cannot tell before it makes a network whether the zone has DHCP: when the
  network it made comes back with DHCP it says so and names it, so that the tenant can delete it.
  When every network of the project has DHCP it says that a new one would be the same and sends the
  tenant to the operator: the zone is yours to change (the Check row `tenant-network`).
- *Not fixed by this release:* a flavor must exist in the catalog and fit the project's quota (the
  form disables the ones that do not); a price rule for clusters must exist or usage is billed as
  zero; the worker root disk is the provider's `rootVolumeGiB` (30); without the gateway listener a tenant
  cluster has no block volumes ([section 9](#9-limits-on-the-compose-install)); the path from the
  tenant network to the platform's load balancer range must be open
  ([the path from tenants to the platform](#the-path-from-tenants-to-the-platform)); nothing
  publishes a Service of type LoadBalancer outside the tenant network.

**Platform cluster access.** **Download platform kubeconfig** (`GET …/platform-kubeconfig`) saves
`<name>-platform.kubeconfig`. It is described under
[Credentials](#8-credentials-and-the-seed-backup): one hour, read access without Secrets, and the
way into the cluster's ArgoCD.

**Open ArgoCD.** There are two ArgoCD instances and neither has an address by default: no Service
of type LoadBalancer, no ingress, no URL. The platform cluster's can be given one
([An address for the platform cluster's ArgoCD](#an-address-for-the-platform-clusters-argocd)); the
seed's never gets one. Without an address both serve plain HTTP inside their cluster, so the way in
is a port-forward from a machine that has `kubectl` and reaches the API address of the cluster. The
card prints the commands with the installation's file names:

| ArgoCD | What it holds | Kubeconfig | Local port |
|---|---|---|---|
| On the platform cluster | One Application per tenant cluster and tenant database | **Download platform kubeconfig** | 8080 |
| On the seed | The platform's own components, the cluster itself included | **Download seed kubeconfig** | 8081 |

```sh
export KUBECONFIG=./<name>-platform.kubeconfig     # or ./<name>-seed.kubeconfig
kubectl -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d; echo
kubectl -n argocd port-forward svc/argocd-server 8080:80      # 8081:80 for the seed
```

The first command prints the password of user `admin`; the second runs until you stop it. Then open
`http://localhost:8080` (or `:8081`). The Secret `argocd-initial-admin-secret` is the one ArgoCD
writes at its first start; ProxCloud sets no password. If someone deleted it or changed the
password in ArgoCD, the first command no longer gives a password that works, and ProxCloud cannot
recover one. Seen on a lab (2026-11-18), on the platform cluster and on the seed: the chart of this release
(argo-cd 10.14.0) names the Service `argocd-server` with ports 80 and 443 and writes that Secret,
the first command gave a password of 16 characters, and with the second `http://localhost:8080/`
answered `200` (ArgoCD v3.6.1). No login to either ArgoCD was made.

`admin` in an ArgoCD can deploy anything to the cluster it runs on, and the platform cluster's hosts
every tenant control plane. Use it to look and to sync again. What you change by hand on a
platform component, the next **Apply this release** writes back; a tenant Application is written
again by the provider's next sync.

#### An address for the platform cluster's ArgoCD

Off by default. A platform whose settings never name an address is rendered exactly as before this
feature: the same Application values, no change at the upgrade to this build.

Fill **ArgoCD address** and **Operator networks** under Access in step 1 (`spec.access.argocd`
`{address, sources[]}`), save, and press **Apply this release**. The plan lists the row
`access.argocd` with what it does. The apply then:

- makes the Service `argocd/argocd-server` on the platform cluster a `LoadBalancer` that asks
  MetalLB for that one address (`metallb.io/loadBalancerIPs`) and lets in only the operator networks
  (`loadBalancerSourceRanges`);
- leaves `server.insecure` out, so `argocd-server` serves HTTPS on port 443 with the self-signed
  certificate it generates (port 80 redirects). The browser warns once. There is no certificate
  authority of ProxCloud's and no cert-manager Certificate: an IP address gets no publicly trusted
  certificate either way. A domain with an ACME certificate is not built;
- restarts the platform cluster's ArgoCD (the change of `server.insecure` restarts its pods). Tenant
  clusters and databases keep running; their status in the consoles is stale for the restart. A
  later change of the address or of the networks alone restarts nothing;
- records `status.argocdUrl` once the Service holds the address. The ready card then shows the link.

**Which ArgoCD.** The platform cluster's only: the one with an Application per tenant cluster and
database. The seed's ArgoCD gets no address, by decision: its admin controls Cluster API and with it
every machine of the platform, and the seed has no load balancer. It stays behind the seed
kubeconfig and the port-forward above.

**Signing in.** With ArgoCD's own `admin` account. ProxCloud creates no ArgoCD account, stores no
ArgoCD password, puts none in any API answer and has no route that reveals one. Read the password as
before, with the one-hour platform kubeconfig (an audited download) and the first command of the
block above. Nothing rotates that password: it is the one ArgoCD wrote at its first start.

**What admin there means.** `admin` on this ArgoCD can deploy anything to the cluster that hosts
every tenant control plane and database: it is cluster-admin there in effect. Use it to look and to
sync again. What you change in ArgoCD by hand is undone by the next sync, because the Applications
heal themselves; a tenant Application is written again by its provider. For an everyday look that
changes nothing, the ready card's component list (`GET …/installations/{id}?live=1`) is enough.

**Who can reach the address.** The address is in the MetalLB pool, which tenants reach by design
(their cluster APIs and databases are there). Only `loadBalancerSourceRanges` stands between a
tenant VM and the ArgoCD login page. Two limits follow:

- On a site where tenant traffic leaves under a Proxmox node's address (SNAT, the routed and simple
  zone layouts), a tenant VM arrives from the node's address. An operator network that contains that
  address lets every tenant in, and a source range cannot tell the two apart. The Check row
  `argocd-access` warns when an operator network contains a node's address. On such a site name
  networks no node is in (a VPN range, a jump host as `/32`), or leave the address out.
- That the platform cluster enforces the source ranges (kube-proxy and Cilium as the BOM configures
  them) was seen on a lab (2026-11-20, v0.10.0-rc.1) for one layout: bridge mode, a VLAN tenant
  zone, no SNAT. With one operator address as the only source, the address answered that host and
  timed out for two Proxmox nodes, for the gateway host on the platform network and for a tenant VM
  that reached a tenant cluster's API at another address of the same pool in the same second. On a
  site where tenant traffic leaves under a node's address (the Check row warns there) this is
  **not verified on a lab**: do not set the address on such a production site.

**When the address is taken.** The pool is the tenants' pool, so the address may be held by a tenant
load balancer. MetalLB then gives the Service none, stage 9 waits and, at its deadline (20 minutes
in the wave), the run fails with `argocd_address_unavailable`; the message names the Service that
holds the address when one does. The platform keeps serving, and ArgoCD answers inside the cluster,
over HTTPS now: forward to port 443 (`port-forward svc/argocd-server 8080:443`, then
`https://localhost:8080`). Put a free address in the settings, or clear both fields, save and
**Retry**.

**Clearing it.** Empty both fields, save, apply: the Service is a `ClusterIP` again, MetalLB no
longer announces the address, ArgoCD restarts and serves plain HTTP inside the cluster as before,
and `status.argocdUrl` is cleared.

Run once on a lab (2026-11-20, v0.10.0-rc.1, an installed platform with two tenant servers and no
tenant cluster or database at the apply): the two spec refusals at save, the Check row warning and ok, the plan row, the apply (2
minutes 1 second; the address answered 63 seconds after the start), HTTPS with ArgoCD's self-signed
certificate from the operator address, the refusals above, the status fields, and clearing (1
minute 10 seconds; the Service was a `ClusterIP` again and nobody announced the address). Not run
on a lab: the sign-in, an address a tenant load balancer holds (`argocd_address_unavailable`), and a
site with SNAT ([Not verified on a lab yet](#not-verified-on-a-lab-yet)).

#### Which machines answer for the addresses

MetalLB answers for each address of the load balancer range from one machine of the platform cluster (layer 2): tenant
cluster APIs, databases, ArgoCD, the S3 gateway and `sandbox-proxy`. Traffic goes through that machine, also when the pod
runs on another one.

A MetalLB speaker that starts answers for every address until it has found the other speakers. Before platform chart
0.1.5 every machine that joined `system`, `kamaji` or `dbaas` did this. On a test site a customer cluster with
three control planes lost about 340 requests in 25 seconds that way, although none of its pods moved (#1202). With
platform chart 0.1.5 a run names the groups whose machines answer (the L2Advertisement `services`, by the label
`node-restriction.kubernetes.io/proxcloud-node-group`):

| Settings | Machines that answer |
|---|---|
| `system` has two or more machines (its minimum, when it autoscales) | `system` |
| `system` has one machine | `system`, and `kamaji` and `dbaas` where they have a fixed size, so that an address has another place to go |
| `system` has one machine, `kamaji` and `dbaas` autoscale | `system` alone. **While that machine is away no address answers** |

A sandbox machine never answers: no speaker runs there. **Give `system` two machines.** With one, a machine that joins
`kamaji` or `dbaas` still disturbs the addresses, or there is no second machine to answer. When `system` alone answers, all
traffic to these addresses enters through its machines: size their CPU and network for it.

**When the machines are named:**

- A new installation names them from the start.
- **The upgrade to 0.17.0 moves no address.** A platform built with an older chart goes on as before: every machine of
  `system`, `kamaji` and `dbaas` answers, and `status.clusters[].announcers` is absent.
- The first run that changes machines of a group the table does not name then puts the table in place: another number of
  machines, another size, node list, node template or boot store, autoscaling turned on, or an upgrade that replaces the
  machines. It does so in stage 7 (`cluster`), waits until ArgoCD has synced it, and only then changes the machines. Each
  address that a machine of another group answered for moves once, and none moves for the new machines. With two machines in
  each of the three groups about two thirds of the addresses move (164 of 250 in MetalLB's own election code).
- A connection open to an address that moves can be cut, and the client must open it again. On a test site
  the run that turned on autoscaling for `dbaas` cut the open connections once. Choose a quiet hour for that run.
- There is no action that only names the machines. A second `system` machine alone does not do it either: every machine goes
  on answering until a run changes `kamaji` or `dbaas`, and the new one disturbs the addresses as before. Measured once, as the first
  change of machines after the upgrade ([figures](#machine-changes-after-the-upgrade)).
- **Do not change machines in the same apply as the upgrade to 0.17.0.** They change in stage 7, before stage 9 brings the
  chart, so each new machine still disturbs every address. Upgrade first. The plan says so. `kamaji` and `dbaas` machines for
  [high availability](#how-to-become-highly-available), or `kamaji` machines that `etcd.members` asks for, are the exception: add
  them with the apply before the upgrade. Each one disturbs every address for some seconds, and the plan of the older
  release does not say it: choose a quiet hour. If autoscaling was turned on in
  that apply, the next apply puts the table in place, also when it changes no machine.

When `system` moves to other nodes and none of its machines with a ready speaker stays, stage 7 keeps the machines of one
old node until MetalLB's speaker is ready on a new `system` machine and its Node has the group label. For that time both are there, so the new node needs
room for the new machine first. The stage message names what is kept. When groups trade places on nodes with little free
memory, move one group per apply, `system` first.

**When the machines of `system` are lost** (their Proxmox node is down), give `system` other nodes and apply. While no
`system` machine has a ready speaker, stage 7 takes no group off and goes on to build the new machines. `kamaji` and
`dbaas` still answer only when they are among the machines that answer (`status.clusters[].announcers` names them, or is
absent). When it names `system` alone, **no address answers until a new `system` machine has a ready speaker**: apply at
once, and do not wait for the addresses first. Of a group that moves in the same apply the last node with a ready speaker
is kept as above. A machine that joins in that run can disturb every address. On a platform whose machines a run had
named, stage 9 puts the table in place; on one where none had, the next run that changes `kamaji` or `dbaas` does.

A portal database restored from before a run named the machines has no record of them. The next run, also the upgrade that
corrects such a record ([how](#when-the-record-is-older-than-the-platform)) and a run that was restored in the middle, takes
them over from the seed's Application as they are, and moves no address when it changes no machine. When the settings would
name other groups, the plan after it has the row `announcers`. When the run does change machines, it first waits until
ArgoCD has synced the names, because until then every machine may still answer.

The record can also be behind the platform after a run that was cancelled between ArgoCD's sync of the names and the change
of the machines. So the plan reads what answers from the Application (what it names, its last successful sync, also while a
newer one runs or after that failed, and what that newer one may have applied) and has the row `announcers` when the next
apply moves addresses, also when the record and the settings agree: after the settings were put back, say.

**What still moves or disturbs an address:**

- A machine that answers is lost: its addresses go to another one that answers.
- A machine is added to a group that answers: by the settings, replaced in an upgrade, repaired, or added by the autoscaler.
  So choose a minimum for `system` that rarely needs more.
- MetalLB's speaker restarts on a machine that answers.
- The settings change which groups answer: `system` goes from one machine to two or back, or `kamaji` or `dbaas` starts or
  stops to autoscale. A group whose machines the run changes stops answering in stage 7; a group is added, or dropped for
  another reason, in stage 9 (`workload-platform`). When both happen in one run an address can move twice.

The plan has the row `announcers` when the run changes which groups answer, or changes machines of a group that answers. It
reads the seed for it; when the seed does not answer, the plan goes by the record alone and the row can be missing. In an
upgrade the table **What customers notice** then has a line for the addresses too.

The S3 gateway and `sandbox-proxy` keep the caller's address (`externalTrafficPolicy: Local`): only a `system` machine
that runs one of their pods answers for them, and a machine without such a pod does not disturb them.

`status.clusters[].announcers` holds the groups a run last named. A platform on an older BOM is applied as before: its chart
cannot name machines, and the plan says nothing of them.

Customer clusters have a MetalLB of their own, in which every worker answers. A worker that joins there disturbs the
addresses of Services with `externalTrafficPolicy: Cluster` (#1206), unless the cluster's owner chose that only fixed node
groups answer ([managed-k8s.md](managed-k8s.md#autoscaling-a-node-group)).

## 5. The stages of a run

One run per installation at a time. The page reads the run every 3 seconds.

| # | Stage (`id`) | What it does | Time limit |
|---|---|---|---|
| 1 | Check the settings and Proxmox (`validate`) | The checks of step 3, on the saved settings; when what a group [autoscales](#node-autoscaling) between changes, what the plan blocks it for. | 5 min |
| 2 | Import the two images (`images`) | The seed image on the seed's node and the node image on the control plane's node and every node of a group, through template updates. An image whose template from an earlier import still exists on that node is not imported again; a template deleted by hand is imported again. An import that has just finished can show `checking`, with the VM it waits for, for a look or two: Proxmox lists a new template a moment after its task ends. That wait ends 5 minutes after the import's last step; a finished import whose VM is still no template in `pc-templates` then fails the stage. | No import moved for 60 min |
| 3 | Create the seed VM (`seed-vm`) | Takes a free VMID, clones the seed template into `proxcloud-seed` with the CAPI token, sets size and network (the template has no network device: Proxmox gives the new one its MAC address, and the CD's network config names that address), generates the seed's k3s server CA and tokens, uploads a NoCloud CD (`pcplat-<id>-…`) to the ISO store, puts it in place of the template's cloud-init drive and protects the VM, turns on the VM firewall (policy DROP; 6443, and 22 when SSH keys are set, from the API sources only) and starts the VM. | 30 min |
| 4 | Reach the seed (`seed-api`) | Waits until `https://<seed address>:6443/readyz` answers with a certificate of the CA made in stage 3. While it does not, the stage says whether the guest agent answers (`seed_not_booted`) or only the API does not (`seed_api_unreachable`). | 20 min |
| 5 | Secure the seed (`seed-identity`) | Reads the token of the service account `proxcloud-system/proxcloud-portal` with a bootstrap token, checks that it is cluster-admin, stores it encrypted, deletes the bootstrap token and its RBAC, then ejects the CD (the drive stays, empty: Proxmox removes no drive from a protected VM) and deletes it. The seed counts as ready from the moment its credential is stored; the stage is done only when the running seed's config no longer names the CD (an eject Proxmox took but left pending does not count, and the CD's file is kept until then) and no store lists it. | 10 min |
| 5a | Upgrade the seed's k3s (`seed-k3s`) | Reads the seed's node and records the k3s it runs (`status.seed.k3sVersion`). Skipped on every run but an upgrade whose BOM names a newer k3s: then a privileged Job on the seed replaces the k3s binary and restarts k3s ([Upgrade between BOMs](#the-seeds-k3s)). It is 5a so that stages 6 to 11 keep the numbers this guide, the codes and the messages use. | 20 min |
| 6 | Install the seed's components (`seed-platform`) | ArgoCD as a k3s HelmChart, the AppProject `proxcloud-platform` (BOM chart repositories only; the `default` project locked), then `cert-manager` and `capi` wave by wave. An Application counts when it is Synced and Healthy, compared against the chart version and values it has now, and its last sync operation ended `Succeeded`; when that sync was of another version or of other values, ArgoCD first compares again. ArgoCD shows Synced and Healthy from the resources alone while a hook of the sync still runs or fails. `capi` is done when, besides, the clusterctl inventory equals the BOM. The item of an Application names the resources and hooks its sync failed on, with their messages, and the stage's message repeats the first. Once an Application counts, its item has its state and no text: what ArgoCD still shows of an earlier attempt is left out. | 30 min |
| 7 | Build the platform cluster (`cluster`) | The [memory limit](#what-each-controller-may-use) and the image of the seed's Cluster API provider for Proxmox; the CAPI token's Secret on the seed; when the run changes machines of a group that is not to answer for the load balancer addresses, that group [stops answering](#which-machines-answer-for-the-addresses) first, if a `system` machine answers, and the stage waits for ArgoCD's sync of it; the Application `pc-platform`; MachineDeployments of nodes no longer in a group are deleted once ArgoCD has synced the settings, but the last ones that [answer for the addresses](#which-machines-answer-for-the-addresses) not before a new machine does; then waits for the control plane, the admin kubeconfig and every Machine Running (of a group that [autoscales](#node-autoscaling), as many as the autoscaler asks for). A change of a group's cores, memory or disk replaces its machines one by one: the stage waits until ArgoCD has synced the settings and every machine of every group and of the control plane is Running and of the current size (`Not settled:` names what is missing), and its 60 minutes start again with each machine replaced. A replacement that Proxmox refuses, for example because the node has no memory for one machine more, fails the stage (`machine_failed`) with the reason; the old machine goes on running. An apply with the old size, or with one that fits, is a way out: Cluster API then removes the refused machine, and the stage waits for that. Before it writes anything it reads each node template: a template with a Proxmox cloud-init drive on another slot than `ide0` is refused (`machine_failed`, with the `qm set` command that removes the drive), because CAPMOX puts its own on `ide0` and a machine with both starts from the wrong one. A template without the drive stays usable everywhere: CAPMOX brings its own, and the template-updates smoke test gives its test VM one when the template has none, so such a template can still be tested and published for tenants. A template whose config the portal token may not read is not checked: the stage goes on and shows an item `template-<vmid>` in state `not checked`. A template that passed has the same item in state `ok`; one that Proxmox no longer knows has none (CAPMOX reports it on the machine). The items list each machine with its VMID (`no VM` until CAPMOX has cloned it) and, while it is not Running, the step CAPMOX is at with its error (the reason and message of the ProxmoxMachine's condition `VirtualMachineProvisioned`). CAPMOX calls a VM provisioned once it runs and has its addresses; for a machine that then does not join (kubeadm, the API address, etcd) the item carries the reason and message of the Machine's own condition `Ready` after `Cluster API:`. The message of the waiting stage repeats, in this order, what the ProxmoxCluster reports, the KubeadmControlPlane's condition `Available` while it is not `True` (`Control plane:`), the machines' errors and, last, the state of the Application `pc-platform` while its sync is not done (not while it is only Progressing, which it is for as long as machines are built). On a **Retry** that finds a ProxmoxCluster still without a condition, the run updates an annotation on it (`proxcloud.io/retried-by`) once, so CAPMOX opens the Proxmox API again at once instead of at the end of its backoff of up to 17 minutes; the 10 minutes count from then. Steps CAPMOX tries again (`CloningFailed`, `PoweringOnFailed`) are waited for. `VMProvisionFailed` and `TaskFailed` end the stage: CAPMOX does not go on with such a machine. Once every machine is Running the stage sets `onboot` on each VM of the platform that lacks it, with the CAPI token, so that the machines start again with their node ([After a Proxmox node reboots](#after-a-proxmox-node-reboots)); a VM it could not set does not fail the stage, and the Check's `machines` row names it. | 60 min, again with each machine replaced |
| 8 | Reach the platform cluster (`workload-access`) | Creates the seed ArgoCD's service account on the cluster and a token for it (one year, renewed by any later apply when under 90 days are left; stage 7 does this part first when it takes a group off the machines that [answer for the addresses](#which-machines-answer-for-the-addresses)), kept only in the seed's cluster Secret; writes the CSI token's Secret for proxmox-csi. | 10 min |
| 9 | Install the platform components (`workload-platform`) | The cluster's components wave by wave, each wave only when the one before is Synced and Healthy with its sync `Succeeded` (as in stage 6); only the built-in sandbox images may still be [on their way](#how-long-running-states-look). An upgrade that moves Kamaji first gives the installed controller the new release's CPU and memory and waits for it ([A Kamaji and etcd move](#a-kamaji-and-etcd-move)). The Cluster API providers of the platform cluster [get their memory](#what-each-controller-may-use). In an upgrade, the customers' PostgreSQL and FerretDB databases get the short shutdown before the first wave ([A database operator move](#a-database-operator-move)). After the first wave (Cilium) every node must be Ready with its group label, and a group that autoscales have its minimum. Before `kamaji-etcd` is applied, the tenants' etcd gets three members ([Three members of etcd](#three-members-of-etcd)). The platform's own volumes are recorded for Remove at every look of the stage, so also when it fails inside `kamaji-etcd`'s wave. A separate sandbox cluster comes last: the stage waits until ArgoCD has synced its settings and every machine of it is Running and of the current size. As in stage 7, a change of the size replaces the machines one by one, and a replacement that Proxmox refuses fails the stage (`machine_failed`) with the reason. | 20 min per wave, and for each part of the etcd step; 60 min for the machines of a separate sandbox cluster, again with each machine replaced |
| 10 | Create the two providers (`register`) | Creates the Kubernetes and Databases providers, or updates the ones this installation created before, with a kubeconfig of the cluster's `proxcloud-system/proxcloud` service account. With `spec.objectStore` enabled it also proves the portal reaches the internal store's admin frontend (`https://s3.<site>:9444`) and registers the `rustfs` provider (its live check calls `:443` and `:9443`); while that path is missing the stage waits, and the gateway's DNS record, route and ports are in [managed-object-storage.md](managed-object-storage.md#network-and-dns). Makes the CSI gateway's Proxmox token while no run has succeeded yet and the gateway listener is on (item `block-volumes`; a warning, never a failure, when tenant clusters get no block volumes; a later apply only reports). Offers the BOM's Kubernetes version when its node image is published on the platform's nodes, and applies a changed `spec.tenants.attach` ([what a tenant can use](#what-a-tenant-can-use-after-the-install)). | 5 min |
| 11 | Finish (`done`) | On a platform with an [autoscaler](#node-autoscaling), makes sure that it runs, and gives the tenant API servers their memory requests when the `kamaji` group was turned on. Then records the components and the BOM as installed. The phase becomes `ready`. | 5 min; while API servers are replaced, no change for 30 min ends the wait and not the run |

An upgrade (an apply that moves the platform to this release's BOM) is the same stages with the
target BOM, two more waits and one more check, and stage 5a when the BOM names a newer k3s: [Upgrade between BOMs](#upgrade-between-boms).

A Remove has three stages: Delete the platform cluster (`remove-cluster`, 45 min), Delete the seed
(`remove-seed`, 30 min), Forget the stored secrets (`remove-secrets`, 5 min).

### How long-running states look

- **Running**: the stage is at work. Stages 2, 6, 7 and 9 show a progress line or items (images,
  Applications, machines) that change as they move.
- **Waiting**, shown with **Trying again. It did not work yet**: the stage looked, found its
  condition not met or met a passing error, and gave the job back. It looks again after 15 seconds;
  after a passing error (Proxmox or a cluster unreachable, a 5xx, or a cluster's API that refuses
  the run's credential, see below) the pause doubles up
  to 5 minutes and the retry counter goes up. The row shows the code the stage would fail with, the message, what
  you can do meanwhile and `must finish by`. This is normal during stages 2, 4, 7 and 9: an import,
  a boot, a kubeadm join and a chart sync take minutes.
- With shared sandboxes, a `Synced/Progressing` row for `pc-platform-sandbox` in stage 9 can name a
  `template-prepull` pod and the built-in image its init container is waiting on. **The run does not
  wait for these images**: it goes on when everything else of the sandbox chart is ready
  (`sandbox-proxy` with its address, `node-setup` and `sandbox-telemetry` on every sandbox machine). A machine
  pulls one image at a time, so the run adds `template-prepull` only then on the first build. It also removes
  the DaemonSet while `node-setup` or `sandbox-telemetry` is not ready on a sandbox machine, for example a new
  or replaced one, and adds it again afterwards. Images that a machine has stay there. Until the images are
  there the installation is shown as **Needs attention**, and an upgrade that replaces machines does not
  start (`platform_unhealthy`). On a machine that has not pulled the image, a sandbox from that
  template waits for the pull, and fails when the image has not come after 12 minutes (the default, `config.sandbox.startup`).
  `PodInitializing` does not prove the download is making progress. `ErrImagePull` or
  `ImagePullBackOff` can be a pull that was cut and runs again; if it stays, check the pod events on the
  platform cluster for the cause (`kubectl -n sandbox-system describe pods -l app=template-prepull`). It
  needs no Retry: the kubelet tries again. When something else of the chart is not ready either, the
  wave has its 20 minutes, and the message names what the run saw.
- A stage fails when its time limit passes (with the code it was waiting on, or `<stage>_timeout`
  when it had none), after 40 passing errors, or at once on a refusal: a Proxmox 4xx other than 429, a
  Kubernetes 4xx other than 401, 403, 409 and 429 (for 401 and 403 see below), a failed Proxmox task, a
  machine CAPMOX gave up, a sync that failed again after the run had started it.
- **A cluster's API that has just started** (the seed's k3s after a restart, the platform cluster's
  API server) refuses a good credential for some seconds, until it has read its Secrets and RBAC
  objects: with a `401`, which is all an API server says of a token it cannot check; with a `403`
  of the RBAC authorizer, with or without its list of roles it does not find (`RBAC: [clusterrole…
  "cluster-admin" not found, …]`); with a `403 … not yet ready to handle request` of an admission
  plugin. No text tells these from a token that was revoked, a role or binding that was deleted, a
  quota or a namespace that is being deleted, and the server's `/readyz` answers a token it does
  not know with the same `401`. So every Kubernetes `401` and `403`, from the seed and from the
  platform cluster, is first a passing error: the message starts with "The cluster's API refuses
  the run's credential, as an API server does for some seconds after it starts" and carries the
  server's text. When five looks on end are refused (3 minutes 45 seconds or more, with the pauses
  above) the refusal is taken as real: the stage fails with its code (`seed_api_unreachable`,
  `workload_api_unreachable`, `component_unhealthy`, …) and "The cluster's API refused the run's
  credential at 5 looks on end:" with the server's text. A look that ends another way starts the
  count again. In stage 5 the same holds for the bootstrap token (`401`); a service account the
  seed does not report as cluster-admin is waited for until the stage's 10 minutes end.
- **Skipped**: the stage had nothing to do (for example `remove-cluster` when no seed ever became
  ready).
- The installation's phase is `applying` or `removing` during a run, then `ready`, `removed` or
  `failed`. A ready installation is shown as **Needs attention** (`degraded`, computed when the page
  loads, never stored) when the seed does not answer, lists no Application, or one is not Synced and
  Healthy.
- If the API stops, the next start resumes the run. An API that is stopped cleanly (`docker compose
  restart api`, a pod that is terminated) cancels the run at the stop signal, before it drains its
  requests, and gives the run's job back as soon as the call the stage has in flight returns: the
  next start takes it at once and no attempt is spent. This holds only when that happens within the
  container's stop grace period (10 seconds by default under Compose, after which Docker kills the
  process); otherwise the stop is as a crash. The release was run once on a lab (2026-11-17, main
  cb2f052): `docker compose restart api` 33 ms into stage 8 of an apply on a ready platform, which
  had nothing new to write. The job was given back 24 ms after the stop signal, the new process
  went on with stage 8 0.9 seconds after the signal, the run succeeded with attempts 1 of 20, and
  nothing was created twice. Not run: a stop while a slow call is in flight, so how often the 10
  seconds are exceeded is not measured, and a stop in stages 2, 3 and 9 of a real install. After a
  crash, or when the release did not reach the database, the run resumes when the job's one-minute
  lease has run out, so up to a minute later, and an attempt is spent (seen on a lab before the
  release existed: a clean restart in stage 7 resumed by itself 61 seconds later, attempts 2 of 20,
  and nothing was created twice). If the job runs out of its 20 attempts (a
  crash during a run or a database error spends one; waits and a clean stop spend none), the run reads `failed` with `job_dead` and the stored phase stays
  `applying` or `removing` until **Retry** or **Remove** settles it; settings cannot be saved until
  then.

Messages are fixed text plus Proxmox, Cluster API or ArgoCD text clipped to 400 characters, with
every secret the run holds replaced by `[redacted]`.

## 6. Failure codes

The failed stage shows a code, a message and what to do. The same is shown, without alarm, while a
stage is still trying.

| Code | Stage | Cause | Operator action |
|---|---|---|---|
| `preflight_failed` | 1, or before it | One or more checks failed (the items list them); or the installation's Proxmox provider is gone or its connection is not valid | Fix what the failed checks name ([step 3](#step-3-check)), press **Check**, then **Retry** |
| `isolation_not_enforced` | 1 | `isolation` is the only failed check | Add the named CIDRs to the provider's blocked networks, run a provider sync, check that the datacenter firewall is on, **Retry** |
| `credentials_missing` | 3 to 5, 7, 8, Remove | A token secret is not stored (the message names which) | Paste it in step 2, then **Retry** or **Remove again** |
| `image_import_failed` | 2 | Proxmox could not be read; a node lacks the import or boot store; an import failed or was refused. Also: an import is finished but the VM at its VMID is not a template in `pc-templates` on its node (moved to another pool or node, or out of the portal token's view), so the stage can neither use it nor call it deleted; the message names the VM | Open Template updates to see the import, then **Retry**. If it keeps failing, install a newer release. For a template that was moved: put it back in `pc-templates` on its node, or delete it so that it is imported again, then **Retry** |
| `image_import_stalled` | 2 | No import moved for an hour | Open Template updates to see the import, then **Retry**. If it keeps failing, install a newer release |
| `image_blocked` | 2 | A BOM image is on the template update blocklist | A new installation: install a newer ProxCloud release. An installed platform stays on its release and its images, and no release moves it to other images yet (see [Upgrade between BOMs](#upgrade-between-boms): a BOM with other images is refused): the message says which case applies, and an apply that must import that image stays blocked |
| `seed_clone_failed` | 3, Remove | The clone task failed or was refused; stage 2 recorded no seed template; the VM stays locked. Also, with nothing being cloned: Proxmox could not be read with the CAPI token while looking at the seed VM or the pool `proxcloud-seed` (unreachable, or the token is refused), in stage 3 on a ready seed or in `remove-cluster` and `remove-seed` | Fix the storage or the node the message names, **Retry**. For a read that failed: check that `capmox@pve!capi` still exists and the stored secret is current, then **Retry** or **Remove again** |
| `platform_network_refused` | 3, Remove | Mode `routed` only: Proxmox refused the zone, the vnet, the subnet or the SDN Apply (the message carries its error); a vnet of the settings' name exists and is not the installation's; the name is an interface of a node; the installation already made a vnet under another name; the zone `pcplat` exists as another kind; the vnet has a subnet that is not the settings'. While another network change of the site holds the SDN lock the stage waits | Correct what the message names in Proxmox (Datacenter, SDN), or name another vnet in step 1 (a draft can be changed), then **Retry** |
| `seed_config_refused` | 3, Remove | Proxmox refused a config change, the read of the VM's config after it, the CD upload, a firewall rule or the start (the message carries Proxmox's own error); the CD could not be rendered or built (`The seed's CD could not be rendered` or `… built`: for example Proxmox reports the seed's `net0` without a MAC address); at Remove, the VM is locked or carries another installation's tag | Fix what Proxmox's error names: the bridge, the boot or ISO store, the node, or a right of `capmox@pve!capi` (then run the script again), and **Retry**; it builds a new seed VM. A CD that could not be rendered or built is a defect, not a setting: nothing was stored and no CD was uploaded, Retry will not pass, report the message. A VM with another installation's tag is not deleted: look at it in Proxmox |
| `seed_not_booted` | 4 | The seed's guest agent did not answer in time: the VM did not boot, or its first boot failed (for example the k3s binary or its install script could not be downloaded, or one failed its checksum) | Open the seed VM's console in Proxmox. **Retry** builds a new seed |
| `seed_api_unreachable` | 4, 6 to 10, Remove, seed access, the page of a ready installation (`live.code`) | The seed is booted but its API does not answer from the API's host; or a seed call failed later (stages 8 to 10 read the cluster's admin kubeconfig from the seed); or the seed's API refused the stored credential or the request with a `401` or a `403` at five looks on end (a seed that restarts answers so for some seconds, with `Unauthorized`, `RBAC: … not found`, a plain `forbidden` or `not yet ready to handle request`, which the run waits out) | Add a route from the ProxCloud host to the platform network, or correct the seed API sources and save. **Retry** writes the seed's firewall rules again first. For a credential the seed keeps refusing: look on the seed VM's console whether k3s runs or keeps restarting (`systemctl status k3s`; a slow disk does that, see [What no check reads](#what-no-check-reads)), then **Retry**. For a ready installation whose seed stopped answering: [When the seed does not answer](#when-the-seed-does-not-answer) |
| `seed_tls_mismatch` | 4 | The server on the seed address presents a certificate of another CA | Another machine holds that address. Correct the seed address, **Retry** |
| `seed_identity_lost` | 4, 5, later | The run holds no credential for the seed; the seed refused the bootstrap token at five looks on end (it expires 3 hours after the seed was built); the seed did not report the service account as cluster-admin to the end of stage 5's time limit | **Retry**. It builds the seed again when it never became ready |
| `seed_cd_not_deleted` | 5, Remove | The CD could not be ejected or deleted, or Proxmox still lists it; or Proxmox took the eject but left it pending on the running seed (the message says so) | The CAPI token cannot delete on the ISO store: run the script again, **Retry**. For a pending eject: `qm pending <vmid>` on the seed's node shows it; stopping and starting the seed VM applies it, then **Retry** |
| `seed_backup_missing` | start, plan | An apply would start an upgrade that replaces the seed's k3s, and the portal saw no `vzdump` archive of the seed VM younger than 24 hours. On most sites it cannot see one: Proxmox shows the portal's tokens the seed's backups on the import store and the platform's ISO store only (row `seed-backup` of the check names the stores it cannot see into). `409`, no run was made | Check in Proxmox that there is an archive of **this** seed VM (its VMID, and the seed VM's name in the notes when it has notes), made after the seed VM was created and younger than 24 hours; take one if there is none (`vzdump <seed VMID>`). Then tick "I checked in Proxmox: seed VM … has a backup made after it was created and younger than 24 hours" in step 4 (`seedBackupTaken` by API) and start the upgrade again |
| `seed_k3s_failed` | 5a | An upgrade run only. The Job that replaces k3s failed: the etcd snapshot, the download (the seed must reach the BOM's k3s URL, as at its first boot), the sha256 check or a later line. Its script stops at the first failure, so a failure before the last two lines leaves k3s as it was. The message ends with the Job's last output; the Job is deleted. Also when the Job ended more than five minutes ago and the seed's node still reports the old k3s (the previous binary was put back by hand): the Job is deleted | Correct what the message names (most often the seed's way out to the download address), **Retry**: it makes a new Job |
| `seed_k3s_refused` | 5a | An upgrade run only. The seed's node reports a k3s that is newer than the BOM's or more than one minor older, or an older k3s than the one both BOMs name (the plan listed no `seed.k3s` row, so the run does not replace k3s): the record and the site disagree. Nothing was changed | The message names both versions. A seed that was changed by hand is not moved by a run |
| `seed_k3s_timeout` | 5a | An upgrade run only. The stage did not end in 20 minutes: the Job did not start or end, the node did not report the new version, or the seed's API did not come back after the restart. The platform cluster and every tenant keep serving; nothing is reconciled while the seed's API is away | If the seed's API answers: **Retry**. If it does not and `/usr/local/bin/k3s.prev` exists on the seed, put the previous k3s back over SSH with a key of `spec.seed.sshKeys`, with the command the message gives, then **Retry**. For a patch step it is `mv /usr/local/bin/k3s.prev /usr/local/bin/k3s && systemctl restart k3s`. For a minor step (as 1.35 to 1.36) it also restores the etcd snapshot the Job saved: stop k3s and the pods (`k3s-killall.sh`), put `k3s.prev` back, `k3s server --cluster-reset --cluster-reset-restore-path=<the snapshot>`, `systemctl start k3s` ([The seed's k3s](#the-seeds-k3s) has the whole command). Neither was tried on a lab |
| `seed_lost` | 3, Remove | A seed that had become ready is gone, or the VM at its VMID is no longer this installation's. It is not rebuilt: a new, empty seed would have no record of the cluster's machines | Remove with the option for a missing seed, then install again ([Remove](#remove)) |
| `component_unhealthy` | 6 to 9 | An Application is not Synced and Healthy in time (the message names it and its condition); or something could not be rendered or applied, in stage 7 the Application `pc-platform` | Download the seed kubeconfig to look closer, then **Retry**. ArgoCD does not sync an Application again by itself once its retries are spent; the run starts the sync of one whose last sync ended `Failed` or `Error`, once per run, so no manual sync is needed after the cause is fixed. When that sync ends `Failed` or `Error` too, the stage fails at once with what the sync failed on (the hook or resource and its message) instead of waiting for its time limit; **Retry** starts the sync once more. ArgoCD takes about 40 minutes to spend the ten retries of one sync, longer than the time limit of stage 6 or of a wave, so the stage does not wait for that either: once one sync has failed four times (about 8 minutes of ArgoCD's backoff), the last time in this run, and ArgoCD shows the hook or resource it failed on, the stage fails with that text while ArgoCD still tries. After a **Retry** the same sync gets one more attempt before the stage fails on it again |
| `capi_init_failed` | 6, 9 | clusterctl did not install the providers of the BOM; or a provider is installed at another version than the BOM names (provider upgrades are not in this release) | The same |
| `machine_failed` | 7, 9 | CAPMOX gave a machine up (in stage 9 one of a separate sandbox cluster): its ProxmoxMachine's condition `VirtualMachineProvisioned` is `False` with `VMProvisionFailed` (not enough memory on the node for its scheduler, no free VMID, the template not found, a VMID held by another VM) or `TaskFailed` (a Proxmox task failed: a clone, a resize, a config change). The message has the machine's name, its VMID and CAPMOX's text. In stage 9 also when Proxmox refuses the sandbox cluster's own token `capmox@pve!pc-sandbox`, which is not in the settings ([its rights](proxmox-permissions.md#sandboxes-on-the-managed-platform)). Also: a node template has a Proxmox cloud-init drive on another slot than `ide0` (the message has the command), or its config could not be read for another reason than a missing permission | Correct what CAPMOX's text names. CAPMOX does not try that machine again, and **Retry** alone finds it as it was: delete the Machine on the seed with the seed kubeconfig (`kubectl -n pc-platform delete machine <name>`, the command is in the message; the Machines of a separate sandbox cluster are on the platform cluster, and the message says which kubeconfig reaches them), Cluster API makes a new one, then **Retry**. Do not delete the Machine when the text says the VM's name does not match (`expected VM name to match`): the VMID in the ProxmoxMachine then belongs to another VM, and CAPMOX deletes the VM at that VMID when its token may. The message then has no delete command and says so: look in Proxmox whose VM it is, and delete the Machine only once its ProxmoxMachine no longer names that VMID. For the template: run the `qm set` command of the message on that node, then **Retry**. The template then has no cloud-init drive, which is fine for its machines and for its smoke test ([template-updates.md](template-updates.md#smoke-test-templateupdatesmokev1)) |
| `capmox_auth_failed` | 7 | Proxmox refuses the CAPI token when CAPMOX uses it (a condition of the ProxmoxCluster or a ProxmoxMachine says so); or CAPMOX has set no condition on the ProxmoxCluster for 10 minutes, which is how a Proxmox API URL the seed cannot reach and a refused token both show, because CAPMOX opens the API before it writes anything | Check the Proxmox API URL as the platform network reaches it ([What no check reads](#what-no-check-reads)), paste the secret again, **Retry**. The Retry makes CAPMOX try at once (it updates the ProxmoxCluster), so a fix shows within its 10 minutes. CAPMOX's log on the seed says which it is: `kubectl -n capmox-system logs deploy/capmox-controller-manager` |
| `capmox_swap_failed` | 7, 9 | The Cluster API provider for Proxmox did not come up with the BOM's image (`images.capmox`) before the stage's deadline: its Deployment `capmox-system/capmox-controller-manager` is missing, has no container `manager`, refused the change, or its new pod is not available (the image cannot be pulled from the cluster, or the pod does not start). Nothing of the stage ran after it: no machine was replaced or deleted | Look at the Deployment with the seed kubeconfig (`kubectl -n capmox-system describe deploy/capmox-controller-manager`, and the pod's events for a pull that fails), correct it, then **Retry**. The old pod keeps running until a new one is ready. The way back to the upstream image is in the plan's `images.capmox` row |
| `control_plane_timeout` | 7, 9 | Not every machine is Running or the control plane is not initialized in 60 minutes, or no machine was replaced for 60 minutes after a change of their size. The items and the message carry the step each machine is at and CAPMOX's last error | **Retry**; the time limit starts again. Look at the machines with the seed kubeconfig |
| `workload_api_unreachable` | 8 to 10, Remove | The cluster's API does not answer from the API's host, or its kubeconfig or CA on the seed is not usable, or it refused the admin kubeconfig or the request with a `401` or `403` at five looks on end (as for `seed_api_unreachable`) | Add a route from the ProxCloud host to the API address, **Retry**. At Remove: restore the route and **Remove again**, or tick the option for a cluster that does not answer |
| `nodes_timeout` | 7, 9 | Not every node is Ready with its group label, or the cluster has another number of nodes than machines: after the first wave of stage 9, and in stage 7 between two units of a replacement of the machines ([The platform cluster's machines](#the-platform-clusters-machines)). The message names every node that is not Ready, and all of them when only the count is off | **Retry**. A Node that is not Ready and that no Machine owns (Cluster API removed its machine and gave up deleting the Node object) is deleted by the run at its next look, and the stage's items name it (`node/<name>`, state `deleted`): a run that stood in this wait on 0.10.1-rc.1 gets out with one Retry. A node that a Machine owns is never deleted: look at that machine with the seed kubeconfig |
| `provider_conflict` | 10 | A provider with the same name exists that is not this installation's, two rows carry its marker, or the provider validation refused the row (an object-store row's live connection check is not a conflict: the run waits for it and fails the stage later as `component_unhealthy`, the gateway's DNS record, route or admin ports being the usual cause; [managed-object-storage.md](managed-object-storage.md#network-and-dns)) | Correct or rename that provider under Cloud providers, **Retry** |
| `bom_unsupported` | start, plan | The installed BOM is not one this release carries: its own, or that of an earlier release from 0.8.0 on. A platform installed by a build of `main` (`dev-<sha>`) gets this after an upgrade | A platform moves only between BOMs a release carries ([Upgrade between BOMs](#upgrade-between-boms)). Go back to the ProxCloud release that installed the platform. Or, if no tenant cluster or database must be kept: delete them all (Remove refuses with `tenants_exist` otherwise), remove managed services, which deletes the platform cluster, and install again |
| `upgrade_refused` | start | An apply names this release's BOM as its target (`targetBom`) and the two BOMs differ in something this release does not move, or the target is a `-dev` BOM, or the control plane has [too little memory](#memory-of-the-control-plane) (`controlPlane.memory`). `409`, no run is made; `details.reasons` has one line per entry, the same lines as the plan | Nothing is wrong with the platform: it stays on its BOM, and **Apply this release** keeps working. For `controlPlane.memory`, raise the memory with an apply first. Otherwise the move needs a later release ([Upgrade between BOMs](#upgrade-between-boms)) |
| `node_image_missing` | start, plan, 1 | The platform part of an upgrade that replaces machines, before its roll has begun: a node the cluster uses holds no template of the target BOM's node image (no finished import of this provider, node and digest whose template is still in `pc-templates`), or that could not be read. Nothing was changed | Run **Seed and node image** in step 4: it imports the image on every node. Then read the plan again |
| `seed_not_upgraded` | start, plan | The same part: the target BOM names another k3s and the seed's recorded k3s is not it yet | Run **Seed and node image** first |
| `capacity_short` | start, plan, 1, 7 | The control plane's node has no room for the one more machine its replacement makes first (memory by the count of the Check row `capacity`, own machines included, and one more full disk on the boot store), or that could not be read; the message has the numbers. In stage 7: the node of the step's unit had room when the plan was read and has none now. Nothing of that step was applied, every machine runs as before. Or a group [autoscales](#node-autoscaling), and the room for its new maximum was taken since stage 1: nothing of the platform cluster was changed | Free memory or space on the node (a stopped VM counts with its configured memory), then read the plan again, or **Retry**. A control plane is never replaced by deleting its machine first |
| `drain_blocked` | start, plan, 1 | The same part: a PodDisruptionBudget on the platform cluster allows no disruption (`status.disruptionsAllowed` 0 with pods), so Cluster API's drain of the machine its pod is on would wait without end; the message names each as namespace/name, and for a customer's database the name its owner gave it and the project. Also when the platform cluster's API could not be read | For a database: bump its chart to 0.5.2 or newer ([managed-dbaas.md](managed-dbaas.md#chart-pin--platform-update)), which sets no budget for one instance. For anything else: a second replica, or delete the budget. Then read the plan again |
| `platform_unhealthy` | start, plan, 1, 7 | The same part: a Machine of the platform cluster is not Running, the count of Machines differs from the settings, a component's Application is not Healthy, a node that left a group still has machines of it (also in stage 7, on a Retry), or the seed could not be read. Unhealthy tenants do not block | Repair it (**Apply this release**, **Retry**), then read the plan again |
| `rollout_stalled` | 7 | A run that replaces machines: the items of the unit the roll stands at did not change for 30 minutes. The message has the machine's state and, for a machine that cannot be drained, Cluster API's text with the pod that blocks. When that is a customer's database, the message names it as its owner does, with the project. The machines that run keep serving | Correct the cause, then **Resume** (Retry): the run goes on at the same unit and renders no unit back |
| `argocd_address_unavailable` | 9 | The settings name an ArgoCD address, and MetalLB did not give it to the Service `argocd/argocd-server` of the platform cluster before the wave's deadline: another Service holds it (the message names it), or it is not in MetalLB's pool. The platform keeps serving; ArgoCD answers inside the cluster | Put a free address of the load balancer range under Access in step 1, or clear both fields; save, then **Retry** |
| `bad_part` | start | `part` on `POST …/runs` is neither `seed` nor empty, or `seed` on an apply that is not an upgrade which replaces machines (`400`) | Send the part the plan lists |
| `record_outdated` | plan, 6, 7, 9 | The platform runs newer charts than the release of its record has: the portal database came back from a backup of before an upgrade. An apply would put every chart back, the tenants' etcd included. The message names the charts. Nothing was written to the platform | First compare step 1 with what runs and save the differences: the upgrade applies the recorded settings. Then start the upgrade to this ProxCloud's release again (not **Retry**): it finds the charts in place and corrects the record. When the message says that ProxCloud itself is older than the platform, install the release it names first ([When the record is older than the platform](#when-the-record-is-older-than-the-platform)) |
| `etcd_stopped` | 9 | The step that gives the tenants' etcd three members, or replaces them, could not go on: the message says what it waited for, or what does not fit the record. No member was taken away, and the tenant API servers keep serving, unless the message says that etcd has no majority: then they cannot write until the members it names are back. Clusters the run had paused cannot be changed or deleted until a Retry (`status.etcd.paused`) | Do what the message says. A member that is away needs its machine **and its volume** back: delete neither. Then **Retry** soon: it goes on where etcd stands ([Three members of etcd](#three-members-of-etcd)) |
| `unexpected_rollout` | plan, 1, 7, 9 | An upgrade run only. The settings have fewer machines of the platform cluster, or of a separate sandbox cluster, than serve now (the message names each group and node), and the upgrade would delete them: no machine was changed. Or the settings change the size, boot store, node image (its mode or its template), sandbox DNS or nodes of a group, and no apply has done it yet, or the machine template of a group is gone from the seed (the message names the group, the node and both sizes): no machine was changed. Or the cluster chart of the target BOM would create a machine or bootstrap template, or change the control plane: Cluster API would replace machines. On a run that replaces machines: the render of the step would also replace machines outside the step's own unit. Nothing of the cluster (of that step) was synced; the Application `pc-platform` is left at the new chart version without automated sync. Also on such a run: the record says every unit is replaced, and the Application does not carry what the run renders (the run moves to another release than the one the machines were replaced for, the settings changed since, or the record was edited); nothing was applied | Fewer machines in the settings: set step 1 to what runs, save, **Retry** ([When the record is older than the platform](#when-the-record-is-older-than-the-platform)). To make a group smaller, use an apply of its own, before or after the upgrade. If machine sizes, nodes or node groups were changed in the settings and not applied: press **Apply this release** before you start the upgrade; when it has started, put them back, save, **Retry**. A run to another release than the one the machines were replaced for: finish that upgrade first (**Retry**, an apply without a target), then start the new one. Otherwise the release is at fault: see [Upgrade between BOMs](#upgrade-between-boms), "When the upgrade cannot finish" |
| `tenants_unhealthy` | 7, 9 | In stage 9 of any apply: the new API servers of the tenant cluster the message names did not get Ready; its old ones serve ([Three members of etcd](#three-members-of-etcd)). Otherwise an upgrade run only. After a wave of stage 9, and between two units of a replacement of machines in stage 7, something the tenants run on that was there when the upgrade first reached the platform cluster is not: a tenant control plane's Deployment has fewer available replicas than it asks for, a database has fewer Ready instance pods than `spec.instances`, a Deployment of the Kamaji or CloudNativePG operator is not available, a tenant's Application on the platform cluster's ArgoCD is not Healthy, or a TenantControlPlane is not Ready. The message names each. The stage waits for them up to the wave's 20 minutes (stage 9) or the unit's 30 minutes (stage 7) | Look at the tenant the message names. **Retry** goes on from the same wave and waits for it again: the list of tenants that were down before is taken once per upgrade (`status.tenantsDownBefore`), not per run, so a tenant a wave broke holds every run until it is healthy or deleted |
| `portal_changed` | any | ProxCloud was upgraded during the run and no longer carries the run's BOM. The stage the run stood at reads `failed` with this code | **Retry** |
| `job_dead` | any | The run's job ran out of attempts | **Retry**, or **Remove again** |
| `platform_disabled` | start | The switch, or template updates, is off | `--managed-services` |
| `stage_unavailable` | any | A run recorded by another release names a stage this one does not have | No action in this release |
| `tenants_exist` | Remove | Tenant clusters or databases still run on the platform (the message names up to five) | Delete them, **Remove again** |
| `sandbox_refused` | 1, 7 | The settings ask for another sandbox placement than the one a run built, the run's BOM has no sandbox chart (a platform an earlier release installed, before its upgrade), or they switch sandboxes off while the sandbox provider is live. Refused at stage 1, before anything is written: nothing was changed, and the installation keeps the phase it had. At stage 7 only when the provider was set live while the run was on its way, or its Proxmox provider fences another sandbox pool; the installation then reads `failed` | Set `placement: off`, apply, then the other placement; or leave `spec.sandbox` out; or disable the provider first |
| `sandbox_access_failed` | 7 | Proxmox refused pool `proxcloud-sbx`, the ACL row of the sandbox group or the token of the sandbox cluster. The portal token writes them with the rights the setup scripts gave it. Nothing of the cluster was changed | The Check's `sandbox` row names what is missing: run the managed-services script again as root on a node, then **Retry** |
| `machine_delete_stuck` | Remove | Cluster API is still deleting machines after 45 minutes, or (missing seed) a tagged VM could not be stopped or deleted | Delete the VM the message names in Proxmox, **Remove again** |
| `volume_delete_failed` | Remove | A recorded volume could not be deleted with the CSI token | Check `csi@pve!csi` and the storage the message names, **Remove again** |
| `platform_token_delete_failed` | Remove | A platform token (`capmox@pve!capi` or `csi@pve!csi`) could not be listed or deleted through the portal token (Proxmox did not answer, or answered an error other than a refusal). What was deleted is noted; a refusal (403) is `not checked`, not this code | Check that the portal token holds `User.Modify` on `/access/groups/proxcloud-kube` (the Check's `privileges:kubemint` row, and `mint-scope` for a user outside the group) and that Proxmox answers, then **Remove again** |
| `<stage>_timeout` | any | A stage's time limit passed while it had stored no code, for example `validate_timeout` | **Retry** |

A failed permission, network or ISO store check has no code of its own: it ends stage 1 as
`preflight_failed` with the check among its items.

## 7. Retry, cancel and Remove

**Retry** starts a new run of the saved settings (save a change first). Every stage looks at what
exists, so finished work is not repeated and the time limits start again. Nothing is deleted when an
apply fails, with one exception: a seed that never became ready (its credential was never stored in
stage 5) is deleted and built again as the next generation, with a new CA and a new CD. A seed that
became ready is never deleted or rebuilt by an apply: a stage 5 that failed after storing the
credential, for example with `seed_cd_not_deleted`, keeps the seed, and Retry goes on with the
bootstrap objects and the CD.

A **Retry** after a failed upgrade goes on to the upgrade's target, never back to the BOM the
platform left ([Upgrade between BOMs](#upgrade-between-boms)).

**Cancel the run** sets a flag the runner reads at its next claim and before every write: usually
within about 15 seconds, and up to 5 minutes while a stage pauses after repeated errors. A Proxmox
task that was started finishes first. The run ends `cancelled` and the installation `failed`.
While etcd stands between two voting members and three, and while the API servers of a tenant cluster are being
replaced, a Cancel waits until that is done ([Three members of etcd](#three-members-of-etcd)).
Cancelling an apply deletes nothing. Cancelling a Remove does not bring back what it deleted.

### Remove

**Remove managed services** asks you to type `remove <name>`, and `delete the data` as well when a managed S3 store
is recorded or the last run failed with `object_store_preserved`: the page sends that one as `deleteData` (below). It is not offered for a draft, for a
removed installation or during a run. The typed text is the page's own safeguard: the page sends
`{"kind":"remove"}` to `POST …/installations/{id}/runs`, and that is the whole body of a plain
Remove for an API caller too. The API field `confirm` is not a confirmation of every Remove: it
is the option described below, and a body that carries it asks for that option.
An installation of which anything is recorded about a store (claim journal, component, volume, the
admin check or the gateway's certificate state) is refused `409 object_store_preserved` unless the operator
also sends `deleteData: "delete the data"`, the approval to delete the data of the stateful
features the Remove takes away ([Optional stateful components](#optional-stateful-components-feature-selection-and-the-delete-data-approval)).
The same holds for a [container registry](#container-registry) a run began to build: `409 registry_preserved`, with the names of the functions that run
its images. The one approval covers everything that is recorded. The page does not ask for it yet where a registry is recorded without
object storage: send the approval over the API, `POST …/runs` with `{"kind": "remove", "deleteData": "delete the data"}`.
The run:

1. refuses with `tenants_exist` while the cluster's ArgoCD holds an Application labelled
   `app.kubernetes.io/managed-by=proxcloud` (a tenant cluster or database). A cluster that never
   could hold one is not asked for long: when its control plane never came up, an API that does
   not answer is neither retried nor needs the option below. That no provider is recorded is not
   taken for that: stage 10 records them only after both are registered, and the first is public
   as soon as its row exists;
2. sets the installation's providers `DISABLED` (the rows stay) and notes on each row the status it
   had (`config.platformStatusBeforeRemove`). The next install gives a row with that note its
   status back in stage 10. A provider you disabled yourself has no note and stays disabled;
3. deletes the Application `pc-platform` on the seed without a cascade, then the Cluster API
   Cluster, and waits until Cluster API has deleted every machine. When the seed showed no Cluster
   before the Application was deleted, the run looks once more before it goes on: a sync that was
   running may have created one in between;
4. deletes the platform's own volumes with the CSI token, by the exact handles recorded in stage 9
   (read again from the cluster when it answers);
5. deletes the seed VM (only when its VMID, pool and name are this installation's and no tag names
   another one) and every `pcplat-<id>-*` CD; then every vnet with this installation's alias
   (a network of mode `routed`, also one the settings no longer name) with its subnet, and the
   zone `pcplat` when no other vnet is in it, with one SDN Apply; then the two platform tokens,
   `capmox@pve!capi` and `csi@pve!csi`, **when each carries this installation's comment mark**
   `proxcloud:<installation id>` (the mark the root command of step 2 puts on the tokens it made),
   each with the ACL rows the portal token may modify (the rows of `/`, `/pool/proxcloud-system` and
   `/pool/proxcloud-seed` are not listed to the portal token and stay as harmless lines in Proxmox's
   `user.cfg`, which Proxmox warns about until it next writes that file — the next install's root
   command does). A token of that fixed id with another comment (or none) is not this
   installation's and is left in place, with the `pveum user token remove` command in the stage's
   item. A token already gone sends no delete and is noted `gone`, so a Remove started again reads
   the same; a portal token that may not list them (no `User.Modify` on `/access/groups/proxcloud-kube`;
   the Check's `privileges:kubemint` and `mint-scope` rows name it)
   notes them `not checked` and does not fail the Remove. The CSI gateway's token stays, as the Proxmox provider
   keeps using it: to delete it, clear it on the provider
   (`PUT /api/v1/admin/service/{id}` with `{"config": {"csiGatewayTokenId": ""}}`) and run
   `pveum user token remove csi@pve gateway-<8 hex>` as root on a node;
6. wipes the stored secrets, the recorded status and the last tenant path test.

Because the two tokens the install's root command made are gone, a new install on the same Proxmox
cluster runs its own root command and enrolls: that command stops only on a token of the fixed id
whose comment is not its own and whose secret the portal does not hold. Remove leaves in place: the
users, roles, the ACL rows of the script that are not of the two deleted tokens (and the rows of the
deleted tokens the portal token could not modify, which stay as harmless lines in `user.cfg` until the
next install's root command writes it) and pools of the script; the two
provider rows, disabled; the image templates in `pc-templates`; and the installation record in phase
`removed`, from which the same steps install again (both secrets must be pasted again — the root
command makes them anew and prints the `PC-ENROLL` line).

A Remove deletes no rule of the cluster firewall, except the installation's own rule for the Proxmox
API, and takes none of the blocked networks a save added off the provider. The provider's `proxcloud:isolation` or
`proxcloud:isolation/<poolPrefix>` rules stay, and because the installation record stays, the
provider sync keeps maintaining them without a project, as before the Remove
([The isolation check and the provider sync](#the-isolation-check-and-the-provider-sync)); no
setting returns the provider to the behaviour of one without an installation. If you then take
the platform's addresses out of `blockedCidrs` on a provider with no project, the sync removes no
`DROP` and logs a warning on every cycle: delete the provider's rules under Datacenter > Firewall
and run a provider sync, which writes the narrower set.

A Remove that fails or is cancelled keeps what it deleted; **Remove again** goes on from there.

The stages of a Remove list what happened, and the list stays on the finished run:

| Stage | Item | States |
|---|---|---|
| `remove-cluster` | `tenants` | `none`: the cluster was asked and holds no tenant cluster or database. `not checked`: its control plane never came up, it did not answer and the option let the run go on, or the seed VM is gone |
| | one per machine, by its name | `deleting` while Cluster API deletes it, then `deleted`, with its VMID (`no VM` when CAPMOX had not cloned it). Cluster API deletes the VM, its disk and its bootstrap ISO; the run does not read Proxmox to confirm it |
| | `cluster` | `gone`: the seed lists no cluster and no machine any more. Also when the seed VM is gone and the installation records no cluster and no volume: the seed was not asked, and the item says that an earlier Remove deleted them or none was built |
| | `volume-<name>` | `deleted`, with the volume's handle, component and claim; `not found` when the store no longer listed a recorded volume |
| | `volumes` | `none recorded`: stage 9 never recorded a volume, so none was deleted. `not checked`: see the option |
| | `vm-<vmid>` (seed gone) | `deleted`: a tagged VM the run deleted itself. `left`: a VM of the pool it did not delete |
| `remove-seed` | `vm-<vmid>` | `gone`: Proxmox no longer has the seed VM; it was deleted with its disk and firewall rules, by this run or an earlier Remove. `left`: the VM at that VMID is not this installation's seed |
| | `cds` | `gone`: no `pcplat-<id>-*` CD is on the ISO store |
| | `token-capi`, `token-csi` | `deleted`: the platform token carried this installation's comment mark and was deleted, with the ACL rows the portal token may modify (the rows on `/`, `/pool/proxcloud-system` and `/pool/proxcloud-seed` are not listed to it and stay as harmless lines in `user.cfg` until its next write, which the next install's root command makes). `gone`: Proxmox has no such token. `left`: the token exists with another comment and was not touched (the item names the `pveum user token remove` command). `not checked`: the portal token lacks `User.Modify` on `/access/groups/proxcloud-kube` (the Check's `privileges:kubemint` row names what to run; `mint-scope` for a user outside the group) |
| `remove-secrets` | `secrets` | `deleted`: the stored token secrets, the seed's credential, the recorded status and the last tenant path test |

**The option "Go on even when the seed VM is gone or the platform cluster does not answer"** sends
the typed text to the API as well: `{"kind":"remove","confirm":"remove <name>"}` (another text is
refused with `400 invalid_confirmation`). It changes two cases:

- **The seed VM is gone** (or the VM at its VMID is no longer this installation's). Without the
  option the run fails `seed_lost`. With it, Cluster API cannot be asked, so the run deletes, with
  the CAPI token, every VM of pool `proxcloud-system` that carries the tag `pc-platform-<id>`, each
  after its bootstrap ISO (`user-data-<vmid>.iso` on the ISO store, which holds the machine's
  kubeadm data), then the recorded volumes. CAPMOX tags a VM only after its clone: a machine that
  was still being cloned when the seed was lost has no tag and is **not** deleted. The stage lists
  such VMs (named `pc-platform-…`, in the pool, with no installation's tag) as items in state
  `left`; delete them in Proxmox.
- **The cluster does not answer** whether tenants still run on it. Without the option the run
  retries, then fails `workload_api_unreachable`. With it, the run goes on without the check. It
  then cannot read the platform's volumes again either and deletes the recorded ones; when none
  was recorded, the stage shows an item `volumes` in state `not checked`: look on the boot store
  for `vm-*-pvc-*` disks of the platform's own components.

In both cases ProxCloud cannot see tenant clusters or databases on the platform: any that exist lose
their control planes and volumes with the machines. Tenant worker VMs live in the projects' pools
and are not deleted by this; delete those clusters from the projects first where you can.

## 8. Credentials and the seed backup

| Credential | Where it is | Rotation |
|---|---|---|
| `capmox@pve!capi`, `csi@pve!csi` | Encrypted in `platformSecret`; the first also in a Secret on the seed, the second in a Secret on the cluster | Create a new token secret in Proxmox (remove the token, run the script again), paste it in step 2, then **Apply this release**: stages 7 and 8 write the Secrets again. Not verified on a lab |
| The seed credential (a service account token, cluster-admin on the seed) | Encrypted in `platformSecret` | **Replace the seed credential**: creates the next token Secret (`proxcloud-portal-token-g<n>`), checks it, stores it, then deletes the older ones, which ends their tokens. Refused during a run. If it stops halfway, press it again; the next apply also removes token Secrets nothing stores. The audit log gets one entry, `ROTATE_CREDENTIAL` on the installation, with the names of the token Secret before and after (`fromSecret`, `toSecret`) and never a token. A rotation that stopped after it had stored the new credential gets that entry with outcome `FAILURE`. The old token does not end at that instant: the seed's API server remembers a token it has checked for some seconds (measured on a lab: the old token still answered 6 to 7 seconds after the rotation had returned). **A seed backup taken before a rotation is of no use after it**: the archive holds only the older token Secret, a seed restored from it refuses the stored credential, and ProxCloud cannot make a new one on a ready seed (the bootstrap token is gone). So run a backup by hand right after every rotation, as root on the seed's node: `vzdump <seed VMID> --storage <backup store> --mode snapshot --compress zstd` ([step 5](#when-the-seed-does-not-answer)). That archive holds the seed's secrets: read the warning under **Seed backup** below before you choose the store |
| The cluster's admin kubeconfig | On the seed only (Cluster API keeps it). A run reads it into memory, and so does a platform kubeconfig download, which never hands it out | Not stored by ProxCloud |
| Service account `kube-system/proxcloud-break-glass` on the cluster, with ClusterRole and ClusterRoleBinding `proxcloud-break-glass` and Role and RoleBinding `proxcloud-break-glass` in `argocd` | On the cluster. It has no token Secret; written by the first platform kubeconfig download and again by each one | Deleting the service account ends every token issued for it. The next download creates it again |
| The seed ArgoCD's token for the cluster | In the seed's cluster Secret only; valid one year | Renewed by any apply when under 90 days are left. The page shows the expiry and warns under 30 days |
| The providers' kubeconfig (service account `proxcloud` on the cluster) | In the two provider rows' encrypted secret | Written again by every apply |
| The platform cluster ArgoCD's `admin` password | On the cluster only, in the Secret `argocd-initial-admin-secret` ArgoCD wrote at its first start. ProxCloud never reads it into the portal, stores nothing for the ArgoCD address and creates no ArgoCD account; you read it with the platform kubeconfig | None by ProxCloud. Changing it in ArgoCD is yours to do and to keep |
| The seed's CA key, k3s token, bootstrap token | On the CD until stage 5 deletes it; the CA key is never stored by ProxCloud, the bootstrap token expires after 3 hours | None |

**Break-glass kubeconfig.** **Download seed kubeconfig** (`GET …/seed-kubeconfig`) asks the seed for
a one-hour token of the portal's service account and wraps it in a kubeconfig: full access to the
seed, and through the Secrets on it to the cluster's admin kubeconfig. The page saves it as a file.
The route itself answers JSON, `{"data": {"kubeconfig": "<the file's text>", "expiresAt": "<time>"}}`,
not the file: a script takes `.data.kubeconfig` (`jq -r .data.kubeconfig > seed.kubeconfig`). It needs
`admin:service:manage`, is written to the audit log as `BREAK_GLASS` (who, which installation, the
expiry; never the token) before it is handed out, and is refused when the audit log is not
available. Nothing in ProxCloud ends such a token before it expires: **Replace the seed credential**
deletes the stored credential's token Secrets, not a token issued this way (measured on a lab: a
kubeconfig downloaded before a rotation kept working after it). So rotating does not help when such a
file has leaked: it stays valid until its hour is over, and ProxCloud offers nothing that ends it
earlier. Treat the file as a root credential for one hour.

**Platform kubeconfig.** **Download platform kubeconfig** on the ready card
(`GET …/platform-kubeconfig`) is the same for the platform cluster, with less in it. ProxCloud reads
the cluster's admin kubeconfig from the seed into memory (a long-lived client certificate that Cluster
API issues; it is never handed out), writes the service account
`kube-system/proxcloud-break-glass` with its roles on the cluster, asks the cluster for a one-hour
token of that account and wraps the token in a kubeconfig. If the cluster grants a longer life than
the hour, nothing is handed out (`502`). Same permission, same audit entry (`BREAK_GLASS`, with
`operation: platform-kubeconfig`; the seed's has `seed-kubeconfig`), same refusal without the audit
log, same JSON answer.

What the token may do:

| Where | What | Why |
|---|---|---|
| The whole cluster (ClusterRole) | `get`, `list`, `watch` on namespaces, nodes, pods and their logs, services, endpoints, events, config maps, volumes and claims, service accounts, quotas, and on every resource of the API groups of workloads, networking, storage, CRDs, metrics, ArgoCD, Kamaji, Cluster API (without its bootstrap group), CloudNativePG, MetalLB, Cilium and cert-manager | The read steps of this guide and of [managed-k8s.md](managed-k8s.md): Applications, tenant control planes, machines, pods |
| Namespace `argocd` (Role) | `get` and `create` on `pods/portforward` (a WebSocket port-forward is authorized as `get`, a SPDY one as `create`); `get` on the Secret `argocd-initial-admin-secret` | The two ArgoCD commands. The Service and the pods that `kubectl port-forward svc/…` looks up first are read through the ClusterRole |

It reads no other Secret (a tenant cluster's admin kubeconfig and the providers' token are Secrets),
no join token of Cluster API's bootstrap group, and it changes, deletes and executes nothing. The
repair steps of the guides that write (`kubectl patch application`, `kubectl delete secret`) are
left out on purpose: they need the admin kubeconfig, which the seed kubeconfig reads
(`kubectl -n pc-platform get secret pc-platform-kubeconfig -o jsonpath='{.data.value}' | base64 -d`).

This is a limit on `kubectl`, not on the holder. The file opens the cluster's ArgoCD as `admin`, and
ArgoCD's own service accounts can change everything on the cluster. So whoever holds the file can,
through ArgoCD, do what a cluster admin can, for as long as the admin password is unchanged, which
is longer than the hour. Keep the file like an admin credential. To end a token before its hour,
delete the service account with the admin kubeconfig
(`kubectl -n kube-system delete serviceaccount proxcloud-break-glass`); the ArgoCD password is
changed in ArgoCD. Neither was run on a lab.

**Seed backup.** The seed holds what cannot be rebuilt from ProxCloud's database: the Cluster API
state of the cluster's machines and the cluster's CA and admin kubeconfig. Nothing backs it up for
you, and the page cannot see whether a job exists. It prints this command for the ready seed; run it
as root on one node with a backup store of your own:

```sh
pvesh create /cluster/backup --vmid <seed VMID> --storage <backup store> --schedule daily --mode snapshot --compress zstd --prune-backups keep-daily=7
```

`--compress zstd` and `--prune-backups keep-daily=7` are there because a job without them writes
one uncompressed archive a day and removes none, on a store that has no retention of its own
(measured on a lab, one `vzdump` by hand each time, for a seed that used 3.8 GiB of its 20 GiB
disk: with `--mode snapshot` only, 2 minutes 17 seconds and a 5.73 GiB archive; with `--mode
snapshot --compress zstd`, 1 minute 45 seconds and a 2.39 GiB archive; the seed stayed up both
times). Change the seven days to your own rule. Not run on a lab: the scheduled job itself and
`--prune-backups`.

> **Warning: the archive holds the seed's secrets.** Every archive of the seed carries its
> cluster-admin token and the token secret of `capmox@pve!capi`. The backup store must not be
> world-readable, and it must not be a shared export that other tenants or VMs can mount. `vzdump`
> does not protect the file: on the lab it wrote the archive with its default mode, 644, on an NFS
> export open to a whole subnet, so every user of the nodes and every client of that export could
> read it. On a production site's NFS store (2026-11-20) it wrote the archive mode 777 and its log
> mode 644. Check the mode of the files and who can mount the store before the first backup, and
> after every backup by hand make the archive and its log readable by root only, as root on the node:
> `chmod 600 <archive> <archive's .log>`, then `ls -l` both. Nothing in ProxCloud checks the store
> you choose.

Choose a backup store that is not the boot, ISO or import store of the settings,
and whose archives no API token other than your own (the operator's) can read. Proxmox lets a token
read an archive when it holds `Datastore.Allocate` on the store, or `Datastore.AllocateSpace` on
the store together with `VM.Backup` on the seed VM. So check both, as root on one node:

```sh
pveum user list                                  # every user
pveum user token list <user>                     # every token of that user
pveum user token permissions <user> <token name> --path /storage/<backup store>
pveum user token permissions <user> <token name> --path /vms/<seed VMID>
```

Run the last two for every token of every user, the portal token and the `csi@pve` and
`capmox@pve` tokens among them. They print the rights the token really has on that path, whatever
gives them. Reading the ACL rows of the store instead (`pveum acl list`) misses some: a row on
`/`, `/storage` or `/vms` with propagate 1 reaches the store or the seed, so does a row on
`/pool/<pool>` when the store or the seed VM is a member of that pool, and a row that names a user
or a group also holds for every token of that user (or of the group's members) made without
privilege separation. The two permission commands were run on the lab for single tokens; going
through every token of every user was not. On the lab the portal
token held `Datastore.AllocateSpace` on the backup store, and only the `NoAccess` row on
`proxcloud-seed` kept `VM.Backup` on the seed from it: do not remove that row. These checks cover API rights
only: on a file store (a directory, NFS, CIFS) the archive is also a file, which every user of the
nodes and every client of the export can read when the file's mode and the export allow it (on the
lab: mode 644 on an NFS export open to a whole subnet). Nothing in ProxCloud checks the store you
choose.

On a Proxmox cluster shared with other portals or tools no store may fit: on the lab, tokens of
another portal held `Datastore.Allocate` on every store that takes backups. Then take the store
the fewest tokens reach, and count every token that can read it as a holder of the seed's
credentials. On a site whose only backup store is `local` while the ISO or
import store is `local` too, the backup is within reach of ProxCloud's own tokens: `capmox@pve!capi` holds
`PVEDatastoreAdmin` on the ISO store and the portal token on the import store. That is the limit ADR
0009 A2 accepts for this milestone.

A restore from such a backup was run once on a lab (2026-11-17): the 2.39 GiB zstd archive above,
restored over the seed it was taken from three minutes earlier, in 2 minutes 8 seconds. The
sequence, what was seen and what was not run are in step 5 of
[When the seed does not answer](#when-the-seed-does-not-answer). Without a backup, a lost seed means Remove with the
option for a missing seed and a new install, which deletes the cluster's machines and volumes. The
same holds for a seed whose VM runs but whose Kubernetes cannot be repaired
([When the seed does not answer](#when-the-seed-does-not-answer)).

### When the seed does not answer

A seed that is down does not by itself change the record: the installation stays `ready` in the list,
in the setup status and in `GET …/installations/{id}`, and the plan shows no change, until a run is
started and fails (below). Only the live read
tells: the page reads the seed each time it loads, shows **Needs attention** and an alert with the
seed's address, VM and node, and `GET …/installations/{id}?live=1` answers `live.phase: degraded`
with `live.code: seed_api_unreachable` and the same text in `live.error`. Nothing sends a
notification, so a seed that went down is noticed when someone opens the page. The message tells two
cases apart: the API **does not answer** (the VM is stopped, unreachable, or runs without its
Kubernetes), or it **refuses the stored credential** (for some seconds after a start; when it stays,
k3s keeps restarting or the token Secret was deleted on the seed).

**What keeps running.** The platform cluster, the tenant control planes and the databases on it do
not need the seed to run (seen on a lab: with the seed's API down for 18 minutes the cluster's API
address kept answering and no machine changed). What stops is what the seed does: Cluster API
replaces no failed platform machine, the seed's ArgoCD syncs no platform component, and no run can
finish.

**What the buttons do meanwhile.**

- **Apply this release** and **Retry**: stage 3 writes the seed's firewall rules again and starts
  the VM when it is stopped; stage 4 then waits 20 minutes for the seed's API and fails
  `seed_api_unreachable` (or `seed_not_booted` when the guest agent does not answer either). A seed
  that had become ready is never rebuilt, and nothing is deleted. So an apply repairs a seed that
  was only stopped, and no other.
- **A run that fails sets the installation to `failed`** (an apply, a Retry or a Remove). The page
  then shows the failed run with its stage and code instead of the live read: the alert about the
  seed and the table of components are gone, because the page asks for the live read only while
  the stored phase is `ready` (`?live=1` itself still reads the seed and carries `live.code`, with
  `live.phase: failed`). Nothing else changed. After the seed is repaired, **Retry** brings the
  installation back to `ready`; reloading the page does not.
- **Download seed kubeconfig**, **Download platform kubeconfig** (it reaches the cluster through the
  seed) and **Replace the seed credential** answer `502`.
- **Remove managed services**: the seed VM exists, so the run asks Cluster API on it to delete the
  cluster, retries, and fails `seed_api_unreachable`. The option for a missing seed does not apply
  while the VM exists.

**What to check, in this order.** The seed's VMID and node are in the alert and in `status.seed`.

1. The VM runs: `qm status <vmid>` on its node. Start a stopped one (`qm start <vmid>`, or **Apply
   this release**).
2. The ProxCloud host reaches it: `curl -k https://<seed address>:6443/readyz`. A timeout is a route
   or a firewall (the seed API sources of the settings); `connection refused` means the VM answers
   and its Kubernetes does not listen; `401` means it runs (the request carries no token).
3. Inside the VM, as root on the node through the guest agent (no login is needed; the seed has a
   serial console, `qm terminal <vmid>`, but no password, so a login takes the SSH keys of the
   settings): `qm guest exec <vmid> -- systemctl is-active k3s`, `qm guest exec <vmid> -- journalctl -u k3s -n 50 --no-pager`
   and `qm guest exec <vmid> -- grep ' / ' /proc/mounts`.
4. A root filesystem line that ends in `emergency_ro` (or reads `ro`) means ext4 found an error and
   takes no more writes: k3s cannot start, and `mount -o remount,rw` does not clear it. The known
   cause is the image: a seed built from an Ubuntu 26.04 image exported before 2026-11-16 has a
   stale field in its ext4 superblock, and its root goes read-only at a reboot
   ([template updates, known issue](template-updates.md#known-issue-ubuntu-2604-images-exported-before-the-orphan-file-fix)).
   **Do not run a plain `e2fsck -f`, `-p` or `-y` on it**: before the field is zero the check
   deletes the file in inode 12 and leaves the field, so the fault comes back. The repair is the one
   of that section, on the Proxmox node, with the VM shut down. On ZFS the seed's partitions are
   `/dev/zvol/<pool>/vm-<vmid>-disk-0-part1` (root) and `-part13` (`/boot`); both are ext4.
   1. Test from the node (reads only; `AFFECTED` names a partition to repair):

      ```sh
      for d in /dev/zvol/<pool>/vm-<vmid>-disk-0-part1 /dev/zvol/<pool>/vm-<vmid>-disk-0-part13; do
        f=$(dd if=$d bs=1 skip=1116 count=4 2>/dev/null | od -An -tx4 | tr -d ' ')
        i=$(dd if=$d bs=1 skip=1664 count=4 2>/dev/null | od -An -tu4 | tr -d ' ')
        if [ $((0x$f & 0x1000)) -eq 0 ] && [ "$i" != 0 ]; then echo "AFFECTED $d s_orphan_file_inum=$i"; else echo "ok $d"; fi
      done
      ```

   2. Keep a way back: `zfs snapshot <pool>/vm-<vmid>-disk-0@before-repair`. Then
      `qm shutdown <vmid>` and wait until `qm status <vmid>` reads `stopped`.
   3. For each `AFFECTED` partition, these three commands in this order (why, and what each exit
      status means: the linked section):

      ```sh
      D=/dev/zvol/<pool>/vm-<vmid>-disk-0-part1     # then again with -part13
      e2fsck -E journal_only -p "$D"
      printf 'ssv orphan_file_inum 0\nclose -a\n' > /tmp/orphan-fix.cmd
      debugfs -w -f /tmp/orphan-fix.cmd "$D"
      [ "$(dd if="$D" bs=1 skip=1664 count=4 2>/dev/null | od -An -tu4 | tr -d ' ')" = 0 ] && e2fsck -f -p "$D"
      ```

      If the last `e2fsck` does not run, or exits 4 or more, stop: do not start the VM.
   4. Start the VM afterwards: `qm start <vmid>`. The seed's API answers again within about a
      minute (`curl -k https://<seed address>:6443/readyz` reads `401`). Then **Retry** when an
      apply or a Remove was started meanwhile and the installation reads `failed`, or reload the
      page until it reads the seed again when none was. The snapshot goes with the seed's disk at a
      Remove; delete it yourself (`zfs destroy <pool>/vm-<vmid>-disk-0@before-repair`) once the
      seed has run for a while.

   Run once on a lab, on 2026-11-17, on a seed on ZFS with e2fsprogs 1.47.2: both partitions were
   affected, every step exited 0, the file in inode 12 was kept, the seed's API answered 41 seconds
   after the start and all components read Synced and Healthy. Not run: a store other than ZFS
   (the partition devices are then the store's: an LVM volume needs `kpartx -a` first), and a root
   that reads `ro` for another reason, where the test prints `ok` and this repair does not apply.
5. If the seed cannot be repaired: restore the seed VM from your backup, over the same VMID. Stage 3
   sets protection on the seed, and Proxmox refuses a restore over a protected VM
   (`unable to restore VM <vmid> - - protection mode enabled`), so the protection comes off first.

   **Choose the archive first: it must be newer than the last replacement of the seed credential.**
   **Replace the seed credential** makes a new token Secret on the seed, stores its token and deletes
   the older Secrets. An archive from before holds only the older Secret, whose token ProxCloud no
   longer stores: the restored seed answers the stored credential with `401`, **Apply this release**
   fails `seed_api_unreachable` after five refusals, and nothing makes a new credential on a seed
   that had become ready (stage 5 uses the bootstrap token only while no credential is stored, and
   that token expired 3 hours after the seed was built). `qmrestore --force` has by then replaced
   the disk of the old seed, and what is left is step 6. This is read from the code, not tried on a
   lab. So compare the archive's time (`pvesm list <backup store> --vmid <vmid>`) with the last
   `ROTATE_CREDENTIAL` entry of the installation in the audit log, whatever its outcome, and take
   only an archive that is newer. The audit log misses a rotation made on a `dev-` build of main from
   before pull request #288 (no release has that older behaviour): there the rotation is logged as
   `CREATE` on the installation, not as `ROTATE_CREDENTIAL`. On an installation that ran such a
   build, also compare the generation in `status.seed.tokenSecret`
   (`proxcloud-portal-token-g<n>`) with the one the installation had when the archive was made.
   The newest archives may hold the fault you restore for; when no
   archive is both newer than that entry and sound, do not restore over the seed: step 6 applies.

   As root on the seed's node:

   ```sh
   qm config <vmid> | grep -E '^(net0|protection):'    # keep the output: the MAC to compare with
   cp /etc/pve/firewall/<vmid>.fw /root/<vmid>.fw.before-restore
   qm shutdown <vmid>                                    # qm stop <vmid> when the guest does not answer: its disk is replaced
   qm set <vmid> --protection 0
   qmrestore <archive> <vmid> --force 1 --storage <boot store>
   qm config <vmid> | grep -E '^(net0|protection):'
   diff /root/<vmid>.fw.before-restore /etc/pve/firewall/<vmid>.fw \
     || cp /root/<vmid>.fw.before-restore /etc/pve/firewall/<vmid>.fw    # missing or changed: put the saved one back
   qm set <vmid> --protection 1                          # only when the config shows no "protection: 1"
   pvesh get /pools/proxcloud-seed                       # the seed VM must still be a member
   qm start <vmid>
   ```

   `<archive>` is the archive's file (`pvesm list <backup store> --vmid <vmid>` names the volume,
   `pvesm path <volume>` prints its path); `<boot store>` is the boot store of the settings.
   - **The same VMID, and never `--unique`.** The installation records the seed by its VMID, its
     firewall file is `<vmid>.fw`, and the seed's network configuration and address go with the MAC
     of `net0`. `--unique` gives `net0` a new MAC; another VMID is a VM ProxCloud does not know.
   - **Check before the start**: `net0` carries the same MAC as before, the config reads
     `protection: 1` (set it back if the archive did not carry it), and `/etc/pve/firewall/<vmid>.fw`
     is there with policy DROP and a rule for 6443. If the file is missing or differs from the copy
     saved before the restore, copy the saved one back
     (`cp /root/<vmid>.fw.before-restore /etc/pve/firewall/<vmid>.fw`) before `qm start`: without it
     the seed's API on 6443 is open to its network until an apply writes the rules again. An apply
     does not set the protection again (stage 3 sets it when it attaches the first-boot CD only).
     The VM must also still be a member of the seed pool (`proxcloud-seed`): the `NoAccess` rows
     that keep the portal token and the `csi@pve` tokens from the seed and from its backups hold
     through that membership. On the lab Proxmox kept it over `--force`; if it is gone, put the VM
     back (`pveum pool modify proxcloud-seed --vms <vmid>`, not run on a lab) before the start.
   - **One config line changes and is harmless**: `vmgenid`. Proxmox gives a restored VM a new
     generation id, so a `diff` of the whole config before and after shows that line and no other.
     k3s, ArgoCD and Cluster API came back with it.
   - Then wait until `curl -k https://<seed address>:6443/readyz` reads `401`, and press
     **Apply this release**.
   - **Times to expect**, from the lab (a 20 GiB disk on ZFS on slow disks, the 2.39 GiB zstd
     archive on NFS): `qm shutdown` 14 seconds, `qmrestore` 2 minutes 8 seconds, `401` 45 seconds
     after `qm start`; the seed's API was away 3 minutes 32 seconds in all. The installation's live
     view read all 14 components Synced and Healthy 41 seconds after the `401`, and the apply took
     6 seconds. `qmrestore` also prints the rescan of every other store of the node; return code 0
     is the signal.
   - **What keeps working**: the platform cluster's API and the tenant clusters' APIs answered
     throughout. A break-glass kubeconfig issued before the backup was made still works on the
     restored seed until its hour is over (the same service account and signing key).
   - **Afterwards** delete `/root/<vmid>.fw.before-restore`: nothing removes it. It holds no secret.

   **Run once on a lab (2026-11-17, main cb2f052)**: a healthy seed restored over itself from an
   archive made three minutes earlier (`vzdump --mode snapshot --compress zstd` by hand), with no
   credential rotation and no machine change in between. Every step went as written above. The
   restored VM kept its MAC and address, `protection: 1` (it came back from the archive, so the
   `qm set --protection 1` was not needed), its firewall file (Proxmox wrote it from the archive,
   equal to the saved copy, so the `cp` did not run) and its pool. The stored seed credential
   worked, and Cluster API found its state equal to the cluster and wrote nothing: the four
   Machines kept their resourceVersions, no machine was replaced, no VM was cloned or deleted. The
   platform cluster and a tenant cluster with three workers were not touched (no pod restarted
   there), and **Apply this release** then succeeded. Seen before the sequence existed: with the
   VM shut down and still protected, `qmrestore … --force 1` ended with the message above and
   changed nothing.

   **Not run**: an archive older than a credential rotation (the `401` path above is read from the
   code) or older than a machine change (Cluster API meeting machines it does not know, or missing
   ones it does); `qm stop` on a guest that does not answer; `--unique`; a boot store other than
   ZFS; an archive made by the scheduled backup job, with or without pruning.
6. Without a backup the seed cannot be brought back: an apply never rebuilds a ready seed, because a
   new one would know nothing of the cluster's machines. What is left is the path of a lost seed:
   delete the tenant clusters and databases you can from their projects, delete the seed VM in
   Proxmox yourself (`qm set <vmid> --protection 0`, `qm stop <vmid>`, `qm destroy <vmid>`), then
   **Remove managed services** with the option for a missing seed ([Remove](#remove)), and install
   again. That deletes the platform cluster's machines and volumes, and with them every tenant
   control plane and database still on it.

Reboot or shut down a seed through the guest (`qm reboot`, `qm shutdown`), not with `qm stop`, and
put the backup job in place before you need it: it is the only way back that keeps the platform
cluster.

### When a machine or a Proxmox node stops

A reboot of a Proxmox node stops the platform machines on it. They start again with the node when they have `onboot`
([below](#after-a-proxmox-node-reboots)), and what ran on them comes back after that. Plan a window for it.

Measured once each on a test site of three Proxmox nodes, themselves VMs, with one `system` machine, one `kamaji` machine and one
control plane machine:

| What happened | How long customers noticed it |
|---|---|
| All three nodes were powered on after a stop | After 2 minutes 34 seconds every cluster API, every database, the S3 gateway and the sandbox proxy answered |
| Two nodes restarted within three minutes | What ran on them was away for 335 seconds |

A physical server can need longer to start. Restart one node at a time, and the next one only when everything answers again.

| What stops | What stops with it, until it is back |
|---|---|
| The only Proxmox node of the platform | Everything on the platform: every customer cluster's API, every database, object storage and sandboxes, also those with several replicas |
| The only `kamaji` machine | The API of every customer cluster, also with three control plane replicas: they and all members of etcd are on it. Nodes and workloads of the clusters keep running when they are on another Proxmox node |
| The only `dbaas` machine | Every database, also with several instances |
| The only `system` machine | Object storage, access to sandboxes and functions, and the platform's operators: no database fails over and nothing can be created or changed. Customer APIs and databases on other machines are expected to go on, while a machine of another group [answers for their addresses](#which-machines-answer-for-the-addresses). Once a run has named `system` alone (`kamaji` and `dbaas` both autoscale), none does: no customer API and no database is reached |
| The only control plane machine | The platform cluster's API: nothing is created, changed, repaired or failed over. Customer APIs and databases went on answering while it was away for 65 seconds in a replacement (lab) |

**With several machines in a group**, when one of them stops. Measured on a test site of three Proxmox nodes, themselves VMs, under constant load.
Each machine lost its power without a warning and came back after two and a half to three minutes. Kubernetes takes 40 seconds or more to call a machine
lost, and that is most of each time:

| The machine that stops | What customers noticed |
|---|---|
| One of three `kamaji` machines, a cluster with three control plane replicas | For about a minute about one in three new connections to its API waited or failed, single ones for up to two and a half minutes. Clients that try again get through |
| The same, a cluster with one replica on another machine | 10 to 17 seconds, in which its load balancer address moves |
| One of three `dbaas` machines, a database of three instances whose primary ran on it | 66 to 74 seconds without writes, until another instance is the primary (two cuts, two databases) |
| The same, a database of one instance on it | Away until the machine is back, and up to 90 seconds more |
| The same, a database that had no primary on it | Up to 10 seconds, and again when the machine comes back: its load balancer address moves |
| One of two `system` machines | Object storage was away for 5 to 6 minutes when its pod ran there: each store is one pod, and Kubernetes waits five minutes before it moves it. Clusters and databases went on |
| The only control plane machine | Nothing. No request to a customer's API or database failed in the two and a half minutes |
| A whole Proxmox node, with the only control plane machine on it | Services with several replicas were away for 90 to 145 seconds: nothing fails over until the platform's API is back |

After the cuts every write that had been acknowledged was there: about 890,000 in databases and customer clusters, none missing, none changed.

- A cluster with three control plane replicas needs two members of etcd that run. One with a single replica on the machine that stopped is
  away until Kubernetes starts it on another machine. By default it waits five minutes before it does that.
- A PostgreSQL or FerretDB database with several instances on different machines fails over while the platform cluster's API answers.
  All control plane machines are on one Proxmox node: when that node stops and the primary was on it too, the database is away
  until the node is back. One with a single instance is away until its machine is back, when its volume is on that Proxmox node.
- The load balancer addresses that the machine answered for move to another one that answers. Open connections through it are cut.
- etcd needs two of its three members. Never stop two `kamaji` machines at the same time, and look first which members are where and that
  all three run: `kubectl -n kamaji-system get pods -o wide`. The loss of a machine with two members stops every customer API.

### After a Proxmox node reboots

Proxmox starts, at boot, only the VMs that have `onboot`. Up to v0.8.0 only the seed had it: after a
reboot of the node the platform cluster's machines stayed stopped until someone started them, and
with them every tenant control plane and database. This was seen on a production site on v0.8.0.

From v0.8.1 stage 7 of every install and of every **Apply this release** ends by setting `onboot`
on each VM of the platform that lacks it (the VMs of the pools `proxcloud-seed` and
`proxcloud-system` with the installation's tag), with the CAPI token, which holds
`VM.Config.Options` there. No chart and no BOM changes for it. A site installed on v0.8.0 gets it
at its first apply on v0.8.1; until then, and at any time, as root on the node:

```
qm set <vmid> --onboot 1
```

What this does not do, and what to do then:

- **A machine Cluster API replaced** (a changed node group, a rollout, a replaced worker) is a new
  VM without `onboot` until the next apply, when its node image template has none. The Check's
  `machines` row names every such VM. See "Start at boot from the template" below.
- **A stopped machine is not started by ProxCloud.** The `machines` row names it with its node;
  start it in Proxmox or with `qm start <vmid>`. Start the control plane machine before the
  others if you start them by hand.
- **No start order is set.** Proxmox takes `Sys.Modify` on `/` to change a VM's `startup` option,
  and the CAPI token does not hold it (the role is not widened for this). Without an order Proxmox
  starts the VMs one after another by VMID. To have the seed first, then the control plane, then
  the rest, as root: `qm set <vmid> --startup order=1` on the seed, `order=2` on the control
  plane machine, `order=3` on the others. A replaced machine loses it.
- **Tenant clusters' machines** are not touched by this: their VMs are made by the platform's
  CAPMOX in tenant pools. They take `onboot` from their node image template, and the provider sync
  sets it on the running workers that lack it (next paragraphs).

**Start at boot from the template.** From v0.9.0 a Kubernetes node image that **Template updates**
imports gets `onboot: 1` on the template itself. A Proxmox clone copies every option of its source
except the disks, MACs and snapshot fields it rewrites, and CAPMOX v0.9.2 has no field for `onboot`
and writes it nowhere (both read in code: `PVE/API2/Qemu.pm` on Proxmox VE 9.2, CAPMOX's
`internal/service/vmservice`). So every machine cloned from such a template has it from its first
boot: tenant workers, platform machines, and the replacement of either, with no call per VM. Stage
7's pass above stays as the backstop for machines made from older templates.

**Templates and workers from before v0.9.0.** A node image imported by v0.8.x has no `onboot`, and
neither has a worker cloned from it. The services sync (every 15 minutes; on demand
`POST /api/v1/admin/job/external-service/sync` on the operator API) closes both, per Proxmox
provider, with the portal's token and no new Proxmox privilege (`VM.Config.Options`, which its role
holds on `pc-templates` and on the tenant pools):

- **Node templates:** `onboot: 1` on every Kubernetes node template that a Template updates import
  of this portal for this provider still holds (the import's receipt: node, VM id, name and source
  digest), staged or published. Clones made after that have it. A **withdrawn** import (tag
  `pc-tu-withdrawn`) is neither read nor written: no new node group gets it. A cluster created on
  it before the withdraw keeps cloning from it (scale up, Replace, a health check's replacement),
  and such a worker has no `onboot` until the worker pass below sets it at the next sync.
- **Workers:** `onboot: 1` on every running worker VM of a tenant cluster of this portal that lacks
  it: a VM in a project's pool with the tag `pc-k8s-<cluster id>`, where that project has that
  cluster. A worker that is not running is left for a later sync, because CAPMOX still writes a new
  clone until its first start.

Both write only what lacks the option, so a sync that finds nothing to do writes nothing. A failed
write is logged (`imported templates start at boot and display`, `kubernetes workers start at boot`) and
tried again at the next sync. After an upgrade from v0.8.x, wait for one sync before a planned node
reboot, or check with `qm config <vmid> | grep onboot`.

What this does not cover:

- A template built by the installer's image pipeline (`images/build.py`), or any template no
  import receipt of this portal holds (the site's own, another portal's), is never written. To add
  it, as root on the node: `qm set <template vmid> --onboot 1`. Workers cloned from it are still
  covered by the sync's worker pass.
- Workers of a provider with `sharedWorkers` are not in a project's pool and are not written: they
  have `onboot` only from their template, or by `qm set <vmid> --onboot 1`.
- A portal whose scheduler is off runs no sync on its own: call the route above once after the
  upgrade. A sync of one project alone does not run these passes.
- A tenant worker that is stopped stays stopped until its node boots: nothing starts it.
- **Not tried on a lab:** that a clone made by CAPMOX carries the option, that Proxmox accepts
  `onboot` on a template, and that it skips a template when it starts the VMs of a booting node
  (it should: a template cannot be started). The template-updates smoke test sets `onboot: 0` on
  its own clone, as before.

Seen on a lab (2026-11-18, a platform installed by v0.8.0, then the build `dev-751a190` of main): the
`machines` row warned for the four machines without `onboot`, the apply set it with the CAPI token,
CAPMOX v0.9.2 had not taken it back 23 minutes later, and the row then read ok. Not verified on a
lab: a stopped machine, a machine the token cannot read, an install on this release from the start,
and a node reboot with `onboot` in place. The privileges (`VM.Config.Options` for `onboot`, and `Sys.Modify` on `/`
besides for `startup`) are read from Proxmox VE's API code (qemu-server, `PVE/API2/Qemu.pm`), and the seed's own `onboot` has been set with the same
token and role since the first install. That Proxmox starts VMs without a start order by VMID is from
its documentation as remembered, and was not checked in its code or on a node.

## 9. Limits on the Compose install

- **Block volumes for tenant Kubernetes clusters need the gateway listener.** They come through the CSI gateway
  ([managed-k8s.md](managed-k8s.md#9-how-a-cluster-lands-on-proxmox), "Turning block volumes on"). From v0.17.0
  `install --managed-services` asks for its address when it turns managed services on, and without a terminal takes
  this host's own address when that is private and port 8444 on it is free; a public address is never taken unasked,
  and `none` or `--no-cluster-gateway` leaves the listener off. Stage 10 then makes the Proxmox token, so the first
  tenant cluster has a default StorageClass. **A site that runs already** changes in nothing by the upgrade. Two steps turn it on:
  1. `./proxcloud-up.sh install --cluster-gateway <address>` on the portal's host (it restarts the API);
  2. **Turn on block volumes** on the Proxmox provider's page.
  Clusters made before get them one by one (**Enable block volumes** in the provider's cluster table, or by their
  owner). The Kubernetes provider is registered with `rwxGiB: 0`, so there is no NAS dataset.
- **The gateway's disks are reached by one token.** `Datastore.Allocate` opens every disk on a store, so the gateway's
  token can reach every disk on the stores of the customers' profiles, the platform's own machines included when a
  profile uses the platform's boot store. The gateway checks each call, and no cluster holds the token; a separate
  store for customers keeps the platform's disks out of its reach altogether.
- **Docker publishes the listener to everyone who can reach `<address>`.** A host firewall such as ufw may not cover a
  published port. What protects it is each cluster's credential; to admit the platform's nodes alone, add rules to
  Docker's own chain, with the ranges the Check's row `block-volumes` names (on a routed platform network the calls
  arrive from the Proxmox node's address), and make them permanent the way your distribution does. Keep
  `--ctdir ORIGINAL`: without it the `DROP` rule also matches the gateway's replies, and no node gets through:

  ```sh
  iptables -I DOCKER-USER -p tcp -m conntrack --ctorigdst <address> --ctorigdstport 8444 --ctdir ORIGINAL -j DROP
  iptables -I DOCKER-USER -p tcp -m conntrack --ctorigdst <address> --ctorigdstport 8444 --ctdir ORIGINAL -s <node range> -j RETURN   # one per range
  ```
- **The gateway listener.** `proxcloud-up.sh install --cluster-gateway <address>` (v0.11.0 or later)
  serves the listener of the clusters' controllers on `<address>:8444` only, with an ECDSA key and a
  self-signed certificate for the address that the API makes on its first start, in its own volume
  ([compose README](../deploy/compose/README.md#optional-features)). It also serves the clusters' load balancer
  controller (cluster chart 0.1.17, which the BOM of v0.11.0 pins for new tenant clusters; 0.1.19 from v0.11.1). A Kubernetes cluster gets
  one only with the listener on, the controller image the flag sets, and `config.cluster.loadBalancer` on the
  Kubernetes provider (a public network and a flavor; [managed-k8s.md](managed-k8s.md)). **A new route:** the platform
  cluster's nodes, on the platform network, must reach the portal host on `<address>:8444`; without it no controller
  reaches the gateway (its cluster page says it has not reported), and nothing else breaks.
- **Database backups only with object storage.** With `spec.objectStore` disabled the Databases provider is
  registered without a backup store (and with the egress fence on, `egressFence: true`). With it enabled the
  register stage writes `config.database.backup` with `platformManaged: true`: endpoint the internal store's
  in-cluster Service in the BOM's `objectstore-internal` namespace (`http://objectstore-internal-svc.<storeNamespace>.svc.cluster.local:9000`,
  derived from the BOM, not a hard-coded name), bucket `cnpg-backups` as the base name of every project's bucket,
  no project prefix, region `us-east-1`,
  path-style addressing, `storeNamespace` and `adminApiUrl` (`https://s3.<site>:9444`), with the internal store's
  admin credential sealed in the row secret (`secret.backupAdminAccessKey`/`backupAdminSecretKey`) — never in
  config, never in an API answer, never in a project namespace. There is no shared backup user or shared backup
  bucket (`cnpg-backup` is not created and does not reach any project namespace; `StoreRoots.Backup` is gone; a
  shared `cnpg-backups` bucket created by an earlier platform candidate is unused; an installer-registered provider
  is an operator store and keeps its own `cnpg-backups` bucket and `backups` prefix). Each project gets its own
  versioned bucket `cnpg-backups-<projectId>` and its own limited user `cnpg-backup-<projectId>`, created once per
  (project, provider) and re-asserted on every use: when a database needs a backup the portal calls
  `client.EnsureProjectBackupUser` with the stored key pair, so a store that lost the user (object storage off then
  on, or Remove then apply) matches the record, and a new secret is minted only when nothing is stored. The user
  cannot create or delete buckets; its policy allows only `s3:ListBucket` (no prefix condition: barman's HeadBucket
  is authorized as ListBucket and carries no prefix), `s3:GetBucketLocation`, `s3:ListBucketMultipartUploads` and
  `s3:ListBucketVersions` on `arn:aws:s3:::cnpg-backups-<projectId>`, the barman-cloud object actions on `.../*`, and denies bucket
  create/delete and bucket-configuration writes everywhere. Each database's backups land under `<databaseId>/` in
  the project's bucket. The key pair is stored sealed per project in
  `dbaasBackupCredential` and written only into that project's per-database backup Secret. The egress fence allows
  that one store endpoint (the store namespace on 9000) and the CNPG barman-cloud plugin server (`cnpg-system`,
  9090/TCP; the CNPG-I lifecycle endpoint the operator calls — the instance-side sidecar uploads from the database
  pod directly, so this rule is kept until the lab drill traces the path end to end), and the internal store's
  ingress fence admits the `proxcloud.io/platform-role: dbaas` namespaces;
  nothing else widens. The barman-cloud plugin is a BOM component (`barman-cloud`, plugin-barman-cloud in
  `cnpg-system`) and the BOM (`deploy/platform/platform-bom.yaml`) pins the database chart; from chart 0.5.3 on its path-style
  base restore needs the plugin at v0.15.1 or later (plugin chart 0.9.0 brings v0.16.0). A provider row's `config.database.backup.platformManaged` is honored
  only when the row also carries `config.platformInstallationId`; raw JSON on an operator row cannot opt in. Adopting a row follows the body: new
  admin keys are sealed, and a body without `config.database.backup` (object storage off, or before the credential
  exists) clears the stored block and its secret keys. The Check for an egress fence beside an operator-configured
  store is the note `configNotes` on the provider row (`Validate` still refuses the combination when the provider
  is built; the platform-managed store is admitted).
- **Database replicas.** PostgreSQL 17 and 18, with one instance or three on every site. The run writes where they go
  (`config.database.scheduling`), from the `dbaas` group: with three or more Proxmox nodes each instance is on a node of its
  own; with fewer each is on a machine of its own while one is free, and from database chart 0.6.2 instances can share
  one ([what that does not survive](managed-dbaas.md#several-instances-on-a-small-site)).
- **No node image for tenants until it is published.** The install imports the node image and does
  not publish it, so the Kubernetes provider is registered with no version until the ready card's
  button, or you in Template updates, published it
  ([what a tenant can use](#what-a-tenant-can-use-after-the-install)). Until then every cluster
  create is refused with a `400` that says so
  (`this provider offers no Kubernetes version yet`), before anything is reserved or a token is made,
  and an upgrade of an existing cluster is refused the same way (`version is not offered by this
  provider`).
- **Tenant clusters need a default zone without DHCP** on the Proxmox provider (EVPN, VLAN, or a
  `simple` zone made without it: `"dhcp": false` in the zone's config, or made by hand). On a
  default zone with DHCP (a `simple` zone that ProxCloud created by its default) the Check warns
  (`tenant-network`), the install still registers and publishes the Kubernetes provider, and a
  cluster create on that zone's networks is refused with a `400`, unless the provider uses shared
  workers (`cluster.shared`) ([Prerequisites](#2-prerequisites)).
- **A database takes at least one whole CPU.** `cpu` is a whole number from 1 up to the provider's
  limit (32 unless the provider sets another), and the default `dbaas` machine has 2 cores with a little requested by the
  platform's own pods, so it holds one database of the smallest size. Give the `dbaas` group more
  cores or machines for more.
- **The API container must route to the platform network** (the seed and the API address, 6443).
  Nothing checks this before stage 4.
- **One host.** The job and its state live in the one API container and its PostgreSQL. While the
  host is down, tenant clusters and databases keep running; nothing reconciles the platform's
  record.

The page shows the first two and the single shared cluster under **What this release does not do**.

## 10. Security boundaries

In short; the full account is in [proxmox-permissions.md](proxmox-permissions.md#managed-services)
and ADR 0009, A2 and A8.

- The portal token holds `NoAccess` on `proxcloud-system` and `proxcloud-seed`: with its own token
  ProxCloud cannot read or change the configuration of a platform VM. This fences the VM, not its
  disks: when the import store is also the boot store, the portal token holds `Datastore.Allocate`
  there (`PVEDatastoreAdmin`) and can reach every platform disk on it, the seed's included. The API
  therefore refuses settings whose import store is the boot store (the `spec` check and stage 1
  repeat the rule). It compares the two names in the settings only: it does not read the portal
  token's rows on the boot store, so a `PVEDatastoreAdmin` row already there (written for a
  provider whose `importStorage` was or is the boot store) is not caught and stays until it is
  removed by hand
  ([step 2](#when-the-providers-import-store-is-the-boot-store)).
- The job uses the CAPI token for the platform VMs. That token holds `ProxCloudCAPI` on `/` (that
  path only), on `/nodes`, on `/sdn/zones` (`SDN.Use` on every zone and vnet, tenant ones included),
  on those two pools and on the boot store; `PVETemplateUser` on `pc-templates`; and
  `PVEDatastoreAdmin` on the ISO store, which reaches every volume on it.
- The preflight reads, with each of the two tokens, that it holds nothing on `/pool`, `/storage` and
  `/vms` as a whole (`token-scope`), that the CAPI token sees one ISO store (`iso-store-visibility`)
  and that the CSI token holds nothing on the seed's pool (`pool-fence`). It does not compare the
  tokens' rows one by one with the script's: a row on a single tenant pool, on a single store that
  takes no ISOs, or on another path (`/access`, `/mapping`, `/sdn` outside the zones) is not reported.
  `pveum acl list` on a node shows them all.
- The seed's API is behind its VM firewall (the API sources only) and the datacenter isolation rules
  (tenant networks cannot reach the seed, the API address or the node range). ProxCloud talks to it
  only over TLS pinned to the CA it made for that seed.
- Tenant control planes run in `pc-*` namespaces placed on the `kamaji` group, tenant databases in
  `pc-db-*` namespaces on the `dbaas` group, by the namespace annotations of the
  `PodNodeSelector` and `PodTolerationRestriction` admission plugins. Database pods reach only their
  own namespace, DNS and the API server.
- Both ArgoCDs have their `default` project locked; the seed's project may source only the BOM's
  chart repositories.
- The platform cluster's ArgoCD has an address only when the settings name one
  (`spec.access.argocd`), and then for the named operator networks only, by
  `loadBalancerSourceRanges` on a MetalLB Service in the pool tenants reach. Its `admin` is in effect
  cluster-admin on the cluster that hosts every tenant control plane; the password is ArgoCD's
  initial secret and nothing rotates it. Where tenant traffic leaves under a node's address, an
  operator network that contains that address admits every tenant to the login page (the Check row
  `argocd-access` warns). That the source ranges are enforced on the platform cluster was seen on a
  lab for a layout without SNAT only. The seed's ArgoCD never has an address
  ([An address for the platform cluster's ArgoCD](#an-address-for-the-platform-clusters-argocd)).
- The portal token creates and deletes API tokens for `capmox@pve` and `csi@pve` only
  (`ProxCloudKubeToken`, `User.Modify` on `/access/groups/proxcloud-kube`). A site set up before
  that group holds the grant on `/access/groups`, where the lab measured that the portal token can
  create a token for `root@pam` (2026-11-16, PVE 9.2.26); the `mint-scope` check fails there until
  the script has run again
  ([the mint grant](proxmox-permissions.md#the-mint-grant-in-m1)). The nodes need
  `libpve-access-control` 9.2.1 or later: before it the same grant also allowed a token without
  privilege separation for those two users, and a new secret for their existing tokens.
- The portal token holds no `Permissions.Modify` on `/pool`: it writes a cluster token's row on a
  tenant pool with its own `ProxCloudPlatform` rights, cannot write on `/pool` itself or on the
  platform pools, and cannot hand out a privilege it lacks. A site set up before 2026-11-16 holds
  `ProxCloudKubeMint` on `/pool` until the script has run again (`mint-scope`).
- **Accepted for this milestone, not closed:** `ProxCloudKubeMint` (`Permissions.Modify` on
  `/storage`, `/sdn/zones` and `/nodes`, and on the import store's own path) lets a stolen portal
  token grant any role on those paths, to itself or to any other user or token, which reaches
  the seed's disk through the boot store; with `ProxCloudKubeToken` it can delete or expire
  the tokens of those two users and disable the users; the CSI token's
  `Datastore.Allocate` on the boot store reaches every disk on it, the seed's included, and so does
  the portal token's when it holds `PVEDatastoreAdmin` on the boot store (the settings may not name
  the boot store as the import store; a row made for the provider's `importStorage` is not read); the providers' service account
  reads every Secret on the cluster, the CSI token's among them; CAPMOX and proxmox-csi reach the
  Proxmox API without verifying its certificate; ArgoCD pulls charts by version, and their digests
  are compared in CI, not at pull time.

## Upgrade between BOMs

One upgrade has run on a lab (2026-11-19, from the BOM of 0.8.0 to that of the candidate
`v0.9.0-rc.1`, on a platform without a tenant cluster or a database): one run of 72.8 seconds,
no machine replaced, no pod restarted. On the candidate `v0.9.0-rc.2` the same lab saw the answer
`409 bom_installed` and the plan that lists and blocks a control plane that does not fit. One
upgrade has run on a production site (2026-11-19: a single-node site with one tenant cluster and
one database, 0.8.0 to 0.9.0): one run of 68.6 seconds, nothing rolled, no tenant request failed
in 149 looks. A third ran on the lab on 2026-11-20, from the BOM of 0.9.1 to that of the candidate
`v0.10.0-rc.1`, with one tenant server and no tenant cluster or database: four changes, one run of
22.8 seconds, no machine replaced, no VM restarted.

The upgrade from 0.16.1 to builds of 0.17 ran twenty-two times to the end on test sites of three Proxmox nodes, themselves VMs, under constant
load (about 40 streams of requests and writes). It then ran nine times on CI's images of the commit of the candidate `v0.17.0-rc.1`, two of
them interrupted on purpose at many steps (the API killed, the run cancelled) and one with an older portal database put back, all to the end,
and twenty-one times on the published images of that candidate, six of them interrupted in the same way and four with an older portal database put back, again all to the end.
Before the tag of `v0.17.0` it ran twice more, on CI's images of the release commit, both to the end, and later on five more sites. No machine was replaced. What customers noticed is in
[What stops, and for how long](#what-stops-and-for-how-long). Where this section does not name a run, it says what
the code and its tests do; [the lab tests it still owes](#what-the-upgrade-still-owes-a-lab) are
listed at its end.

A ProxCloud upgrade does not change an installed platform. The platform stays on the BOM that
installed it, and **Apply this release** keeps running with that BOM. Moving the platform to the BOM
of the ProxCloud release that now runs is a separate run, an **upgrade**, which the operator starts.

### What stops, and for how long

Step 4 shows this for your platform before the upgrade starts: a table **What customers notice**, one line for each service,
and under it the customers' clusters and databases that have one replica, by name and project. By API the table is
`upgrade.effects` of the plan.

**This release, from 0.16.x.** No machine is replaced. The column Measured holds what the [upgrades on test sites](#upgrade-between-boms) showed
where the `kamaji` machines had processor time to spare, unless it names a test cluster.

| Service | One replica | Several replicas | Measured |
|---|---|---|---|
| Kubernetes API, three members of etcd | No interruption expected while the `kamaji` machines have processor time to spare (below). An open connection is closed once. No load balancer address moves | The same | No request on a new connection failed, with one replica and with three. Before that, on a test cluster of one machine: 0 of 6,040 with one API server, 0 of 33,186 with three ([table](#three-members-of-etcd)) |
| Kubernetes API, a site that keeps one member of etcd | About 10 to 16 seconds, for some clusters minutes | Such a site can have none | 9.2 seconds when etcd started again at once, 16.2 when it was away for 5 seconds, 42 when it was away for 20 (test cluster, once each) |
| PostgreSQL and FerretDB, with and without backups | No interruption: no database restarts | The same | PostgreSQL, one instance and three: no write on a new connection failed. With backups on: the same on a test cluster ([details](#a-database-operator-move)) |
| Nodes, workloads and load balancers of customer clusters; servers | Not touched | – | – |
| `kubectl logs`, `exec` and webhooks of a cluster with one node | Some seconds, while its konnectivity agent is replaced | – | Webhooks: 1 to 3 seconds, twice |
| Metrics API of a cluster (`kubectl top`, HorizontalPodAutoscaler) | Some seconds, while its API servers are replaced | The same | Up to 30 seconds with one replica, 8 to 29 seconds with three |
| Object storage | The gateway's two pods are replaced one after the other. New requests can fail for some seconds. An upload or a download still open 30 seconds later is cut | – | New requests: 1.8 to 4.6 seconds in the runs before the candidate, 3 to 13 in those of the candidate and 4 and 17 in the two to 0.17.0, which count sites short of processor time too. One open upload was cut |
| Sandboxes and functions | Running ones stay. A connection still open two minutes after its `sandbox-proxy` was replaced is cut. On the platform cluster DNS lookups fail on a machine while Cilium restarts there | – | In twenty-one upgrades no new request to a sandbox failed, and the running sandbox went on. Functions: not measured |
| The portal and its API, in the portal's own upgrade before | No customer service goes through it | – | 2.5 to 3.8 seconds away (Compose, one machine, five replacements) |

The whole upgrade took about 15 minutes there. Afterwards none of about 4,800,000
written records was missing or changed, those of the sites below included, and none of 70,000 objects. In the nine upgrades to the
candidate it was none of about 3,548,000 records, and in the twenty-one on its published images none of about 4,396,000.
In the two upgrades to 0.17.0 before its tag it was none of about 484,000, and in two complete rounds on the five later sites none of 426,906. In these two rounds the
customers' Kubernetes APIs and databases had no gap of a second or more, the metrics API was away for up to 2 minutes 27 seconds with
three replicas, and object storage for 11 seconds.

**Look at the processor use of the `kamaji` machines before you start.** On test sites where they had 2 cores at 2.0 GHz and used about 70
percent of them in normal work, the upgrade took 20 to 45 minutes and customers noticed more. In three of thirteen upgrades about a third to all of the new
requests to customer APIs with one replica failed or waited for 24 to 40 seconds, once, while Cilium restarted on the machine. With three replicas
a few failed for up to 17 seconds in two of them, on the slowest site, when all three still ran on one machine. The metrics API was away for 1.5 to 5 minutes with three
replicas and for 12 to 28 seconds with one, webhooks of a cluster with one worker for up to 10 seconds, object storage for 3 to 16 seconds. No
database write failed and no record was lost. In the nine upgrades to the candidate, which these numbers do not count, three such sites
noticed something: on two the API with one replica was away for 26 and 28.5 seconds while Cilium restarted, on one of these a few requests
to the API with three replicas failed for up to 13.5 seconds, and on the third one write to an API with three replicas got a `500`.
In the twenty-one on the published images two such sites noticed more: with one replica the API was away for 27 and 79 seconds, and on the second of them about
a third of the new requests to the API with three replicas failed for 24 seconds. The metrics API of a cluster with three replicas was away for up to five and a half minutes.
In one of the two upgrades to 0.17.0, on such a site, new requests to the API with one replica failed on and off for 34 seconds.
A machine whose cores were all in use before the upgrade did not recover by itself: clusters with one replica were away for 5 to 8 minutes, and one run failed with `2 of 3 new pods are Ready` and finished on **Retry** once the load was less. When the
use is high, lower the load, or give the group more cores or machines in the [apply before the upgrade](#how-to-upgrade).

**0.17.1, from 0.17.0.** No machine and no customer API server is replaced, and neither etcd nor a database restarts, so no interruption
is expected. [Two controllers](#two-controllers-that-restart-once) restart. Nine platforms on test sites moved under load, all to the end: in
the first seven and in the one on the images of the release commit no request of a customer failed. Of 386,299 records in the seven, 44,491 in the eighth
and 28,066 in the one on those images none was missing or changed.

**A release with a newer Kubernetes or node image** replaces every machine. This one does not; an upgrade to 0.10.1 did:

| Service | A one-node site | A lab of three nodes, one machine in each group |
|---|---|---|
| Kubernetes API, one `kamaji` machine | 104 seconds | 6 minutes 54 seconds |
| A database of one instance | 75 seconds | 4 minutes 8 seconds |

With several replicas on several machines it was not measured.

**What a customer or you start on one service.** These restarts are not part of the platform upgrade:

| Action | One replica | Several replicas |
|---|---|---|
| Restart of a PostgreSQL or FerretDB database ([details](managed-dbaas.md#planned-restarts)); a new size, or a parameter that needs a restart, restarts it too | 24 seconds (test cluster) | No writes for 4 to 9 seconds, up to 14 with backups (test cluster). This is the switchover: a database has it when it had several instances at this upgrade, or gets them after it ([the exception](managed-dbaas.md#several-instances-on-a-small-site)). Without it 19 seconds or more |
| Turning backups on | 20 to 31 seconds, 48 the first time on a machine | The primary restarts in place, as with one instance |
| Platform update, `SET_HA` or a new Kubernetes version of a customer cluster | Requests to the API can fail for some seconds | The same. In a test 33 of 5,007 failed; none of 5,025 when the old API servers had `--shutdown-delay-duration` already. `SET_HA`, from one replica to three under load on a test site: none failed |

#### Two controllers that restart once

The first upgrade or apply with a 0.17.1 portal restarts the Cluster API provider for Proxmox, on the seed (stage 7) and on the
platform cluster (stage 9), and the one for Kamaji (stage 9): it raises [their memory limit](#what-each-controller-may-use). **Apply this release**
does it too, and shows no row for it. Customers' clusters, databases and servers go on running. For some seconds no machine of a cluster is made or
deleted. A machine that is being cloned at that moment can end up "ready" while its VM is stopped and not set up. So start when no cluster is
being made or gets more nodes, an [autoscaled](#node-autoscaling) one included. Afterwards look for a machine whose node does not join, and delete that
Machine: Cluster API makes it again. Not measured on a site.

#### How to upgrade

1. Back up the seed VM and the portal database, and check that the databases have recent backups
   ([Before you start](#before-you-start)).
2. Upgrade the portal when no server, image or load balancer is being made. Do this before the next step: a portal of 0.16 does not wait
   until resized machines are replaced (#1199). Then go on with the platform soon: until it is
   upgraded a PostgreSQL or FerretDB database with clients connected is away for over three minutes when it restarts.
3. Change the machines now, in **one** apply on the installed release, at a quiet hour:
   - the [memory of the control plane](#memory-of-the-control-plane), when it is under 6 GiB: the upgrade is refused until it has that;
   - the `kamaji` machines, when customers are to get high availability and the group has fewer than three
     ([why before](#how-to-become-highly-available)), or when the plan says that three members of etcd do not fit. Each new
     machine can [disturb every address](#which-machines-answer-for-the-addresses) for some seconds;
   - the `kamaji` machines, when they are short of processor. The Check says so in its row `kamaji-cpu`, and the plan in the line
     **Kubernetes clusters** of **What customers notice**, when one of them used more than half of its cores in the last hour. Neither
     blocks the upgrade, and neither knows the other hours: look in Proxmox at the CPU usage of the VMs `pc-platform-kamaji-…` over a day.
     When etcd [grows to three members](#three-members-of-etcd), the upgrade replaces the API servers of one
     customer cluster after the other, and each has its old and its new ones side by side for some minutes. A site that keeps one
     member has no such replacement. When a machine uses more than about half of its cores in normal work, give the group more
     machines or more cores. More machines are better: more cores [replace the ones that run](#three-members-of-etcd). On slow
     processors (2.0 GHz) 2 cores carried five API servers under load only at the limit, and then not the new ones beside them: API
     servers restarted in a loop, and a cluster with one replica was away for 5 to 8 minutes. Cluster chart 0.2.1 gives API servers
     more time; an existing customer cluster has it only after its own platform update. They still
     [request no CPU](managed-k8s.md#cpu-of-a-hosted-control-plane), so a busy machine makes them slow first.

   Save, press **Apply this release** and wait until it is done. It stays on the installed release. Tell your customers before:
   [what they notice](#memory-of-the-control-plane). Leave the machines as they are in the upgrade itself: with a change of
   their size or their nodes that is saved and not applied the plan refuses the upgrade (`unexpected_rollout`).
4. Open step 4. Read **What customers notice** and make room where the plan asks for it (`controlPlane.memory`, `etcd.members`). Tell the customers of each
   line that says so.
5. Start the upgrade. Make no networks and no clusters meanwhile, and give no cluster more nodes ([why](#two-controllers-that-restart-once)).
6. When the run stops, press **Retry** soon: clusters that wait for their turn serve, but cannot be changed or deleted.
7. Afterwards tell the owners of services with one replica that they can have several (below).

#### Memory of the control plane

A control plane machine of the platform cluster needs **6 GiB** of memory for an upgrade that moves a chart on the platform
cluster. Until it has that, the plan shows the row `controlPlane.memory` and the upgrade does not start
(`409 upgrade_refused`).

**Why.** While Cilium moves, its agents and its operator list everything again and CRDs change. On two test sites of three nested
nodes, with one control plane machine of 2 cores and 4 GiB, the API server grew from about 1.3 GB to 1.86 GB for about a
minute; such a machine has 3.4 GB to use. One site got through with little memory to spare. On the other the machine read its own programs from
the disk again and again, 550 MB each second for more than ten minutes, with no end: the platform cluster's API was away, and every customer
API behind it.

**What to do.** [Upgrade the portal first](#how-to-upgrade). Then set the memory of the control plane to 6 GiB or more in step 1, save, and
press **Apply this release**. The apply stays on the installed release and is not refused. It replaces the machines, because a machine is
made with its size:

- **One control plane machine:** a second one joins, then the old one is removed. The platform's own API is away for about a minute
  (57 and 65 seconds in two replacements on a lab): nothing is created, changed or failed over then. Customers' clusters and databases keep running.
- **Three:** they are replaced one after the other. Measured once, after the upgrade: about 9 minutes for the three, and customers noticed some
  seconds ([figures](#machine-changes-after-the-upgrade)). The other two are expected to keep the
  platform's own API; no figure for it was recorded.

**What customers notice of this apply.** Measured on test sites with a 0.17 portal, for one apply that gave the one control plane machine
6 GiB in place of 4 and the group `kamaji` three machines in place of one. It took no longer when the same apply also made three control plane
machines and two `system` machines. Each happened once:

| Service | Away |
|---|---|
| Customer APIs and databases: open connections were cut, new ones refused | About 3 to 12 seconds, once up to 21 |
| Object storage and sandboxes | Object storage up to 10 seconds, sandboxes 2.5 to 18 seconds. Running sandboxes went on |
| Webhooks and the metrics API of customer clusters | 20 to 63 seconds |

What customers notice of the platform upgrade after it is in [What stops, and for how long](#what-stops-and-for-how-long).

The Proxmox node needs memory for one machine more of the new size meanwhile. Without it the apply ends with `machine_failed` and the
old machine goes on running.

**What counts** is the smaller of the settings and the machines that run, read from the seed: memory that is saved and not applied
is not enough, because an upgrade that keeps the machines gives none another size (it would stop in stage 7 with `unexpected_rollout`). Memory
that is lowered in the settings and not applied is set back and saved, without an apply. When the seed does not answer the
settings count. An upgrade that has started goes on, whatever the memory: it takes no other size until it is done. The move to a
newer release in the place of an unfinished upgrade is a new start and is refused.

#### Machine changes after the upgrade

Measured once each on test sites, on the images of the candidate `v0.17.0-rc.1`, under load:

| Change | How long | What customers noticed |
|---|---|---|
| A second `system` machine, the first change of machines after the upgrade | About 3.5 minutes | Open connections were cut once. No new request to a customer API failed. One database write on a new connection was reset. Webhooks and the metrics API of a cluster with three replicas were away for 21 seconds |
| Three control plane machines replaced one by one, for more memory, on the highly available layout | About 9 minutes | Object storage was away for 38 seconds. The API with one replica refused for 2 seconds, two requests to the API with three replicas timed out within 10 seconds, and a few writes to both got a `500` for about 7 seconds. Databases: nothing. Webhooks and the metrics API were away for about 20 seconds |
| Autoscaling turned on for `dbaas` | About a minute | Open connections were cut once. Webhooks and the metrics API of a cluster with one replica were away for 21 seconds |

Make such a change at a quiet hour.

#### How to become highly available

A service survives a restart of one machine only when both parts hold: it has several replicas, and the platform has several
machines for them. **The machines come first**, before the upgrade that grows etcd and before a service gets more replicas: what
runs already does not move to a machine that is added later.

- **A customer's cluster:** its owner presses **Turn on high availability** (`SET_HA`), and there is no way back
  ([managed-k8s.md](managed-k8s.md#high-availability-of-the-control-plane)). It needs three members of etcd, which this
  upgrade makes, on more than one machine: while all three are on one the portal does not offer it.
- **A customer's database:** its owner chooses three instances under **Scale replicas** (`SCALE_REPLICAS`,
  [managed-dbaas.md](managed-dbaas.md#several-instances-on-a-small-site)). After the upgrade that also moves a PostgreSQL or FerretDB
  database to the current database chart, which gives it the switchover. One with backups on a store that you configured
  yourself keeps its chart: move it with `bump-chart` before.
- **The platform**, in the one apply after the portal's upgrade and before the platform's, not together with it:
  - three `kamaji` machines and three `dbaas` machines, each on a Proxmox node of its own. With two `kamaji` machines one of them holds
    two of the three etcd members, and without it every customer API stops;
  - two or more `system` machines. After the upgrade they alone answer for the load balancer addresses from the first change of
    other machines on ([how](#which-machines-answer-for-the-addresses));
  - three control plane machines. They are all on one Proxmox node
    ([why](#presets-and-the-control-plane-count)), so they cover the loss of a machine and not of that node.
- **Not available with several replicas:** each object store is one pod, and a sandbox runs on one machine.

**When etcd grew before the machines came**, its members stay together: each volume is on the Proxmox node its member started on. The same
holds for the instances of a database, and the API servers of a cluster stay until something replaces them. Look where they are:

```bash
kubectl -n kamaji-system get pods -o wide -l app.kubernetes.io/name=kamaji-etcd   # the members
kubectl get pods -A -o wide -l kamaji.clastix.io/name                             # the API servers
```

What can be done, read from the code and not tried:

- **etcd, new machines on the same Proxmox node:** when all three members run, delete the pod of one member
  (`kubectl -n kamaji-system delete pod kamaji-etcd-2`). It starts on a machine without a member where there is room. Take the next one only
  when all three run again. Then press **Apply this release**: the run records where the members are, and the portal offers high availability.
- **etcd, new machines on another Proxmox node:** this release has no way to move a member there when the boot store is local to each node.
  High availability of clusters is not offered while all members are on one machine.
- **A cluster with three API servers:** delete its API server pods one at a time, the next one when all three are Ready. Connections to that one are cut.
- **A PostgreSQL or FerretDB database with several instances:** its owner scales it to one instance and back to three. The new ones go to other
  machines where possible. Until they are ready it has one instance.

What a restart or a loss of a machine stops is in [When a machine or a Proxmox node stops](#when-a-machine-or-a-proxmox-node-stops).

### What this release moves, and what it refuses

The plan in step 4 (`GET …/plan`, `upgrade`) compares the installed BOM with this release's and
lists every difference. The upgrade is allowed when every difference is one of these:

| Entry | Kind | What the run does |
|---|---|---|
| `release` | record only | Nothing is synced. The record and the label `proxcloud.io/bom-release` of the platform's objects name the new release. Whatever else the plan holds, stages 7 and 9 raise the memory limit of the Cluster API providers for Proxmox and for Kamaji to 512 MiB where it is lower, which [restarts them once](#two-controllers-that-restart-once) |
| `tenantCharts.kubernetes`, `tenantCharts.database` | record only | Stage 10 writes the chart on the two providers. New tenant clusters and databases get it; an existing one keeps its chart until its own chart upgrade. Adding instances to a PostgreSQL or FerretDB database, or turning its backups on, can move it to this chart too ([managed-dbaas.md](managed-dbaas.md#chart-pin--platform-update)) |
| seed `capi`, platform cluster `capi-tenant` (chart `proxcloud-platform`) | chart | The Application moves to the new chart version. ArgoCD syncs, and runs the clusterctl hook again, only when the new chart renders an object differently; the hook then finds every provider at its version and changes nothing |
| platform cluster `platform` (chart `proxcloud-platform`) | chart | The Application moves to the new chart version. ArgoCD syncs what the new chart renders differently of provider RBAC, tenant AppProjects and the MetalLB pool. To 0.1.5 (the 0.17.0 BOM) it renders the same objects: the machines that answer for the load balancer addresses are named by a later run ([Which machines answer for the addresses](#which-machines-answer-for-the-addresses)) |
| seed `pc-platform` (chart `proxmox-kamaji-cluster`) | chart | The Application moves to the new chart version. ArgoCD syncs the Cluster API objects of the platform cluster that the new chart renders differently, after the check that no machine is replaced (below). On a move that replaces machines it moves with the first step of the roll. The 0.12.0 BOM moves it from 0.1.16 to 0.1.19, which renders the same objects for a platform without a sandbox group; the 0.17.0 BOM to 0.2.1, which renders the same objects for a platform without a group that [autoscales](#node-autoscaling) |
| platform cluster `barman-cloud` (chart `plugin-barman-cloud`, in `cnpg`'s namespace), new in the 0.16.0 BOM | added | The CloudNativePG backup plugin joins `cnpg`'s namespace with its `barmancloud.cnpg.io` CRDs and its controller. It starts no engine pod and no database restarts; no machine is replaced ([Optional stateful components](#optional-stateful-components-feature-selection-and-the-delete-data-approval) and [managed-object-storage.md](managed-object-storage.md)) |
| platform cluster `objectstore`, `objectstore-internal` (chart `rustfs`, feature `objectstore`) and `services-gateway` (chart `proxcloud-services-gateway`), new in the 0.16.0 BOM | added | Nothing, on a platform whose settings hold no enabled `spec.objectStore`: the components are rendered only for that setting (`BOM.For`), and the record does not list them. With an enabled store block a move that replaces no machine applies them ([Optional stateful components](#optional-stateful-components-feature-selection-and-the-delete-data-approval)). Every other addition is refused |
| platform cluster `mariadb-operator` (chart `mariadb-operator`, feature `db-mariadb`), new in the 0.17.0 BOM | added | Nothing, on a platform whose settings do not name `mariadb` in `spec.databases.engines`, which no platform of an earlier BOM can: the save asks for the upgrade first ([Database engines beyond PostgreSQL](#database-engines-beyond-postgresql)) |
| platform cluster `sandbox` (chart `proxcloud-sandbox`), new in the 0.12.0 BOM | added | Nothing, on a platform whose settings hold no `spec.sandbox` with `shared`: the component is rendered only for those settings, and the record does not list it. It is one of the components a move may add: a chart marked `feature` of our own or with feature `objectstore`, the `services-gateway`, `barman-cloud`, or a third-party operator chart marked `feature` and on the move allow-list ([Third-party chart moves](#third-party-chart-moves)); every other addition and every removal is refused. With `shared` in the settings and not built yet, a move that replaces no machine builds the group in the same run ([Sandboxes on the platform](#sandboxes-on-the-platform)) |
| `kubernetes.version` (the same, a newer patch or exactly one minor up), `kubernetes.nodeImage`, and `images.kubeVip` together with a new node image, when the target's cluster chart is 0.1.15 or newer and the installation uses the BOM's node image | machines | Cluster API replaces every machine of the platform cluster, ordered by the run ([The platform cluster's machines](#the-platform-clusters-machines)). The plan then begins with the line that there is no way back and has one row `roll/<unit>` per unit with what stops meanwhile, and one row `roll-vm/<unit>` of kind `site` with what is made and deleted on Proxmox |
| seed and platform cluster `cert-manager` (chart `cert-manager` of the chart mirror), in an upgrade with no `seed.k3s` and no `machines` row | chart | The Application moves to the new chart version in the component's wave (1 on both clusters). ArgoCD applies the CRDs in place (the chart renders them with `crds.enabled: true`; `v1` stays the only version) and removes what the new chart no longer renders. The controller, cainjector and webhook Deployments roll together, each keeping its old pod until the new one is Ready. The wave waits for the Application to be Synced and Healthy and for its sync to have Succeeded, which includes the chart's `startupapicheck` Job (a dry-run Certificate against the webhook). Certificates and their Secrets stay. No machine is replaced, nothing is written on Proxmox and no seed backup is asked for. See [A cert-manager move](#a-cert-manager-move) |
| platform cluster allow-listed third-party charts (`cilium`, `cnpg`, `barman-cloud`, `kamaji-crds`, `kamaji`, `kamaji-etcd`, `proxmox-csi`, `mariadb-operator`), in an upgrade with no `seed.k3s` and no `machines` row | chart | The Application moves to the new chart version in the component's wave (see `thirdPartyMoves` in `internal/platformlife/plan.go`). The chart's own rollout replaces the pods it changed; values change only by the pair's sanctioned delta (`thirdPartyDeltas`), and the installed version must be in the target entry's `upgradeFrom`. A move of `cnpg` restarts no tenant database, one of `barman-cloud` would restart those with backups (no release makes it), and one of `kamaji-etcd` replaces its three members one at a time (with one member the API of every tenant cluster stops until it is back). No machine is replaced, nothing is written on Proxmox and no seed backup is asked for. See [Third-party chart moves](#third-party-chart-moves) |
| `images.capmox`, new in the 0.16.0 BOM | provider image | The image the Cluster API provider for Proxmox (CAPMOX) runs at the version `capi.*.infrastructure` names, v0.9.2: that version built with go-proxmox v0.12.0 ([The provider image](#the-provider-image)). The run sets it on the Deployment `capmox-system/capmox-controller-manager` of the seed at the start of stage 7 and of the platform cluster in stage 9, and goes on when the new pod is available. No pod of a tenant restarts, no machine is replaced and no VM is touched. The row is in the plan from every BOM before 0.16.0-rc.1, none of which names one, next to whatever else the move has |
| `images.clusterctl` | provider image | The clusterctl hook Job of the chart `proxcloud-platform` runs with the new image the next time ArgoCD runs it. The image carries the provider manifests at the versions of `capi.*`, which an upgrade never changes, so the hook finds every provider at its version and installs nothing. No provider pod restarts for it |
| `seed.k3s`, to a version that is newer by a patch, by a k3s build (`+k3s2` after `+k3s1`) or by exactly one minor | seed | Stage 5a replaces the k3s binary on the running seed VM and restarts k3s ([The seed's k3s](#the-seeds-k3s)). With it the plan lists four rows of kind `site`, what the stage writes on the seed: the Job, the etcd snapshot, the k3s config drop-in without leader election and the binary (its row gives the way back by hand) |

One more row can be in the plan that is not a difference of the two BOMs: `pve-api-rule`, kind
`site`, when the cluster firewall does not hold the rule for the Proxmox API
([step 4](#step-4-review-and-install)). It never refuses an upgrade.

The BOM after 0.10.0 is the first that names another k3s and another Kubernetes: k3s
`v1.36.6+k3s1` and Kubernetes 1.36.6 with its node image, one minor up from the `v1.35.10+k3s1` and
1.35.10 of every BOM before it. So every upgrade to it has the `seed.k3s` row, the `machines` rows
and the two parts, from whichever earlier BOM it starts
([Upgrade to Kubernetes 1.36.6](#upgrade-to-kubernetes-1366)). Until that BOM no upgrade between
released BOMs had either row. The rows and their stages have run in tests only, against a fake seed
and a fake Cluster API: **no such upgrade has run on a lab or on a site.** No third-party chart and
no Cluster API provider moves with it; two of the charts are then outside the Kubernetes versions
their own documents list.

The BOM of 0.10.2 (the release `v0.10.2`) moves cert-manager from v1.20.2 to v1.21.3 on the seed
and on the platform cluster (both entries list v1.20.2 in `upgradeFrom`), and nothing else: v1.21.3
lists Kubernetes 1.33 to 1.36. From the BOM of 0.10.1 or of 0.10.1-rc.2 the plan has three rows: the
release (record only) and `cert-manager` on the seed and on the platform cluster (chart, wave 1),
with no part and no seed, machines or site row; phrase `upgrade <name> to 0.10.2`. From 0.10.1-rc.1
it also has `pc-platform` 0.1.15 to 0.1.16 and `tenantCharts.kubernetes`, as the move to 0.10.1 had
(five rows). From the BOM of the candidate `0.10.2-rc.1`, which has the same pins, one row, the
release, record only. From every BOM on Kubernetes 1.35.10 (0.8.0 to 0.10.0 and their candidates)
the upgrade is refused: it would move k3s and Kubernetes too, and both cert-manager rows carry the
sentence of [A cert-manager move](#a-cert-manager-move). Such a platform upgrades to 0.10.1 with the
`v0.10.1` build first, both parts, then with this one. The plans are `PlanFor`'s and
`TestPreviousBOMsMoveWithTheKubernetesBump`'s. The candidate `v0.10.2-rc.1` carried these pins first, as
`0.10.2-rc.1`; its drill on one lab (2026-11-21) ran the move from 0.10.1
([A cert-manager move](#a-cert-manager-move) has its figures); the moves from 0.10.1-rc.1 and
0.10.1-rc.2 were read, not run ([ci-release.md](ci-release.md#release-candidates)). Neither carries
an unfinished replacement of the machines: an installation that stands in one toward 0.10.1 or a
candidate of it goes on to that BOM with a Retry, and the move to this one is refused until the
replacement is finished.

The BOM of 0.17.0 moves seven third-party charts of the 0.16.0 BOM, and four of ProxCloud's own (below): cert-manager v1.21.3 to
v1.21.4 on the seed and on the platform cluster, `cilium` 1.18.16 to 1.19.12, `proxmox-csi` 0.5.15 to 0.5.17, `cnpg`
0.29.1 to 0.29.2, `kamaji-crds` and `kamaji` 26.11.2-edge to 26.12.4-edge, and `kamaji-etcd` 0.18.1 to 0.19.0
([A Cilium move](#a-cilium-move), [A proxmox-csi move](#a-proxmox-csi-move),
[A cert-manager move](#a-cert-manager-move), [A Kamaji and etcd move](#a-kamaji-and-etcd-move),
[A database operator move](#a-database-operator-move)). What that stops is in
[What stops, and for how long](#what-stops-and-for-how-long). `barman-cloud` stays at 0.8.1, because a new version of it would restart
every database with backups.
From the BOMs of 0.16.0-rc.1, 0.16.0 and 0.16.1 the plan has the release row, the rows of the two tenant charts
(record only), `images.clusterctl` and `images.capmox`, the rows of ProxCloud's own `pc-platform` (0.2.1), `capi`, `capi-tenant` and
`platform` (chart `proxcloud-platform` 0.1.5), `services-gateway` (0.3.3, with object
storage alone) and `sandbox` (0.2.7, with sandboxes built alone), eight rows of third-party charts
(`seed/cert-manager` in stage 6; in stage 9 `cilium` in wave 0, `cert-manager`, `cnpg` and `proxmox-csi`
in wave 1, `kamaji-crds` and `kamaji-etcd` in wave 2, `kamaji` in wave 3)
and `workload/mariadb-operator` as `added`, with no seed part, no machine replaced and no Proxmox write. The BOMs of
0.17.0-rc.1, 0.17.0 and 0.17.1 have these pins already: from them the plan to a release with the same pins has the release row
alone, record only.
**Every older platform upgrades to 0.16.0 first**, with the `v0.16.0` build: its move here would also change k3s,
Kubernetes and the node image, so every third-party chart row is refused and an apply answers `409 upgrade_refused`. The 12
kept BOMs that pin cert-manager v1.20.2 (0.8.0 to 0.10.1 and their candidates) go to 0.15.3 before that
([Upgrade to Kubernetes 1.36.8](#upgrade-to-kubernetes-1368) has the steps). `TestPreviousBOMsMoveWithTheKubernetesBump`
and `TestRefusedPreviousBOMsReachThisBOMThrough0160` hold the rows and the route. The move from 0.16.1 ran on
[test sites](#upgrade-between-boms); the route from an older platform did not.

The BOM of 0.16.0 moves Kubernetes: `kubernetes.version` 1.36.6 to
1.36.8, `kubernetes.nodeImage` to the image built for it (`ubuntu-2604-k8s-1.36.8-20261216002352-6d27c72c6094`),
`seed.k3s` `v1.36.6+k3s1` to `v1.36.8+k3s1`, and `images.kubeVip` to v1.3.2, which moves only
together with the node image. Every kept BOM before `0.16.0-rc.1` names 1.36.6 or 1.35.10, so a move to it from the 32
kept BOMs that pin cert-manager v1.21.3 (0.10.2-rc.1 to 0.15.3) has the `machines` rows and the
`seed.k3s` rows, with the rows of the starting BOM beside them
([Upgrade to Kubernetes 1.36.8](#upgrade-to-kubernetes-1368)), and cert-manager stays where it is. The kept BOMs of
`0.16.0-rc.1`, `0.16.0` and `0.16.1` are on 1.36.8 already: the move from them to the BOM of 0.17.0 has the rows of the
paragraph above, and no `machines` or `seed.k3s` row. `0.17.0-rc.1`, `0.17.0` and `0.17.1` are on
1.36.8 too, and the plan from them to a release with the same pins has no such row either.
The 12 kept BOMs that pin cert-manager v1.20.2 (0.8.0 to 0.10.1 and their candidates) are refused
by the pair gate on both cert-manager rows (`seed/cert-manager` and `workload/cert-manager`, class
refused): the plan refuses the whole move and an apply answers `409 upgrade_refused`. They upgrade
first to a released BOM that pins v1.21.3 and then to that one;
[Upgrade to Kubernetes 1.36.8](#upgrade-to-kubernetes-1368) gives the steps.

The BOM of the candidate `v0.11.0-rc.1` (`0.11.0-rc.1`) has the pins of 0.10.2 but
`tenantCharts.kubernetes`: cluster chart `proxmox-kamaji-cluster` 0.1.17, which brings the load
balancer controller to new tenant clusters ([managed-k8s.md](managed-k8s.md)); the platform cluster
stays on 0.1.16. From the BOM of 0.10.2 or of 0.10.2-rc.1 the plan has two rows, the release and
`tenantCharts.kubernetes`, both record only, with no part and no seed, machines or site row; phrase
`upgrade <name> to 0.11.0-rc.1`. From 0.10.1 and 0.10.1-rc.2 it also has the two cert-manager rows
(four), from 0.10.1-rc.1 `pc-platform` 0.1.15 to 0.1.16 as well (five); from every BOM on Kubernetes
1.35.10 it is refused as above. The move from 0.10.2-rc.1 ran on one lab (two record-only rows, 39.6 s, no
Proxmox write; [ci-release.md](ci-release.md#release-candidates)).

The BOM of the candidate `v0.11.0-rc.2` (`0.11.0-rc.2`) has the pins of 0.11.0-rc.1: from that BOM the
plan has one row, the release, record only, phrase `upgrade <name> to 0.11.0-rc.2`; from every older
BOM it has the rows and refusals of 0.11.0-rc.1 above. The candidate corrects the load balancer after
the lab drill of `v0.11.0-rc.1`. The move from 0.11.0-rc.1 ran on one lab (2026-11-22): one record-only
row, 8.5 s, no VM restarted.

The BOM of the release `v0.11.0` (`0.11.0`) has the pins of both candidates: from 0.11.0-rc.1 and
0.11.0-rc.2 the plan has one row, the release, record only, phrase `upgrade <name> to 0.11.0`; from
0.10.2 and 0.10.2-rc.1 two rows, the release and `tenantCharts.kubernetes` 0.1.16 to 0.1.17, both
record only, with no part and no seed, machines or site row; from 0.10.1 and 0.10.1-rc.2 also the two
cert-manager rows (four), from 0.10.1-rc.1 `pc-platform` 0.1.15 to 0.1.16 as well (five); from every
BOM on Kubernetes 1.35.10 it is refused as above. The run writes chart 0.1.17 on the Kubernetes
provider, so clusters created after it can get the load balancer controller
([managed-k8s.md](managed-k8s.md)); it changes no existing cluster. No move to 0.11.0 itself has run on
a lab: the two candidates' runs, with these pins, did.

The BOM of the release `v0.11.1` (`0.11.1`) has the pins of 0.11.0 but
`tenantCharts.kubernetes`: cluster chart `proxmox-kamaji-cluster` 0.1.19, whose load balancer controller
watches the tenant's Services, nodes and TLS Secrets ([managed-k8s.md](managed-k8s.md), "Upgrade note for
v0.11.1"); the platform cluster stays on 0.1.16, and no component of the sandbox feature is in it. From
0.11.0, 0.11.0-rc.1 and 0.11.0-rc.2 the plan has two rows, the release and `tenantCharts.kubernetes`
0.1.17 to 0.1.19, both record only, with no part and no seed, machines or site row; from 0.10.2 and
0.10.2-rc.1 the same two rows (the chart from 0.1.16); from 0.10.1 and 0.10.1-rc.2 also the two
cert-manager rows (four), from 0.10.1-rc.1 `pc-platform` 0.1.15 to 0.1.16 as well (five); from every
BOM on Kubernetes 1.35.10 it is refused as above (`TestPreviousBOMsMoveWithTheKubernetesBump`). The run writes
chart 0.1.19 on the Kubernetes provider and changes no existing cluster: a cluster made earlier gets UDP
and TLS from its Services when it is moved to the provider's chart. The phrase is `upgrade <name> to 0.11.1`,
and from each of its five candidates the plan has one row, the release, record only. No move to 0.11.1
itself has run on a lab: the five candidates' runs, with these pins, did (below). Later builds keep it as a
previous BOM: from 0.11.1 the plan to a BOM with its pins has one row, the release, record only.

The BOM of the candidate `v0.11.1-rc.1` (`0.11.1-rc.1`) is that BOM under the candidate's name: the
rows and refusals above, phrase `upgrade <name> to 0.11.1-rc.1`. The candidate exists for the lab drill
of the complete layer 4 load balancer ([ci-release.md](ci-release.md#release-candidates)). One move to
it ran on a lab, from 0.11.0 (2026-11-23): the plan had the two record-only rows, and the run replaced no
machine. Later builds keep it as a previous BOM: from 0.11.1-rc.1 the plan to a BOM with its pins has one
row, the release, record only.

The BOM of the candidate `v0.11.1-rc.2` (`0.11.1-rc.2`) has the pins of `0.11.1-rc.1`: the rows and
refusals above, phrase `upgrade <name> to 0.11.1-rc.2`, and from 0.11.1-rc.1 the release alone. One move
to it ran on a lab, from 0.11.1-rc.1 (2026-11-23): the plan had that one row, and the run replaced no
machine. Later builds keep it as a previous BOM: from 0.11.1-rc.2 the plan to a BOM with its pins has one
row, the release, record only.

The BOM of the candidate `v0.11.1-rc.3` (`0.11.1-rc.3`) has the same pins: the rows and refusals above,
phrase `upgrade <name> to 0.11.1-rc.3`, and from 0.11.1-rc.1 and 0.11.1-rc.2 the release alone. One move
to it ran on a lab, from 0.11.1-rc.2 (2026-11-24): the plan had that one row, and the run replaced no
machine. Later builds keep it as a previous BOM: from 0.11.1-rc.3 the plan to a BOM with its pins has one
row, the release, record only.

The BOM of the candidate `v0.11.1-rc.4` (`0.11.1-rc.4`) has the same pins: the rows and refusals above,
phrase `upgrade <name> to 0.11.1-rc.4`, and from 0.11.1-rc.1, 0.11.1-rc.2 and 0.11.1-rc.3 the release
alone. One move to it ran on a lab, from 0.11.1-rc.3 (2026-11-24, UTC): the plan had that one row, and the
run replaced no machine. Later builds keep it as a previous BOM: from 0.11.1-rc.4 the plan to a BOM with its
pins has one row, the release, record only.

The BOM of the candidate `v0.11.1-rc.5` (`0.11.1-rc.5`) has the same pins: the rows and refusals above,
phrase `upgrade <name> to 0.11.1-rc.5`, and from 0.11.1-rc.1, 0.11.1-rc.2, 0.11.1-rc.3 and 0.11.1-rc.4 the
release alone. One move to it ran on a lab, from 0.11.1-rc.4 (2026-11-25, UTC): the plan had that one row, the
run took 8.5 s and replaced no machine. Later builds keep it as a previous BOM: from 0.11.1-rc.5 the plan to a
BOM with its pins has one row, the release, record only.

The BOM of the candidate `v0.12.0-rc.1` (`0.12.0-rc.1`) is the first that offers sandboxes
([Sandboxes on the platform](#sandboxes-on-the-platform)): the pins of 0.11.1 but the platform's own
cluster chart, 0.1.19, and the sandbox chart, 0.1.0. From 0.11.1 and its five candidates the plan has
three rows: the release (record only), `pc-platform` 0.1.16 to 0.1.19 (chart, stage `cluster`) and
`sandbox` (added), with no part and no seed, machines or site row; phrase
`upgrade <name> to 0.12.0-rc.1`. From 0.11.0, its two candidates, 0.10.2 and 0.10.2-rc.1 it also has
`tenantCharts.kubernetes` to 0.1.19, record only (four); from 0.10.1 and its two candidates the two
cert-manager rows as well (six); from every BOM on Kubernetes 1.35.10 it is refused as above. The run
replaces no machine and checks that itself before it syncs the cluster chart (`unexpected_rollout`
otherwise), and it builds nothing of sandboxes. The candidate exists for the lab drill
([ci-release.md](ci-release.md#release-candidates)). No move to it had run on a lab when it was cut.
`main` keeps it as a previous BOM: until the candidate `v0.12.0-rc.3` the plan from 0.12.0-rc.1 to the
BOM on `main` had one row, the release, record only, and a platform on it is taken `spec.sandbox` as
one on the BOM of `main` is.

The BOM of the candidate `v0.12.0-rc.2` (`0.12.0-rc.2`) has the pins of 0.12.0-rc.1 and the release
alone different. From 0.12.0-rc.1 the plan has one row, the release, record only, also for an
installation that built sandboxes under it; phrase `upgrade <name> to 0.12.0-rc.2`. From every other
previous BOM it is the plan described for 0.12.0-rc.1 above. One move to these pins ran on a lab, under
the first candidate's name: from 0.11.1 to 0.12.0-rc.1 (2026-11-26), with the rollout check on a real
ArgoCD, in 56 s, and no machine, template, control plane or pod was replaced. That drill found the first
candidate not fit to become the release (three defects of the sandbox code, fixed since; no placement
reached "live"), and the second exists for the drill of the fixes
([ci-release.md](ci-release.md#release-candidates)). No move to 0.12.0-rc.2 had run on a lab when it
was cut. `main` keeps it as a previous BOM too: until the candidate `v0.12.0-rc.3` the plan from
0.12.0-rc.2 to the BOM on `main` had one row, the release, record only, and a platform on it is taken
`spec.sandbox`.

The BOM of the candidate `v0.12.0-rc.3` (`0.12.0-rc.3`) moves one pin against 0.12.0-rc.2:
`tenantCharts.kubernetes`, cluster chart `proxmox-kamaji-cluster` 0.1.19 to 0.1.20, the first under
which the sandbox cluster of `separate` comes up (above, "How `pc-sandbox` comes up"). `pc-platform`
stays at 0.1.19. From 0.12.0-rc.2 and from 0.12.0-rc.1 the plan has two rows, both record only: the
release and the tenant chart, which the run writes on the Kubernetes provider (new tenant clusters
get it; an existing one keeps its chart until its own update, and reads as behind until then). The
same two rows for an installation that built `shared` or stored `separate` under either; its settings
plan has the row `sandbox-certificate` for a certificate of the earlier shape, and with `separate`
stored the save and the Check's `spec` row name the way out (off, apply, the upgrade, then
`separate`). From 0.11.1 and every other previous BOM it is the plan described for 0.12.0-rc.1 above
with the tenant chart going to 0.1.20 (four rows from 0.11.1). The candidate exists for the drill of
the fixes of the second candidate's drill ([ci-release.md](ci-release.md#release-candidates)); no
move to 0.12.0-rc.3 had run on a lab when it was cut. One move to it ran on a lab later, from
0.12.0-rc.2 (2026-11-29, UTC): the plan had those two rows, the run took 13.6 s and nothing rolled.
Later builds keep it as a previous BOM: from 0.12.0-rc.3 the plan to a BOM with its pins has one
row, the release, record only, and a platform on it is taken `spec.sandbox` in both placements.

The BOM of the release `v0.12.0` (`0.12.0`) has the pins of 0.12.0-rc.3 and the release alone
different. From 0.12.0-rc.3 the plan has one row, the release, record only; from 0.12.0-rc.2 and
0.12.0-rc.1 the two record-only rows of 0.12.0-rc.3; from 0.11.1 and its five candidates four rows (the
release and the tenant chart to 0.1.20, record only, `pc-platform` 0.1.16 to 0.1.19, chart, stage
`cluster`, and `sandbox`, added); from 0.11.0, its two candidates, 0.10.2 and 0.10.2-rc.1 the same
four, from 0.10.1 and its two candidates six, and from every BOM on Kubernetes 1.35.10 a refusal, as
above. The phrase is `upgrade <name> to 0.12.0`. No move to 0.12.0 itself has run on a lab: the three
candidates' runs, with the pins of 0.12.0-rc.1 and then of 0.12.0-rc.3, did (above). What the drills
showed of sandboxes is under [Not verified on a lab yet](#not-verified-on-a-lab-yet). Later builds keep
it as a previous BOM: from 0.12.0 the plan to a BOM with its pins has one row, the release, record
only, and a platform on it is taken `spec.sandbox` in both placements.

The BOM of the candidate `v0.13.0-rc.1` (`0.13.0-rc.1`) is the first that offers functions
([Functions on the sandbox machines](#functions-on-the-sandbox-machines)): the pins of 0.12.0 but the
sandbox chart, 0.2.1 where it was 0.1.0. From 0.12.0 and 0.12.0-rc.3 the plan has one row, the
release, record only, for a platform without sandboxes or with sandboxes asked for and not built, and
two where a run built them: the release and `sandbox` 0.1.0 to 0.2.1 (chart, stage
`workload-platform`; the Application `pc-platform-sandbox` with `shared`, the add-on of `pc-sandbox`
with `separate`) ([The upgrade that brings the chart](#the-upgrade-that-brings-the-chart)). From
0.12.0-rc.2 and 0.12.0-rc.1 the tenant chart to 0.1.20 is a row as well; from 0.11.1 and its five
candidates four rows (the release and the tenant chart, record only, `pc-platform` 0.1.16 to 0.1.19,
chart, and `sandbox`, added, at 0.2.1); from 0.11.0, its two candidates, 0.10.2 and 0.10.2-rc.1 the
same four, from 0.10.1 and its two candidates six, and from every BOM on Kubernetes 1.35.10 a refusal,
as above. No plan has a machines row or a functions row: the upgrade builds nothing of functions. The
phrase is `upgrade <name> to 0.13.0-rc.1`. The candidate exists for the drill of functions
([ci-release.md](ci-release.md#release-candidates)); no move to it had run on a lab when it was cut.
`main` keeps it as a previous BOM too: a platform on it is taken `spec.sandbox` in both placements
and `spec.sandbox.functions` with placement `shared`, and its plan to the BOM on `main` is the one to
0.13.0-rc.2 below, whose pins `main` has.

The BOM of the candidate `v0.13.0-rc.2` (`0.13.0-rc.2`) has the pins of 0.13.0-rc.1 but the sandbox
chart, 0.2.2 where the first candidate has 0.2.1 ([The upgrade that brings the chart](#the-upgrade-that-brings-the-chart)).
From 0.13.0-rc.1 the plan has one row, the release, record only, where no run built sandboxes, and
two where one did: the release and `sandbox` 0.2.1 to 0.2.2 (chart, stage `workload-platform`), which
changes the image of `sandbox-proxy` alone and stops replicas that drain. Phrase
`upgrade <name> to 0.13.0-rc.2`. From every other previous BOM it is the plan described for
0.13.0-rc.1 above with the sandbox chart to 0.2.2. One move to a BOM of this release ran on a lab, under the first candidate's
name: from 0.12.0 to 0.13.0-rc.1 (chart 0.2.1) with `shared` built and a sandbox running
(2026-11-30), two rows in 44 s, no machine replaced, and every stream open through the proxy cut once.
That drill found one defect that keeps the first candidate from becoming the release (a start of a
function that never served was billed), fixed since, and the second candidate exists for the drill of
the fix ([ci-release.md](ci-release.md#release-candidates)). The move from 0.13.0-rc.1 to 0.13.0-rc.2 ran on
the same lab (2026-12-02) with `shared` built and a sandbox running: two rows in 43.5 s, no retry, only
`sandbox-proxy` rolled, no machine, node or DaemonSet changed, and every QEMU process kept its pid.
Later builds keep it as a previous BOM: a platform on it is taken `spec.sandbox` in both placements
and `spec.sandbox.functions` with placement `shared`.

The BOM of the release `v0.13.0` (`0.13.0`) has the pins of 0.13.0-rc.2, and the two files differ in
the release line alone. From 0.13.0-rc.2 the plan has one row, the release, record only, with or
without sandboxes built. From 0.13.0-rc.1 it has the release and, where a run built sandboxes,
`sandbox` 0.2.1 to 0.2.2; from 0.12.0 and 0.12.0-rc.3 the release and, where a run built sandboxes,
`sandbox` 0.1.0 to 0.2.2; from 0.12.0-rc.2 and 0.12.0-rc.1 also the tenant chart to 0.1.20, record
only; from 0.11.1 and its five candidates four rows (the release and the tenant chart, record only,
`pc-platform` 0.1.16 to 0.1.19, chart, and `sandbox`, added, at 0.2.2); from 0.11.0, its two
candidates, 0.10.2 and 0.10.2-rc.1 the same four, from 0.10.1 and its two candidates six, and from
every BOM on Kubernetes 1.35.10 a refusal, as above (`PlanFor` on the release commit, 2026-12-03). No
plan has a machines row or a functions row. The phrase is `upgrade <name> to 0.13.0`. No move to
0.13.0 itself has run on a lab: the candidates' runs, with its pins, did (above). Later builds keep it
as a previous BOM: from 0.13.0 the plan to a BOM with its pins has one row, the release, record only,
with or without sandboxes built, and a platform on it is taken `spec.sandbox` in both placements and
`spec.sandbox.functions` with placement `shared`.

The BOM of the candidate `v0.14.0-rc.1` (`0.14.0-rc.1`) has the pins of 0.13.0, and the two files differ in the
release line alone. From 0.13.0 and from 0.13.0-rc.2 the plan has one row, the release, record only, with or without
sandboxes built; from every other previous BOM it is the plan described for 0.13.0 above (`PlanFor` on the candidate's
commit, 2026-12-04). No plan has a machines row or a functions row. Phrase `upgrade <name> to 0.14.0-rc.1`. The drill
of the candidate moved one lab's platform from 0.13.0 to 0.14.0-rc.1 on 2026-12-04, with servers, shared sandboxes and
functions running: one record-only row, 41.6 s with no retry, nothing replaced or restarted, and no write to Proxmox
([ci-release.md](ci-release.md#release-candidates)). Later builds keep it as a previous BOM: from 0.14.0-rc.1 the plan
to a BOM with its pins has one row, the release, record only, with or without sandboxes built, and a platform on it is
taken `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`.

The BOM of the release `v0.14.0` (`0.14.0`) has the pins of `0.14.0-rc.1`, which are those of 0.13.0, and the two
files differ in the release line alone. From 0.14.0-rc.1, 0.13.0 and 0.13.0-rc.2 the plan has one row, the release,
record only, with or without sandboxes built; from every other previous BOM it is the plan described for 0.13.0 above
(`PlanFor` on the release commit, 2026-12-04). No plan has a machines row or a functions row. The phrase is
`upgrade <name> to 0.14.0`. No move to 0.14.0 itself has run on a lab: the candidate's run, with its pins, did
(above). Later builds keep it as a previous BOM: from 0.14.0 the plan to a BOM with its pins has one row, the release,
record only, with or without sandboxes built, and a platform on it is taken `spec.sandbox` in both placements and
`spec.sandbox.functions` with placement `shared`.

The BOM of the candidate `v0.14.1-rc.1` (`0.14.1-rc.1`) has the pins of 0.14.0 but one: the platform chart
`proxcloud-platform` 0.1.4 on `capi`, `capi-tenant` and `platform`, which adds `delete` on MachineDeployments to the
ClusterRole of the portal's account ([managed-k8s.md](managed-k8s.md#a-node-group-that-is-removed)). From 0.14.0,
0.14.0-rc.1, 0.13.0 and 0.13.0-rc.2 the plan has four rows: the release, record only, and that chart from 0.1.3 to
0.1.4 on the three components, class chart, with or without sandboxes built; from every other previous BOM it is the
plan described for 0.14.0 above with those three rows (`PlanFor` on the candidate's commit, 2026-12-05). No plan has a
machines row or a functions row, and no pod of a tenant restarts. Phrase `upgrade <name> to 0.14.1-rc.1`. No move to
0.14.1-rc.1 had run on a lab when the candidate's pull request was opened: the lab's upgrade from `v0.14.0` runs on a
build of its commit before the tag is pushed ([ci-release.md](ci-release.md#release-candidates)). It ran on
2026-12-05, with a server, a load balancer and a Kubernetes cluster made on `v0.14.0`: the plan had the four rows and
refused nothing, the run replaced no machine and restarted no tenant pod, and moving the portal on to the published
`v0.14.1-rc.1` images left the plan at no change. Later builds keep it as a previous BOM: from 0.14.1-rc.1 the plan to
a BOM with its pins has one row, the release, record only, with or without sandboxes built, and a platform on it is
taken `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`.

The BOM of the release `v0.14.1` (`0.14.1`) has the pins of `0.14.1-rc.1`, and the two files differ in the release
line alone. From 0.14.1-rc.1 the plan has one row, the release, record only, with or without sandboxes built; from
0.14.0, 0.14.0-rc.1, 0.13.0 and 0.13.0-rc.2 it has the four rows of the candidate, and from every other previous BOM
it is the plan described for 0.14.1-rc.1 above (`PlanFor` on the release commit, 2026-12-06). No plan has a machines
row or a functions row. The phrase is `upgrade <name> to 0.14.1`. No move to 0.14.1 itself has run on a lab: the
candidate's run, with its pins, did (above). Later builds keep it as a previous BOM: from 0.14.1 the plan to a BOM with
its pins has one row, the release, record only, with or without sandboxes built, and a platform on it is taken
`spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`.

The BOM of the release `v0.14.2` (`0.14.2`) has the pins of `0.14.1`, and the two files differ in the release line
alone. From 0.14.1 and 0.14.1-rc.1 the plan has one row, the release, record only, with or without sandboxes built;
from every other previous BOM it is the plan described for 0.14.1 above, with the release `0.14.2` in its place
(`PlanFor` on the release commit, 2026-12-07). No plan has a machines row or a functions row. The phrase is `upgrade
<name> to 0.14.2`. The release pins new sandbox template images (`deploy/templates/images.yaml`), which are not BOM
pins: no plan row names them, and an apply on a platform with sandboxes renders the sandbox chart's `prepull` values
with the new `base` and `code-interpreter` digests, so the `template-prepull` DaemonSet rolls and pulls them. The
templates of the sandbox provider move to them only by `sandboxTemplateAdopt`, for a provider with `imageAdoption`
`on` (a run registers none), or by an edit ([managed-sandbox.md §6.3](managed-sandbox.md#63-built-in-images-and-adoption)).
No move to 0.14.2 had run on a lab when its release pull request was opened. Later builds keep it as a previous BOM:
from 0.14.2 the plan to a BOM with its pins has one row, the release, record only, with or without sandboxes built, and
a platform on it is taken `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`.

The BOM of the release `v0.14.3` (`0.14.3`) has the pins of `0.14.2` but for the sandbox chart, which moves from 0.2.2
to 0.2.3 (`upgradeFrom` 0.1.0, 0.2.1 and 0.2.2). From 0.14.2, 0.14.1 and 0.14.1-rc.1 the plan has the release,
record only, and, where a run built sandboxes, `workload/sandbox` 0.2.2 to 0.2.3, class `chart`; a platform without
sandboxes plans the release alone. From every other previous BOM it is the plan described for 0.14.2 above, with the
release `0.14.3` in its place and the sandbox chart row ending at 0.2.3 (`PlanFor` on the release commit's tree,
2026-12-07: twenty-six allowed, nine refused). No plan has a machines row or a functions row. The phrase is `upgrade
<name> to 0.14.3`. With placement `shared` the apply adds the Role `proxcloud-sandbox-prepull` (`list` on `pods` of
`sandbox-system`) and its RoleBinding and changes no other object of the sandbox chart; with `separate` both chart
versions render the same objects. From that apply, the job of a sandbox provider with `imageAdoption` `on` and the
scheduler on can read the prepull pods ([managed-sandbox.md §6.3](managed-sandbox.md#63-built-in-images-and-adoption)). No move to 0.14.3 had
run on a lab when its release commit was prepared. Later builds keep it as a previous BOM: from 0.14.3 the plan to a
BOM with its pins has one row, the release, record only, with or without sandboxes built, and a platform on it is
taken `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`.

The BOM of the candidate `v0.15.0-rc.1` (`0.15.0-rc.1`) has the pins of `0.14.3` but two: the sandbox chart 0.2.4
(`upgradeFrom` 0.1.0, 0.2.1, 0.2.2 and 0.2.3), whose `node-setup` copies a runtime that kills a command at its exec
timeout, and `tenantCharts.kubernetes` 0.1.21. From 0.14.3 the plan has the release and the tenant chart, both record
only (the run writes the chart on the Kubernetes provider: new clusters get it, an existing cluster keeps its own),
and, where a run built sandboxes, `workload/sandbox` 0.2.3 to 0.2.4, class `chart`. The apply rolls `node-setup` one
node at a time with the same script and containerd config, so containerd is not restarted and running sandboxes go on;
a sandbox that already ran a command keeps its runtime's answer until it ends ([managed-sandbox.md
§3.1](managed-sandbox.md#31-the-native-api)). From 0.14.2, 0.14.1 and 0.14.1-rc.1 the sandbox row starts at 0.2.2 and
the apply also adds the Role `proxcloud-sandbox-prepull` with placement `shared`; from 0.12.0-rc.1 to 0.14.0 the plan
also has the three rows of the platform chart 0.1.3 to 0.1.4. No plan has a machines row or a functions row. The
phrase is `upgrade <name> to 0.15.0-rc.1`. No move to 0.15.0-rc.1 had run on a lab when the candidate's pull request
was opened ([ci-release.md](ci-release.md#release-candidates)).

The BOM of the candidate `v0.15.0-rc.2` (`0.15.0-rc.2`) has the pins of `0.15.0-rc.1` but the sandbox chart 0.2.5,
whose `sandbox-proxy` and runtime are built with Go 1.27.5 and `x/net` 0.64.0 ([managed-sandbox.md
§4.1](managed-sandbox.md#41-sandbox-proxy)). From 0.15.0-rc.1 the plan is the release, record only, and, where a run
built sandboxes, `workload/sandbox` 0.2.4 to 0.2.5, class `chart`: `sandbox-proxy` is replaced one replica at a time
with its drain and `node-setup` rolls one node at a time without a containerd restart. From every other previous BOM
it is the plan described for 0.15.0-rc.1 above, with the release `0.15.0-rc.2` in its place and the sandbox row
ending at 0.2.5, which also replaces `sandbox-proxy` from 0.2.3 and 0.2.2. The phrase is `upgrade <name> to 0.15.0-rc.2`. On a lab (2026-12-10, from 0.14.3 to 0.15.0-rc.1 with placement
`shared`) the plan had exactly the three rows above and no machines row; the run replaced `node-setup` once on the one
sandbox node, containerd was not restarted (same main process, no restart, same config), and only the `sandbox-init`
binary on the node changed. The run also replaced `template-prepull`, which pulls the template images the portal
renders into the chart's `prepull` values: the new portal names the rebuilt built-in images, so the pod pulled them,
and the run waited for it for about 5 minutes. No sandbox ran during that move, so a running sandbox going on through
it was not shown. No move to 0.15.0-rc.2 had run on a lab when its pull request was opened. Later builds keep
`0.15.0-rc.1` as a previous BOM, and a
platform on it is taken `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`.

The BOM of the release `v0.15.0` (`0.15.0`) has the pins of `0.15.0-rc.2`, and the two files differ in the release
line alone. From 0.15.0-rc.2 the plan has one row, the release, record only, with or without sandboxes built; from
every other previous BOM it is the plan described for 0.15.0-rc.2 above, with the release `0.15.0` in its place. The
phrase is `upgrade <name> to 0.15.0`. On a lab (2026-12-11, from 0.15.0-rc.1 to 0.15.0-rc.2 with placement `shared`)
the plan had exactly the release and `workload/sandbox` 0.2.4 to 0.2.5 and no machines row; the run replaced
`sandbox-proxy` one replica at a time with its drain (402 of 402 new connections answered, the ready replicas never
below 2) and `node-setup` once on the one sandbox node, containerd was not restarted (same main process, no restart,
same config), and `template-prepull` was not replaced. On one site (2026-12-11, from 0.14.3 to 0.15.0-rc.2 with
placement `shared`) the plan had exactly its three rows; the first run failed at the workload-platform deadline while
`template-prepull` pulled the rebuilt template images (87 minutes), and a second run succeeded in 5.2 s. On the lab a
first sandbox build failed at the same deadline twice for the same reason, and a second apply succeeded in 51 s and
12 s. From ProxCloud 0.17.1 a run no longer waits for these images; with an earlier one, run the apply again once
`template-prepull` is ready. Later builds keep `0.15.0-rc.2` as a previous BOM, and a platform on it is taken
`spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`.

On 2026-12-12 a lab on CI's images of `a781b1f7` moved from `0.15.0-rc.2` to `0.15.0` with sandboxes off. The plan
had just the release row. The run took about 8 seconds without a retry and left all 46 platform pods in place.
This was not an install of the published images of `v0.15.0`. The branch keeps `0.15.0` as a previous BOM. From it
to `0.15.1` the plan again changes only the release record, with or without sandboxes. The confirmation is
`upgrade <name> to 0.15.1`. The plan from `0.15.0-rc.2` also has just the release row. For older versions use the
plan for `0.15.0` above with `0.15.1` as the release. The kept BOM accepts
`spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`.

`0.15.1` is the BOM of the patch release `v0.15.1`, and the branch keeps it as a previous BOM after its tag. It has
the pins of `0.15.0` but for the release line, so from 0.15.1 the plan to a BOM with its pins has one row, the
release, record only, with or without sandboxes built, and a platform on it is taken `spec.sandbox` in both placements
and `spec.sandbox.functions` with placement `shared`. The phrase is `upgrade <name> to 0.15.2-dev`. No move to
0.15.1 had run on a lab when the pull request that keeps it was opened.

The BOM of the candidate `v0.15.2-rc.1` (`0.15.2-rc.1`) has the pins of `0.15.1` but for the release line. From
0.15.1 the plan has one row, the release, record only, with or without sandboxes built, and the apply replaces no
platform machine and no chart. The phrase is `upgrade <name> to 0.15.2-rc.1`. No move to 0.15.2-rc.1 had run on a lab
when the candidate's pull request was opened ([ci-release.md](ci-release.md#release-candidates)).

After its tag the branch keeps `0.15.2-rc.1` as a previous BOM and goes back to `0.15.2-dev` with the same pins: from
0.15.2-rc.1 the plan to it has one row, the release, record only, and a platform on it is taken `spec.sandbox` in both
placements and `spec.sandbox.functions` with placement `shared`. The phrase is `upgrade <name> to 0.15.2-dev`. The
candidate's lab round had no managed-services platform: no move to or from 0.15.2-rc.1 has run on a lab.

The BOM of `v0.15.2` (`0.15.2`) has the same pins. From 0.15.1 and from 0.15.2-rc.1 the plan has one row, the release,
record only, with or without sandboxes built; the confirmation is `upgrade <name> to 0.15.2`. For older versions use the
plan for `0.15.1` above with `0.15.2` as the release. No move to 0.15.2 has run on a lab.

After the tag `v0.15.2` the branch keeps `0.15.2` as a previous BOM and moves to `0.15.3-dev` with the same pins: from
0.15.2 the plan to it has one row, the release, record only, and the phrase is `upgrade <name> to 0.15.3-dev`. No move
to or from 0.15.2 has run on a lab.

The BOM of the candidate `v0.15.3-rc.1` (`0.15.3-rc.1`) has the pins of `0.15.2` but for the release line. From
0.15.2 the plan has one row, the release, record only, with or without sandboxes built, and the apply replaces no
platform machine and no chart. The phrase is `upgrade <name> to 0.15.3-rc.1`. No move to 0.15.3-rc.1 had run on a lab
when the candidate's pull request was opened ([ci-release.md](ci-release.md#release-candidates)).

After its tag the branch keeps `0.15.3-rc.1` as a previous BOM and goes back to `0.15.3-dev` with the same pins: from
0.15.3-rc.1 the plan to it has one row, the release, record only, and a platform on it is taken `spec.sandbox` in both
placements and `spec.sandbox.functions` with placement `shared`. The phrase is `upgrade <name> to 0.15.3-dev`. The
candidate's lab round had no managed-services platform: no move to or from 0.15.3-rc.1 has run on a lab.

The BOM of `v0.15.3` (`0.15.3`) has the same pins. From 0.15.2 and from 0.15.3-rc.1 the plan has one row, the release,
record only, with or without sandboxes built; the confirmation is `upgrade <name> to 0.15.3`. For older versions use the
plan for `0.15.2` above with `0.15.3` as the release. No move to 0.15.3 has run on a lab.

After the tag `v0.15.3` the branch keeps `0.15.3` as a previous BOM and moves to `0.15.4-dev` with the same pins: from
0.15.3 the plan to it has one row, the release, record only, and the phrase is `upgrade <name> to 0.15.4-dev`. No move
to or from 0.15.3 has run on a lab.

The BOM of the candidate `v0.16.0-rc.1` (`0.16.0-rc.1`), on `release/v0.16` cut from `main` at `37d2f5ec`, has the
pins of the branch: Kubernetes 1.36.8 with its node image and k3s `v1.36.8+k3s1`, kube-vip v1.3.2, sandbox chart
0.2.6 (from 0.2.5, which updates the warming deny-all policy in place and rolls no pod), `images.capmox`
new (`proxcloud-capmox:v0.9.2-pc.1`), `images.clusterctl` `v1.14.4-2`, `database-cluster` 0.5.3, and the new
components `barman-cloud` 0.8.1, `objectstore`, `objectstore-internal` and `services-gateway` 0.3.1, the last three
rendered only with `spec.objectStore` enabled. From `0.15.3` and the other 31 kept BOMs on Kubernetes 1.36.6 that pin
cert-manager v1.21.3 the plan has the `machines` rows, the `seed.k3s` rows and its four `site` rows, the
`images.capmox` row (kind `provider image`), `images.clusterctl`, `tenantCharts.database`, the new components as class
added rows, and the chart and sandbox rows of the starting BOM; the 12 kept BOMs that pin cert-manager v1.20.2 (0.8.0
to 0.10.1 and their candidates) are refused by the pair gate and first move to a BOM that pins v1.21.3
([Upgrade to Kubernetes 1.36.8](#upgrade-to-kubernetes-1368) gives the steps). The phrase is `upgrade <name> to
0.16.0-rc.1`. No move to 0.16.0-rc.1 had run on a lab when the candidate's pull request was opened
([ci-release.md](ci-release.md#release-candidates)).

After its tag the branch keeps `0.16.0-rc.1` as a previous BOM and goes back to `0.16.0-dev` with the same pins: from
0.16.0-rc.1 the plan to it has one row, the release, record only, and a platform on it is taken `spec.sandbox` in both
placements and `spec.sandbox.functions` with placement `shared`. The phrase is `upgrade <name> to 0.16.0-dev`. The
candidate's lab round had no managed-services platform move: its platform was installed from the `0.16.0-rc.1` BOM,
and in that round no move to or from 0.16.0-rc.1 ran on a lab.

The BOM of `v0.16.0` (`0.16.0`) has the pins of `0.16.0-rc.1`, the two files differing in the release line alone. From
0.16.0-rc.1 the plan has one row, the release, record only, with or without sandboxes built; from `0.15.3` and the
other kept BOMs it is the plan described for 0.16.0-rc.1 above, with the release `0.16.0` in its place. The phrase is
`upgrade <name> to 0.16.0`. On 2026-12-22 a lab on CI's images of the release commit `255db01d` moved from `0.16.0-rc.1`
to `0.16.0` before the tag: the plan had just the release row, record only, and the run succeeded
([ci-release.md](ci-release.md#release-candidates)). This was not on the published images of `v0.16.0`, and no move from
an older BOM to 0.16.0 has run on a lab.

After the tag `v0.16.0` the branch keeps `0.16.0` as a previous BOM and moves to `0.16.1-dev` with the same pins: from
0.16.0 the plan to it has one row, the release, record only, and a platform on it is taken `spec.sandbox` in both
placements and `spec.sandbox.functions` with placement `shared`. The phrase is `upgrade <name> to 0.16.1-dev`.

The BOM of `v0.16.1` (`0.16.1`) has the pins of `0.16.0`, the two files differing in the release line alone. From 0.16.0
and from 0.16.0-rc.1 the plan has one row, the release, record only, with or without sandboxes built; from `0.15.3` and
the other kept BOMs it is the plan described for 0.16.0-rc.1 above, with the release `0.16.1` in its place. While the
settings enable object storage and no apply has finished with it yet, the row `object-store` comes on top. The phrase is
`upgrade <name> to 0.16.1`. The lab round before the tag installed
`0.16.1` and did not move to it. A site moved from `0.16.0` on the published images on 2026-12-22, with the row
`object-store` on top, and no machine was replaced ([ci-release.md](ci-release.md#release-candidates)).

After the tag `v0.16.1` the branch keeps `0.16.1` as a previous BOM and moves to `0.16.2-dev` with the same pins: from
0.16.1 the plan to it has one row, the release, record only, with the row `object-store` on top in the case above, and a
platform on it is taken `spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`. The
phrase is `upgrade <name> to 0.16.2-dev`.

The BOM of 0.17.0 names cluster chart `proxmox-kamaji-cluster` 0.2.1 for the platform cluster and for new tenant
clusters, and `database-cluster` 0.6.2. Both charts are published and pinned by digest, as are `proxcloud-platform`
0.1.5, `proxcloud-services-gateway` 0.3.3 and `proxcloud-sandbox` 0.2.7. The release that ships the cluster chart also needs
`images.capmox` at `v0.9.2-pc.2` or newer: a release BOM with this cluster chart and an older build
does not validate. From `0.16.0` the plan has, beside the rows of the third-party charts, the gateway and sandboxes given
above, the release, both tenant charts and `mariadb-operator` (record only and
added), `pc-platform` 0.1.19 to 0.2.1 (chart, stage `cluster`) and `proxcloud-platform` 0.1.4 to 0.1.5 on `capi`,
`capi-tenant` and `platform` (chart), with no part and no seed, machines or site row. The row `announcers` comes on top only
when the settings also change machines, or let a group autoscale that is not to answer ([Which machines answer](#which-machines-answer-for-the-addresses)). A
separate sandbox cluster keeps the chart it was built with until one of its groups, or the `kamaji` group, autoscales.

The BOM of the candidate `v0.17.0-rc.1` (`0.17.0-rc.1`), on `release/v0.17` cut from `main` at `f664a70b`, has the pins
of that commit of `main`, the two files differing in the release line alone. From 0.16.0-rc.1, 0.16.0 and 0.16.1 the
plan has the rows given above, with no seed part and no machine replaced, and the rows `controlPlane.memory` and
`etcd.members` while the site has no room ([How to upgrade](#how-to-upgrade)). The other 44 kept BOMs are refused and
move to 0.16.0 or 0.16.1 first, two BOMs with the same pins; take 0.16.1, with the `v0.16.1` build
([Upgrade to Kubernetes 1.36.8](#upgrade-to-kubernetes-1368) gives the steps to it). The phrase is `upgrade <name> to
0.17.0-rc.1`. The upgrades from 0.16.1 on [test sites](#upgrade-between-boms) had builds of `main` as their target, the last
nine with the same pins. After that pull request nine sites moved from 0.16.1 to 0.17.0-rc.1
on CI's images of its commit, before the tag ([ci-release.md](ci-release.md#release-candidates)).

After its tag the branch keeps `0.17.0-rc.1` as a previous BOM and goes back to `0.17.0-dev` with the same pins: from
0.17.0-rc.1 the plan to a release with these pins has one row, the release, record only, and a platform on it is taken
`spec.sandbox` in both placements and `spec.sandbox.functions` with placement `shared`. While the settings enable object
storage and no apply has finished with it yet, the row `object-store` comes on top. `0.17.0-dev` itself is no target of
an upgrade.

The BOM of `v0.17.0` (`0.17.0`) has the pins of `0.17.0-rc.1`, the two files differing in the release line alone. From 0.17.0-rc.1 the
plan has one row, the release, record only, with or without sandboxes built. From 0.16.0-rc.1, 0.16.0 and 0.16.1 it is the plan described
for 0.17.0-rc.1 above, with the release `0.17.0` in its place. The other 44 kept BOMs are refused and move to 0.16.1 first. While the settings
enable object storage and no apply has finished with it yet, the row `object-store` comes on top. The phrase is `upgrade <name> to 0.17.0`.
No move to 0.17.0 had run on a site when its release commit was prepared. Before the tag, on CI's images of that commit, four platforms
moved from 0.17.0-rc.1, three of them in 16 to 35 seconds with no gap for customers and one in about 3 minutes on a host short of
processor time, and two moved from 0.16.1 under load ([ci-release.md](ci-release.md#release-candidates)).

After the tag `v0.17.0` the branch keeps `0.17.0` as a previous BOM and moves to `0.17.1-dev` with the same pins: from
0.17.0 the plan to a release with these pins has one row, the release, record only, with the row `object-store` on top in
the case above, and a platform on it is taken `spec.sandbox` in both placements and `spec.sandbox.functions` with
placement `shared`. The run of that one row restarts [two Cluster API providers](#two-controllers-that-restart-once). `0.17.1-dev` itself is no target of an upgrade.

The BOM of `v0.17.1` (`0.17.1`) has the pins of `0.17.0`, the two files differing in the release line alone. From 0.17.0 and 0.17.0-rc.1 the
plan has one row, the release, record only, with or without sandboxes built, and no tenant control plane, etcd or machine is replaced. The
run restarts [two Cluster API providers](#two-controllers-that-restart-once). From 0.16.0-rc.1, 0.16.0 and 0.16.1 it is the plan described for
0.17.0-rc.1 above, with the release `0.17.1` in its place. The other 44 kept BOMs are refused and move to 0.16.1 first. While the settings
enable object storage and no apply has finished with it yet, the row `object-store` comes on top. The phrase is `upgrade <name> to 0.17.1`.
The cluster chart stays 0.2.1: 0.2.2 is published and pinned by no release
([why](managed-k8s.md#cpu-of-a-hosted-control-plane)). Before the tag, seven platforms moved
from 0.17.0 under load with a portal API built from the release commit, all to the end and without a failed request of a customer.
An eighth moved from 0.17.0 under load with such an API once CI's images of that commit existed: of 44,491 records none was missing or changed.
Before the tag, on those images, one more site moved its portal and then its platform
from 0.17.0 under load, to the end in about 100 seconds and without a failed request of a customer
([ci-release.md](ci-release.md#release-candidates)).

After the tag `v0.17.1` the branch keeps `0.17.1` as a previous BOM and moves to `0.17.2-dev` with the same pins: from
0.17.1 the plan to a release with these pins has one row, the release, record only, with the row `object-store` on top in
the case above, and a platform on it is taken `spec.sandbox` in both placements and `spec.sandbox.functions` with
placement `shared`. `0.17.2-dev` itself is no target of an upgrade.

"Moves" means that the Application's target is the new chart version and ArgoCD has compared the
cluster with it. ArgoCD starts a sync only for an Application that is out of sync, and a hook is
not part of the comparison: a chart version that renders the same objects as the one before is
recorded as moved with no sync and no hook run. In ArgoCD such an Application is Synced against
the new version while its last sync and its history still name the old one; that is the upgrade
having landed, not a failure. Seen on the lab on 2026-11-19 (0.8.0 to 0.9.0-rc.1): of the four
chart moves only `platform` was synced, and no clusterctl hook ran.

The same status can also be wrong. When ArgoCD fails to compare one object with the new source (a custom resource with a
field that its CRD does not know yet, for example), it keeps "no differences" as the result, and its next look by itself
reports Synced although nothing was synced. So in stages 6 and 9 the run does not count an Application that is Synced
while its last sync was of another version or of other values: it asks ArgoCD for a new comparison first (the annotation
`argocd.argoproj.io/refresh`), once per run and source. A difference then shows as OutOfSync and ArgoCD syncs it; none
means that there is nothing to sync, and the component is recorded. Stage 7 has its own check of the cluster chart and
does not ask. Seen and tried on 2026-12-22 on a local Kubernetes cluster with ArgoCD v3.6.1 and the two Kamaji charts
above, not on a lab.

A chart of the product and an allow-listed third-party chart moves only to a version whose BOM entry
lists the installed version in `upgradeFrom`: the release checked that pair
([ci-release.md](ci-release.md#what-a-release-checks-about-its-bom-pairs); for a third-party chart
the release read upstream's upgrade notes for that pair and compared the render,
`TestThirdPartyMoveRenders`).

#### Third-party chart moves

An upgrade moves a third-party chart of the platform cluster (`ghcr.io/mutex-solutions/charts-mirror`)
only when the chart is on the move allow-list (`thirdPartyMoves` in `internal/platformlife/plan.go`):
cert-manager on the seed and on the platform cluster, and on the platform cluster `cilium`,
`cnpg` (chart `cloudnative-pg`), `barman-cloud` (chart `plugin-barman-cloud`), `kamaji-crds`, `kamaji`,
`kamaji-etcd`, `proxmox-csi` (chart `proxmox-csi-plugin`) and `mariadb-operator`. The tenant charts (`tenantCharts.kubernetes`, `tenantCharts.database`) are not
components: they always move as record only (new tenants get them; an existing tenant keeps its chart
until its own chart upgrade). Every other third-party chart (`argocd`, `metallb`, `rustfs`) is refused
as a move, even when its entry has `upgradeFrom` (the `rustfs` stores are still addable, as components the
target BOM adds: below).

A third-party chart moves under the rules of a chart of the product: the installed version is in its
`upgradeFrom`, the same version with another digest does not change, and every other field of the
component (wave, install mode, namespace, node group, chart source) is unchanged. Its values change
only by the pair's sanctioned delta (`thirdPartyDeltas`): the target BOM entry may carry the value
the chart reads for that move alone (a compatibility version the chart checks while it upgrades),
named by one row per pair: the chart, the installed and the target version, and the value. The
delta is laid over the installed entry: a leaf replaces an installed value (so the value a move
wrote stays in the installed entry, and the next hop's row may replace it), a `nil` removes
an installed key, and a map merges key by key, at any depth (`resources.limits.cpu`, `telemetry.disabled`).
Two moves have a row today, `kamaji` and `kamaji-etcd` ([A Kamaji and etcd move](#a-kamaji-and-etcd-move));
[A Cilium move](#a-cilium-move) says why Cilium needs none. A move with no row changes no values; any value the
row does not name, in the installed entry or in the target, is refused. The
release that moves a chart writes the delta in the same pull request as its `upgradeFrom`.

A third-party chart moves only in an upgrade that changes no k3s, Kubernetes version or node image.
The seed's charts sync in stage 6, after the seed's k3s (stage 5a), and the platform cluster's in
stage 9, after the roll: in one run the old chart would meet the new Kubernetes first. A release that
moves a third-party chart next to such a change refuses the upgrade with one line per third-party
row: "not supported by this release: a third-party chart moves only in an upgrade that changes no
k3s, Kubernetes version or node image, and this one also changes …. First finish an upgrade to a
release with this one's Kubernetes version (…), k3s (…) and node image (…), with that release's
build, then start this one". Upgrade with the build of that release first (its BOM is the target an
apply of that build offers), then with this one.

Every move listed is read and compared as a render (`TestThirdPartyMoveRenders`,
`thirdPartyReads` in `upgrade_chart_test.go`): the release names the pair's upstream upgrade notes and
the objects the new chart stops and starts rendering, and no immutable field may differ. What each move
restarts, and what stops meanwhile, is in the row's text in the plan and in the release notes of the
release that pins it (for `mariadb-operator` in the release notes alone). The moves of
`cilium`, `proxmox-csi` and `cert-manager` have their own sections below, and so have the details of the others; for
`cnpg`, `barman-cloud`, `kamaji-crds`, `kamaji-etcd` and `kamaji`:

| Component | What restarts |
|---|---|
| `cnpg` | The operator alone. It replaces its instance manager inside the running database pods, so no pod is created again and open connections stay. This holds for the pair of versions a release tried: an operator that renders another field of a pod differently still restarts every database |
| `barman-cloud` | The plugin's pod (stopped before the new one starts), and then **every PostgreSQL and FerretDB database with backups turned on**, when the chart brings a new plugin version: the plugin is a sidecar in their pods. A database with one instance does not answer until its pod is back; one with more takes no writes for seconds while a replica takes over. **No release makes this move**: the BOM entry has no `upgradeFrom`, so a BOM with another version is refused |
| `kamaji-crds` | Nothing. The CRDs are updated in place in wave 2; the installed controller runs with them until wave 3 |
| `kamaji-etcd` | The members of etcd, one at a time, after a store of one member has grown to three; the API servers of each tenant cluster are replaced once for that, one cluster at a time ([Three members of etcd](#three-members-of-etcd)). With one member **the API server of every tenant cluster fails** until etcd answers again. Pods that run in the tenant clusters keep running |
| `kamaji` | The Kamaji controller, and before the first wave the installed one, once, when the run gives it [more CPU and memory](#a-kamaji-and-etcd-move). The API servers of the tenant clusters keep serving. A control plane that the new controller renders differently gets new pods, Ready before the old ones stop: 26.12.4-edge renders them as 26.11.2-edge did. In every tenant cluster the konnectivity agent's pods are replaced, one node at a time |

This is read from upstream's documents and source (CloudNativePG 1.30
["Upgrades"](https://cloudnative-pg.io/documentation/current/installation_upgrade/#upgrades), the plugin 0.16,
Kamaji 26.12.4-edge). The moves of `cnpg`, `kamaji-crds`, `kamaji-etcd` and `kamaji` ran on test sites in the upgrade from 0.16.1
([what customers noticed](#what-stops-and-for-how-long)); the `cnpg` row was also tried on a test cluster
([A database operator move](#a-database-operator-move)).

`kamaji` and `kamaji-crds` have one version in a BOM, and the CRDs are in an earlier wave than the controller:
a BOM that breaks either rule is refused when it is loaded. A wave starts only when the one before it is Synced
with its sync Succeeded, so the new controller never starts on the old CRDs. ArgoCD prune is off for
`kamaji-crds`: a CRD its new chart no longer renders stays, because deleting the `TenantControlPlane` CRD would
delete the control plane of every tenant cluster.

No machine is replaced and nothing is
written on Proxmox, so no seed backup is asked for. There is no way back: a platform does not go back
to a BOM it left.

A component an upgrade may add to an installed platform (class `added`) is a chart marked with a
feature that is rendered only for settings that ask for it (`BOM.For`), or the `barman-cloud`
backup plugin, which no feature gates. A third-party component is addable in these cases: an
operator chart marked with a feature and on the move allow-list (`thirdPartyMoves`; the optional
database engines' operators), the object-store pair of `rustfs` charts and the `services-gateway`
that fronts them (feature `objectstore`, both added together and the gateway only with both stores
declared), and `barman-cloud` (plugin-barman-cloud) when it joins `cnpg`'s namespace. For every
other installation the move changes nothing of a feature component. A third-party chart added in
any other way (without a feature, not on the allow-list and not `barman-cloud`, or `rustfs`
without the `objectstore` feature) is refused as any other addition. As a move (chart version),
`rustfs` stays off the allow-list and is refused.

#### A Cilium move

The BOM of 0.17.0 moves the platform cluster's Cilium from 1.18.16 to 1.19.12, one minor, which is the only step
upstream tests. It ran on test sites in the upgrade from 0.16.1
([what customers noticed](#what-stops-and-for-how-long)).

**What the chart changes** with the platform's values (`operator.replicas: 1`, `hubble.enabled: false`,
`ipam.mode: kubernetes`):

- Added: a Role and a RoleBinding `cilium-operator-ztunnel` in `kube-system`. Removed: nothing. No immutable field differs.
- Changed: the DaemonSets `cilium` and `cilium-envoy` and the Deployment `cilium-operator` (new images, so new pods),
  the ConfigMaps `cilium-config` and `cilium-envoy-config`, the operator's ClusterRole and the Service `cilium-envoy`.
- New defaults in `cilium-config`: `policy-default-local-cluster` true, `mesh-auth-enabled` false,
  `packetization-layer-pmtud-mode` `blackhole` (new pods probe the path MTU). Gone: `enable-node-port`,
  `enable-internal-traffic-policy` and `enable-svc-source-range-check`, flags 1.19 no longer has.
- kube-proxy replacement stays off, the tunnel stays VXLAN, and Cilium announces no address: MetalLB does, in layer 2.
  The BGP version 1 API that 1.19 removes was never used. Its CRD `ciliumbgppeeringpolicies.cilium.io` stays on the
  cluster, unused.
- No value was renamed or removed, and `upgradeCompatibility: "1.18"` changes no byte of the render, so the move has no
  values delta.

**CRDs.** The chart renders none: Cilium's operator writes them when the new one starts. The versions the product uses
(`cilium.io/v2`) stay served and stored.

**Network policies keep their meaning.** Of upstream's changes, none meets a policy the product writes: `**.` in a DNS
pattern (a sandbox rule takes one leading `*.` alone), `fromRequires` and `toRequires`, `toServices` with `toPorts`, and
mutual authentication. The policies of the sandbox chart, of a sandbox and a function, of the database fence and of the
object store fence were read by both versions' parsers with the same result, and pass the schemas of the 1.19.12 CRDs.
A policy somebody added by hand is for its owner to check: the pre-flight check below does.

**What stops.** The agent and Envoy are each replaced on up to two nodes at a time.

| While a node's agent is down | |
|---|---|
| Open connections, and new ones between running pods | Keep going, by upstream's statement for traffic that meets no policy or an L3/L4 policy |
| DNS of a sandbox, or of a function with network rules of its own | Fails on that node: it goes through Cilium's DNS proxy, in the agent |
| A new pod on that node | Waits: Cilium's operator taints the node until the agent is Ready |
| A new or changed network policy on that node | Applies when the agent is back |
| Services, load balancer addresses, the platform API address | Not touched: kube-proxy, MetalLB and kube-vip do not restart |

On test sites no new request to a customer API failed meanwhile where the machines had processor time to spare. On `kamaji` machines that were
short of it, new requests to API servers with one replica failed or waited for up to 79 seconds, once in an upgrade ([more](#what-stops-and-for-how-long)).

Kubernetes stops the old pod before it pulls the new image, so the pull is part of the gap. Upstream therefore asks for a
**pre-flight check**, which pulls the images on every node and validates the policies on the cluster. The run does not
make it. By hand, on the platform cluster, before the upgrade:

```sh
helm template cilium-preflight oci://ghcr.io/mutex-solutions/charts-mirror/cilium --version 1.19.12 \
  -n kube-system --set preflight.enabled=true --set agent=false --set operator.enabled=false > cilium-preflight.yaml
kubectl create -f cilium-preflight.yaml
kubectl -n kube-system rollout status ds/cilium-pre-flight-check
kubectl -n kube-system rollout status deploy/cilium-pre-flight-check   # not Ready: a policy is not valid, read its log
kubectl delete -f cilium-preflight.yaml
```

Its objects are all named `cilium-pre-flight`, so ArgoCD leaves them alone. Cilium 1.19 lists Kubernetes 1.32 to 1.35;
the platform runs 1.36, as it did with 1.18 ([Upgrade to Kubernetes 1.36.6](#upgrade-to-kubernetes-1366)).

A tenant cluster and the separate sandbox cluster keep their Cilium: it comes from their own cluster chart.

#### A proxmox-csi move

The BOM of 0.17.0 moves `proxmox-csi` from chart 0.5.15 (driver v0.22.0) to 0.5.17 (v0.23.0). It ran on
test sites in the upgrade from 0.16.1; the gap of the driver itself was not measured. The chart's templates are the same: two
images and the version labels differ, nothing is added or removed, and the four sidecars and the StorageClass `std` stay as they are.

- **Why:** the node plugin of v0.22.0 could format a disk that holds data. A disk that had just been attached and did
  not answer yet was taken for an empty one. The new one waits up to 10 seconds until the disk can be read, and refuses
  to go on when it cannot; Kubernetes then tries again.
- **The controller asks Proxmox another question:** it reads a store from `GET /storage` and no longer from
  `GET /storage/<store>`. That lists the stores on which the token has `Datastore.Audit` or `Datastore.AllocateSpace`;
  `ProxCloudCSI` holds both, so no right changes. A token without them now gets "not found or not visible".
- **What stops:** a mounted volume stays mounted, and its reads and writes do not pass the driver. The one controller
  pod is replaced with a gap: until the new one leads, no volume is created, attached, detached, resized or deleted. The
  node plugin is replaced one node at a time: none is mounted or unmounted there meanwhile. A pod that needs it waits.

A tenant cluster keeps its driver: it comes from the tenant's cluster chart.

#### A Kamaji and etcd move

The BOM of 0.17.0 moves `kamaji-crds` and `kamaji` from 26.11.2-edge to 26.12.4-edge and `kamaji-etcd` from chart 0.18.1
to 0.19.0, with the etcd server v3.6.18 (was v3.6.12). It ran on test sites in the upgrade from 0.16.1
([what customers noticed](#what-stops-and-for-how-long)). Both charts get values they did not have, through a row each in `thirdPartyDeltas`.

**Why.** etcd's own users and roles separate the tenants in the one etcd they share. Two faults in its permission check
could let a user read past the keys it may read (whether a tenant can reach either one was not tested):
[GHSA-xg4h-6gfc-h4m8](https://github.com/etcd-io/etcd/security/advisories/GHSA-xg4h-6gfc-h4m8)
(CVE-2026-73499, fixed in 3.6.14) and [etcd #22867](https://github.com/etcd-io/etcd/pull/22867) (3.6.18). The Kamaji
chart's default limits restart its controller in a loop once a tenant cluster exists (#1094).

**What the charts change.**

- `kamaji-etcd`: the StatefulSet's image, and `spec.defragmentation` of the DataStore. No object is added or removed; the
  selector, the service name and the volume claim template are the same, so the StatefulSet is updated in place.
- `kamaji-crds`: `DataStore.spec.defragmentation`, `.migration` and `.exclusive` and `TenantControlPlane.status.conditions`
  are new. No field goes. The DataStore of `kamaji-etcd` uses the first, and both are in wave 2: the run therefore
  applies `kamaji-etcd` only when `kamaji-crds` is in. Applied together, ArgoCD v3.6.1 cannot compare the new DataStore
  with the old CRD, starts no sync, and minutes later reports `kamaji-etcd` Synced at 0.19.0 with etcd v3.6.12 still
  running. The run no longer takes that for done either
  ([What this release moves](#what-this-release-moves-and-what-it-refuses), at its end).
- `kamaji`: the image, a Role and a RoleBinding `kamaji-manager-role(binding)` in `kamaji-system` (for the
  defragmentation), the resources and `--disable-telemetry`.

**No etcd gap.** The run first gives etcd three members and then replaces them one at a time, so the API of the tenant
clusters stays: [Three members of etcd](#three-members-of-etcd) has the order, what a run that stops means, and what a site
does that keeps one member. With one member its restart is a gap for every tenant cluster: `kubectl` and every controller there
fail for about 10 to 16 seconds, nothing is scheduled or scaled, and pods keep running and keep their network. Kubernetes restarts
a tenant API server after three failed probes (about 30 seconds; eight and about 80 seconds from cluster chart 0.2.1), with a growing back-off, so some can answer only later. The run
pulls the new image to the machine first.

**The data stays.** The volume stays bound to the pod's name. The chart's setup Jobs run at every sync and leave an existing
Secret and an existing `root` user as they are. The step is a patch on
the same storage version (3.6). The two released binaries were run one after the other on one data directory, with the
chart's flags and etcd's users on (a workstation, 2026-12-22): keys, revision, users and roles were there, and a user
still got `permission denied` outside its prefix.

**What is pinned.** The chart writes the server's image as `<repository>:<tag>` and has no field for a digest, so the
BOM's `image.tag` is `v3.6.18@sha256:…` and the pod runs that digest. `bom_verify.py` compares it, and the
defragmentation image, with the registry. The chart's label `app.kubernetes.io/version` still says 3.6.12: read the image,
not the label. The images of the chart's setup Jobs (`clastix/kubectl`, `cfssl/cfssl:latest`, `etcd:v3.5.6`) stay
unpinned, as before.

**Defragmentation.** etcd never gives space back by itself, and at its quota of 8 GiB it refuses writes from every tenant.
Kamaji now makes a CronJob in `kamaji-system` that runs `etcd-defrag` on Sundays at 03:00 UTC, one member after the other. While a
member defragments it answers nobody; with one member nothing takes over. So the rule lets it work only when

- at least 200 MiB can be won back, and
- the file and its live part together are under 90 % of the quota, because etcd writes a copy next to the file and the
  volume is as large as the quota.

On a workstation 500 MB of live data took 4.5 seconds, and 565 MB of dead data 0.14 seconds: the live part counts. Above
about 30 seconds tenant API servers restart (about 80 from cluster chart 0.2.1), and above about 45 the kubelet restarts etcd, which then starts again from the
old file. A file past the 90 % is left alone and needs an operator. `kubectl get datastore default -o wide` shows the last
result. For the CronJob Kamaji keeps a second Secret with etcd's root certificate in `kamaji-system`, next to the chart's.
etcd 3.6.18 is also the first 3.6 that makes the end of a defragmentation safe against a power loss.

**The controller's resources.** The BOM sets limits of 1 CPU and 1 GiB, and requests of 100m and 128 MiB. The controller
starts a manager with caches for every tenant cluster, so both grow with their number: upstream measured about 6 MiB and
12m CPU per cluster, with peaks of 1.2 CPU while 100 were being created
([benchmark](https://kamaji.clastix.io/reference/benchmark/), an older version). By that figure 1 GiB holds about 160
clusters. 26.12.4-edge needs less than 26.11.2-edge: it caches `kube-system` and `kube-public` of a tenant cluster
and no longer all its namespaces, it no longer leaves a directory in its memory-backed `/tmp` at every reconciliation, and
it no longer reads every Secret of the platform cluster each time.
**There is no setting for more:** the values are the BOM's. With many clusters watch the pod
(`kubectl -n kamaji-system top pod`, and restarts with the reason `OOMKilled`) before it reaches the limit. A value patched
by hand into the Application `pc-platform-kamaji` on the seed holds until the next run, which applies the BOM's value over
it. That is also what happens to a limit somebody set there as a workaround for #1094: after this move the
memory limit is 1 GiB, whoever wrote the field before.

**The installed controller gets them first.** Until wave 3 an upgrade works with the controller of 26.11.2-edge: the wait for
the tenants after each wave needs it, and so does the growth of etcd in wave 2. That version caches every object it watches
in every namespace of every tenant cluster. On a test site with two tenant clusters of 45,000 ConfigMaps each it needed 234 MB
and restarted in a loop also with 1 CPU and 256 MiB. So before anything of stage 9 that needs the controller the run (`internal/platformlife/kamajiroom.go`)

1. applies `pc-platform-kamaji` at the installed version with the resources of the BOM and nothing else changed. The version
   stays, so no API server of a tenant cluster is replaced; the controller's pod is, once;
2. waits until ArgoCD has synced that and the Deployment `kamaji-system/kamaji` is available. The stage says `Waiting for the
   installed Kamaji controller (26.11.2-edge) to be available …`. Only then does it note which tenants are down.
   A controller that goes down again after that holds the run too, before etcd grows, as `Waiting for the tenants: …
   Operator kamaji-system/kamaji …`.

It does nothing when both limits are there or larger already, and nothing once wave 3 has moved Kamaji. When one of the two is larger,
that one stays until wave 3. A Retry writes nothing again and waits in the same way. If the controller
does not stay up with 1 GiB, raise `spec.source.helm.valuesObject.resources.limits.memory` in that Application on the
seed: the run leaves a larger limit alone until wave 3 replaces it, and goes on by itself. **Tried on fakes, not on a lab.**

**No report to the vendor.** `telemetry.disabled` starts the controller with `--disable-telemetry`. That turns off all
reports of Kamaji: the counts of tenant control planes and data stores with an id of the cluster, every five minutes,
and one at every create, change and delete of a control plane, each with the Kamaji and Kubernetes versions, to `telemetry.clastix.io`. A platform on
a BOM up to 0.16.0 sends them when it can reach that address.

#### Three members of etcd

One etcd holds the state of every tenant cluster. With one member, each restart of it stops the API of all of them,
those with three control planes too. From chart 0.19.0 of `kamaji-etcd` on a run therefore gives it three members, and a new
platform starts with three. This is in `internal/platformlife/etcd.go` and `etcd_switch.go`. It was tried on a test
cluster and ran on test sites in the upgrade from 0.16.1, also with the portal's API killed in the middle of the growth, and with a Cancel followed
by a Retry.

**What it needs.** The plan has the row `etcd.members` (1 to 3) and refuses the run, as stage 1 does before anything
moves, when one of these is missing:

- **32 GiB on the boot store** of each Proxmox node of the group `kamaji`: two volumes of 8 GiB, and 16 GiB for snapshots,
  because a second one is written beside the first. A volume that is there from an earlier try counts. A new installation
  needs 16 GiB for the two more members; its Check does not count them.
- **Memory in the group `kamaji`** for all control planes, one of them twice (the largest), and 256 MiB for each member. With
  a BOM that names cluster chart 0.2.2 or later (no release has one) each member also requests 50 thousandths of a core, as much as a
  customer's control plane does from that chart on: without it a busy machine would serve etcd last. One
  machine of 4 GiB, as in the Homelab preset, has room for two tenant clusters with one control plane, and for none with
  three. Machines that are saved and not applied count on a Proxmox node where the group already runs: stage 7 of the upgrade
  adds them and waits for them before etcd grows. A node that is new to the group is refused until an apply has built the group there,
  and a larger size that is saved and not applied does not count: the upgrade would stop in stage 7. Better in all
  cases: add a machine to the group with an apply before the upgrade: no machine is replaced for it, and the new one can
  [disturb every address](#which-machines-answer-for-the-addresses) for some seconds. Larger machines help too, but an apply **replaces the
  ones that run**. When the group has one, every customer API is away for that: 104 seconds and 6 minutes 54 seconds where it was measured
  ([table](#what-stops-and-for-how-long)). Tell the customers before.
- **Both Secrets** `kamaji-etcd-certs` and `kamaji-etcd-root-client-certs`, signed by the same CA. With one missing the
  chart would make a new one that the store does not accept.
- **No volume of an earlier growth** (`data-kamaji-etcd-1`, `-2`) beside a store with one member.

Before it changes the store the run also stops when what is there does not fit together. It compares the record, the StatefulSet, the
volume claims, etcd's own member list, and the addresses that Kamaji's DataStore and the Application of `kamaji-etcd` give the
tenant API servers. A member is in those addresses only after it had a vote. So a member that is missing from etcd's list, a
volume that is gone or a StatefulSet with fewer replicas ends the run with `etcd_stopped`, also when the record was restored from
before the growth.

A disk on which one write in a hundred takes over 10 ms to sync is a warning: three members write three times as much to
it, and can lose their leader for a moment.

**The order**, in wave 2 right before the Application of `kamaji-etcd` moves:

1. An admission policy (`proxcloud-kamaji-etcd-replicas`): nobody lowers the replicas of `kamaji-etcd` any more, neither an
   older portal nor `kubectl scale`.
2. A snapshot on a volume of its own (`kamaji-system/proxcloud-etcd-snapshot`), verified, with its revision and hash in
   `status.etcd.snapshot`.
3. The certificates, issued again from the same CA with the names of three members, until the CA's own end. The chart signs
   them for one year and never again, so this is also done for a new platform and for one with one member. No pod restarts
   for it. `status.etcd.certsEnd` is the date.
4. The second member joins without a vote. The third one's pod gets its volume and its image.
5. The second member gets its vote, the third is added, starts and gets its vote. This part takes seconds: in between etcd has
   two votes, and the loss of either machine would stop it. A Cancel waits until it is over. It does not begin while the machine
   of the third pod is not Ready or takes no pods, or its volume claim is not bound, also not at a Retry.
6. The API servers of each tenant cluster are replaced once, one cluster at a time, to know all three members (below).
7. The first two members are replaced, one at a time, only when all three answer and none of their pods is being deleted. The
   first one also waits until no API server knows it alone: the message names the cluster it waits for.

A later change of etcd, such as a new image, replaces the members in the same way, from the last to the first. The upgrade from
0.17.0 to 0.17.1 does not change it. One to a BOM that names cluster chart 0.2.2 or later would, for the CPU request above: the plan
then has the row `etcd.cpu`. Three members are replaced one at a time, and the customer APIs keep serving. A single member restarts, and
every customer API is away for that; while a tenant cluster there has several control planes such an upgrade is refused, until
`etcdMembers` is 3 and there is room for it.

**The switch of a tenant cluster's API servers.** Kamaji starts the new API servers, and the old ones stop as soon as the
new ones are Ready, while the load balancers still send to them. The run moves the Service to the new ones first.

1. It pauses every tenant control plane (`kamaji.clastix.io/paused`, with its own mark `proxcloud.io/etcd-endpoints`), then takes one
   at a time.
2. The selector of the control plane's Service names the old API servers alone, by their `pod-template-hash`, and the new ones start
   beside them. The Deployment is held meanwhile (`paused`, `minReadySeconds`, `progressDeadlineSeconds`), so it stops no old one.
3. When all new ones are Ready, an EndpointSlice of the run (`<control plane>-proxcloud-agents`) adds them to the Service for the
   konnectivity port alone, and the run waits until each of them has a konnectivity agent: webhooks, aggregated APIs, `logs` and
   `exec` go through one.
4. The selector then names the new ones alone. The run waits until no EndpointSlice names an old one, and 5 seconds more, and
   reads the selector again.
5. It ends the hold: the Deployment stops the old ones. The run deletes no pod.
6. When they are gone Kamaji gets the cluster back and writes its own selector.

Step 2 has 5 minutes from the start of the new API servers. After that Kamaji gets the cluster back while they start, so that
a setting that keeps them from starting can be corrected. The wait of step 3 has 5 minutes of its own, from the moment
the agents can look. It also ends then when the run cannot ask an API server for its agent; its message says which one and why.

**Two rare cases** in which requests that need an agent (webhooks, aggregated APIs such as metrics, `logs`, `exec`) can fail for some
seconds with `No agent available`. Other requests need none:

- **The new API servers need more than 5 minutes to get Ready**, for example while a machine is added for them. Kamaji's Service
  then names each one as soon as it is Ready, before it has an agent. How many requests fail was not measured.
- **The control plane goes back to settings it had before.** Kubernetes then takes the old ReplicaSet again, whose age is over the 5
  minutes from the start. Measured once on a test cluster: 63 of 2,059 new requests through konnectivity failed, all within 14
  seconds, and none of the others. An upgrade, and turning autoscaling on for the first time, make new settings.

- **When the run stops in between, nothing goes on by itself**, for however long: the API servers that the Service names serve until
  the next run finishes that cluster, as its first step. A setting of the cluster that is changed meanwhile is taken into the same
  replacement by that run, and has no effect before it. Do not take the annotations or the hold off by hand. While the Service names
  the old ones alone, the new ones do not step in when the old ones are lost with their machines: the next run lets them.
- One case is left: a customer changes a setting in the second in which the replacement ends. Kamaji then rolls it out as it does
  every such change, without the steps above.
- **The new ones get `--shutdown-delay-duration=10s`**, unless the cluster has API server arguments already: a later replacement that no run
  makes then closes the port only after the load balancers know.
- **The konnectivity agents get `--sync-forever=true`**, unless they have arguments of their own, and are replaced once for it, one
  machine at a time. Without it an agent that has as many servers as there are API servers looks for no new one before an old one
  stops. Each agent then opens a connection a second, about 2% of a CPU core for each machine of the cluster, half of it at the
  API servers.
- **A cluster with one machine has one agent:** webhooks, `logs` and `exec` fail there for the seconds in which it is replaced.
- **A connection that stays open** (a watch, `kubectl logs -f`, the kept connection of a client) is closed once and must be made
  again. The API server ends it with an HTTP/2 GOAWAY, or a close, when it stops. A request sent on it in that same moment is
  either not taken, which the GOAWAY tells the client, or answered `503` with `Retry-After: 1`. `kubectl` and what is built with
  client-go sends it again by itself in both cases, as long as it still has the body, which it has for objects and not for a
  stream. A write whose connection broke without an answer is not sent again: the client gets the error and has to look whether it
  was taken. Another client has to do all of this itself. There is no setting of the API server without that moment:
  `--shutdown-send-retry-after` answers `429` in its place.
- **Measured** on a test cluster of one machine, through a node port, with Kamaji 26.12.4, Kubernetes 1.36.8 and three API servers.
  Nothing repeated a request.

| Failed requests | new connections | open ones | through konnectivity, new connections | through konnectivity, open ones |
|---|---|---|---|---|
| Five switches; in one of them the run was killed at three points, and a setting changed after each | 0 of 33,186 | 0 of 33,185 | 0 of 10,563 | 49 of 11,035, each a connection that was closed |
| One switch of a cluster with one API server | 0 of 6,040 | 3 of 6,040 (`503`) | 0 of 1,779 | 10 of 1,983, the same |
| A plain rollout, from API servers with the flag | 0 of 5,025 | 0 of 5,025 | 21 of 1,614 | 9 of 1,672, the same |
| A plain rollout, from API servers without it | 33 of 5,007 | 9 of 5,006 | 32 of 1,624 | 31 of 1,667 |

  In seven earlier switches, before the run waited for the agents, 3 of 38,884 requests on open connections failed.

  Not measured in these tests: the autoscaler's change through ArgoCD, a load balancer address, a webhook itself (the requests through konnectivity were reads of a pod through the API
  server), and a client that repeats. Webhooks and the metrics API were measured [on test sites](#what-stops-and-for-how-long).

The autoscaler's change of the control planes ([Node autoscaling](#node-autoscaling)) uses the same steps. The cluster chart it needs,
0.2.0, has both arguments already, so it replaces no agent.

**When the run stops.** The stage has 20 minutes for each finished part and each tenant cluster. It ends with
`etcd_stopped`, or with `tenants_unhealthy` for the API servers of a cluster, and the message says what it waited for.

- **Everything serves**, unless etcd has no majority (below). No step takes a member away, and a cluster whose turn has not come keeps its API servers.
- **Tenant clusters that wait stay paused:** they cannot be changed until a Retry, and one that is deleted goes at the Retry.
  The message of the run and of its failed stage names them. So press Retry soon. `pc-sandbox` among them is the platform's own
  cluster for sandboxes.
- **The cluster it was at** is named apart: it serves, and its settings can be corrected before the Retry, which takes them.
  `status.etcd.paused` holds both.
- **Retry goes on** where the store stands: it reads the members, the pods and the paused clusters, and repeats nothing. An
  answer of etcd that was lost is found in its member list.
- **Between two votes and three** the next look of the run starts with exactly that, before any other component. Until then
  do not drain a `kamaji` machine.
- **"etcd has no majority"**: bring back the machine and the volume of the member the message names, and delete neither.
  Until then the tenant API servers cannot write. The run adds and removes no member meanwhile.
- **"new pods are Ready; the old ones serve"** (`tenants_unhealthy`): the new API servers of the tenant cluster the message names
  do not start, and it holds the clusters behind it. Read the logs of its newest API server pods. A wrong sign-in setting
  (an issuer that is not `https`) is one cause: have its owner correct the setting, then Retry. The run takes the corrected
  one, from 5 minutes after the new API servers were started. A Cancel waits for that cluster too, up to the end of the stage's time.
- **Another cluster or member id** than the record's, or a member the platform does not know: somebody changed etcd by
  hand. The run changes nothing, whenever it asks etcd. Look at `etcdctl member list` before anything else. After a
  restore or a repair you made on purpose, run the `kubectl annotate` command of the message
  (`proxcloud.io/etcd-identity` on the StatefulSet), then Retry: it accepts exactly the ids the message names.
- **"etcd does not list kamaji-etcd-N any more"**: see the next paragraph.
- **Do not delete the StatefulSet `kamaji-etcd`** while a run has not finished, also not with `--cascade=orphan`: it comes back
  without the hold on its members, which are then replaced without a check in between.

**A member that etcd no longer lists.** Somebody took it out, or the store was restored from a snapshot with fewer members. No run
adds it again, because its pod would start with the old volume. The stopped run leaves the pod `proxcloud-etcd-tools`, which has
the certificates. For member 2, with member 0 in the list:

```bash
E=kamaji-etcd.kamaji-system.svc.cluster.local
kubectl -n kamaji-system exec proxcloud-etcd-tools -- etcdctl --endpoints=https://kamaji-etcd-0.$E:2379 member list
kubectl -n kamaji-system exec proxcloud-etcd-tools -- etcdctl --endpoints=https://kamaji-etcd-0.$E:2379 \
  member add kamaji-etcd-2 --learner --peer-urls=https://kamaji-etcd-2.$E:2380
kubectl -n kamaji-system delete pvc data-kamaji-etcd-2 --wait=false   # what it holds belongs to the member that was taken out
kubectl -n kamaji-system delete pod kamaji-etcd-2                     # comes back with an empty volume and joins
```

Then Retry twice. The first one stops with the member's new id and names the `kubectl annotate` command that accepts it; the second,
after that command, gives the member its vote. When two are missing, add the lower one first and give it its vote by hand
(`etcdctl member promote <id>`, sent to the member that leads, once it has caught up) before you add the other: etcd takes one member
without a vote at a time. **Tried in the unit tests only**, not on a cluster.

**A volume claim of a member that is being deleted** (`data-kamaji-etcd-N`, `etcd_stopped`): the claim stays as long as the member's pod
runs, and the next pod would get an empty volume. The run therefore restarts no member. Do not restart the pod. When the other two members
answer, take the member out (`etcdctl member remove <id>`, with its id from `member list`), then go on with the commands above.
**Tried in the unit tests only**: that the run stops.

**The snapshot is for a disaster only.** No run restores it. A restore loses every change since, and gives the store a new
identity. It goes with the platform at a Remove. When you trust the upgrade you can give its space back:
`kubectl -n kamaji-system delete pvc proxcloud-etcd-snapshot`.

**A site without the room** sets `spec.clusters[0].etcdMembers` to `1`: one member, with a gap at each of its restarts. The page
has no field for it. Read the installation, change the one value and save it with the API, then apply:

```bash
curl -s -H "Authorization: Bearer $TOKEN" $API/admin/platform/installations/<id> \
  | jq '.data | {name, rev, spec} | .spec.clusters[0].etcdMembers = 1' > installation.json
curl -s -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  --data @installation.json $API/admin/platform/installations/<id>
```

- An upgrade that restarts the member is refused while a tenant cluster has several control planes. It is asked again right
  before the restart. An apply that does not restart it goes on, with a warning.
- From then on nobody can create a cluster with three control planes there. Right before the restart the run applies the
  admission policy `proxcloud-single-control-planes`, which refuses such a control plane on the platform cluster. The portal
  refuses it (`409`) as soon as the run has written `status.etcd.members`, at the start of the same step. A
  cluster asked for before that waits without a control plane: delete it. Both end when a run has ended the growth to three members.
- `1` is refused once the store has more than one member. `3` or no value is three; a save that leaves the field out keeps what is
  stored.

**A services cluster the installer built** is not grown: `make install` leaves an etcd with one member as it is and gives
a new cluster three ([install.md](install.md#stages)). It does not replace the members of a store that runs, so one built before the CPU
request keeps going without it ([by hand](install.md#a-cpu-request-for-an-etcd-that-runs)).

**What it does not cover.** All members can be on one `kamaji` machine, or on one Proxmox node: the loss of a machine with two
of them stops the tenant APIs until it is back. At the end of the step each run records on how many machines and Proxmox nodes they are
(`status.etcd.machines`, `nodes`), and the portal goes by it: no high availability with one machine, a note below three Proxmox nodes. A
machine that is added later gets no member by itself ([what to do](#how-to-become-highly-available)). An older portal does not know the three members: the policy stops its apply at
`kamaji-etcd`, but that is after it has put older charts back, CloudNativePG's among them, and every tenant database restarts
for that. Do not start one.

#### A database operator move

The BOM of 0.17.0 moves `cnpg` from chart 0.29.1 (operator 1.30.1) to 0.29.2 (1.30.2). **No database restarts for it.**
Tried on a test cluster. On test sites no write on a new connection failed in the upgrade from 0.16.1, with one PostgreSQL instance and with three.

- **How:** the operator runs with `ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES`. It swaps its instance manager inside each
  running database pod, and PostgreSQL keeps running. With one and with three instances, both with backups on and with
  clients that wrote all the time, no write failed, open sessions stayed and no pod was created again. A backup made after
  the move and a restore from it held every row.
- **The setting must be the string `"true"`.** As a boolean the ConfigMap is refused, the new operator starts all the
  same, and every database restarts. Turning it off later restarts them too. An apply of a platform on a BOM before this
  one renders no such setting.
- **What you still notice:** while the operator restarts, no database is created, changed or failed over. The database
  pods go on showing the old operator's image.
- **The backup plugin does not move.** It runs as a sidecar in every database with backups, so a new version creates
  their pods again: with several instances the database takes no writes for 7.5 to 14 seconds. `barman-cloud` stays at chart
  0.8.1 (plugin v0.15.1). The next plugin's fix, that a failed backup is no longer taken for a good one when the
  catalog is read, waits until there is a move without that gap.
- **Before the first wave the run shortens the next restart of every database**, for the restarts a customer or a later
  drain makes. It writes to each `Cluster` with the label `app.kubernetes.io/managed-by: proxcloud`, and only where a
  field has CloudNativePG's default; this restarts nothing and changes no chart pin:
  - `smartShutdownTimeout: 5`. The default is 180 seconds, in which the database refuses new connections and waits for
    the open ones: away for over three minutes with clients connected (measured: 200 s, against 21 s with 5).
  - `primaryUpdateMethod: switchover`, with several instances. The replicas restart first; then the old primary shuts
    down and an updated replica takes over, with no writes in between. The default restarts the primary in place. 4 to 9
    seconds without writes, against 19; with backups the longest was 14. Turning backups on still restarts the primary in
    place. A new database gets the same from chart 0.6.2. Also on a database whose timeout was set by hand.
  - TCP keepalive (`tcp_keepalives_idle` 60, `_interval` 10, `_count` 3) where the `Cluster` names none, which PostgreSQL
    reloads: a [silent connection](managed-dbaas.md#silent-connections) whose other end is gone ends after 90 seconds.
  - `max_slot_wal_keep_size`, a quarter of the disk, with several instances and backups and where the `Cluster` names none,
    also a reload: the log kept for an instance that does not follow [has a limit](managed-dbaas.md#when-the-disk-is-full).
    One that is further behind at that moment loses its place at the next checkpoint and reads the backups. A database without
    backups gets no limit, because such an instance could not catch up.
- When such a patch fails the run stops before the wave under `workload_api_unreachable` and tries again. When the
  operator was down before the upgrade it goes on, because the operator has to admit the patch and the upgrade may be
  what repairs it, and asks again after the wave of `cnpg`. So one database whose patch the running operator refuses holds the
  upgrade there; the message names it.
- **Until the platform is upgraded, a restart is still long.** After the portal's own upgrade a customer who
  turns backups on, or restarts a database, still waits over three minutes with clients connected; the console says so. Upgrade the platform soon after the portal.
- **What the chart changes:** the operator's image, new optional fields in the CRDs, and one verb of the operator's
  ClusterRole (`delete` on leases). Nothing is added or removed, no immutable field differs.
- **No PostgreSQL version changes:** the database chart names the image of every database. CloudNativePG no longer
  supports PostgreSQL 14, which upstream stopped fixing on 2026-11-12. The operator does not refuse one that runs;
  plan its move to a newer major version.
- A backup or a restore that runs during the move can fail and must be started again.

#### A cert-manager move

cert-manager is on the seed and on the platform cluster, and moves only in an upgrade that changes no
k3s, Kubernetes version or node image (the pair gate above). The seed's charts sync
in stage 6, after the seed's k3s (stage 5a), and the platform cluster's in stage 9, after the roll: in
one run the old chart would meet the new Kubernetes first. A release that moves cert-manager next to
such a change refuses the upgrade with one line per cert-manager row: "not supported by this release:
a third-party chart moves only in an upgrade that changes no k3s, Kubernetes version or node image,
and this one also changes …. First finish an upgrade to a release with this one's Kubernetes version
(…), k3s (…) and node image (…), with that release's build, then start this one". Upgrade with the
build of that release first (its BOM is the target an apply of that build offers), then with this one.

There is no way back: a platform does not go back to a BOM it left, and cert-manager documents no
downgrade. Its upgrade guide advises a backup of the cert-manager resources first; on the seed and on
the platform cluster:

```sh
kubectl get certificates,issuers,clusterissuers -A -o yaml > cert-manager-backup.yaml
```

Read the preflight row `certificates` before and after ([api.md](api.md)): it is `ok` when the three
cert-manager Deployments are available on both clusters and every Certificate is Ready, and a warning
that names each one that is not. It never fails and no run waits on it, so a Certificate that was not
Ready before the upgrade (an Issuer removed by hand) does not hold the run; fix it on its own. A
Certificate that is not Ready keeps the certificate its Secret holds until a new one is issued. The run's
own gate is the wave: if the chart's `startupapicheck` fails, the sync fails; the run starts it once
more, and when that one fails too the stage fails `component_unhealthy` with what the sync failed on.
Retry walks the waves again; cert-manager is recorded at its new version (`status.components`) only
after its wave passed.

**What holds the wave.** ArgoCD creates the chart's `startupapicheck` Job when the sync's hooks
start, not once the new webhook pod is Ready. On the lab it was created before the new webhook pod
was Ready on both clusters (on the seed 36 seconds before), and it checked the new webhook only
because its own image pull took longer. On a site that already has the v1.21.3 images the Job may
check the old webhook. The wave holds anyway: it waits until ArgoCD reports the three Deployments
rolled (the Application Healthy against the new chart, compared with the new source) and the sync,
the Job included, Succeeded.

**On a lab, one sample.** The drill of the candidate `v0.10.2-rc.1` (2026-11-21: one lab, a seed of
one VM, a platform cluster of four nodes on 1.36.6, one tenant cluster at 1.36.6 and one database,
probed every 2 seconds) moved a platform from the BOM of 0.10.1:

- **One run of 3 minutes 8 seconds**, no retry: stage `seed-platform` 98 seconds, stage
  `workload-platform` 84 seconds, every other stage under 4.1 seconds.
- **The rollout.** On each cluster the three new ReplicaSets appeared 9 to 11 seconds after ArgoCD's
  operation began, and their pods were Ready 20 to 53 seconds later (the images pulled from
  quay.io). Each Deployment kept a Ready pod in every look. The `startupapicheck` Job took 32 to 47
  seconds from created to succeeded. The CRDs stayed `v1` only (storedVersions `[v1]`), and the
  Role and RoleBinding `cert-manager-tokenrequest` were removed.
- **No Certificate issued again.** Each of the 11 (5 on the seed, 6 on the platform cluster) kept
  its revision, its Secret's serial and its notBefore, and was Ready in every look.
- **No webhook gap.** No server-side dry run against the webhooks of cert-manager or of Cluster API
  was refused, the CA bundles stayed as they were, and ArgoCD did not loop on Kamaji's Applications.
- **Tenants.** The tenant API and the database failed no look; no tenant pod restarted, no machine
  was replaced and nothing was written on Proxmox.
- **After the move.** A new Certificate was Ready in about 1 second on each cluster. A renewal of
  `capi-serving-cert` (`cmctl renew`) issued a new certificate in 1.5 to 1.7 seconds, and the
  cainjector put the new CA on Cluster API's webhook configuration and CRD within 3.4 seconds. A new
  tenant cluster and a new database were created and deleted.

**A seed of one VM is slow for about half a minute.** While the seed pulled and started the new
images its API answered every call slowly for about 30 seconds, cert-manager's and every other's
(up to 3.1 seconds, one client timeout of 4 seconds); nothing was refused. The platform cluster's
answers stayed under 1.1 seconds.

**v1.21.3 to v1.21.4** (the BOM of 0.17.0) is a patch: the images, the version labels and one description in the
Certificate CRD differ, and no object is added or removed. It ran on test sites in the upgrade from 0.16.1, on
the seed and on the platform cluster. One of its fixes can issue a certificate again: a Certificate made from an Ingress or a
Gateway that names the same DNS name twice loses the repeat. The platform makes none that way.

**Not drilled.** The installer path (stage 40 at `make upgrade`, stage 50 at the next `make
install`, and the two Certificates and the Issuer of plugin-barman-cloud on the services cluster);
the moves from 0.10.1-rc.1 and 0.10.1-rc.2; the refusal on a real platform on a BOM from 0.8.0 to
0.10.0 (a unit test only); a site that already has the v1.21.3 images; a failed `startupapicheck`,
`component_unhealthy` and the Retry after it; a seed of more than one node and a production site.
The figures are one lab's. There is no way back to try.

The rest of this subsection is the record of the moves to the BOM of 0.10.0 and the ones before
it, none of which replaced a machine. The plan to the BOM with Kubernetes 1.36.6 holds the same
rows and, in addition, the ones of [Upgrade to Kubernetes 1.36.6](#upgrade-to-kubernetes-1366).

From the BOM of 0.8.0, 0.8.1 or 0.8.2 to that of 0.10.0, the plan has these rows and no
other: `pc-platform` from cluster chart 0.1.13 to 0.1.15, `capi`, `capi-tenant` and `platform` from
platform chart 0.1.2 to 0.1.3, `tenantCharts.kubernetes` to 0.1.15, `tenantCharts.database` to 0.5.2,
and the release. All four
charts list the installed version in `upgradeFrom`, and the release's check found that chart
0.1.15 renders the platform cluster's control plane and templates as 0.1.13 and 0.1.14 did, so no machine is
replaced. After the upgrade the platform can go from 1 to 3 control plane machines, Replace works,
and new tenant clusters get the health check. From the BOM of 0.9.0, of one of its candidates or of 0.9.1 the plan has four changes:
`pc-platform` from 0.1.14 to 0.1.15, the two tenant charts and the release. A build of `main`, whose BOM is a `-dev` one,
refuses the move for that reason alone; the release `v0.10.0` allows it, as its candidate `v0.10.0-rc.1` did for a lab (the candidate's BOM is `0.10.0-rc.1`; run there from 0.9.1 on 2026-11-20, without a tenant cluster or database; from that BOM to `0.10.0` the plan has one change, the release, record only; no move to `0.10.0` itself was run); the releases `v0.9.0` and `v0.9.1` allowed the move to their BOM (chart 0.1.14), as the candidates
`v0.9.0-rc.1` and `v0.9.0-rc.2` did for a lab ([ci-release.md](ci-release.md#release-candidates)). From the BOM of 0.8.0 to
that of `v0.9.0-rc.1` it was run on a lab without tenants (2026-11-19): six changes, and no machine
replaced. Not run on a lab: the move from 0.8.1 or 0.8.2, the move to `0.9.0-rc.2`, to `0.9.0` or to `0.9.1`, three control
plane machines, and the health check on a cluster made before the upgrade. From the BOM of 0.9.0, or of
one of its candidates, to that of `0.9.1` the BOMs differ in the release line alone: the plan lists one
change, record only, and nothing is synced for it; not run on a lab either.

Every other difference refuses the whole upgrade, each with its own line in the plan and in the
`409 upgrade_refused` of a run. All lines begin with "not supported by this release":

| Entry | Why it is refused |
|---|---|
| `kubernetes.version` to an older version | "Kubernetes never goes back" |
| `kubernetes.version` more than one minor ahead | "one minor at a time: go through 1.<n+1> first" |
| `kubernetes.version`, `kubernetes.nodeImage` or `images.kubeVip` when the target's cluster chart is older than 0.1.15 | "the BOM names cluster chart X, which cannot order a rollout" |
| `kubernetes.nodeImage` on an installation with `nodeImage.mode: templates` | "this installation names its own node templates; the roll needs the BOM's image" |
| `seed.image` | Only a rebuilt seed would boot it, and a ready seed is never rebuilt |
| `seed.k3s` to an older version | "k3s never goes back" |
| `seed.k3s` more than one minor ahead | "one minor at a time: go through 1.<n+1> first" |
| `seed.k3s` at the same version with another sha256 or URL | A published k3s version does not change |
| `images.kubeVip` without a new node image | It is in the control plane's machine spec: the control plane machine would be replaced. kube-vip moves only together with a new node image, when the control plane is replaced anyway |
| `capi.seed.*`, `capi.workload.*` | The Cluster API providers are upgraded (`clusterctl upgrade`) only by a later release. The image of the Proxmox provider moves at its version (`images.capmox`, above) |
| `images.capmox` from a BOM that names one to a BOM that names none | A platform that runs this release's build of the Proxmox provider does not go back to a BOM without one |
| A third-party chart not on the move allow-list: `argocd`, `metallb`, `rustfs`, even when its entry has `upgradeFrom` | Not in this release, as a move (the `rustfs` stores are still addable as class `added`, above). The allow-list is `thirdPartyMoves`: cert-manager on both clusters, and `cilium`, `cnpg`, `barman-cloud`, `kamaji-crds`, `kamaji`, `kamaji-etcd`, `proxmox-csi`, `mariadb-operator` on the platform cluster. A chart joins it in the release that reads its move ([Third-party chart moves](#third-party-chart-moves)) |
| An allow-listed third-party chart (`cert-manager`, `cilium`, `cnpg`, `barman-cloud`, `kamaji-crds`, `kamaji`, `kamaji-etcd`, `proxmox-csi`, `mariadb-operator`) in an upgrade that also has a `seed.k3s` or `machines` row | "a third-party chart moves only in an upgrade that changes no k3s, Kubernetes version or node image" ([Third-party chart moves](#third-party-chart-moves)) |
| An allow-listed third-party chart at a version that does not list the installed one in `upgradeFrom`, the same version with another digest, or values changed other than by the pair's sanctioned delta (`thirdPartyDeltas`) | As for a chart of the product; the values delta is one row per move |
| A chart of the product at a version that does not list the installed one in `upgradeFrom`, or the same version with another digest | The release did not check that move |
| A component added or removed, or changed in its wave, install mode, namespace, node group, chart source or values | A run moves only a chart version |
| `controlPlane.memory` (without "not supported by this release") | A control plane machine has under 6 GiB: [raise it with an apply first](#memory-of-the-control-plane) |
| The target's `release` ends in `-dev` | No later build carries a development BOM, so the platform could afterwards be applied by that one build alone |

So a release whose cluster chart changes a machine or bootstrap template by itself (a NIC option
on the machines, a kubelet argument) still reaches new installs only: the roll replaces machines
for a new Kubernetes version or node image, and its check refuses any other template change next
to it. The release notes of such a release must say so.

### Upgrade to Kubernetes 1.36.8

**Drilled on a three-node lab (2026-12-18).** The BOM of 0.16.0 names Kubernetes 1.36.8, k3s
`v1.36.8+k3s1`, the node image built for it (`ubuntu-2604-k8s-1.36.8-20261216002352-6d27c72c6094`, exported,
published and attested by run
[49682933500](https://github.com/mutex-solutions/proxcloud/actions/runs/49682933500), see
[vm-artifact-publishing.md](vm-artifact-publishing.md)) and kube-vip v1.3.2. A lab drill build carrying this BOM
upgraded a platform installed at the 0.15.3-rc.1 BOM (one control plane machine, one machine per group, three
nodes), probed once a second from the portal host:

| Unit | Gap measured |
|---|---|
| Seed's k3s `v1.36.6+k3s1` to `v1.36.8+k3s1` (part **Seed and node image**) | Seed API: 2 s. Platform API VIP: none |
| Control plane machine, kube-vip v0.8.9 to v1.3.2 | Platform API VIP: 57 s in four stretches over about a minute, while the one control plane machine was replaced (no second one holds the VIP meanwhile), then one 1 s miss |
| system, kamaji and dbaas machines | Platform API VIP: none |

Every node ended Ready at v1.36.8 and the kube-vip static pod ran v1.3.2 at the pinned digest with no restart.
The roll stalled at each old machine on that lab's Proxmox VE (pve-manager 9.3.1), with the upstream provider
image the drill build still ran: see
[Known issue: old machines are not deleted on pve-manager 9.2.30 and later](#known-issue-old-machines-are-not-deleted-on-pve-manager-9230-and-later)
and the provider image this release sets instead.
1.36.8 is two patch levels
up from 1.36.6 (1.36.6 to 1.36.8), within the `k8sStep` rule; the k3s move is a patch
(`v1.36.6+k3s1` to `v1.36.8+k3s1`).

**What the BOM changes.** Four pins: `kubernetes.version` 1.36.6 to 1.36.8, `kubernetes.nodeImage`
to the 1.36.8 image, `seed.k3s` to `v1.36.8+k3s1` (its binary's sha256 and the install script's,
the last byte-identical to the 1.36.6 tag's) and `images.kubeVip` v0.8.9 to v1.3.2. Nothing else:
no chart, no Cluster API provider version, no clusterctl image, no seed image. The BOM also names the image of
the Proxmox provider since then (`images.capmox`, [The provider image](#the-provider-image)). kube-vip is a major-version
jump with no upstream upgrade guide, and one upstream change (#1724) reworked how it reads its
environment variables; the static pod's nine settings (`cp_enable`, `vip_interface`, `address`,
`port`, `vip_arp`, `vip_leaderelection`, `vip_leaseduration`, `vip_renewdeadline`,
`vip_retryperiod`) all still exist in v1.3.2, and the chart's control plane template
(`deploy/charts/proxmox-kamaji-cluster/templates/control-plane-kubeadm.yaml`) sets every one of them
explicitly (the lease 60/40/5 seconds through `vipLease`, `vip_interface` empty for auto-detection),
so kube-vip's own changed defaults do not apply to the render. The lab drill measured the API gap while the
VIP holder was replaced (the table above).

**The plan, from every kept BOM.** This is the move to the BOM of 0.16.0, made with the `v0.16.0` build. The BOM of
0.17.0 has the same Kubernetes pins and also moves third-party charts, so of the older platforms it takes those on 0.16.0-rc.1, 0.16.0 and
0.16.1 only, and from 0.17.0-rc.1 it moves the release row alone
([What this release moves](#what-this-release-moves-and-what-it-refuses)). Every kept BOM before 0.16.0-rc.1 names 1.36.6 (0.10.1-rc.1 to 0.15.3) or 1.35.10
(0.8.0 to 0.10.0 and their candidates); 0.16.0-rc.1 (and 0.16.1) is on 1.36.8 with the pins of 0.16.0, so between them the plan has the
release row alone, record only, and replaces no machine. From the 32 kept BOMs on 1.36.6 that pin cert-manager v1.21.3
(0.10.2-rc.1 to 0.15.3) the move is allowed and has the `roll` row, the two `machines` rows, the
`seed.k3s` row with its four `site` rows and `images.kubeVip` among the machines rows, the
`images.capmox` row (kind `provider image`), and the
chart and tenant rows of the starting BOM ([What this release moves](#what-this-release-moves-and-what-it-refuses)
holds the rows per BOM); cert-manager stays where it is, since the pair gate lets no third-party
chart move with a move that replaces machines. From the 12 kept BOMs that pin cert-manager v1.20.2
(0.8.0, 0.8.1, 0.8.2, 0.9.0-rc.1, 0.9.0-rc.2, 0.9.0, 0.9.1, 0.10.0-rc.1, 0.10.0, 0.10.1-rc.1,
0.10.1-rc.2 and 0.10.1) the plan refuses the whole move: both `seed/cert-manager` and
`workload/cert-manager` carry the pair gate's sentence (v1.20.2 to v1.21.3 next to
`kubernetes.version`, `kubernetes.nodeImage`, `seed.k3s` and `images.kubeVip`), `allowed` is false,
and an apply answers `409 upgrade_refused`, for the seed part and the platform part alike. Such a
platform first upgrades to a released BOM that pins v1.21.3, then to 0.16.0:

- From 0.10.1-rc.1, 0.10.1-rc.2 or 0.10.1 (Kubernetes 1.36.6): to `0.15.3` (or `0.10.2`) directly,
  then to 0.16.0.
- From 0.8.0 to 0.10.0 and their candidates (Kubernetes 1.35.10): to `0.10.1` with the `v0.10.1`
  build first (both parts; the move the 0.10.2 paragraph above describes), then to `0.15.3` (or
  `0.10.2`), then to 0.16.0. A move straight from them to 0.15.3 is refused like the one to
  0.16.0: it also changes Kubernetes and k3s next to cert-manager.

`Classify` and `PlanFor` give these answers for every pair (`TestRefusedPreviousBOMsReachThisBOMThrough0160`).
The plan refuses a BOM whose k3s or Kubernetes is ahead of this one (installer pins stay one minor
behind, as ever).

**Tenants keep their version.** No tenant cluster and no database is upgraded. Stage 10 offers 1.36.8
to the Kubernetes provider next to the versions it has, **only once the 1.36.8 node image is
published on every node the provider uses**, as it did for 1.36.6
([What a tenant can use after the install](#what-a-tenant-can-use-after-the-install)).

**The installer path stays on 1.35.10 and v0.8.9.** `installer/playbooks/group_vars/all/versions.yml`
keeps k3s `v1.35.10+k3s1`, `services.k8s_version` 1.35.10 as [Upgrade to Kubernetes 1.36.6](#upgrade-to-kubernetes-1366)
explains, and `kube_vip` v0.8.9: that pin is the services cluster's static pod image, which the chart's
default renders and `TestChartKubeadmControlPlaneMatchesTheInstaller` compares with the chart. The
platform's own kube-vip v1.3.2 moves only with the console's upgrade, whose render passes the BOM's
image to the chart explicitly, so no chart bump is needed. `TestBOMMatchesInstallerVersions` no longer
compares `kube_vip` with the BOM's `images.kubeVip` for that reason; every other pin it compares stands.

### Upgrade to Kubernetes 1.36.6

**Run on one lab, and on one production site of one Proxmox node.** The candidate `v0.10.1-rc.1` was the first release with
this BOM ([ci-release.md](ci-release.md#release-candidates)). Its drill on 2026-11-20 (three Proxmox
nodes on one shared lab disk, one control plane machine, one tenant cluster and one database under a
write loop) ran part "seed" to the end and the control plane's unit of part "platform", and stopped
there: the old control plane machine's Node object stayed in the cluster and the run waited for a
node count that could not come true (`nodes_timeout`; corrected since, see
[The platform cluster's machines](#the-platform-clusters-machines)). The figures marked "one lab's
sample" below are that drill's and those of the second one: one run each on one lab, not a promise
for a site. The candidate `v0.10.1-rc.2` carries the corrections and cluster chart 0.1.16 in its
BOM, `0.10.1-rc.2`. Its drill on the same lab (2026-11-20, on the platform the first drill had left
after the control plane's unit) got out with one Retry, replaced the units `system`, `kamaji` and
`dbaas` with one more machine first, was paused once and resumed, and ended with every machine on
1.36.6 and no Node left behind. The release `v0.10.1` has the BOM `0.10.1`, with the pins of
`0.10.1-rc.2`; its code differs from that candidate's in the wait for the tenants between two
units, corrected after the second drill. One production site moved on `v0.10.1` (2026-11-20: one
Proxmox node, the platform's disks and its node template on one NVMe pool, one control plane
machine, one machine per group, one tenant cluster and one database of one instance); its figures
are below, marked "one-node site", and the corrected wait held there (after the `kamaji` unit the
run named the tenant control plane's Deployment while its TenantControlPlane still read Ready, and
stored the next step 33 seconds after the tenant API answered). Everything else is what the plan,
the code and its tests say, and is **not measured**: a unit replaced delete-first, stages 8 to 11 as
figures, a control plane of three, and the wait for the tenants between two units on a lab
([The platform cluster's machines](#the-platform-clusters-machines), point 5).

**What the BOM changes.** `kubernetes.version` 1.35.10 to 1.36.6, `kubernetes.nodeImage` to the
image built for 1.36.6 (`ubuntu-2604-k8s-1.36.6-20261116194043-72f0eaa3d0d4`, from the same source
commit and the same build chain as the 1.35.10 image it replaces), and `seed.k3s` `v1.35.10+k3s1` to
`v1.36.6+k3s1`. Next to them the BOMs `0.10.1-rc.2` and `0.10.1` name cluster chart 0.1.16 (for the platform
cluster and for new tenant clusters), which sets the node deletion timeout and replaces no machine
for it. Nothing else: no Cluster API provider, no clusterctl image, no kube-vip, no seed image.

**The plan, from every earlier BOM.** Nine of the eleven BOMs this release carries name 1.35.10
and `v1.35.10+k3s1`, so each is one minor from the target and the move is allowed from each. The
other two name 1.36.6 already and replace nothing: from `0.10.1-rc.1` the plan has three rows, the
release, the tenant chart and `pc-platform` 0.1.15 to 0.1.16; from `0.10.1-rc.2` one, the release,
record only. The plan
has, in this order: the row `roll` (there is no way back); `release`; `kubernetes.version` and
`kubernetes.nodeImage`, kind `machines`; `seed.k3s`, kind `seed`, with its four `site` rows
(`seed-k3s-job`: Job `proxcloud-system/k3s-upgrade-v1-36-6-k3s1`; `seed-etcd-snapshot`:
`pre-upgrade-v1.35.10-k3s1-<node>-<time>`; `seed-k3s-config`: the drop-in without leader election;
`seed-k3s-binary`, with the way back by hand across the minor); the chart rows of the starting BOM;
one row `roll/<unit>` per unit and one row `roll-vm/<unit>` per unit with a machine. With the control
plane and one machine each of `system`, `kamaji` and `dbaas` that is 19 rows from 0.10.0 or
0.10.0-rc.1 (`tenantCharts.kubernetes` and `pc-platform` 0.1.15 to 0.1.16), 20 from 0.9.0, 0.9.1 or
a candidate of 0.9.0 (the two tenant charts and
`pc-platform` 0.1.14 to 0.1.16), and 23 from 0.8.0, 0.8.1 or 0.8.2 (the two tenant charts,
`pc-platform` 0.1.13 to 0.1.16, and `capi`, `capi-tenant` and `platform` 0.1.2 to 0.1.3). (The
candidate `v0.10.1-rc.1`, whose BOM kept cluster chart 0.1.15, had 17 rows from 0.10.0.) From
each of the nine the cluster chart moves "with the first step of the roll": the release's check
renders the new chart with the old version and templates and finds the machines unchanged
([ci-release.md](ci-release.md#what-a-release-checks-about-its-bom-pairs)). The plan has two parts.
`seed`: phrase `upgrade <name> to <release>`. `platform`: blocked with `seed_not_upgraded` until the
seed's k3s is at `v1.36.6+k3s1`, then phrase `upgrade <name> to <release> and replace its machines`.
Only the move from 0.10.0 is drilled on a lab; the plans from the eight other BOMs were read
(`PlanFor`), not run.

**Before the platform part: databases made before database chart 0.5.2.** A database of one
instance on chart 0.5.1 or older has a PodDisruptionBudget that allows no eviction, and the plan's
part `platform` is then blocked with `drain_blocked`, which names it ("PodDisruptionBudget
<namespace>/<name>-primary (database "<the customer's name>" (<name>) of project ...) allows no disruption ..."): Cluster API could never drain its machine. A
database keeps its chart when the provider's pin moves, so one made before 0.10.0 still has it
after the upgrades to 0.9.0 and 0.10.0 (seen on the production site, 2026-11-20). Read the platform
part's `blocking` before you start the seed part, and move each such database to 0.5.2 first with
the operator route ([managed-dbaas.md](managed-dbaas.md#chart-pin--platform-update)):

```text
# {id}: the Databases provider; {clusterId}: the database's Application name, as GET .../db-clusters lists it
POST /api/v1/admin/service/{id}/db-clusters/{clusterId}/bump-chart   # one database
POST /api/v1/admin/service/{id}/db-clusters/bump-chart               # every database of the provider
```

Then read the plan again. The bump changes only `enablePDB` to `false` for one instance: on
CloudNativePG 1.30.1 it removed the budget without restarting the database (the same pod, the same
postmaster start, no failed look), and `drain_blocked` left the plan at once. The database is still
down while its machine is replaced in the `dbaas` unit: take a backup of it first.

**What it does and what stops, step by step.** The sentences are the plan's; the sections
[The seed's k3s](#the-seeds-k3s) and [The platform cluster's machines](#the-platform-clusters-machines)
have the detail.

| Step | What the run does | What stops serving | How long |
|---|---|---|---|
| Part "seed", stage 2 | Imports the 1.36.6 node image as a template on every Proxmox node the cluster uses (a download of about 2.4 GiB), one node after another: the file is uploaded through the Proxmox API node, written to the import store, and imported into the node's boot store | Nothing by design. On a slow disk, or one the seed or the control plane shares with the import, the upload and the disk import can stall the etcd of the seed and of the platform cluster's control plane for seconds: the lab saw the seed's k3s restart once (39 s without its API), the platform API fail for up to 30 s, and single tenant API looks time out, all inside the minutes of an upload or import; the database port never failed. Choose a quiet hour | 11 to 19 minutes per node, 41 minutes for three nodes; the 19 include two uploads Proxmox answered with an error, which the import tried again by itself (the stage's item says which try runs) (one lab's sample, 2026-11-20). **No import when the node already has the BOM's node image as a published template** of Template updates: on the one-node site the stage took 0.08 seconds and wrote nothing on Proxmox |
| Part "seed", stage 5a | Saves an etcd snapshot on the seed, writes the k3s config drop-in that turns leader election off in three components, replaces the k3s binary, restarts k3s. k3s moves its bundled containerd from 2.2 to 2.3 with it | The seed's API. Reconciliation only: no machine is repaired, the seed's ArgoCD syncs nothing, no platform run goes on. The platform cluster, tenant clusters, tenant API servers and databases keep serving | The stage took 2 minutes 1 second and the seed's API was away for 43 seconds (one lab's sample, 2026-11-20) |
| Part "seed", stage 6 | The seed's charts are compared again, now on k3s 1.36 | Nothing | Not measured |
| Part "platform", step 1: control plane (one machine) | A second machine is cloned from the 1.36.6 template and joins; the old one is removed. etcd moves from 3.6.6 to 3.6.8 with the machine | The platform cluster's API, from the removal of the old etcd member until the new machine holds the API address: no tenant cluster or database operation, no repair, no failover, stale status in the consoles. Running tenant API servers, workloads and databases keep answering. **On a node whose disk the control plane shares with the clone, the API can be away during the clone too, before anything has joined** | Clone 6 minutes 5 seconds; the platform API away for up to 2 minutes 21 seconds during the clone on the control plane's own node (kube-vip let the address go, the API server restarted), then for 65 seconds at the hand-over, from the removal of the old etcd member until the new machine held the address (the kube-vip lease is 60 seconds); about 11 minutes for the whole unit. Tenant API: single looks failed, 13 seconds at most. Database: no failed look, no failed insert (one lab's sample, 2026-11-20). One-node site: clone 8 seconds, the platform API away 67 seconds at the hand-over and never during the clone, the unit 3 minutes 46 seconds |
| Step 2: `system` | The machine is replaced | The platform's operators (ArgoCD, Cluster API for tenants, CloudNativePG, MetalLB's controller, cert-manager, the CSI controller, CoreDNS) while they start on the new machine and pull their images; load balancer addresses move ([which machines answer](#which-machines-answer-for-the-addresses)) | The operators were away for 3 to 5 minutes; the service addresses moved to another node in seconds, with no failed look at the platform API, a tenant API or the database. 8 minutes 50 seconds for the whole unit (one lab's sample, 2026-11-20) |
| Step 3: `kamaji` (one machine) | The machine is replaced; kamaji-etcd's disk follows | **Every tenant API server.** Tenant workloads keep running | **Tenant API servers away for 6 minutes 54 seconds.** During the unit's clone, on the node that also holds the control plane, single looks at the platform API and the tenant API failed for up to 10 seconds. Clone 6 minutes 7 seconds; 10 minutes 21 seconds for the whole unit (one lab's sample, 2026-11-20). One-node site: clone 7 seconds, the tenant API away 104 seconds |
| Step 4: `dbaas` | The machine is replaced; each database's disk follows | **Every database with one instance** on the machine | **The database away for 4 minutes 8 seconds**: a writer that inserted every 2 seconds failed 53 times and lost no row. 11 minutes 20 seconds for the whole unit (one lab's sample, 2026-11-20). One-node site: clone 6 seconds, the database away 75 seconds |
| Stages 8 to 11 | The platform cluster's charts are compared on 1.36, the providers are written, the record moves | Nothing | Not measured |

The figures are from two drills on one lab of three Proxmox nodes with one machine per unit
(`v0.10.1-rc.1` for the seed and the control plane, `v0.10.1-rc.2` for the three node groups), every
unit replaced with one more machine first. On the one-node site (2026-11-20, `v0.10.1`) the node
image was already a published template, each clone took 6 to 8 seconds (a full clone on the same
NVMe pool), the `system` unit had no gap, each unit took 2 minutes 44 seconds to 3 minutes 46
seconds and the whole part 13 minutes 14 seconds: the gaps were 67 seconds (platform API), 104
seconds (tenant API) and 75 seconds (database), and a clone stalled nothing. Another site's disks
and image pulls give other figures: announce more than these.

**Why the two stateful gaps are minutes, not seconds (known issue).** A new machine counts as Ready,
and Cluster API drains the old one, before the CSI node plugin of the new node has registered: the
plugin's pod is still pulling its image. The volume of kamaji-etcd, and of each database, is detached
from the old machine and then cannot be attached to the new one ("AttachVolume.Attach failed ...
CSINode ... does not contain driver", 8 or 9 times on the lab, 1.5 to 2.5 minutes of each gap); the
tenant API server meanwhile restarts with a growing back-off until kamaji-etcd answers. Nothing in
this release shortens it: the lever is `minReadySeconds` on the MachineDeployments, a change of the
cluster chart that needs a drill of its own.

**A clone is felt on the node that holds the control plane.** With one control plane machine, a
clone on its Proxmox node, sharing its disk, can stall the platform API: for up to 88 seconds
during the control plane's own clone on the lab (2 minutes 21 seconds together with a second stall),
for single looks of up to 10 seconds during the `kamaji` unit's clone on the same node, and for up
to 52 seconds on a tenant API during a Template updates smoke test there. Choose a quiet hour for
all three.

A unit on a node without room for one more machine is replaced delete-first: everything on it is
away for the whole clone and join (not measured). After step 1's new machine has joined etcd there
is no way back.

**The VM ids of the replaced machines are used again.** Proxmox gives a new machine the lowest free
id, so a new machine takes the id an old machine freed, possibly on another node and for another
unit (on the lab: 103 was the control plane on one node and became the `system` machine on another).
A backup job, a firewall rule or a note of yours that names a platform machine by its VM id points
at another machine after the roll: look at them before and after.

**The old machine templates stay on the seed.** After a roll the `ProxmoxMachineTemplate` objects of
the old version are still in namespace `pc-platform` on the seed, next to the new ones: the
Application `pc-platform` never prunes. Nothing refers to them and they hold no VM; they are
harmless and may stay. (The Proxmox templates of the old node image are another matter: Template
updates lists them, and they are yours to withdraw once no tenant cluster uses the old version.)

**The old machine's Node object.** Cluster API deletes a Machine's Node last, after the drain and
after the VM is gone, and gives up once the Machine has been in deletion for longer than
`nodeDeletionTimeoutSeconds`: 10 seconds by Cluster API's default, which the drain alone uses up.
With one control plane machine the delete falls into the gap in which the address moves, so on
cluster chart 0.1.15 the Node of the old control plane machine always stayed, NotReady, with no
Machine: five Nodes for four machines, the DaemonSets' rollouts held by a pod that could never be
ready, and a run that ended in `nodes_timeout` at every Retry. Two things correct it. Cluster chart
0.1.16 sets the timeout to 1800 seconds on the control plane and on every node group (Cluster API
puts it on the machines in place; no machine is replaced for it), so the delete is tried again
until the API answers. And the run, in the wait between two units and in stage 9, deletes a Node
that is not Ready and that no Machine owns: Cluster API joined it for a Machine of this cluster
(its annotations), that Machine is gone, and no Machine or ProxmoxMachine names the Node by
`status.nodeRef`, by its own name or by the provider id of its VM. The delete goes through the
platform cluster's API with the admin kubeconfig Cluster API keeps on the seed (no Proxmox call, no
new privilege) and only while the Node's uid is the one that was read. The stage's items name each
Node deleted (`node/<name>`, state `deleted`) and keep the item until the run ends, whatever the
stage writes afterwards, and the audit log has one entry per Node (action `DELETE` on the
installation, by the run, with the Node's name and the reason). The Check row `nodes` warns about
one before a run starts. **"Error deleting Node" during the hand-over is expected.** While the
platform API is away at the control plane's hand-over, the stage's item can read "<machine> (no VM):
old machine being removed: DeletingNode: Error deleting Node, please check controller logs for
errors": Cluster API's own condition, passed through. On the one-node site it showed for about 50
seconds and cleared by itself; once the API answered, Cluster API deleted the Node and the run had
none to delete. Do not delete that Node by hand. **A site that stands there after the control plane's unit** (the lab did,
on `v0.10.1-rc.1`: installation `failed`, `roll.step` 1, five Nodes) **gets out with one Retry** on
a release from `0.10.1-rc.2` on: the lab's Retry carried the unfinished roll to the new BOM, put
the timeout on the machines without replacing one, deleted the Node 41 seconds after the request
and stored step 2 after 62 seconds, with nothing to confirm and nothing done by hand. The
kube-vip lease stays at 60, 40 and 5 seconds: a shorter one would move the address sooner, but a
changed lease replaces every control plane machine (it is in the static pod), and a single control
plane loses its own address whenever its etcd is slow for longer than the renew deadline, which is
what the lab's disk did during the clone.

**Tenants keep their version.** No tenant cluster and no database is upgraded: a tenant cluster
stays on the Kubernetes version and the chart it has. Stage 10 adds 1.36.6 to the versions the
Kubernetes provider offers, next to the ones it has, **only once the 1.36.6 node image is published
on every node the provider uses**, and the run publishes nothing: the image it imported in stage 2
is `staged`, and a run's import is never smoke-tested by itself. Until then stage 10 ends with the
item `kubernetes-version` in state `warn` ("Kubernetes 1.36.6 is not offered to tenants: no node
image of it is published on ...") and a tenant's create at 1.36.6 is refused with `400` ("version
"1.36.6" is not offered by this provider"). To offer it: open **Template updates**, start the smoke
test of the new image on each node and publish it (the Ready card's button does all nodes; it needs
the provider's smoke network, and took 4.5 to 5.7 minutes per node on the lab), then **Apply this
release** once more, or wait for the provider's next sync: [What a tenant can use after the
install](#what-a-tenant-can-use-after-the-install) has the steps. Kamaji 26.11.2-edge and 26.12.4-edge take tenant
versions up to 1.37.0 by its code; its document lists tenants up to 1.35 only. On the lab a tenant
cluster at 1.36.6 was created after the publish and was READY in 7 minutes 20 seconds.

**Two charts are outside their documented Kubernetes versions on 1.36.** The upgrade to 1.36.6
moves no third-party chart, so both stay at their pin:

- **cert-manager v1.20.2** (seed and platform cluster): its release table lists Kubernetes 1.32 to
  1.35. The first cert-manager that lists 1.36 is 1.21. This is new with the BOM of 0.10.1.
  **Closed by the BOM of 0.10.2**, which moves it to v1.21.3 (lists 1.33 to 1.36) in an upgrade
  of its own, after the one to 1.36.6 ([What this release moves](#what-this-release-moves-and-what-it-refuses)).
  A platform stays outside until it has made that move.
- **Cilium 1.18.16** (the platform cluster's CNI): its compatibility page lists 1.30 to 1.33, and
  says that other versions depend on Kubernetes' own compatibility. It was outside the list on
  1.35.10 already; 1.36 is one minor further. The first Cilium that lists 1.36 is 1.20.
  The BOM of 0.17.0 moves it to 1.19.12, which lists 1.32 to 1.35: closer, still outside.

No source says either breaks on 1.36. cert-manager v1.21.3 issued a new certificate and renewed
one on 1.36, on the seed and on the platform cluster, on the lab after its move (2026-11-21); v1.20.2
issued none there. Cilium 1.18.16 ran on every new node of the lab and of the one-node site, with
no fault seen. If one of them fails on your site, stop before the next part or unit: an upgrade to 1.36.6 cannot move either
chart (a third-party chart moves only in an upgrade that changes no k3s, Kubernetes version or node
image: [Third-party chart moves](#third-party-chart-moves)). Argo CD 3.6, Cluster API v1.14 (as management and as workload cluster) and
CloudNativePG 1.30 list 1.36. The Proxmox provider, the in-cluster IPAM provider, the Helm addon
provider, the Kamaji control plane provider, Kamaji, kamaji-etcd, MetalLB, proxmox-csi and kube-vip
state no Kubernetes version for their pin.

**Kubernetes 1.36 refuses a non-canonical address or CIDR in a new value.** From 1.36 the API
server validates addresses strictly by default (`StrictIPCIDRValidation`): an address with leading
zeros, or a CIDR with host bits set (`192.168.0.5/24` in place of `192.168.0.0/24`), is refused in
a built-in field. The product writes operator and tenant CIDRs into
`Service.spec.loadBalancerSourceRanges` on the platform cluster: a database's and a tenant
cluster's `allowedCidrs`, and the sources of the platform cluster's ArgoCD address. A value that is
already stored keeps working, on any later update of its object too (KEP-4858, ratcheting); only a
new or changed value, or an object that is created again, is refused, and its Application then
fails to sync. The product follows the same rule at its inputs: a database's or a tenant cluster's
`allowedCidrs`, a Kubernetes provider's `config.cluster.allowedCidrs` and
`spec.access.argocd.sources` refuse a new entry that is not canonical with the form to write
(`192.168.0.5/24 has host bits set: use 192.168.0.0/24`), and take an entry that is already stored
as it is, so a save that leaves the list alone is never refused. Stored values are not rewritten:
the Check row `argocd-access` warns about a stored source with host bits, a Kubernetes provider's
page names a stored default (a new tenant cluster gets it without the host bits), and a database
shows its list as stored. Before the platform part, read those lists for such values and correct
them through the product; it is a precaution, the roll itself breaks none. Not run against a 1.36
API server yet: the drill creates a database and a tenant cluster with an allow-list on the moved
platform.

**The installer path stays on 1.35.10.** `installer/playbooks/group_vars/all/versions.yml` keeps
k3s `v1.35.10+k3s1` and `services.k8s_version` 1.35.10: `make upgrade` would move a management
cluster of several servers, which runs Traefik, in place and without any of this upgrade's gates,
and nothing of that path was studied for 1.36. The kubectl in the clusterctl image therefore stays
1.35.10, one minor behind the 1.36 API servers it talks to, which is inside Kubernetes' skew rule
for kubectl and not for 1.37.

### The seed's k3s

An upgrade whose BOM names a newer k3s replaces it in place, in stage 5a, on the seed VM that
runs. The seed is not rebuilt and its disk is not touched.

**What is away.** The seed's API, while k3s restarts: 43 seconds on one lab on 2026-11-20 (one lab's
sample).
What stops meanwhile is reconciliation only: Cluster API replaces or repairs no machine, the
seed's ArgoCD syncs none of the platform's own components, and no platform run goes on. The
platform cluster, every tenant cluster, the tenant API servers and the databases keep serving:
they do not need the seed to run ([When the seed does not answer](#when-the-seed-does-not-answer)).
ArgoCD and Cluster API on the seed keep their state, which is in the seed's etcd on its disk; the
pods on the seed keep running through a k3s restart (k3s's own documentation). k3s rewrites the
add-ons it bundles (CoreDNS, metrics-server) at a version change; traefik, servicelb and
local-storage are disabled on the seed. From `v1.35.10+k3s1` to `v1.36.6+k3s1` the bundled CoreDNS,
metrics-server, etcd and Flannel are the same versions and containerd moves from 2.2.10 to 2.3.7
(k3s's release notes); whether the pods on the seed keep their restart counts across that containerd
step is not measured.

**What the stage does.** ProxCloud has no shell on the seed, so the stage makes one Job there,
`proxcloud-system/k3s-upgrade-<version>`, privileged and in the host's namespaces, with the BOM's
own clusterctl image (already on the seed; no other image or download source is added). The Job
runs these lines on the host and stops at the first one that fails:

```
k3s etcd-snapshot save --name pre-upgrade-<old version>
curl -fsSL --retry 5 -o /usr/local/bin/k3s.new <the BOM's k3s binary URL>
printf '%s  %s\n' <the BOM's sha256> /usr/local/bin/k3s.new | sha256sum -c -
chmod 0755 /usr/local/bin/k3s.new
mkdir -p /etc/rancher/k3s/config.yaml.d
printf '%s\n' '<the drop-in, one line>' > /etc/rancher/k3s/config.yaml.d/10-proxcloud-leader-elect.yaml.new
mv -f /etc/rancher/k3s/config.yaml.d/10-proxcloud-leader-elect.yaml.new /etc/rancher/k3s/config.yaml.d/10-proxcloud-leader-elect.yaml
cp -p /usr/local/bin/k3s /usr/local/bin/k3s.prev
mv -f /usr/local/bin/k3s.new /usr/local/bin/k3s
systemctl restart k3s
```

The download, checksum and mode lines are the ones of the seed's first boot. The install script is
**not** run again: the systemd unit and `/etc/rancher/k3s/config.yaml` stay as installed, which is
k3s's documented manual upgrade (the binary and a restart). A snapshot, download, checksum or
drop-in write that fails ends the Job before the binary is touched (`seed_k3s_failed`). The drop-in
is written after the checksum and before the binary: if a later line fails, the file stays, the
running k3s does not read it, and the next start of either binary takes it as intended. The stage is done when the
Job has ended, the seed's node reports the new version and is Ready; it then records the version,
and the snapshot the Job saved by its real name (k3s adds the node's name and a time to
`pre-upgrade-<old version>`): the path on the seed is `status.seed.preUpgradeSnapshot`, and the
finished stage carries it in its message and in the item `etcd-snapshot`, with the size and the
command that deletes it once the upgrade has held (k3s prunes no snapshot saved on demand). Then it
deletes the Job, whose log was the only other place with the name. Stage 6 follows unchanged and is the check that ArgoCD and Cluster API kept
their state: ArgoCD's repo server available, every Application Synced and Healthy, the clusterctl
inventory equal to the BOM.

**No leader election on the seed.** The drop-in
`/etc/rancher/k3s/config.yaml.d/10-proxcloud-leader-elect.yaml` holds one line:

```
{"kube-controller-manager-arg+":["leader-elect=false"],"kube-scheduler-arg+":["leader-elect=false"],"kube-cloud-controller-manager-arg+":["leader-elect=false"]}
```

A seed is one k3s server. With its embedded etcd, k3s still runs kube-controller-manager,
kube-scheduler and its cloud-controller-manager under a leader lease (it turns that off by itself
only for sqlite: `pkg/cluster/cluster.go` line 222 and `pkg/daemons/control/server.go` lines 135,
168 and 379 at `v1.36.6+k3s1`). A component that cannot renew its lease in time exits, and k3s with
it: that was seen on a lab seed during a backup and during a heavy apply, although no second server
exists that could take the lease. With `leader-elect=false` each of the three starts its
controllers at once and holds no lease, so a slow disk cannot end it that way. k3s reads
`config.yaml.d/*.yaml` after `config.yaml`, in alphabetical order, and a key that ends in `+` is
appended to the value before it (k3s's "Configuration File" document; `pkg/configfilearg/parser.go`
lines 226 to 292, the same in `v1.35.10+k3s1`), so an argument you set yourself in `config.yaml`
stays, and `config.yaml` is not rewritten. A new seed gets the same file at its first boot; an
existing seed gets it from the Job of the first upgrade that replaces its k3s, and it takes effect
with that restart. Limits: k3s's own controllers (`pkg/server/server.go`, `leader.RunOrDie`) keep
their lease and no argument turns it off, so this removes the exits that were seen, not every
possible one; a second k3s server must never join a seed that has this file; none of it has run on
a lab. To undo it by hand: delete the file and `systemctl restart k3s`.

**What stays on the seed.** The etcd snapshot under `/var/lib/rancher/k3s/server/db/snapshots`
(k3s prunes no snapshot saved on demand: delete old ones with `k3s etcd-snapshot delete`), the
drop-in and the previous binary as `/usr/local/bin/k3s.prev`. The plan lists them, and the Job,
before the run starts.

**No way back in the product.** Nothing restores the snapshot or puts the old binary back. If the
seed's API does not come back, the failure code `seed_k3s_timeout` and the plan's row `seed-k3s-binary` give the command that
does it by hand, over SSH with a key of `spec.seed.sshKeys`. Neither form has been tried on a lab.

- **A patch step** (the minor stays): `mv /usr/local/bin/k3s.prev /usr/local/bin/k3s && systemctl restart k3s`.
- **A minor step**, as `v1.35.10+k3s1` to `v1.36.6+k3s1`: the old binary alone is not enough. k3s's
  rollback document ("Rolling Back K3s", embedded etcd) says "If you cannot restore the database,
  you cannot roll back to a previous minor version", and gives this order: stop k3s and its pods
  with `k3s-killall.sh`, put the old binary back without starting it, restore the snapshot with
  `k3s server --cluster-reset --cluster-reset-restore-path=<snapshot>`, start k3s. The snapshot is
  the one the Job saved before it touched the binary:
  `/var/lib/rancher/k3s/server/db/snapshots/pre-upgrade-<old version>-<node>-<time>` (the plan's row
  `seed-etcd-snapshot` and the stage's first message name it; the time is the second of the save,
  which the run cannot read once the seed's API is away, so the command takes the newest file of
  that name). In one line, as the message gives it for `v1.35.10+k3s1`:

  ```
  S="$(ls -t /var/lib/rancher/k3s/server/db/snapshots/pre-upgrade-v1.35.10-k3s1-* | head -n 1)" && test -n "$S" && k3s-killall.sh && mv /usr/local/bin/k3s.prev /usr/local/bin/k3s && k3s server --cluster-reset --cluster-reset-restore-path="$S" && systemctl start k3s
  ```

  It stops before it changes anything when no such snapshot exists (`--cluster-reset` with an empty
  path would reset etcd without restoring it). `k3s server --cluster-reset` ends by itself with
  "Managed etcd cluster membership has been reset, restart without --cluster-reset flag now".
  `k3s-killall.sh` stops every pod on the seed; they start again with k3s. What was written on the
  seed after the snapshot is lost: that is the run's own progress since the Job began, and nothing
  of the platform cluster or a tenant. The restored etcd still holds the upgrade Job as it was while
  it ran; what k3s makes of it is not known (expected: its pod is found gone, the Job fails, the
  stage reports `seed_k3s_failed` and deletes it), so after the restore look at the run before
  **Retry**. The embedded etcd is 3.6.14 in both k3s versions, so the restore crosses no etcd
  version. The drop-in without leader election stays; k3s 1.35 reads it the same way.

If neither brings the seed back, the backup of the seed VM is the last net ([Credentials and the seed backup](#8-credentials-and-the-seed-backup)).

**The seed backup.** Such an upgrade starts only with a backup of the seed VM, and on most sites
you confirm it yourself: step 4 shows the reason `seed_backup_missing` and a box, "I checked in
Proxmox: seed VM … has a backup made after it was created and younger than 24 hours". Ticking it
lets the upgrade start, and the run and the audit log record that it was ticked. Before you tick
it, look in Proxmox (the seed VM's **Backup** tab, or the backup store's content) for an archive

- of **this** seed VM: its VMID, and, when the archive has notes, the seed VM's name in them
  (vzdump's default notes are the guest's name). Proxmox gives a freed VMID to the next VM and a
  store keeps the old archives, so a year-old archive of an earlier VM with the seed's VMID is not
  the seed's backup;
- made **after the seed VM was created** (the row names the time the seed became ready, when the
  record has it);
- **younger than 24 hours**.

The portal cannot do this for you on most stores. Proxmox lists a VM's backups only to a token that
holds `VM.Backup` on that VM or `Datastore.Allocate` on the store; to any other token it answers
with a list that leaves them out, not with an error. The portal token is kept off the seed VM on
purpose (the `NoAccess` row on the seed's pool, Check row `pool-fence`), and no token of the product
is given `VM.Backup` on it. So the check's row `seed-backup` (step 3) reads with the two tokens the
portal holds and sees the seed's archives where one of them manages the store: on the provider's
import store (the portal token) and on the platform's ISO store (`capmox@pve!capi`). An archive it
sees there, of this seed VM and younger than 24 hours, makes the row `ok` with its time and store,
and the upgrade then starts without the box. For every other backup store the row says that the
portal cannot see backups of the seed VM there: this is no sign that a backup is missing. The row
warns only while such an upgrade waits to be started, or when it could read every backup store of
the node and found no archive younger than 24 hours; it never fails, as a plain apply does not need
the backup. Neither of those two stores is where the seed's backup belongs
([Credentials and the seed backup](#8-credentials-and-the-seed-backup)), so expect to tick the box.

Seen on a lab (2026-11-20, v0.10.0-rc.1): with today's archive of the seed on the site's backup
store, the row of that build read "the stores read (…) hold none"; Proxmox had answered the portal
token with an empty list. The row described here is the correction; it has run in tests against a
fake Proxmox that filters the list as Proxmox does, not on a lab.

**Take the backup some minutes before you start.** On a busy node or a slow disk a snapshot backup
of the seed stalls the seed's disk for seconds; the seed's k3s then exits and systemd starts it
again, and the seed's API is away for about a minute (seen on the same lab, twice: during the
seed's own `vzdump`, and during an apply with no backup running). A run
that meets the restart retries its stage and goes on; that lab's run passed after two retries. The
same `vzdump` also left the etcd of another control plane VM on that node unhealthy until the
backup ended. So take the backup in a quiet hour, let it end, wait until the seed's API answers
again, and then start the upgrade: not the backup and the click in the same minute. On a one-node
site every VM shares the disk the backup reads.

### The platform cluster's machines

**Nothing in this section has run on a lab.** It says what the code and its tests do; every
duration is an expectation read from the manifests and marked "not measured" in the plan.

An upgrade whose BOM names another Kubernetes version, or another node image of the same version,
replaces every machine of the platform cluster. Cluster API replaces them (a new VM cloned from the
new image's template, the old one drained and deleted); the run orders it: the control plane first,
then one node group on one node at a time (`system`, `kamaji`, `dbaas`, then other groups by name;
inside a group its nodes by name). Nothing is upgraded in place.

**There is no way back.** Once the new control plane machine has joined, etcd has moved on and
kubeadm has no downgrade. The run restores nothing and has no rollback; Cancel, Retry and Remove do
not bring the old machines or the old version back. A step that fails leaves the machines that
still run serving, and Retry goes on at that step. If a database's volume does not follow its pod
to the new machine, the database stays down and the tenant's backups are the only net: take them
before you press the second button. Between "the new etcd member joined" and "the old member
removed" the two members need each other; a failure there is not repaired by the run.

**Two actions, in this order** (the plan's `parts`):

1. **Seed and node image** (`part: "seed"`). Stages 1 to 6 and no other: stage 2 imports the
   target's node image on every node the cluster uses, stage 5a moves the seed's k3s when the BOM
   names another, stage 6 moves the seed's own charts. No machine is replaced and no tenant is
   touched. The run ends succeeded with `status.targetBom` still set: the upgrade has started and
   the record names the BOM the platform left. Phrase: `upgrade <name> to <release>`, and the seed
   backup rule of [The seed's k3s](#the-seeds-k3s) when k3s moves.
2. **Platform cluster** (no `part`). The whole run, with the roll in stage 7. Phrase: `upgrade
   <name> to <release> and replace its machines`, asked of the run that begins the roll whether it
   starts the upgrade or continues it. Once the roll has begun every apply goes on without a phrase.

The second action is refused, in the plan, at `POST …/runs` (409) and again in stage 1 of the run,
until every pre-check passes: `node_image_missing` (a template of the target image on every node
used, which is how "the image is on the site" is known before any machine is touched),
`seed_not_upgraded`, `capacity_short`, `drain_blocked`, `platform_unhealthy`
([Failure codes](#6-failure-codes) has the fix of each). Tenants that are unhealthy before the
start do not block.

**One more machine first, or the old one deleted first.** A unit is replaced one machine at a time.
The control plane always gets one more machine first (a control plane of one cannot delete its only
etcd member first); a node without room for it refuses the upgrade (`capacity_short`). A node group
gets one more machine first where its node has room for one machine of that group; units go one at
a time, so one spare is needed at a time, never the sum the Check row `capacity` warns about. Where
the node has no room the unit is replaced **delete-first**: the old machine is deleted before the
new one exists. The plan says which, per unit; the run does what the plan it was confirmed with
said (`status.clusters[0].roll.deleteFirst`), and counts the node again before each step that needs
room: short now is `capacity_short` with nothing of the step applied.

**What stops, per unit** (the plan's `roll/<unit>` rows carry these sentences; the table in
[Upgrade to Kubernetes 1.36.6](#upgrade-to-kubernetes-1366) has what one lab measured):

| Unit | What stops while it is replaced |
|---|---|
| Control plane, one machine | A second machine is cloned and joins, then the old one is removed. From the removal of the old etcd member until the new machine holds the API address (the kube-vip lease, up to 60 seconds) the platform cluster's API does not answer: expected one to a few minutes. Meanwhile nothing on the platform can be created, changed, repaired or failed over: no tenant cluster or database operation, no restart of a failed tenant API server pod, no database failover, no ArgoCD sync, stale status in the consoles. Running tenant API servers, tenant workloads and databases are expected to keep answering: they are pods on the node groups, not on the control plane. Whether tenant API servers answer through the gap is for the lab to measure |
| Control plane, three machines | No API gap expected |
| `system` | The platform's operators restart. Its machines answer for the load balancer addresses ([which machines answer](#which-machines-answer-for-the-addresses)): they move to another machine that answers, and the new machine can disturb every address for some seconds. If it is the only machine that answers and is replaced delete-first, no address answers until the new one has joined |
| `kamaji`, one machine | **All tenant API servers are away** while their pods restart on the new machine, and kamaji-etcd moves with its disk. Tenant workloads keep running |
| `dbaas` | Every database with one instance on the machine is down while its pod moves and its disk is attached to the new machine; the plan counts them. Volumes are Proxmox disks on the node's store: the new machine is on the same Proxmox node, so the disk can follow. The images are there before the drain begins (below), unless the unit is replaced delete-first |
| Any unit that is delete-first | Everything on the machine is away for the whole clone and join, and stays away if the new machine fails to join, until a Retry succeeds |

**What the run writes on the site** (rows `roll-vm/<unit>`, kind `site`): per machine one new VM
cloned on the unit's node from the target image's template, and the old VM deleted with its boot
disk. Volumes of proxmox-csi are separate disks and are kept. Only VMs that carry the
installation's tag (`pc-platform-<id>`) are deleted: no other VM on the node is touched.

**The images of the databases go ahead of the drain.** Cluster API drains an old machine as soon as the new one's Node is
Ready, and a database with one instance was then away until the new machine had pulled its images. So a run holds each
machine of the `dbaas` group that Cluster API deletes, in a roll and when the machines get another size, and pulls the
images of the database pods on it on the machine that takes them. Then it lets the drain begin.

- **How it holds:** with Cluster API's own pre-drain hook, the annotation
  `pre-drain.delete.hook.machine.cluster.x-k8s.io/proxcloud-database-images` on the Machine, set when stage 7 begins.
- **How it pulls:** a pod `database-images-<hash>` in `kube-system` of the platform cluster, with one container per image
  and a command that no image has, so nothing of an image runs. The pod ends as `Failed` (`StartError`): that is its normal
  end. The end of the stage deletes it.
- **Where:** on the Ready machines of the same group on the same Proxmox node, where the volumes stay. With none there, as
  when the only machine of a unit is replaced delete-first, nothing is pulled and the drain begins at once: a database with
  one instance is away until the new machine has joined and pulled its images.
- **The limit is 10 minutes** from the deletion of the machine. The drain then begins whatever is missing, and
  at once when the new machine refuses the pull pod, as for an eviction. The stage's item
  `images/<machine>` says `pulled`, `pulling` or `not pulled`, with the images that were missing and why.
- **Nothing stays held.** The stage's end takes every hook off, and so does a run that fails or is cancelled. Two
  cases are left: the seed does not answer at that moment, which the run's message says, and a run that ended as `job_dead`
  because its job crashed too often, which says nothing. The next run then takes the hooks off when it completes this
  stage; until then a machine of the group that is deleted waits. By hand, on the seed:
  `kubectl -n pc-platform annotate machine <name> pre-drain.delete.hook.machine.cluster.x-k8s.io/proxcloud-database-images-`.
- A machine that the autoscaler, or somebody with `kubectl`, deletes while no run works on the cluster is drained at once,
  as before.

This has run on test doubles only, not on a lab.

**The autoscaler is stopped for the whole roll.** On a platform with a group that [autoscales](#node-autoscaling) the
plan counts what runs of it, and is blocked while the group is being scaled. Before each step the run pauses the
autoscaler of the platform cluster (`autoscaler.paused` in the values of the Application `pc-platform`) and waits until
it has stopped: the autoscaler removes nothing from a group whose machines are replaced, but it would still add machines,
and take the room of the one more machine a step makes first. It is not paused while a group is on its way or a node is
being emptied. That wait has 60 minutes per step (`rollout_stalled`). It runs again as soon as the last unit is
replaced, before stage 8, because the components of stage 9 may need a machine; a Retry after that finds it running, or
starts it. A run that fails with
`tenants_unhealthy` or `capacity_short` starts it again as well, because no machine is half way then and a waiting tenant
may need a machine; Retry pauses it again. After any other failure, and after a Pause, it stays stopped until the Resume,
and the run's message says so.
The units to replace delete-first are fixed when the run starts, and the autoscaler runs until the first pause: a machine it
adds in between can take the room of a unit that was to get one more machine first. The step then ends with
`capacity_short`, and a Retry does not change the unit to delete-first: free memory on the node, or wait until the group
has shrunk.
**A node that left a group is not part of a roll.** While machines of it still run, the plan, the start and every step
refuse to go on (`platform_unhealthy`): they would stay on the old version. Before the roll, an apply of the installed
release removes them. In the middle of one, put the node back.
A minimum raised above what runs, before the roll or in the middle of it, holds nothing up: the roll replaces the
machines there are, and the autoscaler adds the others once it runs again.

**Stage 7 on such a run.** The order is made by the values the cluster chart is rendered with
(chart 0.1.15: a node group's `kubernetesVersions` and `deleteFirstOn`), not by pausing objects on
the cluster, which ArgoCD would put back. Step 1 renders the control plane at the target and every
group at the old version and template; each later step moves one MachineDeployment. Per step:

1. The stage records the step (`status.clusters[0].roll.step`) **before** it applies anything. The
   step is only ever raised, and every apply renders from it, so a Retry never puts a replaced unit
   back on the old version.
2. The rollout check reads ArgoCD's comparison of the step's render before anything of it syncs:
   at step 1 the KubeadmControlPlane and the control plane's machine template may differ, at a later
   step the templates of that step's MachineDeployment, and old templates to prune always. Anything
   else that is not Synced fails `unexpected_rollout` (a machine size edited together with the
   upgrade), with the step not synced.
3. The Application is applied and the stage waits until ArgoCD has synced exactly that render.
4. The unit is done when its owner (the KubeadmControlPlane or the MachineDeployment) has seen its
   last change and counts as many replicas, up-to-date, ready and available as it asks for, every
   Machine of the unit is at the target version, cloned from the target image's template and
   Running, and the unit has no Machine more. The
   stage's items name each machine with its VM, its unit and where it stands (not replaced yet,
   being cloned, cloned and joining, joined, old machine being removed with Cluster API's text and
   the pod that blocks a drain).
5. Then every node must be Ready with its group's label, and everything the tenants run on that
   was there before the first step must be there again (`tenants_unhealthy` while not), before the
   next unit's step is stored. The wait reads what the platform cluster's controller manager and
   kubelets write, which a unit does not take away together with the tenants: per tenant control
   plane the Deployment Kamaji runs it as (available replicas against replicas, its last change
   observed), per database its instance pods that are Ready against `spec.instances`, and every
   Deployment in the namespaces of the Kamaji and CloudNativePG operators. The health ArgoCD shows
   for a tenant's Application and the TenantControlPlane's own status are read as well, but are not
   enough alone: they are written by controllers the same drain evicts. On the drill of
   `v0.10.1-rc.2` they still said Healthy and Ready 76 seconds after the `kamaji` machine was
   drained, the next unit began, and its clone ran while the only tenant API server was away for
   another 5 minutes 38 seconds. What was down before the first step is noted once
   (`status.tenantsDownBefore`) and not waited for. Neither is a tenant that was made after that note
   (`status.tenantsBaselineAt`): it may need a machine that only the stopped autoscaler adds. The wait ends with the unit's 30 minutes; the
   message names what is still away. It is between two units, not between two machines of one
   MachineDeployment. This corrected wait has run on test doubles only, not on a lab.

During the control plane's step the platform cluster's API may not answer: that is waited for
(`workload_api_unreachable` on the waiting stage), not counted as an error. The stage fails with
`rollout_stalled` when no machine of the unit moved for 30 minutes. `status.clusters[0]
.kubernetesVersion` and `.templates` name the old version and templates until the last unit is
done.

**Pause and Resume.** Cancel is honoured between two looks and is called **Pause** on the page
while machines are replaced; a machine in flight is finished by Cluster API on its own, so a Pause
that is to stop before the next unit must be asked for before that unit's clone starts: once the
step is stored the run compares, syncs and clones within a minute. **Resume** (Retry) goes on at
the unit the record names and puts no replaced unit back. A paused cluster with the control plane
at the new version and node groups at the old one is a supported state (a kubelet may be up to
three minors older than the API server). There is no drain timeout: it would delete a machine
under a running database.

On the lab a Pause asked for right after the `system` unit ended the run as `cancelled` in 15
seconds, with nothing of the next unit applied and no clone started. The installation then reads
`failed` with `roll.step` 3 and the old `kubernetesVersion`, the plan allows the platform part
with nothing to confirm, and the Check is `ok`. Such a Pause falls into the wait for ArgoCD's
comparison of the next step, so the seed's Application `pc-platform` is left **OutOfSync and
without automated sync** until the Resume: while paused, ArgoCD neither applies the next step nor
puts back a hand edit of the cluster's objects. The mixed cluster served through the pause without
a failed look, and the Resume switched the automated sync back on at once and went on at step 3.

**Known gaps.** A MachineHealthCheck that replaces a machine of a unit not reached yet clones from
the old template; if Template updates has deleted that template since, the machine fails
(`machine_failed`). Keep the old node template until the upgrade has finished. A record edited by
hand on the seed can disagree with the stored step; the stage then waits or fails with a message
and does not guess.

### Before you start

- Before an upgrade that replaces machines: a dump or backup of every tenant database, the seed
  backup, and an announcement of what stops per unit (the plan's table).
- Take a backup of the seed VM (`vzdump`, [Credentials and the seed backup](#8-credentials-and-the-seed-backup))
  and a dump of the portal database. Take the seed backup some minutes before you start the upgrade
  and let it end first: on a busy node or a slow disk the backup can make the seed's k3s restart
  ([The seed's k3s](#the-seeds-k3s)); a run that meets the restart retries. The seed holds the Cluster API state of every machine of the
  platform cluster. Restoring both after a failed upgrade has not been tried. An upgrade that
  replaces the seed's k3s asks for the seed backup before it starts ([The seed's k3s](#the-seeds-k3s)).
- Give the control plane [6 GiB of memory](#memory-of-the-control-plane) first when it has less.
- Do not change machine sizes, nodes or node groups in the same step: apply such a change before
  the upgrade or after it. The plan and stage 1 refuse the upgrade while a node group has another size, boot store, node image or node
  than its machines were built with (`unexpected_rollout`), because stage 7 would stop there. A change of `nodeImage.mode` is such
  a change. More machines on the nodes a group runs on are not refused.
- What stops for tenants, and whom to tell: [What stops, and for how long](#what-stops-and-for-how-long). Tenants that are
  unhealthy before the upgrade do not stop it.

### Starting it

An upgrade that replaces the platform cluster's machines shows the card **Kubernetes upgrade to
release X** instead, with two actions and a button each
([The platform cluster's machines](#the-platform-clusters-machines)); by API the first is the same
`POST …/runs` with `"part":"seed"`, the second one without `part` and with the longer phrase.

Step 4 shows **Upgrade to release X** with the table of changes when the upgrade is allowed, and
the reasons when it is not. The button asks for the phrase `upgrade <installation name> to
<release>`. By API: `POST …/runs {"kind":"apply","targetBom":"<sha256 of this release's BOM>",
"confirm":"upgrade <name> to <release>"}` ([api.md](api.md)), with `"seedBackupTaken":true` for
the ticked seed backup box (what to check before ticking it: [The seed's k3s](#the-seeds-k3s)).

### What the run does

The stages of an apply, rendered from the target BOM:

- **Stages 1 to 5** find the images and the seed as they are when both BOMs name the same images.
  When the target names another node image, stage 2 imports it on every node the cluster uses.
- **Stage 5a** replaces the seed's k3s when the target BOM names a newer one
  ([The seed's k3s](#the-seeds-k3s)); otherwise it only records the version the seed runs.
- **Stage 6** applies the seed's ArgoCD HelmChart again (the same chart version, the new release
  label), then the seed's waves. `capi` at its new version passes when ArgoCD reports it Synced and
  Healthy against the new version, with the sync it started for it (if the render differs)
  `Succeeded`, and the clusterctl inventory equals the BOM. The stage shows where it stands as
  `step 2 of 2, wave 2`: the step counts the waves the stage has, the wave is the BOM's number,
  the one the plan shows.
- **Stage 7** makes the rollout check before it lets the cluster chart sync. The names of the
  machine and bootstrap templates carry a hash of their spec, so a chart that renders another
  template makes a new one and Cluster API replaces every machine that used the old one; a changed
  KubeadmControlPlane replaces the control plane machine. The stage therefore applies the
  Application `pc-platform` with the new chart version and **without** automated sync, waits until
  ArgoCD has compared the cluster with it, and reads the comparison (`status.resources`): a
  `ProxmoxMachineTemplate` or `KubeadmConfigTemplate` that is not Synced (and is not one ArgoCD
  would only prune, an old template), or a `KubeadmControlPlane` that is not Synced, fails the run
  with `unexpected_rollout`. Nothing was synced then. Otherwise the stage applies the Application
  as always, automated, waits until ArgoCD reports it Synced and Healthy against the new version or
  its last sync is of the new version, and goes on as in any apply. A new chart that renders every
  object as it is leaves the Application Synced with no sync at all (seen on the lab on 2026-11-19).
  There is also no sync to wait for when the new chart renders every object as it is and the Application
  is out of sync only for what it would prune (the machine templates of an earlier size: it never
  prunes them): ArgoCD starts no sync for that, so the stage passes when the comparison is of the
  new version and nothing but such objects is out of sync. That ArgoCD starts no sync then is read
  from its source, not seen on a lab.
  On a run that replaces machines the stage takes the roll instead, one unit per step, with this
  check per step ([The platform cluster's machines](#the-platform-clusters-machines)).
- **Stage 8** is unchanged.
- **Stage 9** notes which tenants are unhealthy before its first wave (once per upgrade, in
  `status.tenantsDownBefore`; a Retry keeps the note; a run that replaces machines takes it in
  stage 7, before its first step), then applies the waves. After
  each wave it waits until every component of the wave is Synced and Healthy against the new
  version (by a new comparison when ArgoCD started no sync for it), and until everything the tenants run on that was there at the start is there again
  (`tenants_unhealthy` while not): every tenant control plane's Deployment with its replicas
  available, every database with its instance pods Ready, the Deployments of the Kamaji and
  CloudNativePG operators available, the tenant Applications on the platform cluster's ArgoCD
  Healthy and every TenantControlPlane Ready. It is the same wait as between two units of a roll
  ([The platform cluster's machines](#the-platform-clusters-machines), point 5).
- **Stage 10** writes the tenant charts of the target BOM on the two providers.
- **Stage 11** records every component and sets `status.bom` to the target.

### What the record says meanwhile

| Field | During the upgrade | After the last stage |
|---|---|---|
| `status.bom` | The BOM the platform left: "last fully applied" | The target |
| `status.targetBom` | The target, from the start of the first run (absent again when that run ends in stage 1) | Absent |
| `status.tenantsDownBefore` | From the first time a run reaches stage 9, or stage 7 on a run that replaces machines: what the tenants run on that was not there then, one text per object (`Deployment <namespace>/<name> (0 of 1 replicas available)`, `Database <namespace>/<name> (0 of 1 instances Ready)`, `Application <name> (Degraded)`, `TenantControlPlane <namespace>/<name> (NotReady)`, `Operator <namespace>/<name> (...)`) | Absent |
| `status.tenantsBaselineAt` | When that note was taken. A tenant cluster or database made later does not hold the upgrade. Absent on an upgrade that an earlier release began: every tenant then holds it | Absent |
| `status.clusters[0].roll` | On an upgrade that replaces machines, from the moment stage 7 begins the roll: `step` (the unit being replaced, counted from 1, the control plane; one more than the number of units when all are done) and `deleteFirst` | Absent |
| `status.clusters[0].kubernetesVersion`, `.templates` | The old version and templates until the last unit is done | The target's |
| `status.components[]` | Each component at the version it runs: it moves when its wave (stage 7 for `pc-platform`) has passed | Every component at the target's version |
| The run's `bom`, `fromBom` | The target, and the BOM the platform left | The same |

The page shows it in the run card ("This run upgrades the platform from release A to release B")
and, after a run that passed stage 1 and did not succeed, in step 4 ("The upgrade to release B has not finished").

### Failure, Retry, Cancel and Remove

- A machine can boot while the platform cluster's API is away, for example when one apply also replaces the only control plane
  machine. Its `kubeadm join` runs once and fails, and the run waits for the machine. After 8 minutes the stage names it. For a machine of a
  node group it also gives the command that helps, once the platform cluster's API answers again: with the
  [seed's kubeconfig](#after-the-install), `kubectl -n pc-platform delete machine <name>`. Cluster API makes a new one, and the run goes on by itself, or with
  **Retry** when its stage has run out of time. Do not delete a control plane machine that way: read
  `/var/log/cloud-init-output.log` in it first, because it can have left a member in etcd.
- The run that begins an upgrade and ends in stage 1 (refused, cancelled or out of time) has changed nothing: `status.targetBom` goes away, the platform has the phase it
  had, and an apply on the installed release can make what the check asked for. Then start the upgrade again in step 4.
- Any other failed or cancelled upgrade run keeps `status.targetBom`. Every later apply, **Retry** and
  **Apply this release** alike, continues to the target without a new confirmation. No apply goes
  back to the BOM the platform left: an apply that names it as `targetBom` is `409 upgrade_refused`.
  Before this release a Retry would have run with the installed BOM again and written the old
  chart versions over the components already moved.
- Nothing is rolled back, by the run or by ArgoCD. The components whose wave passed stay at the new
  version, the others at the old one, and `status.components` says which.
- A tenant that a wave broke holds the upgrade in every run, a Retry included, until it is healthy
  again. A tenant that breaks for a reason of its own during the upgrade holds it in the same way:
  the run cannot tell the two apart. Repair it, or delete it; nothing in this release lets an
  upgrade pass an unhealthy tenant that was healthy at its start.
- A Cancel while stage 7 waits for ArgoCD's comparison leaves the Application `pc-platform` at the
  new chart version without automated sync and self-heal, as `unexpected_rollout` does. The next
  apply makes the check again and switches them back on.
- **Remove** works as always, and forgets the upgrade with the rest of the status.

**When the upgrade cannot finish.** `unexpected_rollout` without a change of the settings means the
release shipped a cluster chart that replaces machines, which its CI check should have refused. The
platform cluster runs as before, with the seed's `capi` chart already at the new version. Install
the ProxCloud release that corrects the chart and start the upgrade to its BOM: an upgrade to this
release's BOM is accepted over an unfinished target when both the installed BOM and the unfinished
target may move to it (each component stands at one of the two). Step 4 then shows two boxes: "The
upgrade to release X has not finished", and **Upgrade to release Z instead** with its own typed
phrase (the plan's `replacement`; by API the same `POST …/runs` with `targetBom` and `confirm` as
for any upgrade). **Apply this release** and **Retry** still continue to release X and fail at the
same check; only the second box leaves it. Until the corrected release is installed the platform
cannot be applied.

**A later release while the machines are being replaced.** Once the replacement has begun
(`status.clusters[0].roll`) and a unit is still to be replaced, a ProxCloud release whose BOM names
the same Kubernetes version, node image, kube-vip and k3s as the unfinished target, and differs
only in the product's own charts and the release, takes the target's place by itself: **Retry**
(an apply without `targetBom`, or one that names the new BOM) goes on under the new BOM with
nothing to confirm, `status.targetBom` becomes the new BOM, and the plan shows one upgrade in
progress whose `upgrade.carried` names the target it replaced. The step is kept. The units already
replaced render as they are, the units not reached render with the new cluster chart, and nothing
is rendered back. This is the way out for a site whose replacement stands at a defect of the
release that started it: install the corrected release, press Retry. It needs what any target
needs: the new chart lists both the installed version and the unfinished target's in `upgradeFrom`.
A later release that names another Kubernetes version, node image or k3s again is not taken while
the replacement runs: Retry goes on to the unfinished target (the newer ProxCloud embeds its BOM),
and an apply that names the new BOM is `409 upgrade_refused` with "the replacement of the platform
cluster's machines for release X has begun (step N) and release Z changes … again"; finish first,
then start the next upgrade. Before the replacement has begun, and after its last unit, nothing is
carried and the two boxes above apply.

The check reads what ArgoCD reports and has not run against a real ArgoCD. If on a site it fails
for a cluster chart that provably changes no template (compare `kubectl -n pc-platform get
proxmoxmachinetemplates,kubeadmconfigtemplates` with `helm template` of the new chart), the API's
environment variable `PROXCLOUD_PLATFORM_SKIP_ROLLOUT_GATE=true` (`PLATFORM_SKIP_ROLLOUT_GATE` in
the Compose `.env`) turns it off. With it off a chart that does change a template replaces every
machine of the platform cluster at once, control plane and all node groups together. On a run that
replaces machines the switch turns off the check of every step too: the order of the units is
kept (it is in the rendered values), but a machine size edited together with the upgrade is then
rolled with its step and not refused.

#### When the record is older than the platform

A backup of the portal database taken before an upgrade, and restored after it, names the release the platform left and no
target. **Apply this release** would then put every chart back to that release. Before stages 6, 7 and 9 write anything,
the run therefore compares the chart version of each of the platform's Applications on the seed with the BOM it applies.
When one that runs is newer it ends with `record_outdated`, and no chart is written. The installation then reads `failed`,
as after any failed run, and everything keeps running. The plan shows the same line, and step 4 does not offer the apply.

**What to do:**

1. Compare step 1 with what runs: nodes, machine counts, autoscaling, the control plane, the other settings. Changes made after the
   backup are not in the record, and **the upgrade applies the recorded settings**. Save the differences. The save refuses
   autoscaling while the record names a release that does not have it: enter a fixed count for such a group, large enough
   that its even share gives every node what it runs, and turn autoscaling on again after the upgrade.
2. Start the upgrade to this ProxCloud's release again, with its typed phrase. It finds the charts in place and corrects the
   record.

An upgrade deletes no machine that serves. When a node group or the control plane is smaller in the settings than on the
platform, the plan blocks the upgrade and names it, and a run ends with `unexpected_rollout` before it changes a machine. The
machines of a separate sandbox cluster count too. So do not make a
group smaller together with an upgrade; do it with an apply of its own, before or after it. The size of a group's machines, their boot
store and their nodes are compared too: where they differ, set them to what runs. Other settings are not compared. When ProxCloud itself was put back to an older release than the platform, the message names the
release to install first.

A portal of 0.16 or older does not know this rule: do not start it on a platform a newer one has upgraded.

### What the upgrade still owes a lab

Lab only. One lab upgrade (2026-11-19, 0.8.0 to 0.9.0-rc.1, no tenants) ran U2 without its tenant
probes and the passing half of U3; U1, U4, U5, U6 and the refusing half of U3 have not run. The
[upgrades from 0.16.1 to builds of 0.17 and to its candidate](#upgrade-between-boms) ran parts of U17 and U18; the table
has what they left open. Each
drill build must carry the BOM of the build before it
([ci-release.md](ci-release.md#upgrade-drill-builds)).

| Test | What it would show |
|---|---|
| U1 Record-only move: install from a release (v0.8.0, v0.8.1 or v0.8.2) with one tenant cluster and one database under a write loop; upgrade to a drill build whose BOM differs in `release` alone | Every stage done in seconds, no Application revision changed, `status.bom` moved; whether k3s's helm controller runs a Job for the seed ArgoCD when only the HelmChart's label changes |
| U2 Own-chart move: a drill build that bumps `proxcloud-platform` (and, when one exists that changes no template, `proxmox-kamaji-cluster`), with a probe of the tenant API and the database address once a second | The gaps, if any; that the clusterctl hook changes nothing; that `status.components` moves per wave |
| U3 The rollout check against the real ArgoCD: a drill build whose cluster chart changes a machine template value | That ArgoCD lists the new template as not Synced before any sync, that the run fails `unexpected_rollout` with no machine replaced, and that an unchanged chart leaves the KubeadmControlPlane Synced. On a platform that once changed a machine size (old templates left, the Application OutOfSync for them alone), a drill build whose cluster chart version is new and renders identically: that ArgoCD starts no sync and stage 7 passes all the same. Also that the result of the last sync carries its source (`status.operationState.syncResult.source`), which stage 7 waits on when the Application stays OutOfSync |
| U4 Failure and Retry: a drill build with a wrong chart digest for `platform`, so workload wave 3 fails; then the corrected build | No Application goes back to the old revision; with the corrected build step 4 shows **Upgrade to release Z instead**, and the later build's BOM is accepted over the unfinished target |
| U5 The tenant wait: stop a tenant control plane's pod during stage 9 | The run waits with `tenants_unhealthy` and goes on when it is Ready. Then let the wait run out (the run fails) and Retry with the tenant still down: the new run waits again |
| U6 Restore: after U4's failure, restore the seed's `vzdump` and the portal database dump | Whether that returns the platform to the BOM it left |
| U7 The seed's k3s: a drill build whose BOM differs in `seed.k3s` alone, on a platform with one tenant cluster and one database under a write loop, the tenant API and the database probed once a second | That the run ends succeeded; the gap of the seed's API in seconds; no gap on the tenant API or the database; the node at the target version; the etcd snapshot file on the seed; the drop-in `10-proxcloud-leader-elect.yaml` on the seed and `--leader-elect=false` in k3s's log lines "Running kube-controller-manager", "Running kube-scheduler" and "Running cloud-controller-manager"; no exit of k3s during the rest of the run; every Application of the seed Synced and Healthy and the clusterctl inventory unchanged afterwards; no Machine replaced. Also whether the Job's end is recorded once the kubelet is back (it restarts the k3s that runs it), and that the clusterctl image's `nsenter` enters the host as the Job asks |
| U8 The seed's k3s, failing: a throwaway build with a wrong sha256 for the binary, then the corrected build | `seed_k3s_failed` with k3s untouched (`k3s --version` on the seed, no `k3s.prev`), and Retry with the corrected build passes |
| U10 The roll, homelab shape (one node, one control plane machine): drill builds whose BOM names the next Kubernetes patch with a node image built for it; a tenant cluster serving a pod behind a LoadBalancer and a database under a write loop; probes once a second on the platform API, the tenant API and the database | That **Seed and node image** imports the template and that the platform part is blocked before it and allowed after; that the roll completes; the measured gap per unit (platform API; tenant API during the control plane's step and during the kamaji step; database during the dbaas step), to replace "not measured" in the plan and in this guide; every volume attached to the new machine; the owner's other VMs untouched (`qm list` before and after) |
| U11 Pause after the control plane, Resume an hour later | That the mixed-version cluster serves and the run goes on at the next unit |
| U12 The roll's refusals: a PodDisruptionBudget with no allowed disruption (before the start, and added mid-roll); memory too short for the control plane's one more machine, and for a group's | `drain_blocked` in the plan; `rollout_stalled` with the pod named; `capacity_short` with nothing changed; a delete-first unit with its gap |
| U13 A surge machine that fails to join, then Retry | `machine_failed` with the old machine still serving, and Retry continues at the same unit |
| U14 A machine size edited together with the upgrade; a chart-only upgrade | `unexpected_rollout` at the step, nothing of it synced; the chart-only upgrade still replaces nothing |
| U15 Three control plane machines | No API gap; that the kube-vip hand-over needs no change of the lease values |
| U16 A minor step: the BOM with k3s `v1.36.6+k3s1` and Kubernetes 1.36.6 is the first that carries one, so the drill of its candidate from the BOM of 0.10.0 is U7, U10 and U16 in one ([Upgrade to Kubernetes 1.36.6](#upgrade-to-kubernetes-1366)) | Whether the seed's k3s and the roll hold across a minor; every gap of that section's table, to replace "not measured"; the seed's pods across the containerd step; cert-manager v1.20.2 and Cilium 1.18.16 on 1.36; the Proxmox, IPAM, addon and Kamaji providers reconciling on 1.36; a new tenant cluster at 1.35.10 and one at 1.36.6, and a new database, on the 1.36 platform; a CIDR with host bits in `allowedCidrs` refused by the API server; the version skew during a pause; the way back of stage 5a with the snapshot restore, tried once on purpose with the command of the message (on a clone of the seed, or after the round): that the seed answers again on 1.35.10, what the upgrade Job's object does after the restore, and that **Retry** then moves the seed again |
| U17 The third-party charts of the BOM of 0.17.0: a platform on 0.16.0 with one tenant cluster, one database under a write loop, running sandboxes and functions, probed every second through the whole run | The gap of a node's DNS proxy while its Cilium agent is replaced, with and without the pre-flight check; that pod to pod, ClusterIP, every load balancer address and one long database connection lose nothing; that the fences still deny (sandbox to a private address, database to the internet, store port 9000 from a third namespace); that the network guard's chain in the CNI config stays on the sandbox nodes; a volume created, attached, resized and deleted on the new driver, and the mounted ones untouched; no Certificate issued again; etcd as in U18, and on a site with one member the gap of each tenant API at its restart; one konnectivity agent roll per tenant cluster; the DataStore's sync when it comes before its CRD; one defragmentation started by hand from the CronJob, with the file's size before and after, and its pod on the `kamaji` group; the controller without a restart and its memory with one and several clusters; no restart of a database with backups and no failed write there; a backup made before the move restored after it, and a restore to a time after a failover |
| U18 The growth of etcd (it ran on three Proxmox nodes, with the portal's API killed once in the middle, and with a Cancel and a Retry): a platform on 0.16.1 on one Proxmox node, tenant clusters with one and with three control planes, requests and writes through their load balancer addresses the whole time, a webhook inside a cluster; the run killed in each part and retried; the portal database of before restored and applied | No failed request, equal hashes of the three members; that ArgoCD leaves the partition, the argument and the paused clusters alone; that Retry goes on; that the old record is refused |
| U9 The seed backup: start U7 without ticking the box, then with it; a backup on the import store or on the platform's ISO store | The `409 seed_backup_missing`, its sentence and the box in step 4; the `seed-backup` row saying "cannot see" for an archive on the site's own backup store (a directory store, a Proxmox Backup Server) and turning `ok` for one on the import or the ISO store; an old archive of an earlier VM with the seed's VMID not counting |

## Known issue: old machines are not deleted on pve-manager 9.2.30 and later

**What happens with the upstream provider image.** A run that replaces machines stops at **cluster**: the new
machine joins, and the old one stays `Deleting` with `WaitingForInfrastructureDeletion`. An upgrade that moves
Kubernetes fails with `rollout_stalled` once no machine has moved for 30 minutes; an apply that changes a machine
size fails with `control_plane_timeout` at the stage's 60-minute deadline. Deleting a tenant cluster leaves its VMs
the same way. Cluster API Provider Proxmox (CAPMOX) v0.9.2 asks `GET /cluster/nextid?vmid=<id>` whether the VM is
gone before it stops and destroys it, and the go-proxmox client v0.8.2 inside the upstream v0.9.2 image reads only
the old answer for a held id (`VM <id> already exists`). pve-manager 9.2.30 answers `guest ID <id> is already in
use`, so the delete fails and is retried forever; the VM is never stopped. Seen on pve-manager 9.3.1.

### The provider image

**This release ships a provider that deletes machines there.** go-proxmox v0.12.0 reads both answers, and no CAPMOX
release carries it yet (upstream pull request 978 moves the provider to it). So the BOM names the image the
provider runs, `images.capmox`: `ghcr.io/mutex-solutions/proxcloud-capmox:v0.9.2-pc.2`, CAPMOX v0.9.2 built from the
upstream source of its release tag with the two commits of that pull request and, from `-pc.2` on, the check before a
delete that is described below (`deploy/capmox`, built, scanned, published and attested by `.github/workflows/capmox.yml`,
[ci-release.md](ci-release.md)). The provider version stays v0.9.2 everywhere: in `capi.seed.infrastructure` and
`capi.workload.infrastructure`, in the clusterctl inventory, and in what an upgrade compares.

- **A new platform** gets the image from the clusterctl hook: the provider manifest inside the clusterctl image
  names it.
- **An installed platform** gets it with the upgrade to this release. The plan has the row `images.capmox`, kind
  `provider image`; the run sets the image on the Deployment `capmox-system/capmox-controller-manager` of the seed
  at the start of stage 7, before it replaces or deletes any machine, and on the platform cluster's in stage 9 (at
  its start when the Deployment is there, and again once the stage's waves have synced), and waits each time until
  the new pod is available. A provider that does not come up ends the stage with `capmox_swap_failed`; at the start
  of stage 7 nothing of the stage has run then.
- **From build `-pc.2` on the provider looks before it deletes.** The upstream provider deletes by VM number alone: when
  another VM took the number of a machine deleted a moment before, it destroyed that VM. The build compares the VM's
  UUID with the machine's (its name while the machine has no UUID yet) and never deletes number 9999
  ([VM id 9999](#vm-id-9999-and-the-csi-volumes)). [Node autoscaling](#node-autoscaling) removes machines all the time, so
  no release ships it without that build. An installed platform gets it with the upgrade, as above.
- **The installer path** (`mode: split`) sets the same image on the mgmt cluster and on the services cluster in
  stage 50, at every run.

**What still applies.**

- **A platform on an earlier release keeps the upstream image** until it is upgraded. On pve-manager 9.2.30 and
  later, upgrade it to this release (the run sets the image before it replaces a machine), or remove each stuck
  machine by hand as below.
- **Remove of a platform that never ran this release's image** still needs the steps below for each machine:
  a Remove sets no image.
- **A machine that was already stuck** before the upgrade is deleted by the new provider on its next try; nothing
  has to be done by hand for it.
- **The fix is this build of v0.9.2 only.** It goes away when a CAPMOX release carries go-proxmox v0.12.0 or newer
  and this product can move the provider version of an installed platform.
- The upgrade with the row ran on test sites, from 0.16.1 to builds of 0.17. **Not drilled on a lab yet with the
  published image**: a machine replaced and a tenant cluster deleted on pve-manager 9.3.1, and a provider image that
  cannot be pulled.

**By hand, where the upstream image still runs.** For each old machine that stays `Deleting`: check in Proxmox that
its VM is the old machine (the name the run names, pool `proxcloud-system` or `proxcloud-sbx` for a shared sandbox
group, the tag of the old Kubernetes version in dashed form, for example `pc-k8sver-1-36-6`) and that it holds no
disk of another VM (a `vm-9999-pvc-…` volume of a database must have moved to the new machine first), then stop
and destroy that VM. The provider's next try finds the id free and finishes the delete. Then **Retry** the run.
Never remove the machine's finalizer instead: that leaves the VM running.

## Known issue: no PostgreSQL database on a node image built before 2026-11-16

The node image an earlier BOM named (`ubuntu-2604-k8s-1.35.10`, built 2026-11-14) runs Ubuntu 26.04 with kernel
7.0.0-43. Ubuntu 26.04 sets `kernel.apparmor_restrict_unprivileged_unconfined=1`, and since kernel
7.0.0-42 a container's processes then run under a stacked AppArmor label
(`cri-containerd.apparmor.d//&unconfined`) to which containerd's own profile allows no signal: the
processes of one container cannot signal each other ([Launchpad 2172640](https://bugs.launchpad.net/ubuntu/+source/linux/+bug/2172640)
for the symptom). The kernel change is intentional (it closes CVE-2026-90231), so no kernel that undoes it is
expected: the fix comes from containerd
([issue 14485](https://github.com/containerd/containerd/issues/14485),
[pull request 14487](https://github.com/containerd/containerd/pull/14487)).
PostgreSQL wakes its processes with signals, so a new database stops at "Configuring new PostgreSQL
instance" and stays `PENDING` (seen on a lab: 12 denied signals of `postgres` in the `dbaas` node's
`/var/log/audit/audit.log`). The controllers of the platform are Go programs and run.

- **The fix in the image.** A node image built from this release on sets that sysctl to `0`, the
  value of Ubuntu 24.04, in `/etc/sysctl.d/90-proxcloud-apparmor-stack.conf`; containers stay
  confined by containerd's profile. The export's cold-boot check refuses a Kubernetes image without
  it. **The BOM of v0.8.0 names an image with the fix**
  (`ubuntu-2604-k8s-1.35.10-20261116181221-72f0eaa3d0d4`; the file was read from the published
  disk). A database that comes up on it is not recorded from a lab. The setting
  and the cold-boot check go away again when the image carries a containerd release with the
  stacked-label rules: pull request 14487 was merged to containerd's main branch on 2026-11-16 and is
  in no release yet; the backport for 2.3 is pull request 14590, still open.
- **On a platform that runs now**, on every platform machine, as root: write the same file
  (`kernel.apparmor_restrict_unprivileged_unconfined = 0`), run `sysctl --system`, then restart the
  pods or reboot the machine: a running container keeps its stacked label. A machine that Cluster
  API replaces comes from the template again and needs it again. This is the workaround
  named in containerd pull request 14487 and its discussion (set the sysctl to 0, recreate the
  containers); nobody in the Launchpad report tested it, and it has not been run on our lab.
- **Not changed:** the seed image (the same kernel and k3s; no denial was measured there and its
  workloads are Go programs) and the tenant OS image `ubuntu-2604`, which keeps Ubuntu's default: a
  tenant who runs Docker or containerd on a 26.04 server meets the same bug and may set the same
  sysctl. Ubuntu 24.04 images are not affected.

## Not implemented yet

- **No release before v0.8.0.** The BOM of v0.8.0 is `0.8.0`, that of v0.8.1 is `0.8.1`, that of v0.8.2 is `0.8.2`, that of v0.9.0 is `0.9.0`, that of v0.9.1 is `0.9.1`, that of v0.10.0 is `0.10.0`, that of v0.10.1 is `0.10.1`, that of v0.10.2 is `0.10.2`, that of v0.11.0 is `0.11.0`, that of v0.11.1 is `0.11.1`, that of v0.12.0 is `0.12.0`, that of v0.13.0 is `0.13.0`, that of v0.14.0 is `0.14.0`, that of v0.14.1 is `0.14.1`, that of v0.14.2 is `0.14.2`, that of v0.14.3 is `0.14.3`, that of v0.15.0 is `0.15.0`, that of v0.15.1 is `0.15.1`, that of v0.15.2 is `0.15.2`, that of v0.15.3 is `0.15.3`, that of v0.16.0 is `0.16.0`, that of v0.16.1 is `0.16.1`, that of v0.17.0 is `0.17.0` and that of v0.17.1 is `0.17.1` (`main` carries a `-dev` one between releases, `0.17.0-dev` up to the cut of `release/v0.17` and `0.18.0-dev` since; the candidates `v0.9.0-rc.1` and `v0.9.0-rc.2` carry `0.9.0-rc.1` and `0.9.0-rc.2`, release BOMs for a lab, and the candidates `v0.10.0-rc.1`, `v0.10.1-rc.1`, `v0.10.1-rc.2`, `v0.10.2-rc.1`, `v0.11.0-rc.1`, `v0.11.0-rc.2`, `v0.11.1-rc.1`, `v0.11.1-rc.2`, `v0.11.1-rc.3`, `v0.11.1-rc.4`, `v0.11.1-rc.5`, `v0.12.0-rc.1`, `v0.12.0-rc.2`, `v0.12.0-rc.3`, `v0.13.0-rc.1`, `v0.13.0-rc.2`, `v0.14.0-rc.1`, `v0.14.1-rc.1`, `v0.15.0-rc.1`, `v0.15.0-rc.2`, `v0.15.2-rc.1`, `v0.15.3-rc.1`, `v0.16.0-rc.1` and `v0.17.0-rc.1` carry `0.10.0-rc.1`, `0.10.1-rc.1`, `0.10.1-rc.2`, `0.10.2-rc.1`, `0.11.0-rc.1`, `0.11.0-rc.2`, `0.11.1-rc.1`, `0.11.1-rc.2`, `0.11.1-rc.3`, `0.11.1-rc.4`, `0.11.1-rc.5`, `0.12.0-rc.1`, `0.12.0-rc.2`, `0.12.0-rc.3`, `0.13.0-rc.1`, `0.13.0-rc.2`, `0.14.0-rc.1`, `0.14.1-rc.1`, `0.15.0-rc.1`, `0.15.0-rc.2`, `0.15.2-rc.1`, `0.15.3-rc.1`, `0.16.0-rc.1` and `0.17.0-rc.1`; v0.9.0 keeps both as previous BOMs, v0.9.1 keeps those and that of v0.9.0, v0.10.0 keeps that of v0.9.1 and that of the candidate `v0.10.0-rc.1` too, v0.10.1 keeps that of v0.10.0 and those of the candidates `v0.10.1-rc.1` and `v0.10.1-rc.2` as well, v0.10.2 keeps that of v0.10.1 and that of the candidate `v0.10.2-rc.1` too, v0.11.0 keeps that of v0.10.2 and those of the candidates `v0.11.0-rc.1` and `v0.11.0-rc.2` as well, v0.11.1 keeps that of v0.11.0 and those of the candidates `v0.11.1-rc.1`, `v0.11.1-rc.2`, `v0.11.1-rc.3`, `v0.11.1-rc.4` and `v0.11.1-rc.5` too, v0.12.0 keeps that of v0.11.1 and those of the candidates `v0.12.0-rc.1`, `v0.12.0-rc.2` and `v0.12.0-rc.3` as well, v0.13.0 keeps that of v0.12.0 and those of the candidates `v0.13.0-rc.1` and `v0.13.0-rc.2` as well, v0.14.0 keeps that of v0.13.0 and that of the candidate `v0.14.0-rc.1` too, and v0.14.1, and `main` after the merge of `release/v0.14`, keep that of v0.14.0 and that of the candidate `v0.14.1-rc.1` as well, and `release/v0.14` after that tag, and `main` after its merge, keep that of v0.14.1 too, as does v0.14.2, and `release/v0.14` after the tag v0.14.2, and `main` after its merge, keep that of v0.14.2 as well, as does v0.14.3, and `release/v0.14` after the tag v0.14.3, and `main` after its merge, keep that of v0.14.3 as well, and v0.15.0-rc.2 keeps that of the candidate `v0.15.0-rc.1`, and v0.15.0 keeps that of the candidate `v0.15.0-rc.2` too. After the v0.15.0 tag, `release/v0.15` keeps the BOM of v0.15.0 as well, and after the v0.15.1 tag it keeps that of v0.15.1 too, and the release pull request of the candidate `v0.15.2-rc.1` keeps that of v0.15.1 under the candidate's own name after its tag, and the release pull request of the candidate `v0.15.3-rc.1` keeps that of v0.15.2 under the candidate's own name after its tag, and after the v0.15.3-rc.1 tag `release/v0.15` keeps that of the candidate too; the release pull request of the candidate `v0.16.0-rc.1` keeps that of v0.15.3 under the candidate's own name after its tag, and after the v0.16.0-rc.1 tag `release/v0.16` keeps that of the candidate too, and v0.16.0 keeps that of the candidate `v0.16.0-rc.1` too, and after the v0.16.0 tag `release/v0.16` keeps that of v0.16.0 as well, as does v0.16.1, and after the v0.16.1 tag `release/v0.16` keeps that of v0.16.1 too, as does the candidate `v0.17.0-rc.1`, and after the v0.17.0-rc.1 tag `release/v0.17` keeps that of the candidate too, as does v0.17.0, and after the v0.17.0 tag `release/v0.17` keeps that of v0.17.0 too, as does v0.17.1, and after the v0.17.1 tag `release/v0.17` keeps that of v0.17.1 too). `--managed-services` needs v0.8.0 or later: no
  earlier released image reads `PROXCLOUD_PLATFORM_ENABLED`, and the images of v0.8.0 exist once
  its tag's workflows have succeeded. For a test ahead of a release,
  `proxcloud-up.sh` takes a build of main as its version (`--version dev-<sha>`, `upgrade dev-<sha>`;
  CI publishes one per push to main) and prints that it is not for production
  ([deploy/compose/README.md](../deploy/compose/README.md)).
- **The third-party charts come from our mirror, and ArgoCD pulls them by version.** Every chart of the
  BOM has an exact version and a digest; the nine third-party ones are served by
  `ghcr.io/mutex-solutions/charts-mirror` ([ci-release.md](ci-release.md), "Chart mirror"), `kamaji`
  and `kamaji-crds` as version `26.12.4-edge`, packaged from the upstream tag of that name. CI
  compares the digests; ArgoCD does not, so a version replaced in the mirror between two checks
  would be installed.
- **An upgrade between BOMs moves the product's own charts and the allow-listed third-party charts**
  ([Upgrade between BOMs](#upgrade-between-boms)). Until an operator starts one, an installed
  platform stays on the BOM that installed it. A release
  carries its own BOM and, from the release after v0.8.0 on, the BOM of each earlier release back
  to `0.8.0` (`deploy/platform/previous/`, byte for byte the file of that release's tag). After a
  ProxCloud upgrade the platform a release installed keeps working: the reads and the Check, an
  apply (**Apply this release**) and Remove. The apply runs with the installed BOM and takes every
  pin from it, the images, k3s, the charts and their digests, the Cluster API providers and the
  charts the two providers name: it repairs, applies changed settings and renews the seed ArgoCD's
  token, and it moves no component to the version of the newer release. Step 4 lists the contents
  of the installed release and the plan of the move to the newer one, allowed or refused.
  The move, as detailed in [What this release moves, and what it refuses](#what-this-release-moves-and-what-it-refuses):
  the product's own charts, the tenant chart record (new tenants get the new chart; an existing
  one keeps its chart), and the allow-listed third-party charts (`thirdPartyMoves` in
  `internal/platformlife/plan.go`: cert-manager on the seed and on the platform cluster, and on
  the platform cluster `cilium`, `cnpg`, `barman-cloud`, `kamaji-crds`, `kamaji`, `kamaji-etcd`, `proxmox-csi` and
  `mariadb-operator`) when the
  target lists the installed version in `upgradeFrom` and the pair has no `seed.k3s` or `machines`
  row. The seed's k3s moves by a patch, a k3s build or one minor up, and the Kubernetes version
  with its node image by a patch or one minor up (replacing every platform machine). A BOM that
  changes an image, a Cluster API provider or a third-party chart outside the allow-list is
  refused: those moves are a later release. Provider (Cluster API) upgrades are refused as
  `capi_init_failed` where a run meets one.
  - **Seen on a lab once** (2026-11-18): a platform installed by the released v0.8.0, then the
    portal upgraded to the build `dev-751a190` of main. The plan had no change and named that
    build's BOM as `newer`, the Check passed, **Apply this release** succeeded in 6.6 seconds,
    `status.bom` stayed the 0.8.0 one and no Application of the seed was synced again. That
    build's own BOM pinned the same versions as 0.8.0, so the lab does not show an apply that
    keeps older pins while the build carries other ones, and the build was not the release
    v0.8.1 itself. The same platform was read the same day on the build `dev-03bc9f3` of main,
    which carries the BOMs of 0.8.0 and 0.8.1 as previous ones: the plan had no change, named
    that build's own BOM as `newer` (not 0.8.1), `status.bom` stayed the 0.8.0 one and both
    previous BOMs were answered by their hash; no apply was run there. What tests show: the file under `previous/` has the sha256 that
    a v0.8.0 platform records (`8eb87498…6600c6`), what the renderers of this build make of the
    0.8.0 BOM is byte for byte what v0.8.0 rendered from it (the goldens of the tag), and a run on
    fakes takes its images, Applications and provider bodies from the 0.8.0 BOM.
  - The pins come from the installed BOM; the code that renders them is the running release's. A
    release that changes a renderer changes what the next apply writes to an installed platform.
    `TestRenderGoldenOfPreviousBOMs` shows such a change as a diff in review.
  - A provider that the apply registers again gets the tenant chart versions of the installed
    BOM, not those of the newer release.
  Two consequences to know before an install is finished on a build that is not a release:
  - The installed BOM is recorded by the sha256 of the BOM file as that build carries it, in
    stage 11 only. Any later change of the file, a digest filled in for an entry that said
    `pending` or a comment, is another BOM. Only the BOMs of releases are kept as previous ones. A
    platform installed on a `-dev` build (a `dev-<sha>` build, or any version that ends in `-dev`, such as
    `0.17.2-dev`) is therefore refused (`bom_unsupported`) by every later build whose BOM file
    differs, a release included: keep the build that installed it, or Remove and install again.
    Finish an install you want to keep only on a release.
  - An installation that never finished has no recorded BOM. **Retry** after a ProxCloud upgrade
    runs with the new build's BOM on whatever the failed run left on the seed and the cluster,
    without the comparison an installed platform gets. Nothing checks that step from one BOM to the
    other; when the failed run had passed stage 6, Remove first if the new BOM changes a chart or
    provider version.
- **Remove does not delete the seed's other Applications** (ArgoCD, cert-manager and `capi` on the
  seed) one by one, as the design's step 6 describes. They go with the seed VM. With the seed kept
  (a Remove that stops before `remove-seed`), they stay.
- **`seed.mode: existing` and `provisionedBy: installer` are not implemented.** The API refuses
  both in a create or an update (`400 invalid_installation`), and the `spec` check fails for a
  record stored with either before that. A draft can change both; an installed record stored with
  `provisionedBy: installer` is corrected by a PUT that sends `provisionedBy: portal`, the one
  change of that field the API accepts after a run succeeded. Nothing in the installer writes an installation record,
  and a site with an installer-built services cluster is not shown on the page.
- **The cluster chart's fixes of 0.1.12 reach a new install only.** The BOM
  (`deploy/platform/platform-bom.yaml`) names a later `proxmox-kamaji-cluster`, for the platform cluster and
  for new tenant clusters (whose node group replicas it places by free capacity,
  [managed-k8s.md](managed-k8s.md#9-how-a-cluster-lands-on-proxmox)). A platform cluster built from the BOM that named 0.1.11 has a control
  plane node that registers the API address as its InternalIP (its kubelet has no `node-ip`;
  nothing failed on it with one control plane machine) and a kube-vip that gives up the API address
  when a lease renewal takes over 10 seconds. Chart 0.1.12 gives the kubelet the machine's own
  address and kube-vip a renew deadline of 40 seconds (several tries of at most 10 seconds each,
  see [What no check reads](#what-no-check-reads)). Those BOMs were of builds of main, which no
  release carries: an apply on the earlier platform is refused (`bom_unsupported`), and it gets the
  fixes by Remove and a new install. The same holds for a platform built from the BOM that named 0.1.12 and
  `proxcloud-platform` 0.1.1: its Kubernetes provider keeps `chartVersion` 0.1.12 (no placement by
  free capacity) until the operator sets it to 0.1.13 on the provider's page, and its provider
  service account cannot read Machines (no provisioning reason) until a Remove and a new install:
  the `platform` Application keeps the ClusterRole of chart 0.1.1 (self-heal), so re-applying
  `deploy/mgmt-cluster/rbac.yaml` there does not last.
- **`layout: separate`** (one cluster for Kubernetes, one for databases) is refused by the API.
- **`spec.sandbox`** is taken from v0.12.0 on, by a platform on that release's BOM
  ([Sandboxes on the platform](#sandboxes-on-the-platform)). Not built for it: an operator's own
  certificate, a sandbox registry with custom templates and template updates between releases, an
  egress address or a network of the sandboxes' own, and an upgrade in place of `pc-sandbox`.
- **Optional stateful components beyond the sandboxes.** The lifecycle rule, the run path and the BOM declaration for
  object storage are in this build
  ([Optional stateful components: feature selection and the delete-data approval](#optional-stateful-components-feature-selection-and-the-delete-data-approval)):
  `objectstore`, `objectstore-internal` and `services-gateway` render only with `spec.objectStore` enabled, and the
  admin page sends the `deleteData` approval with a Remove only (switching the pair off is an API step).
- **No IPv6** on the platform network, and one platform network per installation. A VLAN tag needs
  a BOM that names cluster chart 0.1.14 or newer, as this build's does, and the network is fixed after the
  first install: a platform installed without a tag never gets one
  ([the three forms](#the-platform-network-bridge-vlan-tag-or-routed)).
- **The node leg of an existing VLAN site is one root command per node**, which ProxCloud makes and you
  run: [The path from tenants to the platform](#the-path-from-tenants-to-the-platform). Not covered: a
  platform network on a plain Linux bridge or with a VLAN tag.
- **Control plane machines on one node only.** The count is 1 or 3, and all three are on one
  Proxmox node and one store. Machines on several nodes (`controlPlane.nodes`) are refused, and so is
  going from 3 back to 1 once a run has built three. Three need cluster chart 0.1.14 or newer, which this
  build's BOM names. On an installation of an earlier BOM (0.8.x) the save, the Check and the run
  refuse 3 until the platform is upgraded to this release's BOM.
- **kube-vip's lease values are those of one machine** (60, 40 and 5 seconds) also with three.
  They are chart values (`controlPlane.kubeadm.vipLease`); what suits three members on one store
  was not measured.
- **No sandbox node group**, and no sandbox cluster, on a platform of a released BOM (see
  `spec.sandbox` above). The sandbox machines have a range of their own (`spec.sandbox.nodeRange`),
  because they must not reach the Proxmox API: the range is left out of the API rule's sources and
  fenced as a sandbox network.
- **One installation on the page.** The API keeps one per Proxmox provider; the page shows the first.
- **No route deletes a draft or an installation record.**
- **No block volumes for tenant clusters without the gateway listener**, and no database backups without object
  storage ([section 9](#9-limits-on-the-compose-install)).
- **No per-namespace RBAC for the providers' service account** on the shared cluster.

## Not verified on a lab yet

**The machines that answer for the load balancer addresses** (platform chart 0.1.5): the chart ran on test sites as part
of the upgrade from 0.16.1, which names no machines. Which machine answers was
checked with MetalLB 0.16.2's own election code; the renders, the plan and the record by tests. A second `system` machine that was added after the
upgrade, and autoscaling turned on for `dbaas`, ran once each ([figures](#machine-changes-after-the-upgrade)). A lab must still count the
failed requests, on new and on held connections, of a `kamaji` machine that joins and leaves while `kamaji` does not answer
(0 expected), of the first change of `kamaji` or `dbaas` machines after the upgrade, with the wait in stage 7 and
the one move, and of a `system` machine that is replaced and lost.

**Node autoscaling of the platform's groups (`autoscale`)** ran once on a test site, for `dbaas` from 3 to 5 machines
([Node autoscaling](#node-autoscaling)), and was turned on for `dbaas` and `kamaji` under load. For the rest the settings, the plan, the pause of a roll and the wait for the
tenant API servers ran against test doubles, the chart through `helm` and against the real Cluster API core and
autoscaler in kind, without Proxmox. A lab must still show: a platform group growing and shrinking with volumes attached;
`kamaji` turned on while the group is full, with calls to the API of a tenant of one and of three replicas all along; the
two object stores and `kamaji-etcd` keeping their machines; a roll with a cluster and a database created during it; sandbox
machines that are not removed when they become usable; a maximum that is held while another project fills the node; a cut
between the machines and the API for 40 minutes, with no machine removed; and that ArgoCD never puts a machine count back.

**Sandboxes on the platform (`spec.sandbox`)** ran on one lab of three Proxmox nodes, in three drills
of the release candidates (2026-11-26 to 2026-11-29, UTC), each followed by a read-only audit. On
`v0.12.0-rc.3`, whose code `v0.12.0` is: the move from 0.12.0-rc.2 (two record-only rows, nothing
rolled); `shared` built with the scheduler on, fenced, the four gates holding, live, sandboxes through
the E2B-compatible API with the pinned SDK, no private target answering from inside a sandbox, and its
off; `separate` at the product's minimum built up to `register` and its fence, then switched off. On
`v0.12.0-rc.1`: the move from 0.11.1 with every VM id as before, the plan showing the sandbox chart as
`added` and no machines row. **`separate` went no further than `register` on a lab**: its go-live,
sandboxes and packet isolation were not run, because the lab's node reached the drill's memory stop
line while the sandbox chart pulled its images. The full lists are in the [release notes of
v0.12.0](releases/v0.12.0.md). The lists below are what a lab was asked to show; the items above ran,
and for `separate` everything after the fence is still to be shown, with the rest named in the release
notes.
A lab must still show, for each placement: the portal token making pool
`proxcloud-sbx` and writing the ACL row or minting the token (Proxmox accepting `Pool.Allocate`
for a `ProxCloudCAPI` row there is run for tenant pools, not for this one); CAPMOX giving a
sandbox machine its address from `nodeRange` and none from the cluster's range; the group built
on an installed platform with no other machine replaced; the sandbox chart Healthy with the
run's certificate; `pc-sandbox` built on the kamaji group and the memory its control plane takes
there; `off` taking all of it away, and Remove in the order it promises; a roll with a `shared`
group as its last unit; the mint on a platform network that is an SDN vnet.

**Functions on the sandbox machines (`spec.sandbox.functions`)** ran on one lab with `shared`, through
the product, on v0.13.0-rc.1 and v0.13.0-rc.2 ([release notes of v0.13.0](releases/v0.13.0.md)): the
upgrade run from the BOM of 0.12.0 moving the chart (every stream open through the proxy cut once)
and from 0.13.0-rc.1 (the proxy replaced once, one replica at a time, with its drain), `sandbox-proxy`
reaching the portal from the system group, the tick and the provider's gate, the replicas replaced
when the token changes, and `off` with every running interval ended. The BOM of 0.13.0 pins the chart
that takes their values (0.2.2), and they are off until the settings tick them. Run against fakes and
compared as renders only: the values of `separate` and its fence input. A lab must still show:
`sandbox-proxy` reaching the portal from a fenced machine with the one address open (`separate`), and
which certificate it meets there; the add-on controller upgrading the release inside `pc-sandbox` in
place for a changed value and for a new chart version, with the node setup of the sandbox machines not
restarting; that the function records' intervals are ended before Remove deletes a cluster.

**The sandbox provider and the fence on the platform network** were run against fakes only: a fake
Proxmox for the VM firewall (it stores rules and does not filter a packet), fake clusters for the
gates and the registration, and a model of the shared identity's RBAC for the portal's calls. A lab
must still show, for each placement:

1. After stage `cluster`, with no provider sync run: the provider row holds `config.sandbox` and
   the one `sandboxCidrs` entry, the cluster firewall holds the isolation rules for the range
   (for `shared` with the five ACCEPTs above the range's DROP), the Check's `isolation` row is
   `ok`, the rules of other owners are byte-equal, and a tenant network create still works.
2. After stage `register`: the provider "… Sandboxes" exists DISABLED, a provider sync fences each
   sandbox VM (both policies DROP, the generation's group as its only rule, the IP filter pinned to
   its address) and takes the `unsecured` taint off after 20 minutes, and **no VM outside pool
   `proxcloud-sbx` changed** (compare `pvesh get /nodes/<n>/qemu/<id>/firewall/options` of a
   platform machine before and after).
3. `shared`, from a sandbox machine with its firewall in force, **on a node where
   `net.bridge.bridge-nf-call-iptables` is 1** (v0.12.0-rc.1 failed exactly there: after the first
   sync the machine opened no connection to its cluster) and on one where it is 0: `node-setup`
   stays Ready and the Application Healthy after the first and the second provider sync, new
   connections to the API address and to a control plane machine on TCP 6443 open, the tunnel and
   the health port of a `system` machine answer, and the `fence` gate holds; the Cilium agent stays Ready across
   a restart (the API through the `kubernetes` Service, which is TCP 6443 to a control plane
   machine), a pod on it reaches a pod on a `system` machine and back, `kubectl logs` and `exec`
   work (TCP 10250 from the control plane), image pulls and the runsc download work, and from the
   machine itself the Proxmox API, the seed, a MetalLB address other than through the pod network,
   and a management address do not answer.
4. `separate`: the same from a machine of `pc-sandbox`, plus a client outside the range reaching
   `https://<port>-<id>.<domain>` at the proxy address, and `sandbox-proxy` starting with the run's
   certificate.
5. The gates on the Ready card. Right after the run and before any provider sync, one of the four
   fails, `fence` (no machine has its VM firewall yet, and every Node has the `unsecured` taint),
   and three hold: `noderestriction`, `network-guard`, and `isolation`, whose rules the run wrote
   itself. After a sync and the 20 minutes all four hold. (v0.12.0-rc.1 left the isolation rules
   to the sync, so two failed there, `isolation` and `fence`, not four as its notes said.) Then
   set the provider live, start `base` with the E2B SDK (`sudo` works, egress to the internet works, a private
   address and TCP 25 do not), and read the usage row.
6. `shared`: with the portal identity's kubeconfig, `kubectl get pods -A` and a read of a pod in
   `kube-system` are refused, a Sandbox with a privileged, runc or hostPath pod is refused, and a
   second project gets its own `sb-` namespace and RoleBinding.
7. Edit the RuntimeClass by hand (drop its `scheduling`): the `fence` gate fails and a sandbox
   create is refused within a minute.
8. With the scheduler off: "live" is refused with one message that names the scheduler and each
   gate that fails with its reason; one operator sync fences and untaints once.
9. `placement: off` with the provider live is refused; disabled, the apply removes the machines,
   the provider's sandbox settings, the range's isolation rules (the `isolation` row is `ok` right
   after the run, with no provider sync, and the next apply passes stage `validate`), the firewall
   groups and IP sets (`pvesh get /cluster/firewall/groups` names none of `sbx…` of this pool),
   the access and the pool.
10. The datacenter firewall off: the Check's `sandbox` row fails.

**The address of the platform cluster's ArgoCD** (`spec.access.argocd`) was run once on a lab
(2026-11-20, v0.10.0-rc.1; bridge mode, a VLAN tenant zone, no SNAT): set on an installed platform
and applied, HTTPS from the operator address with a certificate warning, no answer for a tenant VM,
two Proxmox nodes and the gateway host of the platform network, and cleared again
([An address for the platform cluster's ArgoCD](#an-address-for-the-platform-clusters-argocd)).
A lab must still show: the sign-in with the password read through the platform kubeconfig; an
address already held by a tenant load balancer giving `argocd_address_unavailable` with the
platform still serving; tenant cluster and database status in the consoles across the restart of
ArgoCD with tenants on the platform; and a site where tenant traffic leaves under a node's address
(SNAT: the single-node and the routed layouts), where the Check row `argocd-access` warns and the
source ranges cannot tell a tenant from the node. For such a site the feature is not for production.

Of the prerequisites of v0.9.0 nothing was run on a Proxmox node; the tests run the root command
against a `pveum` that records its arguments, and the firewall rule against a fake Proxmox API. To
verify on a lab:

1. **The root command on an empty lab.** Paste it once: both tokens are made with the comment
   `proxcloud:<id>`, no secret is on the screen, the last line is `PC-ENROLL:…`, and the page stores
   it. This is where `pveum user token add --output-format json --comment` and
   `pveum user token list --output-format json` (the comment in its output) are first seen to behave
   as the command assumes. Paste the command again: no token changes, no line.
2. **A foreign token.** Make `capmox@pve!capi` by hand, then paste the command: it stops with the
   text of [The root command of an installation](#the-root-command-of-an-installation) and
   `pveum acl list` is as before. Remove the token with the printed command, paste again: it goes on.
3. **A site with tokens of v0.8.x** (no comment, secrets stored in ProxCloud): the command adds the
   comment and prints no line; the platform keeps working. Then remove `capmox@pve!capi` and make
   it again by hand: the page's command now has the stop text for it (Proxmox answered `401` to the
   stored secret).
4. **The pasted line twice**, and an older line after a newer one: `409 enrollment_replayed`. A
   line printed with the node's clock set an hour ahead: `400 enrollment_clock_ahead`, and after
   the clock is set right the next line is stored.
5. **The API rule, datacenter firewall on.** Install with the platform network on a VLAN other than
   the nodes': stage 3 lists the rule, `nft list ruleset` shows the accept, the seed reaches the
   Proxmox API (stage 6 and 7 pass). Whether Proxmox takes a comma list of CIDRs as the source and
   returns it as written (the rule would otherwise be rewritten at every apply) is read here. Delete
   the rule by hand, **Apply**: it is back. **Remove**: it is gone, and no other rule changed.
6. **The API rule in mode `routed`**, datacenter firewall on: the same, which settles whether the
   rule is needed there at all (it is written either way).
7. **Blocked networks.** Save a draft on a provider whose `blockedCidrs` is empty: the page lists
   what was added, a provider sync writes the `DROP` rules, the `isolation` row is `ok`, and a tenant
   server cannot open the seed, while it reaches a load balancer address.
   Then correct the seed address and save: the page lists the old entry as taken off, and on a
   provider with a project the next sync rewrites the rules; on one without, the `isolation` row
   names the rules to delete by hand.
8. **The tenant zone.** A provider whose default zone is a `simple` zone that Proxmox does not
   have: save the settings, create a tenant network, and `pvesh get /cluster/sdn/zones/<zone>` shows
   no `dhcp`; a tenant cluster on it becomes Ready. With a zone that exists with DHCP: nothing
   changes and `tenant-network` warns.
9. **The boot store row.** A boot store that also holds a VM of your own: the row warns and names
   the VM; on a store of its own it is `ok`.

The milestone run (M0) finished once on a lab Proxmox VE cluster: attempt 5, with one **Retry**, on
the code before the changes it led to. A later round (2026-11-17, main cb2f052) removed that
platform and installed again in one run without a Retry, on cluster chart 0.1.13 and platform chart
0.1.2; the Remove listed every deleted machine with its VMID. Not run on a lab: a cluster's `401`
and `403` tried again for five looks. The lab checks L0 to L11 of the design are not recorded as passed. Until they
are recorded here, treat every behaviour above as what the code and its tests say, not as
observed, except the figures this guide marks as seen on a lab. The upgrade between BOMs has its
own list ([What the upgrade still owes a lab](#what-the-upgrade-still-owes-a-lab)). These checks are open, but for what a row says has run:

| Check | What it would show |
|---|---|
| U1 (v0.9.0) | A green install is usable: on a fresh install the ready card's button smoke-tests and publishes the node image on the platform's nodes and the Kubernetes provider then offers the BOM's version; a tenant of an attached project creates a cluster with a name and a flavor. Shows whether a node image template that already serves the platform's own machines passes the smoke test unchanged, and how long the test takes beside a running platform |
| U2 (v0.9.0) | An apply after U1 leaves a version line the operator edited as it is, and offers nothing twice: a version deleted from the provider after U1 stays deleted, and `POST …/kubernetes-version` brings it back |
| U3 (v0.9.0) | `spec.tenants.attach`: `all` on a site with projects attaches each one (Kubernetes and databases in the tenant menu) and the audit log names the run's author; `new` attaches a project created afterwards and no earlier one; an apply after a hand detach does not attach again |
| U4 (v0.9.0) | The customer console's cluster form on a project without a network: **Create a network for this cluster** makes one the cluster create accepts, in a `simple` zone without DHCP |
| U5 (v0.9.0) | The same form in a `simple` zone **with** DHCP: a network made with DHCP off is not marked and its cluster create is refused with "Worker nodes need a network without DHCP"; on a project without a network the form's button makes a network that comes back with DHCP, and the form names it; a network marked with DHCP whose flag is stale (the zone's DHCP was turned off, the scheduler is off) can still be picked and its create is accepted |
| L0 | The API container routes to the platform network |
| L1 | The script, the checks and the mint drill ([proxmox-permissions.md](proxmox-permissions.md#the-mint-grant-in-m1)) |
| L2 | The seed: its CA, the bootstrap token, the CD gone after stage 5, cloud-init off |
| L3 | The seed's components and the clusterctl inventory |
| L4 | The first kubeadm join of the BOM's node image, group labels and taints, kube-vip. With it: that a machine cloned from a template with its cloud-init drive on `ide0` starts from CAPMOX's ISO (`qm config <vmid>` shows one cloud-init medium, on `ide0`; in the machine `grep 'Using data from' /var/log/cloud-init.log`), and the texts of CAPMOX's conditions as stage 7 shows them |
| L5 | Placement of Kamaji and etcd on the `kamaji` group; the locked `default` project |
| L6 | The seed ArgoCD reaching the cluster with its token; a public OCI chart pulled without credentials |
| L7 | End to end: a tenant cluster and a tenant database, and the database egress fence. Run once, partly: the two project attaches, the placement of a database on the `dbaas` group and the first tenant network passed; no tenant cluster was created (no published node image, a `simple` default zone) and no database became healthy. A later round (2026-11-17, main cb2f052) created a tenant cluster on a network of a VLAN default zone, with a router for that VLAN set up outside the product: three workers were Ready 12 minutes after the create ([the node image's known issue](#known-issue-no-postgresql-database-on-a-node-image-built-before-2026-11-16)) |
| L8 | Resume after an API restart in stages 2, 3, 7 and 9; cancel and Retry. Run once on 2026-11-17, on a ready platform only: an API restart in stage 7 of an apply that had nothing new to write resumed by itself (61 seconds later, before the job was released at a clean stop), and a cancel between the two waves of stage 6 followed by **Retry** passed. Run once more the same day with the clean-stop release in place: a restart 33 ms into stage 8 of such an apply was given back at once and went on 0.9 seconds after the stop signal, attempts 1 of 20, nothing created twice ([section 5](#5-the-stages-of-a-run)). Not run: a restart in stages 2, 3 and 9 of a real install, and a stop with a slow call in flight |
| L9 | Failure drills: `seed_not_booted`, `machine_failed`, a removed grant, a template deleted by hand |
| L10 | Seed reboot, the backup job and a restore, Remove, and Remove with the seed gone. One clean reboot was run and **failed**: the seed's root filesystem came up in ext4 `emergency_ro` and its API never answered again. The cause was the image's stale ext4 superblock field, and the documented repair brought the seed back on 2026-11-17 ([When the seed does not answer](#when-the-seed-does-not-answer)); on a seed built from the fixed image two clean reboots then passed (same address and MAC, the pinned CA still valid, all components Synced and Healthy). One `vzdump` by hand with `--mode snapshot` passed, and one with `--compress zstd` (2.39 GiB in 1 minute 45 seconds); the scheduled job was not created and `--prune-backups` was not run. The restore was first refused by Proxmox over the protected seed; with the sequence of [step 5](#when-the-seed-does-not-answer) it was run once on 2026-11-17 and passed: a healthy seed restored over itself from a three-minute-old archive, Cluster API wrote nothing, the tenant cluster was not touched. Not run: an archive older than a credential rotation or a machine change, `qm stop` on a dead guest, `--unique`, a boot store other than ZFS, an archive of the scheduled job. Remove of a ready platform and Remove from a failed stage 7 passed |
| L11 | Seed credential rotation and the expiry of the break-glass kubeconfig. The rotation and that a break-glass kubeconfig outlives it were measured; the `401` after the hour was not |

[After the install](#after-the-install) was run on a lab once (2026-11-18, the build `dev-03bc9f3`
of main, `kubectl` 1.35.10), at the API and with `kubectl`: the platform kubeconfig against the
real cluster (a token of `kube-system/proxcloud-break-glass` whose claims give it one hour, no
client certificate), the audit row `BREAK_GLASS` with `operation: platform-kubeconfig` and no
token in it, `403` for a tenant and `401` without a token, what the token may do (the reads of the
table; refused on spot checks: Secrets in any namespace, `argocd-secret`, `pods/exec`, a delete, a
patch of an Application, Cluster API's bootstrap group, a port-forward outside `argocd`), the two
ArgoCD commands on the platform cluster and on the seed, and the name and ports of the
`argocd-server` Service and the Secret `argocd-initial-admin-secret` of chart argo-cd 10.14.0.
On that build the Role allowed only `create` on `pods/portforward`: `kubectl` was refused on its
first request (a WebSocket `GET`) and fell back to SPDY without a word. The Role has `get` and
`create` since; that a port-forward now opens on its first request is not run on a lab. Also not
run: the `401` after the hour, the card in a browser, a user with the support role, the `409`,
`502` and `503` answers of the route, the row "Offers no Kubernetes version yet", and a login to
either ArgoCD.

An install of a build of 0.17 with three control plane machines, two `system`, three `kamaji` and
three `dbaas` machines ran once on a test site: 34 minutes on slow hosts. Clusters and databases, with
one instance and with three, came up on it. A Remove with the deletion of the stores took 75 seconds.
The change from 1 to 3 control plane machines ran in an apply that also gave them more memory
([what customers noticed](#memory-of-the-control-plane)). Not run on a lab: an install from a preset,
the Check row `capacity` against a real node, and a rolling update on a node that is full. The tests owed are listed in
[Presets and the control plane count](#presets-and-the-control-plane-count).

Also not run: `onboot` set by stage 7 and a reboot of a node with it
([After a Proxmox node reboots](#after-a-proxmox-node-reboots)), the `machines` row against a real
cluster, a `simple` zone created from `"dhcp": false`, a tenant cluster or a load balancer on a
network of a `simple` zone without DHCP, the identities script on a site that already has the installer's tokens, a token
secret rotation, an install on a Proxmox cluster with a single node, and `--managed-services` on a
Compose host against a published release.

The row `tenant-path` and its guide ([The path from tenants to the platform](#the-path-from-tenants-to-the-platform))
were run on a lab in part (2026-11-18, the build `dev-03bc9f3` of main): the row read `ok` for a
VLAN default zone and warned for a `simple` default zone, with the texts of the code, and a warning
did not fail the Check. That is a read of the configuration; no path was measured (on that lab the
platform gateway is on a router, so the warning was the layout's, not a seen drop). Not run on a
lab: the two other `ok` cases (the node routes the platform network; the platform's machines are
on other nodes), an EVPN zone, the warning for a Proxmox that could not be read, and the row
against a path that is in fact closed. The mechanism is stated from
source and fits what the production site showed; the node leg command was run against Proxmox's
ifupdown2 in containers and a test VM, not on a Proxmox node; and the layout with a platform network
routed by the node was run nowhere.

The network modes are not verified on a lab either
([The platform network: bridge, VLAN tag or routed](#the-platform-network-bridge-vlan-tag-or-routed)):
mode `routed` (the zone, vnet and subnet the run makes, the install through its SNAT, forwarding
from a tenant vnet, Remove), the VLAN tag (the seed's NIC, the machines' NICs with chart 0.1.14,
the privilege on the tag's path, a bridge that is not VLAN-aware), the rows `bridge` and
`privileges:capi` against a real cluster, **Test the tenant path** (every step of it), and the node leg
command over a real SDN Apply and a real reboot.

The k3s upgrade of the seed is not verified on a lab either ([The seed's k3s](#the-seeds-k3s)):
no released BOM names a newer k3s, so it has run against a fake seed only. Open, and listed as
U7 to U9 in [What the upgrade still owes a lab](#what-the-upgrade-still-owes-a-lab): that a Job
which restarts the k3s it runs under ends and is reported as ended once the kubelet is back; that
`nsenter` of the clusterctl image enters the seed's host namespaces as the Job asks (the image has
the applet with these flags; that was read from the image, not run on a seed); how long the
seed's API is away; that the seed reaches the k3s download address (nothing checks it before the
Job, as nothing does before the first boot); what k3s does to its bundled CoreDNS and
metrics-server at the version change; the hand step that puts `k3s.prev` back, and across a minor the snapshot restore with it; that the
three components run without leader election after the Job's restart and after a first boot, and
that k3s then no longer exits under disk load; and whether the
corrected `seed-backup` row reads on a real site (the row of v0.10.0-rc.1 was seen on a lab on
2026-11-20 to report "hold none" for a store that held today's archive; the correction and the
`409 seed_backup_missing` have run in tests only).
