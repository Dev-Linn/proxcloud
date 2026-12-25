# Onboarding with an agent (v0.13.0)

The path of [onboarding.md](onboarding.md), from a Proxmox node to the first customer workloads, done by a coding
agent with a shell instead of by clicks: the agent drives the portal install over SSH, the operator steps through the
operator API, and the customer steps through the MCP endpoint. You keep every secret and every root shell. Read
onboarding.md first: it says what each step does and what you see.

The agent skill [proxcloud-setup](agent-skills/proxcloud-setup/SKILL.md) says how an agent runs the conversation with
you around this guide: copy its folder to where your agent loads skills from, or tell any agent to read the file.
It is tested by dry runs of its replies; no live setup has been run with it yet.

What this guide is built from: the routes the v0.13.0 consoles send for the same steps (`web/admin/src/pages/setup`,
`web/admin/src/pages/platform`), [docs/api.md](api.md) and the MCP tool reference
([mcp-server.md](../web/admin/src/docs/content/reference/mcp-server.md)). The times are those of our site's run of the
same steps in the consoles on 2026-12-03. The sequence was not run end to end through the API: when an answer is a
refusal, read it and stop, do not work around it. Names and addresses below are examples.

## 1. What the agent does and what you do

| The agent | You |
|---|---|
| Installs the portal over SSH on the portal host and runs `./proxcloud-up.sh` | Give it SSH to that host as a user in the `docker` group, and no other access |
| Makes an Admin API key on the portal host and signs every operator call with it | Sign in to the operator console once and set the operator's password |
| Fetches the two root scripts and says what they do | **Read each script and run it as root on one Proxmox node.** The agent never signs in to Proxmox: the token secrets the scripts print go from your files to the portal |
| Reads whether the import store takes `import` content | Add `import` to the import store's content as root when it does not (`pvesm set`, 5.4) |
| Runs the connection checks | Compare the certificate fingerprint with `pvenode cert info` on the node |
| Shows the default rates | Confirm the prices you want invoiced before the scheduler goes on |
| Checks the invoice details | Fill the business name, address and country your invoices carry, in the operator console |
| Saves the settings, starts the runs, polls them, reads the gates | Choose the names, the addresses, the stores and the prices |
| Creates the customer's resources through MCP | Sign up as the customer, fill the billing details, make the personal access token and the sandbox key |

## 2. Before you start

