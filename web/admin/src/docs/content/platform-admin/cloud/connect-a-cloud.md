# Connecting a Proxmox VE Cluster

ProxCloud provisions and meters against one or more Proxmox VE clusters. You register each cluster as a *cloud provider* in the admin portal. One provider is one cluster, and one cluster is one region. ProxCloud drives the cluster through its REST API on port 8006 with a single API token. Tenancy is enforced on the platform side: every project gets its own resource pool, and ProxCloud checks ownership of every VM, network, firewall group and GPU mapping against its own database before it changes anything.

The **Add provider** dialog also offers other provider kinds: `ceph-s3` (S3 object storage on Ceph RGW), `rustfs` (S3 object storage on RustFS), `truenas` (NFS and SMB file shares), `powerdns` (tenant DNS zones), `kamaji` (managed Kubernetes), `dbaas` (managed databases) and `sandbox` (gVisor sandboxes on the platform's sandbox cluster). This page covers the `proxmox` kind.

## Before you start

You'll need:

- **The cluster's API URL**, e.g. `https://pve1.example.com:8006`.
- **A dedicated, privilege-separated API token**, such as `proxcloud@pve!platform`, holding the `ProxCloudPlatform` role. Do not use a `root@pam` token. The role, its ACL paths and the pool layout are defined in the repository document `docs/proxmox-permissions.md`. In short:
  - `ProxCloudPlatform` on `/` (no propagation), `/pool`, `/sdn` and `/storage`, and on `/mapping/pci` for GPU clusters.
  - Read-only `PVEAuditor` on `/nodes`.
  - `NoAccess` on the `proxcloud-system` pool.
- **The datacenter firewall switched on** (Datacenter → Firewall → Options). Without it, security groups and tenant network isolation are not enforced.
- **The nftables firewall on every node** (`nftables: 1` under Node → Firewall → Options). The legacy iptables firewall ignores the FORWARD rules that isolate tenant networks.
- **A CIDR pool for tenant networks**, e.g. `10.100.0.0/16`. Every project subnet is carved from it.

## Registering the provider

Open **System → Cloud providers**, choose **Add provider**, and pick the **Proxmox VE** kind.

| Field | Description |
|---|---|
| Display name | A unique name for the provider, for operators. |
| Region | A short key for this cluster, e.g. `pve`. It is set once and never changes, and no two clusters have the same one. The name customers see is `config.regions.<region>.displayName`, which you can change through `PUT /api/v1/admin/service/{id}`. |
| API URL | The cluster API endpoint, e.g. `https://pve1.example.com:8006`. |
| API token ID | The full token identity, e.g. `proxcloud@pve!platform`. |
| Token secret | The token's secret. It is encrypted at rest and never returned by the API. When you edit the provider later, leaving it blank keeps the stored secret. |
| TLS certificate fingerprint | Optional SHA-256 pin for a self-signed cluster certificate (`pvenode cert info` prints it). Empty means the system CA pool is used. |
| Skip TLS verification | Last resort. Prefer the fingerprint pin. |
| Pool prefix | Default `pc-`. Each project gets the pool `<prefix><projectId>`, which is its tenancy boundary. Don't give your management pool a name that starts with this prefix. A second portal on the same cluster needs its own prefix. |
| Tenant network isolation | `Shared zone` (default) or `EVPN zone per project`. Both drop cross-tenant traffic with cluster firewall rules inside the CIDR pool, including other tenants' gateway addresses, and keep tenants off the nodes' management networks plus any **Networks tenants must not reach** you list; the EVPN mode also gives every project its own EVPN zone (VRF). The sync job puts these rules back within 15 minutes if they change, and a changed setting reaches existing projects the same way. Switching mode applies to new networks: existing ones stay in their zone until they are deleted. Widen the CIDR pool rather than move it: subnets left outside the pool lose the rule that separates them. |
| EVPN controller | Only for `EVPN zone per project`: the controller every project zone uses. Blank means the default zone's controller. |

Saving creates the provider as `PUBLIC` and enables the four services a Proxmox cluster serves in its region: `compute`, `network`, `volumev3` and `image`. There is no discovery round-trip. Traffic is metered from Proxmox's own counters (`pve`) from the start (see *Usage metrics* below).

## Test connection

**Test connection** is available both in the Add dialog and on the provider's **Connection** tab. It authenticates with the token and then runs these preflight checks. The test **fails** when:

- the datacenter firewall is disabled;
- any online node still runs the iptables firewall instead of nftables;
- a configured public network sits on a node's management bridge, meaning the bridge carries the node's own IP or default gateway.

It **warns** without failing when:

- the token belongs to `root@pam`;
- the token lacks a `ProxCloudPlatform` privilege. A cluster without GPUs can, for example, leave out the PCI mapping privileges on purpose;
- `gpus` is set on a saved provider and the token sees none of the PCI mappings named there. No GPU server can be created until you grant the token and its user `Mapping.Audit` and `Mapping.Use` on `/mapping/pci`, or correct the mapping ids;
- there is another Proxmox provider and the two are the same cluster, or share a region, public addresses, a CIDR pool, VLAN tags or an ASN; see *A second cluster* below.

On success it reports the Proxmox VE version and how many nodes, storages and PCI mappings the token can see.

![Current Add cloud provider dialog showing Proxmox connection fields with an example.invalid endpoint and empty secret](/docs-img/add-proxmox-provider.png)

*Local mock illustration of the connection fields; the dialog has additional options below the visible scroll area. No token was entered and no cloud connection was attempted.*

## A second cluster

Nodes that join a cluster you have already added need nothing here. Add a provider only for another cluster, or for a machine that stands alone. Before you save it, choose numbers that no other cluster uses:

| Setting | Why |
|---|---|
| Region | One key per cluster. A key that is taken is refused. |
| `cidrPool` and public addresses | Refused when another cluster has them, or a server there still has the address. Two clusters with one tenant range could open a file share to another customer's network. |
| `vlanMin` and `vlanMax` of a VLAN zone | On one switch, equal tags put networks of two customers on one segment. |
| `asn` of an EVPN zone (65000 when it is not set) | If the clusters peer with each other or with one route reflector, equal ASNs join networks of two customers. |

For VLAN tags, the ASN and private addresses the save is refused with a question, because only you know how the clusters are wired. If they share no switch and no route reflector, send the same save through the API with `"acknowledgeOverlap": true` beside `config`. A cluster that is already registered is refused too: ProxCloud compares the names and addresses of the nodes. If another site only looks the same, or a cluster or one of the addresses you entered cannot answer at the moment, add `"differentCluster": true`. Both answers go to the audit log.

New projects are not attached to a further cluster until you turn on *Attach new projects automatically* on its **Projects** tab. A project that has a file server is not attached to a second cluster with the same tenant range; the attach says why, in bulk too.

If you had two clusters before this check existed, nothing changes for what runs. Run **Test connection** on each: it names what the two share.

## Proxmox resources

The provider's **Connection** tab has a **Proxmox resources** card with one JSON editor per configuration block. Each block saves on its own.

| Block | What it holds |
|---|---|
| `network` | `defaultZone` and `zones` (SDN zones by kind: `evpn`, `vlan` or `simple`, with per-zone settings such as peers, exit nodes and, for `evpn` zones, `mtu` (default 1450)). Also `cidrPool` (required), `isolation`, `evpnController` and `publicNetworks`. |
| `storageProfiles` | Named storage profiles mapping nodes to a Proxmox storage (`"*"` for every node where the storage is active), with an optional `label` shown to clients, capability flags (`shared`, `snapshots`, `thin`, `liveMigrate`, `replication`) and the caps `bootDisk` and `dbaas` (both on unless set to `false`). Flavors and volumes refer to a profile by its slug. The save is checked against the cluster; see *Storage* below. |
| `templates` | Optional. OS templates are discovered from their tags in the cluster; an entry here overlays one (`name`, `osDistro`, `minDiskGb`), and `vmid` + `node` pin it: `{slug: {vmid, node, name, osDistro, minDiskGb}}`. `minDiskGb` is only needed to ask for more than the template's own disk: a server is never made smaller than that disk, and it is what counts against the project's quota. |
| `gpus` | GPU PCI mappings by mapping id, each with the model `alias` used everywhere GPU-related, e.g. `{"<mapping-id>": {"alias": "nvidia-4090"}}`. |
| `metadata` | Server seeds (cloud-init user-data delivery), all optional: `url` (the API as tenant networks reach it), `isoStorage`, `forceIso`, `vendorData`. |

Set **Backup store** (`backupStorage`) and **Import store** (`importStorage`) in **Platform setup → Storage**. The
installer sets both on a site with a NAS. The import store must allow `import` content to offer **Import image** from
a URL. The backup store turns on the client's **Backups** tab. To create new backups, it must be shared, allow
`backup` content and be active on at least one node. If setup status warns about the backup store, check it under
**Datacenter → Storage** in Proxmox, run storage detection again in Platform setup and save an eligible store.

### Public networks

Projects have no floating IPs. A server becomes reachable from outside when it gets a public NIC: a second interface on an operator-designated bridge, with one address allocated from that network's pool and pinned by the VM firewall. Declare those bridges under `network.publicNetworks`:

```json
"publicNetworks": [
  {
    "id": "vmbr1",
    "name": "Internet",
    "cidr": "203.0.113.0/24",
    "gateway": "203.0.113.1",
    "ranges": ["203.0.113.10-203.0.113.200"],
    "exclude": ["203.0.113.53"]
  }
]
```

`ranges` and `exclude` are optional; without `ranges` the whole CIDR is the pool. Never use the management bridge. **Test connection** rejects a public network on a node's management bridge. The traffic-metrics job also uses these bridge ids to tell public traffic from private traffic. Which public networks a given project may use is set on the project's detail page (see [Running the Platform](/docs/platform-admin/overview)).

A public NIC is bridged straight to the uplink, so the isolation rules do not apply to it: the server reaches whatever the uplink routes. Filter management and internal networks on the uplink's router.

## Storage

![Current Storage tab showing synthetic storage capabilities and class selectors](/docs-img/provider-storage.png)

*Local mock data illustrates the layout; it is not live storage detection or PVE acceptance evidence.*

ProxCloud reads what each Proxmox storage can do from the cluster instead of trusting the profile flags. The provider's **Storage** tab lists every storage with its type, content, tier (*full* for Ceph RBD/CephFS, otherwise *standard*), capability badges (shared, snapshots, thin, live migrate, replication), the nodes where it is active, and its class. Detection runs on every sync cycle, on every save of the storage profiles, and when you press **Re-detect capabilities**.

### Storage classes

Each storage has a class: **performance** (local ZFS, LVM-thin, Ceph RBD), **standard** (CephFS, iSCSI, shared LVM) or **capacity** (NFS, SMB, directory storage). The detected class comes from the storage type. The **Class** select overrides it, for example to mark an SSD NFS share as *standard*; choose *Detected* to clear the override. The **Suggested** column shows the installer's disk benchmark result. It is only a suggestion and is never applied on its own.

A profile's class is the lowest class among its storages. A **capacity** profile, such as an HDD NAS share labelled "Capacity HDD (NFS)", is for bulk data volumes only. Clients can't put a server's boot disk on it, can't run a managed database on it, and can't snapshot a server into an image while one of its disks is attached. This holds whatever the profile claims, and the editor lists your capacity profiles above the JSON.

### What a profile save checks

Saving the storage profiles runs a fresh detection. The save is refused when:

- a profile maps a storage that does not exist, is not active on the node it is mapped to (or, for `"*"`, on any node), or does not hold VM disks (`images` content);
- a profile claims a flag the storage does not support, such as `shared` on local ZFS or `snapshots` on NFS (you can always turn a flag off);
- a capacity profile sets `snapshots`, `bootDisk` or `dbaas` to `true`.

If the cluster can't be reached, the save is refused too.

### Placement and free space

When a client creates a server, ProxCloud picks a node where the flavor's storage profile is active and where the storage keeps at least 10% of its size free after the new disk. Adding a volume and changing a volume's type check the same on the server's node. To change the 10%, set `storageHeadroomPct` (0–99) in the provider config through `PUT /api/v1/admin/service/{id}` with `{"config": {"storageHeadroomPct": 15}}`; there is no form field for it yet.

Where an OS template's disks live matters too. Proxmox clones to another node only from shared storage to shared storage. A template on shared storage (NFS, Ceph) can be cloned to any node when the flavor's profile is shared too (Ceph RBD, a shared LUN). A template on local storage, or any template with a local profile such as local ZFS, can only be cloned on the template's own node, so servers from it always land there, and the create is refused with a clear message when the flavor's profile is not active on that node. To spread local-ZFS servers across nodes, keep one template per node.

A detached volume on local storage can only be attached to a server on the same node as its current server. On shared storage (Ceph RBD, NFS) it can go to any server: Proxmox moves a disk between VMs on one node only, so ProxCloud carries it across on a short-lived holder VM, which migrates offline without copying data. Clients see the servers they can pick.

## Default quota

The provider's **Quota** tab sets the default quota that applies to every project without a quota of its own: `servers`, `vcpus`, `ramMb`, `diskGb`, `networks`, `floatingIps` (public addresses) and `gpu` (the any-model GPU limit). Changing the default applies to those projects at once. A project's own quota, set on its **Quota** tab, replaces the default for that project.

Two more keys, `securityGroups` and `securityGroupRules`, limit what a project's members write into the cluster's firewall configuration, which every project's rules are read from: the security groups they make, and the rules in those groups. They are never unlimited. Each is resolved by itself: the project's value, else the provider default's, else 10 groups and 100 rules. The project's `default` group and the group of a Kubernetes cluster are made by the platform and are not counted; a rule a member adds to one of them is. A project that already holds more keeps everything and is refused the next group or rule until it is below the limit or the limit is raised.

Below the quota, the **Firewall file** card shows how many rules and IP set entries the cluster's firewall file holds: every project's, the platform's and any made in Proxmox. Every node reads the whole file whenever a rule changes, so this total, not one project's, decides how fast a change takes effect. Above 5,000 the card warns: on the cluster this was measured on, a change reached every node within about 8 seconds at 2,700, and the measured growth reaches 10 seconds at about 5,000. Lower the limits of the projects that hold the most, or place new projects on another provider.

## Usage metrics

The **Metrics** tab chooses where the traffic-billing job reads per-VM network usage:

- `pve` is the default for a Proxmox provider. It reads the byte counters of each VM's public NIC from Proxmox every minute. SDN traffic is not metered. Traffic in the last minute before a VM stops or migrates is lost, because Proxmox restarts the counter there.
- `none` turns traffic metering off.
- `prometheus` reads a Prometheus-compatible endpoint (Prometheus, Mimir, VictoriaMetrics or Thanos). Set the endpoint URL and the metric schema, plus headers, credentials or a custom CA if needed. The only schema today is `libvirt-exporter`, a legacy layout that doesn't match Proxmox VMs yet.

Always run **Test** after you change the source. A misconfigured source doesn't fail loudly; ingestion stops and traffic goes unbilled. The same settings are available through `PUT /api/v1/admin/service/{id}/metrics-config`, `POST /api/v1/admin/service/{id}/metrics-test`, and the admin MCP tools `set_metrics_config` and `test_metrics_config`.

## After the provider is saved

- **Bootstrap.** When a billing profile is activated (or an admin provisions a project), ProxCloud bootstraps each project onto the provider. It creates the project's pool and default security group; the provider's default quota applies to the project until it gets its own. See [Account Activation](/docs/platform-admin/account-activation).
- **New and existing projects.** On the provider's **Projects** tab, *Attach new projects automatically* controls whether a new project is attached to this provider when it is first opened. It is on by default, but off on a Proxmox provider added beside another one. Projects that existed before the provider are not attached on their own: use *Attach to existing projects* to attach all projects, the projects of chosen organizations, or chosen projects. It runs in the background and shows progress, up to 5000 projects per run. Projects already attached and projects being deleted are skipped, and suspended projects are attached and stay suspended. You can cancel a run, and retry the projects that failed; results are kept for 30 days. Starting a run needs both the *Manage external services* and the *Edit projects* permission. You can still attach a single project from that project's page.
- **Sync.** A periodic sync, every 15 minutes, keeps ProxCloud's cache of each project's servers, volumes, networks, security groups and templates in step with the cluster, so billing accrual reflects what exists. VMs outside the project pools are invisible to ProxCloud. The same cycle re-detects the storage capabilities. Each volume carries its storage profile and storage class, so a price rule can filter on `profile` or `storage_class` to price capacity storage separately.
- **Firewall state.** Test connection checks the datacenter firewall and the nodes' firewall once. The sync reads both again on every cycle. If the datacenter firewall was switched off, or a node runs the legacy firewall, the provider's page shows a red row with the reason, the audit log gets one **FIREWALL_NOT_ENFORCED** event and the API log one error line with `alert=pve_firewall_not_enforced`; tenants see a warning on their servers and security groups. Nothing is blocked: servers can still be created, and their rules are not applied until the site enforces again. The row clears on the first sync after that, with one **FIREWALL_ENFORCED** event. While Proxmox cannot be reached the last state stays. The row also turns red when a VM's firewall names a security group that no longer exists: Proxmox then stops applying every firewall change on that VM's node, so the row names the node and the VM; delete that rule from the VM or make the group again. When a rule of the product's groups names an IP set that no longer exists, Proxmox skips only that rule: the page shows it as a note, not as a red row.
- **Network changes.** A customer's network change makes Proxmox reload the network of every node. ProxCloud refuses it while a node holds an address on the managed-services bridge that was added by hand, because the reload would remove it and cut tenant clusters and databases off, and while a node, or the SDN configuration, has an edit that somebody saved and did not apply, because the change would activate it. It also waits while a node does not answer or has not loaded the current SDN configuration, because such an address would not show. Customers then read that network changes are paused; nothing that runs is touched. An IPv6 address that a node took from a router advertisement on the managed-services VLAN, and a connected address that was added with `ip addr add` on a node that needs no leg, look the same to Proxmox and pause changes too; `docs/managed-services.md`, "The path from tenants to the platform", says how to end each. ProxCloud does not see such an address when the same bridge has any other `iface` line on the node, in `/etc/network/interfaces` or in any file of `/etc/network/interfaces.d`, and does not look for one on a site whose services cluster the installer built. On such a site run the node leg command before the next network change: from **Managed services**, step 3, or, on a site of the installer, from that section of `docs/managed-services.md`. The provider's page shows a red row with the reason and what to run, the audit log gets one **NETWORK_CHANGES_PAUSED** event and the API log one error line with `alert=network_changes_paused`. After the repair the next network change goes through, and the row clears on the next sync with one **NETWORK_CHANGES_RESUMED** event.
- **The path from tenants, after a network change.** For some minutes after each network change that ProxCloud applies, it looks every minute whether the workers of customers' Kubernetes clusters still report to their API servers. When none on a Proxmox node does any more, the provider's page shows the red row **Tenants may be cut off from the platform** with the node and what to run, the audit log gets one **TENANT_PATH_LOST** event and the API log one error line with `alert=tenant_path_lost`. The row clears when a worker on that node reports again, or when no worker is left there, with one **TENANT_PATH_RESTORED** event. Stopping, restarting or replacing a silent worker, or rebooting the node, does not clear it. This also covers an address on the managed-services bridge that the pause above does not see. It needs a customer cluster with a running worker on the node and an enabled Proxmox provider with its compute service on, and it does not follow changes that you apply in Proxmox yourself or that the installer makes.
- **Services.** Every service is available by default. Adjust that on the provider's **Services** tab; see [Service Availability](/docs/platform-admin/cloud/service-availability).
- **Tabs.** A Proxmox provider has the Connection, Storage, Services, Configuration, Quota, GPU, Metrics, Projects and Advanced tabs. The **Advanced** tab's Danger zone is where a provider is deleted.

## GPU capacity and quotas

GPUs are exposed through Proxmox PCI resource mappings, one mapping per card. List each mapping under the `gpus` block with its model alias, e.g. `nvidia-a6000`. That alias is the shared vocabulary for pricing rules (`gpu_model`), flavors (System → Flavors (Proxmox)), this capacity view and project quotas.

The provider's **GPU** tab shows capacity per model: the cards in the mappings for that alias, and how many of them are not free: a server has them, the scan refused them, or their node does not answer. The same tab lists **unpriced flavors**, meaning flavors that match no enabled public price rule and would therefore bill zero. The dashboard shows the same capacity as a per-model usage bar.

### Where the cards sit

A server with several GPUs is fastest when they share a CPU socket, and slowest when the guest sees cards of two sockets in a mixed order. ProxCloud picks the closest free cards and gives them to the server in the order of their places. For that it needs to know where each card is, which the Proxmox API does not say. Run the scan that ships with the installer as root on every node with GPUs:

```bash
scp installer/playbooks/files/gpu-scan.py root@<node>:
ssh root@<node> python3 gpu-scan.py            # read only: the cards, their problems, and what would be written
ssh root@<node> python3 gpu-scan.py --apply    # writes the result into the description of the cards' mappings
```

Run it once, and again after you add, move or remove a card, change its mapping, or change NUMA or IOMMU settings in the firmware. It only writes the `proxcloud …` part of the description: your own text stays, and no mapping is made or removed. For a card without a mapping it prints the command that makes one.

- **It refuses a card** whose IOMMU group also holds another device of the host (a PCI bridge does not count), and one that a VM uses that ProxCloud did not make. ProxCloud then gives that card to no server. Mend the cause and scan again.
- **A card listed in `gpus` belongs to ProxCloud.** Do not give it to a VM by hand: the portal's token does not see VMs outside its pools, and would hand the card out a second time.
- **Two cards in one IOMMU group** only go to one server together. A flavor with one GPU does not get either of them, and the table says so on both.
- **One mapping with several devices of a node** counts as one card, because Proxmox picks the device when the server starts. Make one mapping per card and put these into `gpus` in place of the old one. Leave the old mapping in Proxmox until no server uses it: such a server does not start without it, and all cards of the mapping stay taken as long as it is there. Its GPUs are still billed and counted in the quota: ProxCloud takes the number from the VM's `g-<model>x<n>` tag, so leave that tag as it is.
- **A node that was not scanned** keeps working: its cards are used in the order of their PCI addresses. Servers that ask for one socket (`gpuSameSocket`) are refused there.

The **GPU cards** table on the provider's GPU tab lists every card: its node and address, CPU socket, PCIe switch, link, who holds it and what is wrong with it. The link is the most that the card and its slot both take. Two equal cards can differ in it several times over, and ProxCloud does not choose by it.

Servers that exist keep their cards in the order they have. **Sort GPUs** in that table gives a stopped server the same cards in the order of the table. Ask its owner first: programs in the guest may name GPUs by number.

### Per-project GPU quota

On a project's **Quota** tab, set per-model device limits (`nvidia-a6000 → 4`, or `*` as a catch-all). ProxCloud enforces them when servers are created or resized through the client portal or API. A request that would exceed the limit is rejected with a clear error. No entry means unlimited.
