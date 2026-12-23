# ProxCloud documentation

Contributor and operator documentation for ProxCloud — a self-service platform for
selling, billing, and operating Proxmox VE private-cloud capacity (a Go backend, two React
19 SPAs, and a Helm chart).

> **Audience.** These docs are for people working *on* ProxCloud. End-user and
> operator product help ships inside the SPAs themselves at `/docs` — a different
> audience and a separate source.

## Current status and operations

- [Security model](security-model.md) — project access, network isolation, quotas and sandbox placement.
- [Billing accuracy](billing-accuracy.md) — how idle resources, failed starts and outages affect bills.
- [release-readiness.md](release-readiness.md) — current preview/support boundaries,
  evidence versus unverified paths, and the checklist before first publication.
- [ci-release.md](ci-release.md) — exact workflow triggers, runner/security model,
  public GHCR permissions, image/chart versions, and known release-gate limits.
- [images pipeline](../images/README.md) — static Debian/Ubuntu builds and the
  Kubernetes static NoCloud seed mode (real ISO acceptance still pending).

## Getting started

- [quickstart.md](quickstart.md) — pick a path (laptop, one node, production, split, Helm),
  the keys to fill, the one command, first login and first-install fixes.
- [onboarding.md](onboarding.md) — the onboarding video in writing: one Proxmox node to the
  first customer workloads on v0.13.0, chapter by chapter, with the times of our site.
- [onboarding-with-an-agent.md](onboarding-with-an-agent.md) — the same path driven by an
  agent: who does what, secrets, the API calls and MCP tools, the checks, a starting prompt.
  The agent skill [proxcloud-setup](agent-skills/proxcloud-setup/SKILL.md) says how the agent
  runs the conversation with the operator around it.
- [install.md](install.md) — the one-shot installer: `make install`, its stages, options
  and day-2 commands.
- [development.md](development.md) — prerequisites, build, run the full stack with
  `docker compose`, run the backend and SPAs locally, seed config, point at a dev
  cloud, and the edit/run loop.
- [configuration.md](configuration.md) — the full configuration contract:
  `application.yml` keys and the environment variables that override them.
- [update-check.md](update-check.md) — the daily question for a newer version: every field it sends,
  who receives it, and how to turn it off.

## Architecture

- [architecture.md](architecture.md) — the big picture: the single API binary,
  the handler→service→repo layering, the SPAs, and how they fit together.
- [data-model.md](data-model.md) — the PostgreSQL/JSONB document model, the core
  aggregates and their tables, id and serialization conventions.
- [Architecture diagrams (C4)](architecture/c4/README.md) — system context,
  containers, components and code views with Implemented/Planned status, and the
  architecture change log.

## Subsystems

- [Template updates](template-updates.md) — admin discovery of newer GHCR VM/sandbox templates,
  the GitHub integration, and the fenced VM import job.
- [Public VM artifacts](public-vm-artifacts.md) — portable QCOW2 contract and
  digest/checksum verification, distinct from site-local Proxmox templates.
  [Offline sanitization](public-vm-sanitization.md) defines copy-only policy and
  residual limits; [export and publication](vm-artifact-publishing.md) describes the
  one workflow run from a lab template to an attested, anonymously verified image.
  The [VM catalog](vm-catalog.md) lists the published images for portals, signed by its own
  hosted-only workflow.

- [Template build disk sizes](template-build-disk.md) — 5 GiB native OS and 8 GiB
  Kubernetes node templates (20 GiB before 2026-11, still accepted), fresh-base-only
  disk floor, exact readback and bounded cleanup after the Ubuntu 26.04 APT-space
  canary failure; guest filesystem and full build acceptance remain separate gates.

- [Template OS baseline](template-os-baseline.md) — four native OS choices,
  Ubuntu-only pinned upstream Kubernetes targets, immutable cache export and
  explicit build/boot/Goss/seed-cleanup versus supported-product acceptance gates.

- [Frontend runtime baseline](frontend-runtime-baseline.md) — supported Node and
  stable NGINX selection, unchanged app contracts and explicit actual-musl/static
  server versus complete-image/deployment verification boundaries.

- [Supported Go build baseline](supported-go-build-baseline.md) — exact compiler
  pins, separate module minimum, six builder stages/seven outputs and explicit
  native-test, external-envd, image-provenance and runtime acceptance limits.

- [Managed PostgreSQL version baseline](managed-postgresql-version-baseline.md) —
  the images of new databases (Debian 13), why an existing database keeps its image,
  the refusal of new PostgreSQL 14 databases, and how to move a database.

- [Dependency patch baseline](dependency-patch-baseline.md) — narrow verified Vite
  and Ansible security-floor pins, actual-new-byte test requirements and explicit
  remaining dependency/support/advisory coverage limits.

- [SSO alias retirement](sso-alias-retirement.md) — durable primary-backed retirement
  before broker deletion, retained-session refusal, legitimate social login compatibility
  and explicit cache/rollout/recovery limits, with C1–C4 flow.

- [Managed Kubernetes Gateway API](managed-k8s-gateway-api.md) — opt-in NGINX Gateway
  Fabric, pinned tenant Standard CRDs, C1–C4 delivery flow and explicit legacy
  ingress preservation/migration boundaries.

- [Tenant authorization boundaries](tenant-authorization-boundaries.md) — stored-profile
  order reads, custom-role assignment authority and runtime-aware private traffic
  token checks, with C1–C4 flows and explicit regression/acceptance limits.

- [Legacy SMTP credential TLS boundary](smtp-credential-tls-safety.md) — verified
  configured-host TLS before credential AUTH; explicit NoAuth relay compatibility,
  bounded synthetic tests and unchanged dormant mail-outbox safety holds.