- What [onboarding.md, Starting point](onboarding.md#starting-point) lists: one Proxmox VE 9.2 or later node with the
  datacenter firewall and the nftables firewall on, an import store that takes `import` content (ours: `local`; on a
  fresh node you add it in 5.4), a Linux host with Docker for the portal, four DNS names, a platform network, a GitHub
  token (classic) with `read:packages`, room for the Homelab preset, and DNS servers on the nodes that customer servers
  can reach.
- An agent with a shell on your workstation, and `ssh`, `curl` 7.76.0 or later (`--aws-sigv4`, and the
  `--fail-with-body` of the `pc` helper in section 4), `kubectl` (5.12), `python3` and `openssl` there. An MCP client
  for the customer steps. Every signed call below writes its query parameters in sorted order
  (`setup/status?live=1&serviceId=<id>`), because curl before 8.3.0 signs the query as written while the API checks
  the signature over the sorted query, so an unsorted one answers 401.
- The values you chose, written down for the agent: portal domain or the four host names, TLS mode, the operator and
  ACME e-mails, the Proxmox API URL, the stores (the import store, which takes `import` content: ours `local`; the
  server seed ISO store, `config.metadata.isoStorage` of 5.6: ours `local`), the tenant zone and `cidrPool`, the
  platform network (bridge, VLAN, prefix, gateway, DNS), the seed address, the cluster API address, the node range,
  the load balancer range, the sandbox range, the proxy address, the sandbox domain, the prices. None of these is a
  secret.

## 3. Secrets

Every secret lives in a file, mode 600, in one directory on the workstation, mode 700:

```sh
umask 077; mkdir -p ~/proxcloud-setup
```

| File | Holds | Written by |
|---|---|---|
| `admin-key.json`, `curl-admin.cfg` | The Admin API key | The agent, from the portal host's output, without printing it |
| `pve-token-secret` | The portal token secret the first root script prints | You |
| `enroll.txt` | The `PC-ENROLL:…` line of the second root command | You |
| `github-token` | The GitHub token | You |
| `customer-token` | The customer's personal access token | You |
| `e2b.key` | The customer's sandbox API key | You |
| `kubeconfig` | The tenant cluster's kubeconfig, downloaded in the console | You |

An agent's shell often starts afresh for each command, and then the `umask 077` above is gone: a file written later
would get the default mode, usually 644. Section 4 writes `~/proxcloud-setup/env`, and every command below that
writes a file here starts with `. ~/proxcloud-setup/env`, which sets `umask 077` again.

Rules for the agent: read a secret only as a file argument (`curl -K file`, `--data-binary @file`) or inside one
command (`"$(cat file)"`, never in a command that prints or logs it); never `cat`, `echo` or print one; build a request
body that carries a secret into a file in this directory and delete it after the call. Rules for you: never paste a
secret into the chat; put it in its file and tell the agent the file is there. Do not stage files in `/dev/shm` on a
host you SSH into: the login manager empties it when your last session ends (it stopped our first install). Delete the
directory when you are done.

## 4. The operator API helper

Every operator call below is signed with an Admin API key (SigV4). The operator console's own sign-in is a browser
flow, and from the release after v0.13.0 the operator console's clients take no password grant (#628), so a key is the way for a
script ([auth.md, HMAC keys](auth.md#hmac-keys)). `curl` signs SigV4 itself. Write once:

```sh
umask 077
cat > ~/proxcloud-setup/pc <<'EOF'
#!/bin/sh
# Signed call to the operator API: pc [curl options] <url>
exec curl -sS --fail-with-body -K "$HOME/proxcloud-setup/curl-admin.cfg" \
  --aws-sigv4 "aws:amz:us-east-1:execute-api" -H 'Content-Type: application/json' "$@"
EOF
chmod 700 ~/proxcloud-setup/pc
printf '%s\n' 'umask 077' 'API=https://api.cloud.example.org/api/v1' > ~/proxcloud-setup/env
```

With TLS mode `internal`, add `--cacert` with the portal's `portal-ca.crt` to that `curl` line.

`~/proxcloud-setup/env` holds no secret. Every command below that calls `$API` or writes a file in
`~/proxcloud-setup` starts with `. ~/proxcloud-setup/env`, so `$API` is set and files are written mode 600 also in a
shell that starts afresh for each command. The calls that the text and the tables name without a command
(`GET $API/…`) are run the same way: `. ~/proxcloud-setup/env; ~/proxcloud-setup/pc "$API/…"`. A query with more
than one parameter goes with its parameters in sorted order, as written here (section 2).

## 5. The steps

Each step: who does it, the exact command or call, the check after it, our time.

**Reading the setup status.** `GET $API/admin/setup/status?live=1&serviceId=<id>` also runs the connection test, and
every row of it becomes an item of the step it is about: `zone`, `cidr-pool`, `frr`, `public-networks`,
`store-reach`, `other-clusters` and `tenant-dns` go to `network`; `storage-profile`, `import-store`, `boot-iso` and
`csi-vmid` to `storage`; every other row, `token` and `privileges:…` among them, to `connect`
([api.md, Platform setup](api.md#platform-setup--apiv1adminsetup)). A row keeps its id, except `zone`, `cidr-pool`
and `storage-profile`, which take the place and the id of the items `zone`, `cidrPool` and `defaultProfile`. A `warn`
row is an item in state `attention` and makes its step `attention`; a `fail` row is an item in state `todo`. So a
step a check below wants `done` also passes when it is `attention` and each of its items that is not `done` is a
`warn` row of the connection test (ours: `privileges:/mapping/pci` in `connect`, `csi-vmid` in `storage`): list
those warnings to the person, with their messages, and go on. One warning is not to go on with: `import-store` is
about the store the OS image imports of 5.6 write to, and when it says a store does not take `import` content an
import is refused. Stop on it and show it to the person (5.4). A `tenant-dns` warning (from v0.18.0)
does not stop the setup, but settle it with the person before the first customer server and load balancer (5.5). Any
other item that is not `done` is a failed row or work a step of this guide does (`importStore` in 5.4, `seeds` in 5.6,
`billingDetails` in 5.7, `scheduler` in 5.8): stop there.

### 5.1 Portal (agent)

```sh
ssh portal 'git clone --depth 1 --branch v0.13.0 https://github.com/mutex-solutions/proxcloud.git ~/proxcloud'
ssh portal 'cd ~/proxcloud/deploy/compose && ./proxcloud-up.sh install --domain cloud.example.org \
  --tls acme-dns-cloudflare --acme-email ops@example.org --cloudflare-token-file ~/cf-token \
  --operator-email admin@example.org --managed-services'
```

You put the Cloudflare token file on the portal host (mode 600) before; the agent deletes it after the install.

**Check:** the script printed the four URLs; `./proxcloud-up.sh status` shows the containers and a ready API;
`ls -l .env operator-password` shows mode 600. **You** copy `.env` off the host (the encryption key cannot be
recovered). Then the certificate:

```sh
ssh portal 'openssl s_client -connect localhost:443 -servername api.cloud.example.org </dev/null 2>/dev/null | openssl x509 -noout -issuer -enddate'
```

`Let's Encrypt` is the good answer. `CN=TRAEFIK DEFAULT CERT` with "returned REFUSED" in
`docker compose logs traefik-acme-dns-cloudflare` means a network that answers DNS itself:
[onboarding.md, Certificates](onboarding.md#certificates-on-a-network-that-answers-dns-itself) (the
`--acme-dns-disable-ans-checks` setting, from the release after v0.13.0). Functions and the E2B SDK need a certificate
that verifies. On v0.13.0 the agent writes the `compose.override.yaml` described there, adds
`COMPOSE_FILE=compose.yaml:compose.override.yaml` to `.env` and runs `docker compose up -d` in `deploy/compose`.
Every later `./proxcloud-up.sh install` of v0.13.0 (the scheduler switch of 5.8 is one) writes
`COMPOSE_FILE=compose.yaml` again and recreates `traefik-acme-dns-cloudflare` without the two flags: its
certificates stay until the next renewal, which then fails. So after each such run the agent puts the line back and
runs `docker compose up -d` again (5.8 has the command). Our time: **1 min 55 s**, every image pulled.

### 5.2 First sign-in (you)

Sign in to the operator console with the temporary password in `operator-password`, set a new one, then the agent
deletes the file on the host. Our time: 30 s.

### 5.3 Admin API key (agent)

```sh
. ~/proxcloud-setup/env
ssh portal 'cd ~/proxcloud/deploy/compose && docker compose exec -T api proxcloud-api admin-key create -description onboarding' \
  > ~/proxcloud-setup/admin-key.json
python3 -c 'import json,sys; k=json.load(open(sys.argv[1])); print("user = \"%s:%s\"" % (k["id"], k["secretKey"]))' \
  ~/proxcloud-setup/admin-key.json > ~/proxcloud-setup/curl-admin.cfg
```

The command prints `{id, secretKey}` once and needs no sign-in ([auth.md, HMAC keys](auth.md#hmac-keys)).
**Check:** `. ~/proxcloud-setup/env; ~/proxcloud-setup/pc "$API/admin/setup/status"` answers `200` with the steps
`connect`, `network`, `storage`, `templates`, `catalog`, `golive`, `managed`.

### 5.4 Prepare Proxmox (agent fetches, you run)

```sh
. ~/proxcloud-setup/env
~/proxcloud-setup/pc "$API/admin/setup/proxmox-script?importStorage=local" -o ~/proxcloud-setup/prepare-proxmox.sh
```

The agent says what the script creates (role `ProxCloudPlatform`, pools `pc-templates` and `proxcloud-system`, user
`proxcloud@pve`, token `platform`, ACLs) and that it changes no traffic
([proxmox-permissions.md](proxmox-permissions.md#portal-token-script)). **You** read it, run it as root on one node,
and put the secret it prints into `pve-token-secret`.

The script grants the token rights on the import store but does not change what the store takes, and the OS image
imports of 5.6 are refused on a store without `import` content. **You** run `pvesm status --content import` on the
node; when `local` is not listed, add `import` to its content as root, keeping what it holds
(`pvesh get /storage/local` shows it; a fresh node's `local` holds `iso,vztmpl,backup`):

```sh
pvesm set local --content iso,vztmpl,backup,import
```

Ours already took it. **Check (you):** the script's last lines; `pvesh get /cluster/firewall/options` shows
`enable: 1` (the datacenter firewall) and `pvesh get /nodes/<node>/firewall/options` shows `nftables: 1` on every node
(the node's nftables firewall), else the rows `firewall-datacenter` and `firewall-nodes` of 5.5 fail; and
`pvesm status --content import` lists `local`. The agent reads the same in 5.5 (rows `firewall-datacenter`,
`firewall-nodes` and `import-store`). Our time: 13.7 s.

### 5.5 Connect (agent, you compare the fingerprint)

```sh
. ~/proxcloud-setup/env
python3 -c 'import json,sys; print(json.dumps({"apiUrl": sys.argv[1], "tokenId": "proxcloud@pve!platform",
  "tokenSecret": open(sys.argv[2]).read().strip()}))' https://192.0.2.11:8006 ~/proxcloud-setup/pve-token-secret \
  > ~/proxcloud-setup/connect.json
~/proxcloud-setup/pc -X POST --data-binary @"$HOME/proxcloud-setup/connect.json" "$API/admin/service/proxmox/auth?checks=all"
```

The answer has one row per check ([api.md](api.md), "Proxmox connection test"). When `connect` failed over the
certificate (ours did: the node's certificate names no IP address), the answer carries `presentedFingerprint`.
**You** compare it with `pvenode cert info` on the node, the last command of the 5.4 script: the `pve-ssl.pem` entry
on a stock node, the `pveproxy-ssl.pem` entry on a node with its own certificate (ours). Only when they are equal the
agent adds `"fingerprint"` to `connect.json` and runs the checks again. Then the provider save the page sends,
`POST /api/v1/admin/service` with the provider document of `proxmoxFormToBody` in
`web/admin/src/pages/system/proxmoxProvider.tsx`, `config` with `attachToNewProjects: false`, `secret.tokenSecret`
from the file. Delete `connect.json` and the body file.
**Check:** no `fail` row; `import-store` is `ok` (when it warns that no storage takes `import` content, the person
runs the `pvesm set` of 5.4, then the checks run again); the other warnings are ones you can name (ours:
`privileges:/mapping/pci`, no GPUs chosen; `csi-vmid`, VM 9999 in use);
`GET $API/admin/setup/status?live=1&serviceId=<id>`: `connect` done, or `attention` from warnings only (with ours,
`attention` from `privileges:/mapping/pci`).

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

**You** run that command and choose: a change of the nodes' DNS is yours, not the agent's. From v0.18.0 the agent reads
the row `tenant-dns` of the checks too, once the zone of 5.6 is saved; it is an item of the step `network`. It came
after our run.

### 5.6 Network, storage, OS templates (agent)

The page's calls, all on the provider `<id>` (read it first with `GET $API/admin/service/<id>` and send each block
back whole, as `web/admin/src/pages/setup/NetworkStorage.tsx` and `TemplatesStep.tsx` do):

| What | Call |
|---|---|
| Zone, `cidrPool` (set once), blocked networks | `PUT $API/admin/service/<id>` `{"config": {"network": {…}}}` |
| Server seeds on an ISO, and their store | `PUT $API/admin/service/<id>` `{"config": {"metadata": {…, "forceIso": true, "isoStorage": "local"}}}` |
| Detect the stores | `POST $API/admin/service/<id>/storage/detect` |
| Profiles, default profile, import and backup stores | `PUT $API/admin/service/<id>` `{"config": {"storageProfiles": {…}, "defaultStorageProfile": "…", "importStorage": "…", "backupStorage": "…"}}` |
| GitHub token | `POST $API/admin/integrations` `{"thirdParty": "GitHub", "name": "GitHub", "config": {}, "secret": {"token": "…"}}` (body file from `github-token`) |
| Smoke-test network | `PUT $API/admin/service/<id>/update` `{"config": {"templateSmoke": {"bridge", "vlan", "ip", "gateway", "nameserver"}}}` |
| The images and where they go | `GET $API/admin/template-updates`, `GET $API/admin/template-updates/placement/<id>` |
| Import, one per image and node | `POST $API/admin/template-updates/vm` `{"package", "digest", "confirmDigest", "serviceId", "node", "importStorage", "diskStorage"}` |
| Smoke state, then publish | `GET $API/admin/template-updates/templates`; `POST $API/admin/template-updates/templates/<importId>/publish` `{"confirmDigest": "sha256:…"}` |

The `isoStorage` of `metadata` is the server seed ISO store of section 2: on the provider page, tab **Connection**,
the key `isoStorage` of the JSON block **Server seeds (user-data delivery)**; the setup wizard has no field for it. A
server created with a password, user-data or metadata, or any server when the provider sets
`config.metadata.vendorData`, gets a seed CD there when its network has no DHCP (our zone `pc`), when `forceIso` is
on, or when there is no seed URL (neither `config.metadata.url` nor `PROXCLOUD_SELF_API_BASE_URL` is set): a plain
file (the password as a bcrypt hash) for the server's lifetime. Left empty,
each CD goes on the first active store of the server's node that takes `iso` content, a shared one before any
node-local one (`pve.PickSeedStorage`; PVE does not migrate a VM whose CD is on a node-local store): on our site a NAS
store. So send the store the person chose, before the first server of 5.12: a node-local one on a one-node site
(ours: `local`), or a shared one exported to the node addresses only on a cluster whose servers migrate
([onboarding.md, Provider setup](onboarding.md#provider-setup), step 3). It is not the top-level
`config.isoStorage`, the Kubernetes workers' bootstrap ISO store.

A smoke test runs by itself after each import ([template-updates.md](template-updates.md)); publish only what passed.
**Check:** `GET $API/admin/setup/status?live=1&serviceId=<id>`: `network`, `storage` and `templates` done, or
`attention` from warnings only (with ours, `storage` is `attention` from `csi-vmid`, VM 9999 in use); the item
`importStore` of `storage` is `done` (it is no row of the connection test: while it is `attention`, stop, 5.4);
`GET $API/admin/service/<id>` shows `config.metadata.isoStorage` as the person chose it (no item of the setup status
reads it). Our time: two images imported and smoke-tested in **about 5 min**.

### 5.7 Catalog, prices and invoice details (agent shows, you confirm and fill)

```sh
. ~/proxcloud-setup/env
~/proxcloud-setup/pc "$API/admin/setup/defaults?serviceId=<id>"
```

The agent shows you the preview: the flavors, the quota and the rate table. Only after you confirmed the rates:

```sh
. ~/proxcloud-setup/env
~/proxcloud-setup/pc -X POST --data '{"serviceId": "<id>", "items": ["flavors", "pricePlan", "quota", "region"], "confirmRates": true}' \
  "$API/admin/setup/defaults"
```

Then the per-minute rules for sandboxes and functions, which the defaults do not add: find the plan with
`GET $API/admin/price-plan`, then one `POST $API/admin/price-plan/rule` per resource type, in the shape of
`deploy/seed/price-plan-seed.json`:

```json
{"name": "sandbox: CPU + RAM per minute", "pricePlanId": "<plan id>", "resourceType": "sandbox", "timeUnit": "minute",
 "applyMethod": "ADD_TO_TOTAL", "filters": [], "modifiers": [],
 "prices": [{"attributeName": "vcpus", "tiers": [{"value": "0.00142"}]}, {"attributeName": "ram_gb", "tiers": [{"value": "0.00018"}]}]}
```

and the same with `"resourceType": "function"`, at your prices (ours above).

**You** fill the details your invoices carry, which no default writes. A fresh install's billing configuration has
the base currency USD and no business details, so until then `catalog` stays `attention` with the item
`billingDetails`: "The billing configuration lacks the business name, address or country that invoices carry". In
the operator console, **System**, **Billing configuration**, tab **Business details**: **Business name**,
**Address** and **Country** (**City** and **Postal code** are printed too), **Save configuration**; then tell the
agent. In the API these are
`company.businessName`, `address.address` and `address.country` (alpha-2) of
`GET $API/admin/billing/configuration/current`. If you give the agent the values instead, it sets the three in that
answer's `data` object and sends the whole object back with `PUT $API/admin/billing/configuration/<its id>`: the
call replaces every field it is not given.

**Check:** step `catalog` done, its item `billingDetails` `done`; `GET $API/admin/price-plan/<plan id>/rule` lists
both rules; the plan is `enabled`. Our time: the apply, 4 items in about 1 s.

### 5.8 Go live and the scheduler (agent)

```sh
. ~/proxcloud-setup/env
~/proxcloud-setup/pc -X PUT --data '{"attachToNewProjects": true}' "$API/admin/service/<id>/attach-policy"
~/proxcloud-setup/pc -X POST "$API/admin/job/external-service/sync"
~/proxcloud-setup/pc -X POST --data '{"scope": {"mode": "all"}}' "$API/admin/service/<id>/bulk-attach/preview"
```

When the preview has projects to attach, `POST $API/admin/service/<id>/bulk-attach` with the same body. Then, once you
said the prices are the ones to invoice:

```sh
ssh portal 'cd ~/proxcloud/deploy/compose && ./proxcloud-up.sh backup && ./proxcloud-up.sh install --scheduler'
```

On a site that runs the `compose.override.yaml` of 5.1 (a network that answers DNS itself, on v0.13.0), that
`install` wrote `COMPOSE_FILE=compose.yaml` and recreated Traefik without the override. The agent puts it back at
once (or, when you keep such edits to yourself, tells you to):

```sh
ssh portal 'cd ~/proxcloud/deploy/compose && sed -i "s/^COMPOSE_FILE=.*/COMPOSE_FILE=compose.yaml:compose.override.yaml/" .env &&
  docker compose up -d &&
  docker inspect --format "{{.Args}}" "$(docker compose ps -q traefik-acme-dns-cloudflare)" | grep -o "disableanschecks=true"'
```

**Check (such a site):** the last command prints `disableanschecks=true`.

**Check:** `GET $API/admin/setup/status?live=1&serviceId=<id>`: `golive` done, its `scheduler` item `done`. Our time:
go live 1.5 s, the scheduler switch 19.2 s after a 2.5 s backup.

### 5.9 Managed services (agent, you run the root command)

1. **Settings.** `POST $API/admin/platform/installations` with `{"name", "serviceId", "preset": "homelab", "spec"}`.
   The `spec` keys are in [api.md, Managed-services platform](api.md#managed-services-platform--apiv1adminplatform);
   ours had `pveApiUrl`, `storage {boot, iso, import}`, `network {bridge, vlan, prefix, gateway, dns}`, `seed {node,
   address, apiSources}`, one cluster `{endpoint, nodeRange, metallbRange}` and `tenants {attach: "all"}`, no
   `sandbox` yet. `network.vlan` is the VLAN tag of section 2: it tags the NICs of the seed and of every platform
   machine on the bridge, and without it they come up untagged. **Check:** `200` with the installation `id` in phase
   `draft`; read `siteChanges` (what the save wrote into the provider's network).
2. **Root command.** `GET $API/admin/setup/proxmox-script?installation=<inst>` to a file. The agent says what it adds
   ([managed-services.md, section 3](managed-services.md#3-proxmox-identities)). **You** read and run it as root and
   put its last line, `PC-ENROLL:…`, into `enroll.txt`. The agent builds `{"enroll": "<the line>"}` into a body file,
   `PUT $API/admin/platform/installations/<inst>/credentials` with it, then deletes both files. **Check:** the
   installation shows `credentials.capi.tokenId` and `credentials.csi.tokenId`. Our time: 48.2 s.
3. **Check.** `POST $API/admin/platform/installations/<inst>/preflight`. **Check:** `ok: true`, no `fail` row; ours had
   2 warnings, `tenant-path` and `csi-vmid`.
4. **Install.** Read `GET $API/admin/platform/installations/<inst>/plan`, then
   `POST $API/admin/platform/installations/<inst>/runs` `{"kind": "apply"}` → `202 {runId}`. Poll
   `GET $API/admin/platform/installations/<inst>/runs/<runId>` every 30 s until `succeeded`. On `failed`, read the
   stage's `code` and `message` ([failure codes](managed-services.md#6-failure-codes)), fix the cause, and start an
   apply again: a new run is the retry. At most two retries, then stop and ask. Our time: **17 min 33 s**, 0 retries.
5. **Kubernetes version.** The install imports the node image but, on our site, did not smoke-test or publish it,
   and a version is offered only once its node image is published (else
   `409 node_image_unpublished`). So first the node image's import in `GET $API/admin/template-updates/templates`,
   `POST …/templates/<importId>/smoke` (45 s on our site), `POST …/templates/<importId>/publish`
   `{"confirmDigest": "sha256:…"}`, then `POST $API/admin/platform/installations/<inst>/kubernetes-version`.
   **Check:** the answer names version 1.36.6.

### 5.10 Sandboxes (agent)

1. `GET` the installation, add `spec.sandbox` (`placement: "shared"`, `nodes`, `count`, `cores`, `memoryMiB`,
   `diskGiB`, `nodeRange`, `dns`, `proxyAddress`, `domain`, `tls: {mode: "selfsigned"}`), and `PUT` it back with its
   `name` and `rev`. `shared` gives up isolation that `separate` keeps: you decide it
   ([Sandboxes on the platform](managed-services.md#sandboxes-on-the-platform)).
2. Preflight (the `sandbox` row ok), plan (3 rows on our site), `POST …/runs {"kind": "apply"}`, poll. Our time:
   **5 min 28 s**, 0 retries.
3. The sandbox provider's id is `status.providers.sandbox` of the installation: use that id, never guess the provider
   by name or type. Poll `POST $API/admin/service/<sandbox id>/sandbox/release-check` every few minutes until the four
   gates hold. This check only reads; see [the sandbox fence timing](managed-services.md#the-sandbox-provider)
   for the expected wait and what can delay it. At the original site the gates held about
   **21 min** after the sandbox VM was created.
4. `PUT $API/admin/service/<sandbox id>/update` `{"status": "PUBLIC"}` (refused while a gate, the scheduler or a
   `sandbox` price rule is missing), then the bulk attach of 5.8 on that provider.
5. Save `status.sandbox.certificate` of the installation to `sandbox-ca.pem`: the sandbox domain's certificate is
   self-signed, and clients trust it. It is public, not a secret.

**Check:** the provider is `PUBLIC` and attached; the gates hold.

### 5.11 Functions (agent)

1. `GET` the installation, set `spec.sandbox.functions` to `{"enabled": true}` (with TLS mode `internal`, also
   `portalCA`: the PEM of `portal-ca.crt`), `PUT` it back. The save fills `portalURL` with the API's own address and
   refuses a portal whose certificate sandbox-proxy cannot verify. **Check:** preflight row `functions-portal` ok.
2. Plan: one row, `sandbox-functions`. Apply and poll. Our time: **19.9 s**.
3. `POST $API/admin/service/<sandbox id>/sandbox/release-check`: the four gates and the function rows hold.
4. The provider's functions block: `GET $API/admin/service/<sandbox id>`, set `config.sandbox.functions.enabled` to
   `true` in the stored `config.sandbox`, and send the whole block back:
   `PUT $API/admin/service/<sandbox id>/update` `{"config": {"sandbox": {…}}}` (the call replaces each top-level key of
   `config` it is given). Our site used the console's switch for this step.
   [Switching functions on](managed-functions.md#switching-functions-on) has the gate.

**Check:** the provider's `config.sandbox.functions.enabled` is `true`; a customer project lists functions.

### 5.12 The customer (you, then the agent through MCP)

**You:** sign up in the customer console, create the organization and the project, fill the billing details. The
agent activates the billing profile with the Admin API: `GET https://api.cloud.example.org/admin-api/v1/billing_profiles`,
then `POST …/admin-api/v1/billing_profiles/<id>/activate` (same `pc` helper). **You:** create a network in the
customer console (no client MCP tool creates one in v0.13.0), a personal access token with full scope (Account,
Personal access tokens) into `customer-token`, and add the MCP server to your MCP client with that token as the
bearer header:

```json
{"mcpServers": {"proxcloud": {"type": "http", "url": "https://api.cloud.example.org/mcp",
  "headers": {"Authorization": "Bearer <the token>"}}}}
```

The URL is the API name plus `/mcp`, never a console name (a console answers `404` there). This direct HTTP entry with
a static header is the configuration to use: no bridge command is needed, and one that is used needs the identity
provider's name to answer from the machine that runs the agent. A site on a private address needs the agent on that
network. When the connect is slow, run the checks of
[If connecting is slow](../web/admin/src/docs/content/reference/mcp-server.md#if-connecting-is-slow).

The client's configuration file then holds the token: keep it mode 600, and remove the entry and revoke the token at
the end. **The agent**, through MCP:

| Step | Tools | Check |
|---|---|---|
| Find the project and services | `list_projects`, `list_project_services` (service ids, Kubernetes versions, database engines, sandbox templates) | The project lists the Proxmox, Kubernetes, Databases and Sandboxes services |
| Server | `list_flavors`, `list_public_images`, `list_networks`, `create_server` | `get_cloud_resource` until ACTIVE. Ours: request 15.2 s, Active at once |
| Kubernetes | `create_kubernetes_cluster` (the Kubernetes service id, version 1.36.6, one node group) | READY. Ours: about 2 min 40 s. **You** download the kubeconfig in the console to `kubeconfig`; the agent runs `KUBECONFIG=~/proxcloud-setup/kubeconfig kubectl get nodes` |
| Database | `create_database` (the Databases service id, engine and size from its catalog) | READY. Ours: PostgreSQL 18 small, about 1 min 30 s |
| Sandbox | `create_sandbox` (`base`), `exec_in_sandbox` (`echo hello from a sandbox; id -un; uname -r`), `delete_sandbox` | exit 0, kernel `4.19.0-gvisor` |
| Function | `create_function` (`name`, `image`, `port`, `idleSeconds`) | `get_function` until READY. Ours: 8.1 s with the pull |

On a one-node site whose platform network is a VLAN behind the router, check
[the path from tenants to the platform](managed-services.md#the-path-from-tenants-to-the-platform) first.
If the node already has a connected address on the platform bridge and the forwarded route lookup confirms
direct egress, **you** add only the SNAT rule as root. Otherwise the node needs a leg on that bridge: the agent reads
the node leg command, `GET $API/admin/setup/proxmox-script?installation=<inst>&leg=<a free platform address>`, to a
file, and **you** run it as root on the node. A leg added by hand with `ip addr add` is lost at the next network
change, so at a customer's next new network.

Then from the workstation:

- **E2B SDK.** **You** create a sandbox API key in the customer console (Sandboxes, API keys; shown once) into
  `e2b.key`. The agent, in a venv with `e2b==2.63.0`:

  ```sh
  . ~/proxcloud-setup/env
  cat "$(python -m certifi)" ~/proxcloud-setup/sandbox-ca.pem > ~/proxcloud-setup/ca-bundle.pem
  E2B_API_URL=https://api.cloud.example.org/e2b E2B_API_KEY="$(cat ~/proxcloud-setup/e2b.key)" \
    SSL_CERT_FILE=~/proxcloud-setup/ca-bundle.pem python demo.py
  ```

  with `demo.py` as in [onboarding.md](onboarding.md#sandbox-through-the-e2b-sdk). **Check:** exit 0, `hello from a
  sandbox`, `killed: True`. Ours: created in 3.1 s, then 2.2 s.
- **The function's URL.** `curl -sS --cacert ~/proxcloud-setup/sandbox-ca.pem https://hello-<6 hex>.<sandbox domain>/`
  after it went idle. **Check:** HTTP 200. Ours: 1.93 s from 0 instances, 0.019 s warm.

### 5.13 Final checks (agent)

After the next full hour: `list_bills` and `get_project_cost` through MCP. **Check:** the open bill has the server,
its disk, the worker and its disk, the sandbox minutes and the function minutes. Ours after the 11:00 pass:
0.31 USD ([onboarding.md, The open bill](onboarding.md#the-open-bill)). Then the agent deletes the Admin API key
(`DELETE $API/admin/hmac-keys/<id>`, or **you** under System, API keys), and you revoke the demo tokens and delete
`~/proxcloud-setup`.

## 6. Never

The agent never:

- runs anything as root on Proxmox, holds a root or `root@pam` credential, or calls the Proxmox API itself (the token
  secrets of `pve-token-secret` and `enroll.txt` go from their files to the portal, nowhere else);
- hands you a root script it did not show you, or goes past a `STOP` line of one;
- prints, echoes or pastes a secret: token secrets, the `PC-ENROLL` line, `.env`, the operator password, the Admin
  API key, personal access tokens, sandbox keys, kubeconfigs; and never calls `get_kubeconfig`,
  `get_sandbox_access`, `get_database_connection`, `set_database_access` or `create_s3_key`, which return
  credentials into the conversation;
- runs `docker compose down -v` or `./proxcloud-up.sh uninstall --purge`;
- edits `/etc/pve`, the firewall or the SDN by hand, or touches a VM, template or token the product did not make;
- switches the scheduler on before you confirmed the prices;
- turns off TLS verification for a whole tool or session, or pins a fingerprint you did not compare;
- goes on after a `fail` row of a check, or retries a failed run a third time without you;
- changes a provider it found by name or type instead of by the id the installation recorded.

## 7. How long

Our wall times, from [onboarding.md](onboarding.md#wrap-up): first command to sandboxes live about 1 h 28 min, of
which the managed-services install was 17 min 33 s, the OS image imports about 5 min and the sandbox fence about
21 min from VM creation at that site. The agent waits through those. You are needed for the first sign-in, the two
root runs, the `import` content of the import store when it lacks it, any root changes after the
[VLAN tenant path check](managed-services.md#the-path-from-tenants-to-the-platform), the fingerprint, the prices, the invoice
details, and the customer's sign-up, billing details, network, keys and kubeconfig.

## 8. A prompt to start from

Fill in the values; keep the rules.

```text
Set up ProxCloud v0.13.0 on my site, following docs/onboarding-with-an-agent.md of ProxCloud's main branch (the
v0.13.0 tag does not have it), step by step.

Values (none of them is a secret):
- portal host: ssh portal (a user in the docker group); domain cloud.example.org; TLS acme-dns-cloudflare;
  operator e-mail admin@example.org; ACME e-mail ops@example.org; this network answers DNS itself: yes/no
- Proxmox: API https://192.0.2.11:8006, node pve, import store local (takes import content: yes/no), server seed
  ISO store local (config.metadata.isoStorage, 5.6), boot store <store>, ISO store local
- tenant zone <zone> (simple, no DHCP), cidrPool <cidr>
- platform network: bridge <bridge>, VLAN <tag>, prefix <cidr>, gateway <ip>, DNS <ips>; seed <ip>; cluster API <ip>;
  node range <from>-<to>; load balancer range <from>-<to>; sandbox range <cidr>; proxy <ip>; sandbox domain <name>
- prices: sandbox and function <x> per vCPU-minute and <y> per GiB-minute

Rules:
- Secrets are files in ~/proxcloud-setup (700/600). Never print, echo or paste one; use them only as file arguments.
  When you need one, tell me the file name and wait until I say it is there. Start every command that calls the
  API or writes a file there with ". ~/proxcloud-setup/env" (umask 077 and API), as the guide's commands do.
- If this network answers DNS itself, put the COMPOSE_FILE line of the override back after every
  ./proxcloud-up.sh install (5.1, 5.8).
- You hold no root or root@pam credential, never call the Proxmox API yourself and run nothing as root on Proxmox.
  Show me each root script, say what it does, and wait for me to run it.
- After each step, run its check and show me the result before the next step. On a failed check or a refusal, stop
  and tell me what the answer says. A warning is not a failure: a step in "attention" only from warnings of the
  connection test passes; list them to me and go on. The exception is import-store: stop on it, and at 5.4 wait
  until I say the import store takes import content.
- Show me the rates and wait for my yes before the defaults apply and before the scheduler goes on.
- At 5.7, wait until I say the invoice details (business name, address, country) are saved.
- Show me the presented fingerprint and wait until I compared it with pvenode cert info.
- At most two retries of a failed run, then stop. Everything in the "Never" list of the guide holds.
```
