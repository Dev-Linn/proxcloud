# C1: System context

ProxCloud is a multi-tenant private-cloud portal and billing system for Proxmox
VE. Tenants sign up, organize into organizations and projects, and provision
servers, networks, volumes, public IPs and buckets; ProxCloud meters that usage,
rates it against price plans, bills it and collects payment. Operators configure
providers, price plans and quotas.

Status legend and maintenance rule: [README.md](README.md).

```mermaid
flowchart LR
  classDef impl fill:#e6f4ea,stroke:#1e7e34,color:#0b3d1a
  classDef planned fill:#f2f2f2,stroke:#8a8a8a,stroke-dasharray:5 5,color:#555555

  tenant["Tenant user<br/>client console"]:::impl
  orgadmin["Tenant org admin<br/>members, roles, billing"]:::impl
  operator["Platform operator<br/>admin console and admin API"]:::impl
  agent["AI agent<br/>MCP client"]:::impl

  pc["ProxCloud<br/>portal, API, metering, billing"]:::impl

  subgraph ext["External systems"]
    pve["Proxmox VE cluster(s)"]:::impl
    pbs["Configured shared backup store<br/>PVE / Proxmox Backup Server"]:::impl
    kc["Keycloak<br/>OIDC issuer"]:::impl
    idp["Tenant IdPs<br/>per-org SSO"]:::impl
    stripe["Stripe"]:::impl
    airwallex["Airwallex"]:::impl
    smtp["SMTP relay"]:::impl
    rgw["S3 store: Ceph RGW"]:::impl
    pdns["PowerDNS"]:::impl
    proof["Trusted fixed DNS recursors<br/>TXT ownership before new zone"]:::impl
    rustfs["S3 store: RustFS"]:::impl
    nas["TrueNAS NAS"]:::impl
    prom["Prometheus-compatible metrics"]:::impl
    dns["DNS and ACME"]:::impl
    cfdns["Cloudflare DNS API"]:::impl
    reg["Container registry<br/>ghcr.io"]:::impl
    upd["Update receiver<br/>newest version, counts installations"]:::impl
    pubreg["Public image registries<br/>docker.io, ghcr.io, quay.io"]:::planned
  end

  tenant -->|"HTTPS, OIDC"| pc
  orgadmin -->|"HTTPS, OIDC"| pc
  operator -->|"HTTPS, OIDC or SigV4"| pc
  agent -->|"MCP over HTTPS"| pc
  tenant -->|"HTTPS to sandbox ports, *.sandbox domain"| pc

  pc -->|"token validation, JWKS"| kc
  kc -->|"identity brokering"| idp
  kc -->|"password reset mail"| smtp
  pc -->|"REST :8006, API token"| pve
  pve -->|"vzdump / restore through configured storage"| pbs
  pc -->|"deposits, cards, collect"| stripe
  pc -->|"deposits, cards, collect"| airwallex
  pc -->|"transactional mail"| smtp
  pc -->|"RGW admin ops and S3"| rgw
  pc -->|"exact-owner TXT over TCP, BEFORE create"| proof
  pc -->|"zones and records (new zone requires one-use proof)"| pdns
  pc -->|"sandbox wildcard record, RFC2136 DNS-01 (installer, cert-manager)"| pdns
  pc -->|"domains of a pasted token, one test record written and removed"| cfdns
  pc -->|"wildcard certificate for the sandbox domain (cert-manager)"| dns
  pc -->|"admin API and S3"| rustfs
  pc -->|"WebSocket API: shares"| nas
  pve -->|"NFS, SMB, iSCSI"| nas
  pc -->|"PromQL traffic counters"| prom
  dns -->|"hostnames and TLS"| pc
  reg -->|"images and charts"| pc
  pc -->|"once a day: random id, version, install method"| upd
  pc -.->|"digest of a followed tag, anonymous (functions)"| pubreg
```

## Actors

| Actor | Interaction with ProxCloud | Status |
|---|---|---|
| Tenant user | Uses the client console (`web/client`): servers, networks, security groups, volumes, public IPs, images, buckets, bills and payments. Signs in through Keycloak (OIDC, PKCE). | Implemented |
| Tenant user, per-org SSO login | Email-first login that redirects to the organization's own IdP through Keycloak. | Implemented |
| Tenant org admin | Manages organization members, custom roles, project members and invites, billing profiles. Members are matched by an IdP-verified email only. | Implemented |
| Tenant org admin, SSO self-service | Configures the organization's OIDC/SAML IdP, verified domains and group-to-role mapping. | Implemented |
| Platform operator | Uses the admin console (`web/admin`) and the admin routes under `/api/v1/admin/**`; automates through the public admin API `/admin-api/v1` (AWS SigV4 keys, or the admin-api realm on an issuer that gives its client a flow; the derived realms give it none). Configures Proxmox providers, flavors, price plans, quotas, integrations. | Implemented |
| Platform operator, installer | One-command install, add-node and upgrade of the whole stack. | Implemented |
| Tenant user, sandbox ports | Reaches a port inside a running sandbox at `https://<port>-<sandboxId>.<sandbox domain>`: the platform's entry appliance passes TCP 443 to `sandbox-proxy`, where TLS ends; a sandbox created with `allowPublicTraffic: false` wants its traffic token. | Implemented |
| AI agent | Calls `/mcp` with the client toolset (customer realm token or personal access key) or the admin toolset (admin realm token or SigV4 key). Tools dispatch in-process through the same router as the HTTP API. | Implemented |