- [Validation approval outbox](validation-approved-outbox.md) — default-OFF approval-only
  mail decisions for the actual billing-profile validation document; atomic generation,
  keyless revocation/history, and explicitly separate postcommit activation effects.
  [Dedicated C4 view](c4-validation-approved-outbox.md).

- [mail-outbox-safety-limits.md](mail-outbox-safety-limits.md) — dormant primary mail
  infrastructure, frozen encrypted envelopes, typed SMTP receipts and UNKNOWN holds;
  no business activation or resend API.

- [auth.md](auth.md) — the OAuth2/OIDC resource server, realms per audience, and
  SigV4 keys for the public admin API.
- [billing.md](billing.md) — price plans and rules, rating and bills,
  transactions, account credit, savings, promotions, activation/suspension.
- [cloud-integration.md](cloud-integration.md) — Proxmox VE providers, the
  resource cache and sync, traffic metrics, the Ceph RGW S3 backend and the
  managed K8s/DBaaS providers.
- [managed-k8s.md](managed-k8s.md) and [managed-dbaas.md](managed-dbaas.md) —
  managed Kubernetes and database clusters delivered through ArgoCD.
- [managed-services.md](managed-services.md) — the platform for both, built from the
  operator console instead of the installer: the Proxmox identities script, the setup
  steps, the stages of the durable job, every failure code, Retry, Remove, credentials,
  and what is not implemented or not verified on a lab yet.
- [managed-object-storage.md](managed-object-storage.md) — managed object storage on the
  platform: what an operator enables, the gateway certificate modes, what tenants get at
  `s3.<site>`, the admin path, the internal store, capacity, limits and the upgrade path.
- [managed-sandbox.md](managed-sandbox.md) — gVisor sandboxes on a platform-owned
  Kamaji cluster: isolation, release gates, the public entry and wake, the sandbox
  registry and custom templates, with what ran on the lab.
- [managed-functions.md](managed-functions.md) — serverless functions from container images on the
  sandbox cluster: the API, secrets, quota, the records and the row billing reads, and what is not
  built yet (offered from 0.13.0 on a managed platform with a shared sandbox group, off until the
  operator switches them on; not verified on a lab).
- [e2b-compat.md](e2b-compat.md) — the E2B-compatible sandbox API under `/e2b`.
- [saved-runtime-admission.md](saved-runtime-admission.md) — deliberate managed lifecycle
  admission hold, retained-copy/TTL boundaries, separate capture/pinned CREATE, truthful
  capabilities and the still-unimplemented full restore protocol.
- [pricing-rate-card.md](pricing-rate-card.md) — the seed price plan's rules and the
  benchmarks behind them.
- [proxmox-permissions.md](proxmox-permissions.md) — least-privilege PVE roles
  (ProxCloudPlatform, ProxCloudCAPI, ProxCloudCSI and the rest), ACL paths, privsep tokens
  and the `pveum` commands to create them.
- [jobs-scheduling.md](jobs-scheduling.md) — gated cron producers, PostgreSQL
  distributed locking and native durable charge dispatch (no broker).
- [durable-jobs.md](durable-jobs.md) — primary-only claims/financial receipts,
  bounded workers, original-cycle payloads and audited replay.
- [postgres-jobs-migration.md](postgres-jobs-migration.md) — drain/reconcile and
  retain existing broker state before any upgrade; no automatic queue import.

## Reference

- [api.md](api.md) — the HTTP surfaces: the customer `/api/v1`, the operator
  admin routes, the public `/admin-api/v1`, and the `/mcp` endpoint.
- [admin-api-delete-organization-project.md](admin-api-delete-organization-project.md) —
  the Admin API delete of an organization and of a project: preconditions,
  refusals, what is kept, locks, audit, MCP and UI.
- [glossary.md](glossary.md) — domain vocabulary (organization vs. project vs.
  billing profile, user vs. member vs. owner, pricing terms, and more).
- [testing.md](testing.md) — unit tests and the tag-gated integration suite
  (testcontainers PostgreSQL), what's covered, and how to add a test.

## Decisions

Architecture Decision Records ([adr/](adr/)) — the load-bearing choices and their
rationale, in Nygard format:

- [ADR-0001](adr/0001-record-architecture-decisions.md) — Record architecture
  decisions.
- [ADR-0002](adr/0002-go-and-layered-architecture.md) — Go with a
  handler→service→repository layering over the document store.
- [ADR-0003](adr/0003-auth-as-oauth2-resource-server.md) — Authenticate as an
  OAuth2/OIDC resource server (plus SigV4 for machines).
- [ADR-0005](adr/0005-self-contained-helm-chart.md) — the original self-contained
  chart decision, with a current-status note for operator defaults and tag-based
  distribution; publication is not yet established.
- [ADR-0006](adr/0006-mcp-in-process-dispatch.md) — Expose an MCP server that
  dispatches in-process through the existing API.
- [ADR-0007](adr/0007-distributed-job-locking.md) — the original scheduler lock and
  broker decision; its broker/exactly-once claims are superseded by the documented
  PostgreSQL durable-worker contract.
- [ADR-0008](adr/0008-postgres-jsonb-document-store.md) — PostgreSQL + JSONB as
  the document store (supersedes ADR-0004's engine choice).
- [ADR-0009](adr/0009-managed-services-platform-lifecycle.md) — accepted, amended 2026-11-15: managed-services
  platform with two provisioning paths (installer, in-portal), one BOM and one upgrade lifecycle.