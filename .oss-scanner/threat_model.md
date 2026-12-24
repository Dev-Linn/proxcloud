# Threat model

## What this project does and where untrusted input enters

ProxCloud is a self-service cloud portal over a Proxmox VE cluster. Customers (tenants) create VMs, networks, load
balancers, Kubernetes clusters, databases, sandboxes and functions through it, and are billed for what they use. The
portal holds the one Proxmox API token of the site; no customer has a Proxmox login. A site is multi-tenant: its
tenants do not trust each other, and the operator does not trust them. The security model the documentation promises
is in `docs/security-model.md`, `docs/auth.md` and `docs/tenant-authorization-boundaries.md`.

Who is trusted:

- **The operator** is trusted: whoever holds a token of the operator realm (`auth.admin`, `auth.admin-api`), an admin
  HMAC key (`hmac_keys`), the configuration, the database, the Proxmox token or the Kubernetes clusters of the platform.
  An operator who can reach Proxmox, read every tenant or run a job is working as designed.
- **Proxmox VE, the identity provider, PostgreSQL and the payment provider** are trusted to answer honestly. What a
  tenant can put into their answers (a VM name, a guest agent reply, a console stream, a DNS record) is not.
- **Everyone else is not trusted**: an anonymous caller, a signed-in customer, a member of another organization or
  project, a member with a lesser role, the holder of a read-only API token, the code running in a sandbox or a
  function, the workloads and the admin of a tenant Kubernetes cluster, and a tenant's VM.

Where untrusted input enters:

- **The API** (`cmd/api`, port 8080; router in `internal/server/server.go`, handlers in `internal/platform/**` and
  `internal/cloud/**`): the customer API `/api/v1`, the Admin API `/admin-api/v1` (SigV4 or a bearer), the MCP endpoint
  `/mcp`, the E2B-compatible sandbox API `/e2b`. Credentials are checked in `pkg/auth` (OIDC bearer, SigV4, `pk.sk`
  personal access tokens with a `read` scope).
- **Paths that skip the bearer check** and authenticate themselves, or not at all: `publicExact` and `publicPrefix` in
  `pkg/auth/auth.go`. Among them the payment and sign-in callbacks (`/api/v1/callbacks/`), the cloud-init seeds
  (`/api/v1/nocloud/`, a per-VM token), the VNC console WebSocket (`/api/v1/console/`, a console token), downloads
  (`/api/v1/download/`), onboarding (`/api/v1/admin/onboarding/`), and the calls of the sandbox proxy
  (`/api/v1/internal/`).
- **The management port** (8081): health probes, and the callbacks of the billing service
  (`internal/platform/billingcallback`, a token), which can suspend a customer's fleet.
- **The sandbox proxy** (`cmd/sandbox-proxy`, `internal/sandboxproxy`): internet-facing, ends TLS, routes
  `<port>-<sandboxID>.<domain>` to a pod and gates private sandboxes with a traffic token.
- **Inside a sandbox**, next to customer code: `cmd/sandbox-init` (PID 1), `cmd/mcp-gateway`, and on the node
  `cmd/sandbox-netguard` (a CNI plugin that must fail closed).
- **The gateways a tenant Kubernetes cluster talks to** with its own credential: the CSI gateway
  (`internal/cloud/csigw`, which exists to keep the Proxmox token out of the tenant cluster) and the load balancer
  gateway (`internal/cloud/lbgw`, fed by `cmd/lb-controller`).
- **Tenant-supplied names, URLs and images** that the portal later acts on with its own privileges: URLs it fetches
  (VM image imports and per-organization SSO metadata; `pkg/safeurl` is the SSRF guard), container images it imports
  (`cmd/sandbox-import`, `internal/sandboximport`), DNS names, cloud-init user data, load balancer certificates and
  annotations, and anything that ends up in a Proxmox API call, a command on a guest, a rendered chart or a Kubernetes
  object.
- **The two consoles** (`web/client`, `web/admin`): React SPAs that hold the user's token in the browser and render
  tenant-controlled strings, Markdown, a noVNC console and an xterm terminal. The operator console shows data that
  tenants wrote.

## Components that matter most / least

Most, in this order:

1. Authentication and the mapping from a credential to an identity and a surface: `pkg/auth`, `internal/oidc`,
   `internal/platform/mcp`, `internal/platform/adminapi`, `internal/platform/sso`. A customer credential must never
   reach an operator surface.
