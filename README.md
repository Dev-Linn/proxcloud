<div align="center">

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/brand/logo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/brand/logo-light.svg">
  <img alt="ProxCloud" src="docs/assets/brand/logo-light.svg" width="360">
</picture>

**Keep Proxmox VE. Give teams a self-service cloud.**

ProxCloud is an open-source cloud portal for the Proxmox VE cluster you already run.
Your users create VMs, networks, Kubernetes clusters and databases themselves. You set quotas and prices, and bill for what they use.

[![test](https://github.com/mutex-solutions/proxcloud/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/mutex-solutions/proxcloud/actions/workflows/test.yml)
[![security-scan](https://github.com/mutex-solutions/proxcloud/actions/workflows/security-scan.yml/badge.svg?branch=main)](https://github.com/mutex-solutions/proxcloud/actions/workflows/security-scan.yml)
[![Latest release](https://img.shields.io/github/v/release/mutex-solutions/proxcloud?sort=semver)](https://github.com/mutex-solutions/proxcloud/releases/latest)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue)](LICENSE)
[![GitHub stars](https://img.shields.io/github/stars/mutex-solutions/proxcloud?style=flat)](https://github.com/mutex-solutions/proxcloud/stargazers)

[Try the demo](#try-it-in-two-minutes) · [Deploy on Proxmox VE](#deploy-on-proxmox-ve) · [Documentation](docs/README.md) · [Releases](https://github.com/mutex-solutions/proxcloud/releases)

</div>

![ProxCloud customer console: the Servers page with sample VMs while a new VM is created](docs/assets/proxcloud-tour.gif)

*The customer console running on mock data. [Still image](docs/assets/proxcloud-tour.png).*

## Why ProxCloud

- **Nobody needs a Proxmox login.** The portal talks to Proxmox VE with one token you configure. Each project gets its own Proxmox pool, private subnets and cluster firewall rules, and the API checks organization and project membership on every call.
- **Usage turns into invoices.** Metering, price plans, bills, credits and suspension are built in. Customers pay by card through Stripe or Airwallex, or by bank transfer. Money is exact decimal, never a float.
- **More than VMs, on the same hardware.** Managed Kubernetes, managed databases, sandboxes and functions run on VMs the platform builds on your cluster. Each one is optional.
- **Works with agents.** The API has an MCP endpoint, and sandboxes speak the E2B API, so the stock E2B SDKs work after you set two environment variables.
- **Yours to run.** Apache-2.0 and self-hosted. Release images, charts and newly published VM images are built by the GitHub Actions workflows in this repository.

## What you get

| Area | What is there today |
|---|---|
| Compute | VMs from Debian and Ubuntu templates (CachyOS builds too, without runtime acceptance yet), flavors, project quotas, GPU flavors through Proxmox PCI resource mappings, server backups |
| Networking | Private networks per project, security groups, public IPs, load balancers (a high-availability pair of HAProxy appliances by default, or one VM with `ha: false`; TCP, HTTP, TLS and HTTPS listeners, and UDP on a pair only), DNS zones through PowerDNS |
| Storage | Volumes on local ZFS, TrueNAS or Ceph; S3 buckets on RustFS or Ceph RGW; NFS and SMB file shares on TrueNAS |
| [Managed Kubernetes](docs/managed-k8s.md) | Control planes on Kamaji, workers as Proxmox VMs through Cluster API, Cilium and MetalLB, block volumes through a CSI gateway that keeps Proxmox credentials out of the tenant cluster (its listener is set up with managed services). Node groups can autoscale between a minimum and a maximum (one group ran on a test site). No GPU node groups yet |
| [Managed databases](docs/managed-dbaas.md) | PostgreSQL 17 and 18 through CloudNativePG on the managed-services platform. MySQL, MariaDB, OpenSearch, Kafka and Valkey (beta) need a [database cluster](deploy/dbaas-cluster/README.md) where you install their operators yourself; FerretDB runs there over a CloudNativePG backend, with no operator of its own |
| [Sandboxes](docs/managed-sandbox.md) | Short-lived containers for untrusted code under gVisor, with an [E2B-compatible API](docs/e2b-compat.md) and custom templates. Off by default |
| [Functions](docs/managed-functions.md) | Your container image behind a stable internal HTTPS URL, run under gVisor. Off by default; read the limits [below](#before-you-go-live) |
| Billing | Usage metering, price plans, invoices, credits, promo codes, Stripe and Airwallex card payments, bank transfer, [accuracy checks](docs/billing-accuracy.md) |
| Identity | Bundled Keycloak or any OIDC provider, per-organization SSO, Google, Microsoft and GitHub sign-in through Keycloak providers the operator adds (Google also gets a button on the portal's sign-in page) |
| Interfaces | Customer console, operator console, REST API, admin API, MCP endpoint ([API overview](docs/api.md)) |

Managed Kubernetes, databases, sandboxes and functions are optional. The managed-service pages and the release notes say what ran on a lab; read them before you offer a service to customers.

## Try it in two minutes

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
The [operator console runs in mock mode](docs/development.md#run-the-consoles-with-demo-data) too.

### The whole stack on a laptop

With Docker and Compose, from the repository root:

```sh
docker compose up --build
```

The customer console is on `http://localhost:8082` and the operator console on `http://localhost:8083`.
The logins are fixed development credentials, listed in [the quick start](docs/quickstart.md#a-laptop-docker-compose):
**do not expose this stack to a network**. Cloud pages stay empty until you
[connect a Proxmox cluster](docs/quickstart.md#a2-connect-an-existing-proxmox-cluster).
For backend work, see the [development guide](docs/development.md#run-the-whole-stack-with-docker-compose).

## Deploy on Proxmox VE

Use **Proxmox VE 9.2 or newer**. Start from the [latest stable release](https://github.com/mutex-solutions/proxcloud/releases/latest)
and follow `docs/quickstart.md` from that release's tag, not the mock or development setup.

| You want | Read | Command |
|---|---|---|
| Evaluate on one Proxmox node | [Path B](docs/quickstart.md#b-one-proxmox-node-evaluation) | `make install` |
| A small production site with one management host | [Path C](docs/quickstart.md#c-production-one-management-host-allinone) | `make install` |
| Add managed Kubernetes, databases and sandboxes | [Path D](docs/quickstart.md#d-managed-kubernetes-databases-and-sandboxes-split) | `make install` with `mode: split` |
| The portal on a Kubernetes cluster you run | [Path E](docs/quickstart.md#e-install-on-kubernetes-with-helm) | `helm install` |
| The portal on one Docker host, with TLS | [Path F](docs/quickstart.md#f-production-on-one-host-with-docker-compose) | `deploy/compose/proxcloud-up.sh` |

The installer (paths B to D) runs from a site inventory. On paths C and D, encrypt `vault.yml` and add `ARGS=--ask-vault-pass` to each `make` call, as [path C](docs/quickstart.md#c-production-one-management-host-allinone) shows:

```sh
cd installer
cp -r inventory/example inventory/mysite
$EDITOR inventory/mysite/hosts.yml inventory/mysite/group_vars/all/proxcloud.yml inventory/mysite/group_vars/all/vault.yml
# path B as shown; on paths C and D add ARGS=--ask-vault-pass to both make calls
make preflight INVENTORY=inventory/mysite
make install INVENTORY=inventory/mysite
```

A portal from the published images asks the project for the newest version when it first starts and then once a day, which lets
the project count installations. [Turn it off](docs/update-check.md#before-the-first-start) before the first start or at any
time later.

The stages, options and day-2 commands are in [install.md](docs/install.md). On the portal-only paths, register your cluster in the
operator console under **System → Platform setup**, which walks through the Proxmox token, network, storage,
templates and prices one step at a time ([guide](docs/quickstart.md#a2-connect-an-existing-proxmox-cluster)).

Replace the placeholder rates with your real prices and review the price plans before enabling the
scheduler. It's off by default; turning it on starts scheduled resource sync and billing.

## Before you go live

- **Release evidence.** Check your tag's [release notes](https://github.com/mutex-solutions/proxcloud/releases)
  for what was tested and what wasn't. A lab-tested upgrade does not validate a fresh install.
- **Tenant access.** Read the [security model](docs/security-model.md) and review
  [Proxmox permissions](docs/proxmox-permissions.md), live firewall rules and project quotas.
- **Sandboxes and functions.** Sandboxes are off by default. **Do not use `shared` sandbox placement
  for untrusted tenants.** It puts sandbox workers in the same cluster as managed Kubernetes control
  planes and databases. See [placement options and verification limits](docs/managed-services.md#sandboxes-on-the-platform).
  On stable v0.17, functions require `shared`, so keep them off for untrusted tenants. Function endpoints
  lack caller authentication and rate limiting: **do not expose the proxy to the internet**.
  See the [v0.17 release limits](docs/releases/v0.17.1.md#known-issues).
- **Billing.** Follow the [billing accuracy checklist](docs/billing-accuracy.md#check-before-charging-customers)
  to compare metered usage and an invoice against your cluster before charging customers.

## How it works

One Go service, `proxcloud-api`, serves the REST, admin and MCP APIs, meters usage and runs background jobs on
PostgreSQL. Two React and TypeScript consoles sit in front of it, and Keycloak (or your own OIDC provider) handles
sign-in. The managed services run on Kubernetes clusters that the platform builds from Proxmox VMs.

- [Architecture overview](docs/architecture.md): boot, routing, auth and the code layout
- [C4 diagrams](docs/architecture/c4/README.md): context, containers, components and code, each marked Implemented or Planned
- [Data model](docs/data-model.md) and [billing internals](docs/billing.md)
- [Managed-services component versions](deploy/platform/platform-bom.yaml)

## Documentation

| Start here | For |
|---|---|
| [Quick start](docs/quickstart.md) | Picking an install path and reaching the first login |
| [Installer](docs/install.md) | `make install`, its stages, options and day-2 commands |
| [Onboarding](docs/onboarding.md) | One Proxmox node to the first customer workloads, chapter by chapter |
| [Onboarding with an agent](docs/onboarding-with-an-agent.md) | The same path driven by an agent through the API and MCP tools |
| [Configuration](docs/configuration.md) | The main configuration reference: `application.yml` keys and the environment variables that override them |
| [Update check](docs/update-check.md) | The daily question for a newer version, which lets the project count installations: every field, and how to turn it off |
| [Development](docs/development.md) | Building, running the stack locally and the edit/run loop |
| [All docs](docs/README.md) | The full index |

## Releases and roadmap

The [C4 diagrams](docs/architecture/c4/README.md) mark the components that are planned but not built yet.
Every release since v0.8.0 has notes in [docs/releases](docs/releases) with what changed, what ran on a lab and the known issues,
and the [CHANGELOG](CHANGELOG.md) collects each release. Merged work waits for the next release as
[change log fragments](docs/ci-release.md#change-log-fragments) in `docs/changelog.d`.

## Community

- **Contribute.** Read [CONTRIBUTING.md](CONTRIBUTING.md) and the [Code of Conduct](CODE_OF_CONDUCT.md). Issues and pull requests are welcome.
- **Report a bug or ask for a feature.** [Open an issue](https://github.com/mutex-solutions/proxcloud/issues/new/choose).
- **Report a vulnerability.** Follow [SECURITY.md](SECURITY.md): report it privately on the repository's [Security tab](https://github.com/mutex-solutions/proxcloud/security/advisories/new), never in a public issue.

ProxCloud builds on [Proxmox VE](https://www.proxmox.com/en/products/proxmox-virtual-environment/overview),
[Kamaji (CLASTIX)](https://github.com/clastix/kamaji), [Cluster API](https://cluster-api.sigs.k8s.io/),
[CAPMOX](https://github.com/ionos-cloud/cluster-api-provider-proxmox), [CloudNativePG](https://cloudnative-pg.io/),
[Keycloak](https://www.keycloak.org/), [gVisor](https://gvisor.dev/), [Cilium](https://cilium.io/)
and [MetalLB](https://metallb.io/). Thanks to their maintainers.
Proxmox is a trademark of Proxmox Server Solutions GmbH. ProxCloud is an independent project and is not affiliated with it.

## Follow the project

If ProxCloud is useful to you, **star the repository**, and **watch its releases** (Watch → Custom → Releases)
to hear when a new version ships.

## License

[Apache-2.0](LICENSE)
