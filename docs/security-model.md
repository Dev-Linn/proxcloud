# Security model

ProxCloud is a self-service layer over Proxmox VE. This page explains where isolation is enforced,
what the operator must configure, and when a shared sandbox cluster is the wrong choice. It is not
a security certification or a substitute for the evidence and known issues in your
[release notes](https://github.com/mutex-solutions/proxcloud/releases).
To report a vulnerability, follow the [security policy](../SECURITY.md).

## What separates projects

- **API access.** The consoles are two interfaces, not a security boundary. The API checks the
  caller's identity, organization and project membership, and permissions for the operation. The
  operator manages the underlying provider and is trusted. See [Authentication](auth.md) and
  [Tenant authorization boundaries](tenant-authorization-boundaries.md).
- **Proxmox resources.** A project's VMs and templates are grouped in its Proxmox pool. The portal
  uses an operator-configured provider token rather than handing each customer a Proxmox login.
  For resources that Proxmox does not scope to pools, such as virtual networks and firewall groups,
  ProxCloud checks ownership itself. A pool is not a separate cluster or a storage boundary. Review
  [Proxmox token permissions](proxmox-permissions.md) and the [managed platform's security boundaries](managed-services.md#10-security-boundaries).
- **Project traffic.** ProxCloud assigns non-overlapping private subnets and maintains Proxmox cluster
  firewall rules. The rules allow traffic between a project's own subnets, block cross-project
  traffic within the configured tenant range, and block access to management and configured blocked
  networks. An optional EVPN zone gives each project its own routing domain; **the firewall is still
  required**. Tenant-facing service endpoints and external routes must be configured separately.
  See [Tenant network isolation](architecture/c4/c4-code.md#c41-tenant-network-isolation) and
  [provider networking](cloud-integration.md#tenancy-the-pool-is-the-boundary-the-platform-db-decides-the-rest).

The Proxmox datacenter firewall must be on and all participating nodes must use the nftables firewall.
ProxCloud checks this at provider setup and on sync. A failure is an alert, not an automatic block
on tenant operations; a passing check does not test packet delivery. Verify the site's routes, allowed
endpoints and firewall behavior before opening access or after changing those controls.

Tenant Kubernetes workers are an exception to per-VM protection: they have no Proxmox VM
firewall or address filter unless the operator protects the cluster or turns on the provider's
worker firewall. See [Worker firewall](managed-k8s.md#worker-firewall).

## Sandbox placement

This is separate from the provider's SDN isolation mode. The portal's managed platform starts with
sandboxes **off**. The operator must choose a placement; a preset can fill an enabled sandbox block
but does not turn it on. The portal displays a warning and asks for acknowledgement for `shared`.
A newly built sandbox provider registers disabled and must pass its release gates before it goes live.

| Placement | Trust boundary and intended use |
|---|---|
| `off` | No managed sandbox workers are provisioned. Leave sandboxes off if you cannot validate a suitable topology. |
| `shared` | Sandbox workers join the Kubernetes cluster that hosts managed Kubernetes control planes and databases. A gVisor escape can compromise a node inside that cluster. Its workload network and node credentials are part of the exposure; network policy does not contain a compromised worker. Use this layout only for trusted homelab or internal evaluation, not for untrusted tenants. |
| `separate` | Sandbox workers join a separate sandbox cluster; its control plane runs on the managed platform. This reduces exposure of the main platform but is not a dedicated cluster or node per tenant: sandboxes can still share the sandbox cluster. Validate the exact release's isolation and go-live checks before accepting outside tenants. |

The split installer has its own opt-in [sandbox cluster setup](managed-sandbox.md#1-the-sandbox-cluster-sb2a).
For the portal path, see [the placement and release gates](managed-services.md#sandboxes-on-the-platform).
The [v0.12.0 notes](releases/v0.12.0.md#what-a-shared-node-group-gives-up) explain the shared-worker risk;
the separate-layout drill reported there stopped before go-live and workload isolation validation.
Do not infer full acceptance of either layout from a successful install. In the stable v0.14 line,
managed functions require `shared`; keep them off for untrusted tenants.

## Quotas and noisy neighbors

ProxCloud checks [project compute and network quotas](architecture/c4/c4-code.md#c43-quota-enforcement)
against the request and recorded usage. Set explicit limits for the resources you sell: not every
compute quota is finite by default. [Sandbox quotas](managed-sandbox.md#33-quota-d10) include concurrent
sandboxes, vCPU, memory and GPU; Kubernetes namespace quotas backstop concurrent admissions.
[Functions](managed-functions.md#quota) have project and namespace limits too. CPU and memory limits
and [sandbox egress controls](managed-sandbox.md#10-abuse-controls-sb10) reduce contention and abuse,
but shared hosts still share storage, network and other capacity. Quotas do not guarantee performance
isolation or replace capacity planning.

## Before accepting outside tenants

Use [Protect](managed-k8s.md#worker-firewall) on tenant Kubernetes clusters and verify that the
worker firewall and address filters are in place before accepting outside tenants. Repeat this
for each new tenant cluster while the provider's worker firewall switch is off.

Check operator credentials and roles, the live network rules, per-project quotas and capacity,
and the chosen sandbox placement. Review the release's test limits, and verify metering, your
price plans and a real invoice on the intended topology before charging customers. See
[Billing accuracy](billing-accuracy.md) for idle workloads, failed starts and reconciliation.