## External systems

| System | Interaction | Status |
|---|---|---|
| Proxmox VE cluster(s) | REST API on `:8006` with a least-privilege API token (see [proxmox-permissions.md](../../proxmox-permissions.md)). ProxCloud drives pools, full clones, VM config, SDN zones/vnets/subnets, the cluster and VM firewall, storage and PCI (GPU) mappings, and reads tasks and cluster resources. | Implemented |
| Configured shared backup store / PBS | PVE vzdump, owned archive listing and guarded restore/delete exist for a configured supported shared backup store. This does not install a PBS appliance, promise a backup schedule by default or prove every storage/restore combination. | Implemented; site configuration and acceptance required |
| Keycloak | OIDC issuer with one realm per audience (customer, admin, admin API). ProxCloud is a resource server: it validates bearer tokens against the realm JWKS and reads `sub`, `email`, `email_verified`, `azp`. The chart can bundle Keycloak or point at an external one. | Implemented |
| Tenant IdPs | Per-organization OIDC/SAML IdPs brokered through Keycloak. | Implemented |
| Stripe | Deposits, saved cards, off-session collect, refunds. | Implemented |
| Airwallex | Second card gateway, chosen per integration. Deposits and saved cards through the browser Elements SDK, off-session collect, refunds. | Implemented |
| SMTP relay | Bills, reminders, invites, suspension notices. Keycloak sends its password reset mail through the same relay (with per-org SSO on, the API sets it in the customer realm of the Keycloak ProxCloud installs). | Implemented |
| S3 store: Ceph RGW | Tenant buckets on sites with Ceph: RGW Admin Ops for per-project users, keys and quotas, S3 for bucket and object operations. | Implemented |
| S3 store: RustFS | Tenant buckets and internal backups on sites without Ceph. | Implemented |
| TrueNAS NAS | Capacity storage for Proxmox (NFS, SMB, iSCSI) and tenant file shares created through the TrueNAS WebSocket API. | Implemented (iSCSI not used) |
| Prometheus-compatible metrics | Optional per-provider source for per-VM network traffic counters, used to bill traffic. Proxmox providers default to their own public-NIC counters instead. | Implemented |
| DNS and ACME | Hostnames and TLS certificates for the portal, the API and Keycloak, provided by the hosting cluster (the chart renders the routes, not the certificates). The sandbox domain's wildcard certificate comes from an ACME CA through cert-manager on the services cluster (or a Secret the operator provides). | Implemented |
| PowerDNS Authoritative | Tenant DNS zones and records over its HTTP API, owned through the zone's account field. The sandbox domain's zone: installer stage 56 writes its wildcard record and a TSIG key that may update that zone alone, which cert-manager on the services cluster uses for the DNS-01 challenge (RFC2136). | Implemented |
| Cloudflare DNS API | `api.cloudflare.com`, a fixed address: with an API token of a project (or of the site) ProxCloud lists the domains the token sees, and on a check writes one TXT value at `_acme-challenge.<name>` and removes it by its record id. It never replaces what stands at a name. Asked only when somebody stores or checks a token, and by the cleanup after a check that broke off. | Implemented |
| DNS TXT verification | Per-org SSO uses `_proxcloud-challenge.<domain>`. New tenant zones independently require scoped `_proxcloud-ownership.<zone>` proof through fixed public TCP recursors (operator-only literal-IP trust overrides for controlled labs). No tenant-selected resolver or create-first self-vouch; conventional DNS trust, not DNSSEC. | Implemented |
| Container registry (ghcr.io) | CI has publication paths for five app images, built-in sandbox images and independently tagged Helm charts. Current public dev images do not imply any versioned chart/release or built-in image pin is available. The installer may mirror sandbox artifacts into its private registry; verify exact pins before deployment. | Implemented workflows; first versioned publication pending |
| Update receiver | A service of the project, `updates.mutex.solutions`, that its apps share. Its code is private and not in this repository. `publish-update.yml` tells it the version of a stable release, with GitHub's identity token. A release asks it once a day for the newest version, with a random installation id, the version and the install method; the project counts installations by it. A copy of the counted requests goes to PostHog (US cloud) under a hash of the id. On by default, the first time at the first start, and off by a switch or, before that start, by a setting. What it gets, does and keeps: [update-check.md](../../update-check.md). | Implemented here (`internal/updatecheck`); the service is a separate project |
| Public image registries (docker.io, ghcr.io, quay.io) | The job `functionFollow` reads the manifest digest of the tags that functions follow, with an anonymous token, from these three registries' fixed addresses only. | Implemented. Nothing is read until a member lets a function follow a tag |
| VM template pipelines | OS cloud-image/Packer builds and Kubernetes node image-builder publish templates into PVE, not a public VM-file download service. Debian/Ubuntu build+smoke canaries passed; the new static NoCloud Kubernetes ISO path has only synthetic/config validation so far. | Implemented; Kubernetes runtime acceptance pending |
