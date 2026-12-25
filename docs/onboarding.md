# Onboarding: one Proxmox node to the first customer workloads (v0.13.0)

This is the written form of the onboarding video: the same chapters, what to click, what you see, and how long each
step took on our site. It follows a fresh install of **v0.13.0** on a one-node homelab, from the portal install to a
customer's server, Kubernetes cluster, database, sandbox and function, and the bill they make. The same path for an
agent that drives the API and the MCP tools is [onboarding-with-an-agent.md](onboarding-with-an-agent.md).

**Video:** link added when the video is published. <!-- VIDEO_URL -->

Every time below was measured on our site on 2026-12-03 (wall clock). Host names and e-mails in the video are
placeholders, and the ones below are examples (`cloud.example.org`, `192.0.2.x`, `198.51.100.x`): use yours. Private
addresses of our site appear where they help to follow the video.

## Chapters

| Video | Chapter | Our time |
|---|---|---|
| 0:00 | Cold open | |
| 0:33 | [Starting point](#starting-point) | |
| 1:08 | [Install the portal](#install-the-portal) | 1 min 55 s |
| 2:05 | [First sign-in](#first-sign-in) | 30 s |
| 2:34 | [Provider setup](#provider-setup) | about 20 min, 5 of them OS image imports |
| 8:52 | [Managed services](#managed-services) | 17 min 33 s for the install |
| 11:59 | [Sandboxes](#sandboxes) | Apply took 5 min 28 s; the fence held about 21 min after VM creation at the original site |
| 12:45 | [Switch on functions](#switch-on-functions) | 20 s for the apply |
| 14:17 | [Customer workloads](#customer-workloads) | a few minutes each |
| 19:02 | [Sandbox through the E2B SDK](#sandbox-through-the-e2b-sdk) | 2.2 to 3.1 s per sandbox |
| 20:37 | [A function from a container image](#a-function-from-a-container-image) | 8.1 s to deploy, 1.93 s cold start |
| 23:05 | [The open bill](#the-open-bill) | after the next hourly pass |
| 24:04 | [Wrap-up](#wrap-up) | |

From the first command to sandboxes live took **about 1 h 28 min** on our site. Most of it is waiting: the
managed-services install, the OS image imports and the sandbox fence.

## Starting point

What our site had before the first command:

- One Proxmox VE node (9.2.28), named `pve`, with the datacenter firewall and the node's nftables firewall on.
- An import store, a store that takes `import` content, for the OS image imports: ours was `local`, whose content
  was `iso,vztmpl,backup,import` before the first command, so the times below have no step for it. A fresh node's
  `local` holds `iso,vztmpl,backup`: then add `import` as in [Provider setup](#provider-setup), step 1.
- A Linux VM for the portal with Docker Engine and the Compose plugin, ports 80 and 443 free.
  If it runs on the same Proxmox cluster, keep it outside the platform, template and tenant pools.
  Leave it unpooled or in a dedicated operator-only pool and [verify effective privileges](proxmox-permissions.md#pools).
- Four DNS names for the portal (customer console, operator console, API, sign-in). Our site used TLS mode
  `acme-dns-cloudflare` with a zone on Cloudflare; `internal` works on a LAN without any zone
  ([DNS and TLS modes](../deploy/compose/README.md#dns-and-tls-modes)).
- A platform network for managed services: an existing bridge on the node with a VLAN, a /24 with a gateway, and free
  addresses for the seed, the cluster's API, its machines (a range), a load balancer range and the sandbox machines.
- A GitHub personal access token (classic) with `read:packages`, for the OS image imports.
- Room for the **Homelab** preset: the seed, one control plane machine and one machine per group `system`, `kamaji`
  and `dbaas`, each 2 cores and 4 GiB, plus one sandbox machine of 4 cores, 8 GiB and 40 GiB. From v0.17.0 the preset
  gives the control plane machine 6 GiB, which an upgrade of the platform needs, and the `dbaas` machine 4 cores and 8 GiB.

Read [managed-services.md, Prerequisites](managed-services.md#2-prerequisites) before you pick the addresses.

**DNS servers of customer servers.** On a tenant network without DHCP (EVPN, VLAN, or a simple zone with `dhcp: false`)
a server and a load balancer are given the DNS servers of their Proxmox node, unless their OS template sets some in
Proxmox (those ProxCloud builds set none). The tenant networks must reach the ones they are given:
ProxCloud keeps tenant networks out of the nodes' management networks and the networks you block; on a VLAN zone the
site's router decides, which no check can read. The public network must reach them too: a single load balancer asks
from its public address. Otherwise names do not resolve and load balancers stay in `BUILD`. A loopback address
(`127.0.0.1`) does not work, because the server then asks itself. Read them on every node with
`pvesh get /nodes/<node>/dns` before the first customer server. When you change a node's DNS, new servers get it. An
existing one on PVE's own cloud-init drive gets it at its next cold start and runs cloud-init's first-boot steps again,
new SSH host keys among them (read in PVE's source, not tried on a lab). One with a platform seed gets it when that
seed is written again, at a rebuild for example. More, and the other way out:
[DNS servers of customer servers](cloud-integration.md#dns-servers-of-customer-servers).

If you use a `simple` tenant zone, set [gateway MAC announcements](cloud-integration.md#gateway-mac-changes-on-simple-zones)
on every Proxmox node before putting workloads on it.

## Install the portal

On the portal VM, as a user in the `docker` group:

```sh
git clone --depth 1 --branch v0.13.0 https://github.com/mutex-solutions/proxcloud.git
cd proxcloud/deploy/compose
./proxcloud-up.sh install --domain cloud.example.org \
  --tls acme-dns-cloudflare --acme-email ops@example.org --cloudflare-token-file ~/cf-token \
  --operator-email admin@example.org --managed-services
```

`--managed-services` lets the operator console build managed Kubernetes and databases on Proxmox and turns template
updates on (the platform imports its node image). The four names can also be given one by one with `--app-host`,
`--admin-host`, `--api-host` and `--auth-host`.

What you see: the images are pulled, the stack starts, and the script prints the four URLs. `.env` and
`operator-password` are written next to the script, mode 600. **Back up `.env` off the host now**: it holds the
encryption key, which cannot be recovered.

On our site: **1 min 55 s** including the pull of every image (none was cached). The first try stopped after 1.4 s
with "cannot read --cloudflare-token-file": the token file was staged in `/dev/shm` on the portal VM, and the login
manager empties `/dev/shm` when the user's last session ends. Keep such files in your home directory (mode 600) and
delete them after the install.

### Certificates on a network that answers DNS itself

With `acme-dns-cloudflare` the install does not wait for Let's Encrypt. On our site the portal then served Traefik's
own certificate (`CN=TRAEFIK DEFAULT CERT`), and the Traefik log said:

```text
dns01: time limit exceeded: last error: authoritative nameservers: NS <name>.ns.cloudflare.com.:53 returned REFUSED
```

Our LAN sends every DNS query, to any address, to a resolver of its own, which refuses the queries that Traefik sends to
the zone's name servers before it asks Let's Encrypt to validate. Check it from the portal host:

```sh
openssl s_client -connect localhost:443 -servername api.cloud.example.org </dev/null 2>/dev/null | openssl x509 -noout -issuer -enddate
docker compose logs traefik-acme-dns-cloudflare | grep -i refused
```

The best fix is the network's: let the portal host reach the zone's name servers on port 53. Where that cannot be
done, skip that look-up:

```sh
./proxcloud-up.sh install --acme-dns-disable-ans-checks
```

It writes `ACME_DNS_DISABLE_ANS_CHECKS=true` and `ACME_DNS_DELAY_BEFORE_CHECKS=60s` to `.env` and recreates Traefik,
which waits 60 s after creating the challenge record and then asks Let's Encrypt. Later `install` runs and every
`upgrade` keep it; `--no-acme-dns-disable-ans-checks` turns the look-up on again
([A network that answers DNS itself](../deploy/compose/README.md#a-network-that-answers-dns-itself)). The flag came
after v0.13.0 (#647): `./proxcloud-up.sh install` of the v0.13.0 tag does not know it. Our site, still on v0.13.0,
used a `compose.override.yaml` that repeats the `command` list of `traefik-acme-dns-cloudflare` from `compose.yaml`
and adds `--certificatesresolvers.le.acme.dnschallenge.propagation.disableanschecks=true` and
`--certificatesresolvers.le.acme.dnschallenge.propagation.delaybeforechecks=60s`, with
`COMPOSE_FILE=compose.yaml:compose.override.yaml` in `.env`. Every later `./proxcloud-up.sh install` (the scheduler
switch in [Provider setup](#provider-setup) is one) writes `COMPOSE_FILE=compose.yaml` again and drops it, and
recreates `traefik-acme-dns-cloudflare` without the two flags: it keeps its certificates until the next renewal,
which then fails on the same REFUSED look-up. So after each such run put the line back in `.env` and run
`docker compose up -d` in `deploy/compose`, which recreates Traefik with the override; at the upgrade remove the
override and use the flag. With the 60 s wait all four names had their Let's Encrypt certificate about 75 s after
Traefik was recreated.

The certificate matters beyond the browser warning: functions are refused while the sandbox proxy cannot verify the
portal's certificate ([Switch on functions](#switch-on-functions)), and the E2B SDK calls the API over HTTPS. With TLS
mode `internal` give `portal-ca.crt` to browsers once and as the portal CA of functions, and choose **On an ISO**
under Server seeds (tenant servers do not trust that CA).

## First sign-in

Open the operator console (`https://admin.cloud.example.org`), sign in with the operator e-mail and the temporary
password from `operator-password`. Keycloak asks for a new password, then the dashboard shows the **Platform setup**
card. Delete `operator-password` on the host afterwards.

On our site: **30 s**, the password change included.

## Provider setup

Operator console, **System**, **Platform setup** (`/setup`): one tab per step, each marked done from
`GET /api/v1/admin/setup/status` ([quickstart, A2](quickstart.md#a2-connect-an-existing-proxmox-cluster)).

1. **Prepare Proxmox.** Fill the import store (ours: `local`), copy the generated script, read it, and run it as root on
   one node. It creates the role `ProxCloudPlatform`, the pools `pc-templates` and `proxcloud-system`, the user
   `proxcloud@pve` with the token `platform`, and the ACLs; it changes no traffic and no VM
   ([what it does](proxmox-permissions.md#portal-token-script)). Keep the Compose portal VM out of these and the tenant
   pools. It prints the token secret once: keep it in a file
   (mode 600), not in a chat or a note. Check that both firewalls are on: the datacenter firewall with
   `pvesh get /cluster/firewall/options` (`enable: 1`), and the node's nftables firewall with
   `pvesh get /nodes/<node>/firewall/options` (`nftables: 1`) on every node. With either one off, the connection test
   of step 2 fails (`firewall-datacenter`, `firewall-nodes`). On our site the script ran in **13.7 s**. The script
   grants the token rights on the import store but does not change what the store takes, and the OS image import of
   step 5 is refused on a store without `import` content. `pvesm status --content import` on the node lists the
   stores that take it; when the import store is not among them, add `import` to its content as root, keeping what
   it holds (`pvesh get /storage/local` shows it):

   ```sh
   pvesm set local --content iso,vztmpl,backup,import
   ```

   Ours already took it.
2. **Connect.** API URL (`https://192.0.2.11:8006`), token ID `proxcloud@pve!platform`, the secret, **Run the checks**.
   Our first run failed in 1.5 s: the node's certificate names no IP address. The page then shows the fingerprint the
   node presented: compare it with `pvenode cert info` on the node, the last command of the step 1 script. A stock
   node presents its `pve-ssl.pem` entry; a node with its own certificate, as ours, its `pveproxy-ssl.pem` entry. Pin
   it only when they are equal, and run the checks again. Every check passed; two warnings stayed, as expected on our
   node: no rights for GPU mappings (`/mapping/pci`, we chose no GPUs) and VM id 9999 in use (`csi-vmid`, see
   [VM id 9999 and the CSI volumes](managed-services.md#vm-id-9999-and-the-csi-volumes)). **Save provider**.
3. **Network.** The default zone (ours: `pc`, a simple zone without DHCP), the project network range `cidrPool` (set
   once; ours `10.100.0.0/16`), blocked networks (ours: the part of the platform network the platform machines use),
   and Server seeds: **On an ISO**. Where those ISOs go has no field in the wizard: it is the key `isoStorage` in the
   JSON block **Server seeds (user-data delivery)** of the Proxmox provider's page, tab **Connection**
   (`config.metadata.isoStorage`; the wizard's save keeps it). A server created with a password, user-data or
   metadata, or any server when the provider sets `config.metadata.vendorData`, gets a seed CD there when its network
   has no DHCP, as our zone `pc`, when seeds are on an ISO, or when there is no seed URL (neither
   `config.metadata.url` nor `PROXCLOUD_SELF_API_BASE_URL` is set): a plain file (the password as a bcrypt hash) for
   the server's lifetime. Left empty, each CD goes on the first
   active store of the server's node that takes `iso` content, a shared one before any node-local one (PVE does not
   migrate a VM whose CD is on a node-local store). Set it before the first server: a node-local store on a one-node
   site (ours: `local`), or a shared store exported to the node addresses only on a cluster whose servers migrate
   ([Server seeds](cloud-integration.md#server-seeds)). It is not the top-level `isoStorage`, the Kubernetes workers'
   bootstrap ISO store.
4. **Storage.** The detected stores, the storage profiles, the default profile, the import store and the backup
   store. The wizard proposed a profile only on the node's boot pool; we added one on the NVMe pool on the provider
   page and made it the default. The import store list offers only the stores that take `import` content (ours:
   `local`); when none does, the list is empty and the tab shows a `pvesm set` command like the one of step 1: run
   it as root, then **Detect storage** again.
5. **OS templates.** Save the GitHub token (masked on the page), set the smoke-test network (a bridge, an address,
   gateway and name server for the test VM), pick the images (ours: Ubuntu 24.04 and Ubuntu 26.04), **Import**. Each
   import is smoke-tested by itself; then **Publish all that passed**. On our site both were "PASS / ready to publish"
   **about 5 min** after Import.
6. **Catalog and pricing.** Review the three flavors, the default quota and the rate table ("Public rate card",
   placeholder hourly rates), confirm the rates, **Apply** (4 items in about 1 s). The default plan always includes
   `instance`, `instance_traffic`, `volume`, `floating_ip`, `image`, `server_snapshot` and `server_protection`.
   It adds GPU rules only if a Proxmox provider maps GPUs, `share` only if a TrueNAS provider exists, `bucket`
   only if an object storage provider exists and `registry` only if a container registry exists when you apply.
   Applying again leaves an existing plan alone.

   Under **System → Price plans**, add `bucket` if you added object storage later, and `registry` for a container registry. The defaults skip
   `kubernetes_cluster` (the control plane; workers bill as servers), `database_cluster` (check each engine),
   `sandbox`, `sandbox_snapshot` and `function`. Before offering a service, check that an enabled public plan covers
   its provider. **Catalog and pricing** warns for each live Kubernetes, database, object storage or container registry provider
   without a public price rule, including providers attached only to chosen projects. A rule for one engine clears
   the warning, so check every engine you offer. Private plans can already cover usage. Check existing rates:
   overlapping rules can charge twice, and a new paid rule also charges matching earlier usage in the open billing
   cycle (not for `registry`: there it counts from then on). If the service is free on public plans, set its price to 0. The warning does not block go-live.

   For sandboxes and functions, under **System → Price plans**,
   add the per-minute rules for `sandbox` and `function`. We used 0.00142 per vCPU-minute and 0.00018 per GiB-minute
   for both; the page adds one priced attribute per rule, so that was four rules. Without a `sandbox` rule the
   sandbox provider cannot go live, and without a `function` rule functions bill nothing. Careful in the plan list:
   a click on a row's **Enabled** switch turns the plan off (it happened to us; we switched it on again). Last, the
   details your invoices carry, which the defaults do not write: **System**, **Billing configuration**, tab
   **Business details**: **Business name**, **Address** and **Country** (**City** and **Postal code** are printed
   too), **Save configuration**. The step links that page under "Recommended, not required": invoices go out without
   these details, but the step reads **Done** only with all three. A fresh install's billing configuration has the
   base currency USD and no business details, so until then the step needs attention: "The billing configuration
   lacks the business name, address or country that invoices carry".
7. **Go live.** Turns on the attach policy, runs one provider sync and attaches the projects made meanwhile (1.5 s).
   The page warns that the job scheduler is off. Take a backup and switch it on, on the portal host:

   ```sh
   ./proxcloud-up.sh backup
   ./proxcloud-up.sh install --scheduler
   ```

   On a site that runs the `compose.override.yaml` of
   [Certificates](#certificates-on-a-network-that-answers-dns-itself), put
   `COMPOSE_FILE=compose.yaml:compose.override.yaml` back in `.env` and run `docker compose up -d` right after.
   On our site **19.2 s** (after a 2.5 s backup). With the scheduler on, usage is charged and bills are issued on a
   timer: switch it on once the prices are the ones you want invoiced. **Check again**, which asks the cluster.
   **OS templates**, **Catalog and pricing** and **Go live** now read **Done**. The others:

   - **Connect**, **Network** and **Storage** read **Needs attention** only for a warning of the connection test,
     listed in the step with its id and message: read each, then fix it or accept it. On our site the two warnings
     of step 2: **Connect** for `privileges:/mapping/pci` and **Storage** for `csi-vmid`. On another site these
     steps can also warn about a privilege the token lacks on another path (**Connect**), a `cidrPool` that overlaps
     a node's management network, a network store that tenant networks reach (`store-reach`) or, from v0.18.0, DNS
     servers of a node that customer servers may not reach (`tenant-dns`; all three **Network**), or an
     import store or Kubernetes boot ISO store that does not fit (`import-store`, `boot-iso`, **Storage**). One item
     of **Storage** that is no warning of the connection test can need attention too: `importStore`, while no store
     takes `import` content. Then no OS image can be imported and **OS templates** cannot read **Done**: the
     `pvesm set` of step 1 closes it, and the warning `import-store` that comes with it.
   - **Catalog and pricing** needs attention for missing business details (`billingDetails`), an unpriced flavor
     (`unpricedFlavors`), more than one enabled public price plan (`pricePlan`), or a live Kubernetes, database,
     object storage or container registry provider without a matching public price rule (`unpriced:<serviceId>`).
   - **Managed services (optional)** reads **To do** ("No managed-services installation yet") until the next
     chapter installs them, and **Needs attention** while that install runs or after it failed.

## Managed services

Operator console, **System**, **Managed services** ([managed-services.md](managed-services.md), the four steps).

1. **Settings.** Start from **Homelab**. Name (ours: `homelab`), the Proxmox API URL as the platform machines reach
   it, the boot, ISO and import stores, the network (we chose the existing bridge with the VLAN, not the routed
   network the preset proposes), prefix, gateway and DNS servers, the seed's address, the cluster's API address, the
   node range, the load balancer range, the seed API sources (the portal host's address), and Tenants **all**.
   Sandboxes stayed off in this first run: our order was install, then sandboxes, then functions, each run on its own.
   **Save draft**.
2. **Proxmox identities.** Read the root command on the page and run it as root on the node. It adds the roles
   `ProxCloudCAPI`, `ProxCloudCSI`, `ProxCloudKubeMint` and `ProxCloudKubeToken`, the pool `proxcloud-seed`, the tokens
   `capmox@pve!capi` and `csi@pve!csi`, the group `proxcloud-kube` and the ACLs, and prints one line `PC-ENROLL:…`,
   the only secret it prints ([section 3](managed-services.md#3-proxmox-identities)). Paste that line into the page,
   **Store the secrets**. On our site the command ran in **48.2 s**.
3. **Check.** 0 failed, 2 warnings on our site: `tenant-path` (read the note before Kubernetes below) and `csi-vmid`.
4. **Review and install.** The release (BOM 0.13.0, Kubernetes 1.36.6, 16 components) and what is created. **Install**,
   then nothing more to click: the run takes every stage itself. On our site **17 min 33 s, 0 retries**:

   | Stage | Our time |
   |---|---|
   | Check | 0.3 s |
   | Import the node image | 4 min 50 s |
   | Seed VM | 9 s |
   | Reach the seed | 47 s |
   | Secure the seed | 0.6 s |
   | Seed components | 2 min 48 s |
   | Platform cluster (4 machines) | 2 min 32 s |
   | Platform components | 6 min 22 s |
   | Providers | 0.1 s |

   A failed stage shows its code; **Retry** continues from it ([failure codes](managed-services.md#6-failure-codes)).
5. **After ready.** The Ready card lists the Kubernetes and Databases providers. Its button "Test, publish and offer
   Kubernetes 1.36.6" stopped at once on our site: "No node image of Kubernetes 1.36.6 is published". The install's
   own import was marked "smoke test not started". The page's other way worked: **Template updates**, run the smoke
   test of the node image (45 s), **Publish** (type the digest), then the button again: "Offers Kubernetes 1.36.6".

## Sandboxes

Managed services, **Settings**, **Sandboxes**: **Shared node group** (read the text on what `shared` gives up and
tick it), tick the node, one machine (the form's default: 4 cores, 8 GiB, 40 GiB), the sandbox range (ours: a /28 of the
platform network), the proxy address, DNS servers and a domain whose wildcard resolves to the proxy address (ours: a
`sslip.io` name of that address). Our first Save said "Sandbox machines: choose 1 to 16 nodes": the node box must be
ticked. **Check**, then **Apply this release** (3 plan rows). On our site **5 min 28 s, 0 retries**.

Then wait for the fence (see [the timing and what can delay it](managed-services.md#the-sandbox-provider)).
**Check the release gates** on the Ready card only reads the four gates. At the original
site they held **about 21 min after the sandbox VM was created**. Then **Cloud providers**, "homelab Sandboxes": status Public,
save (refused while a gate, the scheduler or a `sandbox` price rule is missing), and attach it to the projects
(ours: 1 project, a minute later). The Ready card offers the sandbox domain's certificate: it is self-signed, and
clients that call a sandbox or a function trust it ([Sandboxes on the platform](managed-services.md#sandboxes-on-the-platform)).

## Switch on functions

Managed services, **Settings**: read the "Functions (optional)" text and tick "Functions: I have read this, and tenants
of this site may run functions on the sandbox machines". Leave the portal URL empty (the save fills in the API's own
address) and the portal CA empty when the portal's certificate is publicly trusted; with TLS mode `internal`, give
`portal-ca.crt`. **Save settings**.

On our site the first Save was refused: sandbox-proxy could not verify the portal's certificate, which was still
Traefik's own ([Certificates](#certificates-on-a-network-that-answers-dns-itself)). After the certificate fix:

1. **Save settings** accepted; **Check**: no check failed, 2 warnings as before, the row `functions-portal` OK.
2. The plan has one row, `sandbox-functions: new → on`. **Apply this release**: **19.9 s**, 0 retries.
3. **Check the release gates**: the four sandbox gates and the function rows, all OK (job scheduler, sealing key, "2
   sandbox-proxy replica(s) reported in the last 90 seconds", billing not external, a price rule for functions).
4. The provider's page, group **Functions**: switch "Offer serverless functions on this cluster" on, keep the
   defaults (functions stop when idle; idle 300 s by default, 60 to 3600 s; at most 2 vCPU and 4096 MiB per
   instance and 5 instances; 20 functions per project), **Save**. Tenants now see **Functions**.

[Switching functions on](managed-functions.md#switching-functions-on) has the gate rows.

## Customer workloads

The customer console (`https://app.cloud.example.org`):

1. **Sign up** (self-registration), an organization and a project, then the billing details (fictional on our site).
   Sign-up to the project dashboard took 47 s. With the default settings the billing details activate the billing
   profile. With an activation constraint set, the operator activates it (operator console, the billing profile,
   **Activate**). The project is then enabled.
2. **Network and server.** Create a network (6.6 s on our site, one SDN apply on the node; the dialog stayed open
   although the network was made: Cancel and Refresh show it). Then a server from the Ubuntu 26.04 template, 1 vCPU,
   1 GiB, 10 GiB: the request took 15.2 s and the server was Active at once; its serial console shows the login
   prompt. Its seed CD went on the seed ISO store, `config.metadata.isoStorage` ([Provider setup](#provider-setup),
   step 3). On our site that key was still empty at the first server, so the product picked a NAS store, the shared
   store coming first, and our operator set `local` afterwards.
3. **Kubernetes.** On a one-node site whose tenant zone is `simple` and whose platform network is a VLAN behind the
   router, check [the path from tenants to the platform](managed-services.md#the-path-from-tenants-to-the-platform).
   If the node is already addressed on the platform bridge and forwarded tenant traffic routes directly out that
   bridge, only the SNAT rule is needed. Otherwise run the **Node leg command** of Managed services, step 3, as root
   on the node, with a free address of the platform network. (Our site added its leg by hand in v0.13; a leg made that
   way is lost at the next network change, also a customer's.) Then: create a cluster, version
   1.36.6, one worker of 2 vCPU and 2 GiB. Ready **about 2 min 40 s** after Create. Download the kubeconfig and run
   `kubectl get nodes`: the worker is Ready, v1.36.6.
4. **Database.** PostgreSQL 18, small (1 vCPU, 2 GiB, 20 GiB): Ready **about 1 min 30 s** after Create.
5. **Sandbox in the console.** **Sandboxes**, **New sandbox**, template `base`, 1 vCPU, 1 GiB, 1 hour: listed Running
   within 6 s. **Run command** `echo hello from a sandbox; id -un; uname -r`: exit 0, `root`, kernel `4.19.0-gvisor`.
   Delete it when done.

## Sandbox through the E2B SDK

Customer console, **Sandboxes**, tab **API keys**, **New API key**, **Create key**. The key is shown once: copy it
with the page's button into a file (mode 600). The tab also shows the two `export` lines and a short Python example.

On the laptop, in a Python venv with `e2b==2.63.0` (the pin of `test/e2b-compat/requirements.txt` at v0.13.0):

```sh
export E2B_API_URL=https://api.cloud.example.org/e2b
export E2B_API_KEY="$(cat ~/e2b.key)"
export SSL_CERT_FILE=~/ca-bundle.pem   # the public roots plus the sandbox domain's self-signed certificate
```

```python
from e2b import Sandbox

sbx = Sandbox.create("base")
r = sbx.commands.run("echo hello from a sandbox; id -un; uname -r")
print(r.exit_code, r.stdout)
print("killed:", sbx.kill())
```

On our site two runs: **created in 3.1 s, then 2.2 s**; exit 0, `hello from a sandbox`, user `user`, kernel
`4.19.0-gvisor`, `killed: True`. Afterwards the key list said "Last used 1m ago"; **Revoke** removes the key. More in
[e2b-compat.md](e2b-compat.md).

## A function from a container image

Customer console, **Functions**, **New function**: name `hello`, image `gcr.io/google-samples/hello-app:2.0` (a small
public HTTP server on port 8080), the defaults 0.25 vCPU and 256 MiB, "Stop after idle" 60 s (the shortest, so the
cold start comes soon). **Create function**.

- Its URL is the name plus six hex characters under the sandbox domain (`https://hello-<6 hex>.<sandbox domain>`).
- Deployment #1 took **8.1 s** including the image pull; the list showed **Ready** 2 s later.
- With no request it went to 0 instances 61 s after the last activity, and the list says **Idle**.
- From the laptop, with the sandbox domain's certificate:

  ```sh
  curl -sS --cacert sandbox-ca.pem -w 'HTTP %{http_code} in %{time_total} s\n' https://hello-<6 hex>.<sandbox domain>/
  ```

  From 0 instances: **HTTP 200 in 1.93 s** (the cold start), "Hello, world! Version: 2.0.0". Then warm: **0.019 s and
  0.014 s**.
- **Details and deployments**: deployment #1 Active, Serving, and the image digest it ran.

## The open bill

Customer console, **Billing**, **History**, the open bill of the month. Hourly items are charged at the full hour,
minute items every minute. Our open December bill after the 11:00 pass:

| Item | Type | Amount (USD) |
|---|---|---|
| The server, 1 vCPU and 1 GiB, at 0.012 per hour | instance | 0.10 |
| Its 10 GiB disk | volume | 0.01 |
| The Kubernetes worker, 2 vCPU and 2 GiB | instance | 0.17 |
| Its disk, 30 GiB | volume | 0.03 |
| The console sandbox, 4 minutes at 0.0016 | sandbox | 0.01 |
| The two E2B SDK sandboxes, one minute each | sandbox | 0.0016 each |
| The function `hello`, three running minutes at 0.0004 | function | 0.0012 |
| The Kubernetes cluster and the database | | 0.00: the setup defaults have no rule for them |

Subtotal 0.3145, total **0.31 USD**, Open. A sandbox minute at 1 vCPU and 1 GiB is 0.00142 + 0.00018 = 0.0016; a
function minute at 0.25 vCPU and 0.25 GiB is 0.0004.

## Wrap-up

| Step | Our time |
|---|---|
| Portal install, every image pulled | 1 min 55 s |
| First operator sign-in | 30 s |
| OS image imports and smoke tests (two images) | about 5 min |
| Scheduler switch | 19.2 s |
| Managed services install, one click | 17 min 33 s |
| Sandboxes apply | 5 min 28 s |
| Sandbox fence (original site, from VM creation) | about 21 min |
| Functions apply | 19.9 s |
| First command to sandboxes live | about 1 h 28 min |

What to click so it goes on by itself: **Install** in Managed services, and **Apply this release** for sandboxes and
for functions. A run takes every stage itself, and **Retry** continues after a failure.

Next: [quickstart.md](quickstart.md) for the other install paths, [onboarding-with-an-agent.md](onboarding-with-an-agent.md)
for the same path driven by an agent, [deploy/compose/README.md](../deploy/compose/README.md) to operate the portal
(backup, upgrade).