2. Tenant authorization: organization and project membership and RBAC (`internal/platform/rbac`, `org`, `project`,
   `projectinvite`, `order`, `billing`), and every handler that takes an id from the caller. Reading or changing
   another tenant's resource by knowing or guessing its id is the bug we most want to hear about.
3. The Proxmox provider (`internal/cloud/pve`): pools, VM ids, private subnets, cluster firewall rules, security
   groups, public IPs, load balancer appliances, guest agent calls. Anything that lets a tenant reach another tenant's
   VM, network or disk, the management network, or the Proxmox token.
4. Sandboxes and functions (`internal/cloud/sandbox`, `internal/cloud/function`, `internal/sandboxproxy`, the four
   `cmd/sandbox-*` and `cmd/mcp-gateway`): tokens, routing, egress and anti-spoof rules, quota, and what code in a
   sandbox can reach.
5. Managed Kubernetes and databases (`internal/cloud/kamaji*`, `csigw`, `lbgw`, `dbaas*`, `internal/platformlife`,
   `deploy/charts`): what a tenant cluster's admin can do to the platform cluster, to another tenant's cluster, or
   through the gateways.
6. Money (`internal/platform/billing*`, `pricing`, `payment`, `promotion`, `affiliate`, `pkg/money`): a tenant who
   uses resources without being charged, mints credit, replays or forges a payment callback, or reads another
   organization's bills.
7. Secrets at rest and in answers (`pkg/textcrypt`, the provider records in `internal/platform/externalservice`,
   logs, audit, error messages).
8. The consoles (`web/client`, `web/admin`): script injection, token theft, open redirects in the sign-in flow.

Still in scope, lower priority: the Ansible installer (`installer/`), the image and template pipeline (`images/`,
`deploy/templates/`), and the workflows (`.github/`). Their input is the operator's or a maintainer's, with one
exception we rate like the product: a way for a pull request from outside to reach a self-hosted runner or a secret.

Least, and not worth a report by themselves: `test/`, `*_test.go`, `cmd/e2edrv`, `cmd/e2egpu`, `cmd/e2eseed` (drivers
an operator runs against a lab), the consoles' mock mode (`npm run dev:mock`), `docs/`, and the development stack
(`docker-compose.yml`, `deploy/dev/`).

Out of scope: vulnerabilities in the code of Proxmox VE, Keycloak, Kamaji, Cluster API, Cilium, gVisor,
CloudNativePG, E2B's envd, and the Go and npm dependencies. A report about one of them is in scope only when it shows
that ProxCloud's own code or shipped configuration is what makes it reachable.

## How to exercise it

The image has Go 1.27.5 with both module caches, Node 24 with `node_modules` in `web/client` and `web/admin`, Helm
3.21.4, PostgreSQL, and the binaries with symbols in `/src/bin` (`api`, `sandbox-proxy`, `sandbox-init`,
`sandbox-netguard`, `sandbox-import`, `mcp-gateway`, `lb-controller`).

- Unit tests, no services needed: `go test ./...` (one package: `go test ./pkg/auth/...`). `gofmt -l .` and
  `go vet ./...` must stay clean.
- Run the API against the local PostgreSQL (role and database `proxcloud`, password `proxcloud`):

  ```sh
  service postgresql start
  PROXCLOUD_CONFIG_FILE=/nonexistent \
  PROXCLOUD_DB_URL='postgres://proxcloud:proxcloud@127.0.0.1:5432/proxcloud?sslmode=disable' \
  PROXCLOUD_ENCRYPTION_DEFAULT_KEY=dev-only-key \
  /src/bin/api &
  curl -s 127.0.0.1:8081/actuator/health/readiness
  ```

  `docs/development.md` and `docs/configuration.md` describe the rest: the configuration documents of `deploy/seed/`
  that the billing and project routes need, the `AUTH_MAIN_OAUTH2_*`, `AUTH_ADMIN_OAUTH2_*` and
  `AUTH_ADMIN_API_OAUTH2_*` variables of the three realms, and the job triggers of the management port.
- There is no identity provider and no Proxmox VE in the image. The tests show how to do without both:
  `internal/server/mcp_reach_test.go` runs the real router with tokens it signs for both realms,
  `pkg/auth/sigv4_test.go` signs Admin API requests, and `internal/cloud/pve/*_test.go` answer as the Proxmox API.
  A reproducer written as a Go test next to the code it breaks is the form we can use best.
