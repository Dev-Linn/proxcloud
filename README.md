# ProxCloud

**Keep Proxmox VE. Give teams a self-service cloud.**

ProxCloud connects to the Proxmox VE cluster you operate. Teams and customers create VMs, private
networks and volumes from a web console or API. You set project access, quotas and prices, and bill
for usage from a separate operator console.

**[Try it locally](#quick-start)** · [Deploy on Proxmox VE](#deploy-on-proxmox-ve) ·
[Documentation](docs/README.md)

![ProxCloud Servers page listing sample VMs, with one new VM being created](docs/assets/proxcloud-tour.png)

*Customer console with mock data.* [Watch the mock walkthrough](docs/assets/proxcloud-tour.gif).

## Quick start

**You need:** Git, Node.js 24 and npm. No Docker or Proxmox VE needed.

```sh
git clone https://github.com/mutex-solutions/proxcloud.git
cd proxcloud/web/client
npm ci
npm run dev:mock -- --host 127.0.0.1 --strictPort
```

Open [http://127.0.0.1:5273/](http://127.0.0.1:5273/). You'll see an example dashboard without
signing in. Go to **Servers → Create server**, select **Ubuntu 24.04** and `m1.small`, then
look for the remaining project quota under **Flavor** and the sample monthly estimate in
**Summary**. There's no need to submit the form.

The demo uses sample data in your browser. There's no backend, no real VM creation and no billing.
Refresh to reset the demo, or press **Ctrl+C** in the terminal to stop it.

[Try the operator console in mock mode](docs/development.md#run-the-consoles-with-demo-data), or use the
[full-stack development guide](docs/development.md#run-the-whole-stack-with-docker-compose) for backend work.
The development Docker stack has fixed credentials: **do not expose it to a network**. Cloud pages
stay empty until you register a provider.

## Who it is for

For hosting providers, infrastructure teams and homelabs that want to delegate provisioning without
handing out Proxmox logins. If everyone already manages VMs directly and doesn't need project quotas
or usage billing, you may not need another portal.

Managed [Kubernetes](docs/managed-k8s.md), [databases](docs/managed-dbaas.md),
[sandboxes](docs/managed-sandbox.md) and [functions](docs/managed-functions.md) are optional.
Check your release notes and the [go-live checklist](#before-you-go-live) before offering them.

## Deploy on Proxmox VE

Use **Proxmox VE 9.2 or newer**. Start with the [latest stable release](https://github.com/mutex-solutions/proxcloud/releases/latest)
and follow `docs/quickstart.md` from that release's tag, not the mock or development setup.
For [a portal on one Docker host](docs/quickstart.md#f-production-on-one-host-with-docker-compose),
install the portal first, then [register your cluster in Platform setup](docs/quickstart.md#a2-connect-an-existing-proxmox-cluster).

Replace placeholder rates with your real prices and review the price plans before enabling the
scheduler. It's off by default; turning it on starts scheduled resource sync and billing.

## Before you go live

- **Release evidence.** Check your tag's [release notes](https://github.com/mutex-solutions/proxcloud/releases)
  for what was tested and what wasn't. A lab-tested upgrade does not validate a fresh install.
- **Tenant access.** Read the [security model](docs/security-model.md) and review
  [Proxmox permissions](docs/proxmox-permissions.md), live firewall rules and project quotas.
- **Sandboxes and functions.** Sandboxes are off by default. **Do not use `shared` sandbox placement
  for untrusted tenants.** It puts sandbox workers in the same cluster as managed Kubernetes control
  planes and databases. See [placement options and verification limits](docs/managed-services.md#sandboxes-on-the-platform).
  On stable v0.15, functions require `shared`, so keep them off for untrusted tenants. Function endpoints
  lack caller authentication and rate limiting: **do not expose the proxy to the internet**.
  See the [v0.15 release limits](docs/releases/v0.15.1.md#known-issues).
- **Billing.** Follow the [billing accuracy checklist](docs/billing-accuracy.md#check-before-charging-customers)
  to compare metered usage and an invoice against your cluster before charging customers.

## Stack and credits

Go and PostgreSQL power the API, metering and jobs. The consoles use React and TypeScript, and
bundled sign-in uses Keycloak. See the [architecture](docs/architecture.md) and the
[managed-services component versions](deploy/platform/platform-bom.yaml).

Thanks to the maintainers of [Proxmox VE](https://www.proxmox.com/en/products/proxmox-virtual-environment/overview),
[Kamaji (CLASTIX)](https://github.com/clastix/kamaji), [Cluster API](https://cluster-api.sigs.k8s.io/),
[CAPMOX](https://github.com/ionos-cloud/cluster-api-provider-proxmox), [CloudNativePG](https://cloudnative-pg.io/),
[Keycloak](https://www.keycloak.org/), [gVisor](https://gvisor.dev/), [Cilium](https://cilium.io/)
and [MetalLB](https://metallb.io/).

[Development](docs/development.md) · [Contributing](CONTRIBUTING.md) · [Apache-2.0 license](LICENSE)

[Report a bug](https://github.com/mutex-solutions/proxcloud/issues) ·
[Report a vulnerability](SECURITY.md)