- The integration suite (`-tags=integration`, `test/integration/`) starts PostgreSQL through testcontainers and so
  needs Docker, which the image does not have. Its tests are still the best examples of driving real handlers and
  repositories; point the same code at the local PostgreSQL.
- The consoles' own tests are Playwright specs; no browser is installed. `npm run build` and `npm run lint` work.

## How we rate severity

Rate by what an attacker with the stated starting position gains on a site set up as the documentation says.

- **Critical**: no credential, or only a customer account anyone can sign up for, and the result is operator access
  (an operator surface, the Admin API, the MCP admin tools), the Proxmox token or another platform secret, code
  execution on the API, a platform cluster node or a Proxmox node, or reading or changing the resources of any tenant.
  An escape from a sandbox or function to the node or to another tenant's sandbox that is caused by ProxCloud's code
  or shipped configuration, in the `separate` placement.
- **High**: crossing a tenant boundary with a customer credential in a way that needs something more (a known id, a
  particular feature turned on, a role in the victim's organization): another tenant's VM, network, volume, bucket,
  database, cluster, sandbox, console, bill or secret. Privilege escalation inside an organization to `OWNER`.
  Reaching the management network, the Proxmox API or a metadata address through the portal (SSRF past
  `pkg/safeurl`) or from a tenant VM, cluster or sandbox past the isolation rules. Authentication bypass on a path
  that carries its own token (console, nocloud, callbacks, sandbox traffic token). A forged or replayed payment
  callback that credits an account. Script injection in the operator console from tenant-controlled data.
- **Medium**: using resources without being charged, or past a quota, by a signed-in tenant. A read-only API token
  that can write or read a live credential. Script injection in the customer console that needs a member of the same
  organization as the author. Secrets written to logs or returned in answers to the tenant they belong to. Denial of
  service of the API or of another tenant's workloads by one unauthenticated or customer request, or a small number.
  A missing check that today is covered by a second one.
- **Low**: information that helps an attack and nothing else (whether an id exists, versions, internal names),
  denial of service that needs many requests or only hurts the caller, hardening gaps with no shown path to one of
  the above.

A finding that needs an operator credential, write access to the database or the configuration, or a malicious
Proxmox VE or identity provider is not a vulnerability; report it at most as low, as hardening. Memory safety is not
a category here (Go and TypeScript); a panic a tenant can cause in the API or the sandbox proxy is denial of service
and rated as above.

One root cause is one report, even when many routes or handlers share it: name the others in the same report.

## Anything to leave alone

These are documented, and not findings:

- The `shared` sandbox placement puts sandbox workers in the platform cluster; a gVisor escape there reaches a node.
  `docs/security-model.md` says so and the portal asks for an acknowledgement. Managed functions are offered with
  `shared` only (`docs/managed-functions.md`).
- Tenant Kubernetes workers have no Proxmox VM firewall or address filter until the operator turns on Protect or the
  provider's worker firewall (`docs/managed-k8s.md`, "Worker firewall").
- A failed firewall check at provider setup or sync is an alert, not a block on tenant operations.
- `PROXCLOUD_JOBS_DEBUG_TRIGGERS=true` mounts unauthenticated job triggers on the management port (8081). It is off
  by default and for a development machine (`docs/configuration.md`).
- `PROXCLOUD_AUTH_ALLOW_SHARED_REALM=true` lets the customer realm be an operator realm. The API refuses to start
  without it in that setup; only the development Compose file sets it.
- The development stack: fixed passwords and plain http in `docker-compose.yml`, `deploy/dev/keycloak-realm.json`
  and `.env.example`.
- Token validation skips the audience check on purpose and binds operator surfaces by `azp` (`docs/auth.md`). `/mcp`
  names clients whose customer tokens were not issued for it in the log, and refuses them only with
  `PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE=true`. Report a way around the `azp` binding or the realm separation, not the relaxed audience by itself.
- The two-second pod cache of the sandbox proxy and its address reuse question
  (`docs/tenant-authorization-boundaries.md`, "Acceptance limits").
- Known vulnerable packages in the shipped images and dependencies: the `security-scan` workflow and
  `docs/security-unfixed-review.md` track them.
- Tags older than the current stable release. `SECURITY.md` lists what is supported.
