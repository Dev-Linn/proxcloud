// Projects, organizations, invites, menu/features, search, user bootstrap.
import { ApiError } from "@/lib/api"
import { on } from "../router"
import { db } from "../db"
import { features, ORG_ID, PID, organizations, uiMenu } from "../fixtures/platform"
import { mockProfile } from "../enabled"
import { myInvites } from "../fixtures/people"
import { FUNCTION_LIMITS } from "./functions"

// Page-URL preview flags (mock runs in-browser): "/?no-projects" previews the
// "/" onboarding states without touching fixtures — combine with "no-org"
// (create-org flow) or "invited" (pending-invite flow).
const pageFlag = (name: string) =>
  typeof window !== "undefined" && new URLSearchParams(window.location.search).has(name)

on("GET /project", () => ({ data: pageFlag("no-projects") ? [] : db.projects }))
on("POST /project", ({ opts }) => {
  const body = opts.body as { name?: string; organizationId?: string }
  const project = {
    id: db.nextId("prj"),
    name: body.name ?? "new-project",
    status: "ACTIVE",
    organizationId: body.organizationId ?? ORG_ID,
    billingProfileId: "bp-acme-1",
    memberships: [],
    services: [{ serviceId: "svc-proxmox-1" }],
  }
  db.projects.push(project)
  return { data: project }
})
// "?project-inactive" previews the 409 an open answers for a project it cannot bring up (#216).
on("POST /project/:pid/init", () => {
  if (pageFlag("project-inactive")) {
    throw new ApiError(409, 409,
      "This project is not active yet: its billing profile is not active (NEW). Add your billing details or a payment method under Billing to activate it.",
      { status: "DISABLED", reason: "billing_profile_inactive", billingProfileStatus: "NEW" })
  }
  return { data: {} }
})
on("POST /project/:pid/rename", ({ params, opts }) => {
  const p = db.projects.find((x) => x.id === params.pid)
  if (p) p.name = (opts.body as { name?: string })?.name ?? p.name
  return { data: p }
})
on("DELETE /project/:pid", ({ params }) => {
  const p = db.projects.find((x) => x.id === params.pid)
  if (p) p.status = "SCHEDULED_FOR_DELETION"
  return { data: {} }
})
on("DELETE /project/:pid/cancel", ({ params }) => {
  const p = db.projects.find((x) => x.id === params.pid)
  if (p) p.status = "ACTIVE"
  return { data: {} }
})
on("DELETE /project/:pid/now", ({ params }) => {
  db.projects = db.projects.filter((x) => x.id !== params.pid)
  return { data: {} }
})
on("PUT /project/:pid/organization", () => ({ data: {} }))
on("POST /project/:pid/billing/:bpId", () => ({ data: {} }))
on("GET /project/:pid/service", ({ params }) => ({
  data: [
    // firewallEnforced: what the services sync last read of the site's firewall (a spec turns it off with
    // __mockFirewallNotEnforcing).
    {
      id: "svc-proxmox-1", name: "ProxCloud Compute", type: "CLOUD", status: "ACTIVE",
      firewallEnforced: { ok: !(globalThis as { __mockFirewallNotEnforcing?: boolean }).__mockFirewallNotEnforcing, at: new Date(Date.now() - 4 * 60_000).toISOString() },
    },
    { id: "svc-ceph-1", name: "ProxCloud S3", type: "CLOUD", status: "ACTIVE" },
    {
      id: "svc-k8s-1", name: "ProxCloud Kubernetes", type: "CLOUD", status: "ACTIVE",
      kubernetesVersions: ["1.37.2", "1.35.10"], kubernetesPlatformVersion: "0.1.13",
      kubernetesBlockVolumes: { available: true, existing: true },
      kubernetesHA: { available: true },
    },
    {
      id: "svc-sandbox-1", name: "ProxCloud Sandboxes", type: "CLOUD", status: "ACTIVE", sandboxE2B: true,
      sandboxTemplates: [{ name: "base", image: "registry.example.com/approved/base@sha256:" + "a".repeat(64), cpu: 2, memoryGiB: 2 }],
      sandboxLimits: { maxCpu: 8, maxMemoryGiB: 28, egressMbps: 100, maxTimeoutSeconds: 86400 },
      sandboxGpuModels: ["nvidia-a10"],
      // The gate of the Functions page and its menu entry: only prj-aurora previews a location that runs functions.
      ...(params.pid === PID ? { functions: FUNCTION_LIMITS } : {}),
    },
    {
      id: "svc-dbaas-1",
      name: "ProxCloud DBaaS",
      type: "CLOUD",
      status: "ACTIVE",
      databasePlatformVersion: "0.1.0",
      databaseLimits: { maxCpu: 32, maxMemoryGiB: 128, maxStorageGiB: 2048 },
      databaseStorageClasses: ["proxmox-csi", "proxmox-csi-nvme"],
      databaseEngines: {
        postgresql: { versions: ["16", "17", "18"], default: "17", replicas: [1, 3] },
        mysql: { versions: ["8.4"], replicas: [1, 3] },
        mariadb: { versions: ["11.8"], retiredVersions: ["10.6", "10.11", "11.4"], replicas: [1, 3] },
        valkey: { versions: ["8"], replicas: [1, 3], beta: true },
        ferretdb: { versions: ["2"], replicas: [1, 3] },
        opensearch: { versions: ["3.3.0"], default: "3.3.0", replicas: [1, 3] },
        kafka: { versions: ["4.2.0", "4.2.1", "4.3.0"], default: "4.3.0", replicas: [3] },
      },
    },
  ],
}))

on("GET /organizations", () => ({ data: pageFlag("no-org") ? [] : organizations }))
// The portal's sign-in buttons; GitHub is there to show that an invitation sign-in offers Google only.
on("GET /auth/providers", () => ({
  data: pageFlag("no-providers")
    ? []
    : [
        { alias: "google", name: "Google", kind: "google" },
        { alias: "github", name: "GitHub", kind: "github" },
      ],
}))
on("POST /auth/sso/discover", ({ opts }) => ({
  data: (opts.body as { email?: string })?.email?.endsWith("@orgco.test") ? { found: true, alias: "org-orgco" } : { found: false },
}))
on("GET /organizations/self-service", () => ({ data: { canCreateOrganization: true } }))
on("POST /organizations", ({ opts }) => ({
  data: { id: db.nextId("org"), name: (opts.body as { name?: string })?.name ?? "new-org" },
}))
on("PUT /organizations/:orgId", () => ({ data: {} }))
on("DELETE /organizations/:orgId", () => ({ data: {} }))

on("GET /project-invites/mine", () => ({
  data: pageFlag("invited")
    ? [
        { token: "tok-aurora", projectId: PID, projectName: "aurora-production", expiresAt: new Date(Date.now() + 7 * 86400_000).toISOString() },
        { token: "tok-staging", projectId: "prj-staging", projectName: "aurora-staging", expiresAt: new Date(Date.now() + 3 * 86400_000).toISOString() },
      ]
    : myInvites,
}))
// "other" previews the invitation of another address (the API's refusal, address masked); "unproven" an account
// whose address is not confirmed.
const inviteRefusal = (token: string) => {
  if (token === "other") throw new ApiError(403, 403, "This invitation was sent to k***@example.com. Sign in with that address to accept it.")
  if (token === "unproven") throw new ApiError(403, 403, "Verify your email address before accepting an invitation")
}
// Any token resolves to a valid invite except the literal "missing" (previews
// the invite-not-found state on /join/missing).
on("GET /project-invites/:token", ({ params }) => {
  inviteRefusal(params.token)
  return {
  data:
    params.token === "missing"
      ? {}
      : {
          email: mockProfile.email,
          projectId: PID,
          projectName: "aurora-production",
          expiresAt: new Date(Date.now() + 7 * 86400_000).toISOString(),
        },
  }
})
// Organization invitations as the invitee sees them; "missing" previews the not-found state.
on("GET /organization-invites/mine", () => ({
  data: pageFlag("invited")
    ? [{ token: "tok-org", organizationId: "org-partner", organizationName: "Partner Labs", role: "ADMIN", expiresAt: new Date(Date.now() + 6 * 86400_000).toISOString() }]
    : [],
}))
on("GET /organization-invites/:token", ({ params }) => {
  inviteRefusal(params.token)
  return {
  data:
    params.token === "missing"
      ? {}
      : { email: mockProfile.email, organizationId: "org-partner", organizationName: "Partner Labs", role: "ADMIN", expiresAt: new Date(Date.now() + 6 * 86400_000).toISOString() },
  }
})
on("POST /organization-invites/accept/:token", () => ({ data: {} }))
on("POST /organization-invites/decline/:token", () => ({ data: {} }))
on("POST /project-invites/accept/:token", () => ({ data: {} }))
on("POST /project-invites/decline/:token", () => ({ data: {} }))
// Pending invitations as their inviter sees them, each with its link. prj-staging is a site without mail.
type MockInvite = { id: string; email: string; projectId: string; expiresAt: string; token: string }
const invites: MockInvite[] = [
  { id: "inv-1", email: "pending@example.com", projectId: PID, expiresAt: new Date(Date.now() + 20 * 3600_000).toISOString(), token: "tok-pending" },
]
const inviteView = (inv: MockInvite) => {
  const { token, ...row } = inv
  return { ...row, mailConfigured: inv.projectId !== "prj-staging", inviteUrl: `${window.location.origin}/join-project?invite-token=${token}` }
}
on("POST /project-invites/invite", ({ opts }) => {
  const body = opts.body as { email?: string; projectId?: string }
  const id = db.nextId("inv")
  const inv = { id, email: body.email ?? "", projectId: body.projectId ?? PID, expiresAt: new Date(Date.now() + 86400_000).toISOString(), token: `tok-${id}` }
  invites.push(inv)
  return { data: inviteView(inv) }
})
on("GET /project-invites/project/:pid", ({ params }) => ({
  data: { mailConfigured: params.pid !== "prj-staging", invites: invites.filter((i) => i.projectId === params.pid).map(inviteView) },
}))
on("DELETE /project-invites/project/:pid/:inviteId", ({ params }) => {
  const i = invites.findIndex((x) => x.projectId === params.pid && x.id === params.inviteId)
  if (i < 0) throw new ApiError(404, 404, "Project invite not found")
  invites.splice(i, 1)
  return { data: {} }
})

// uiMenu + an admin Custom Menu item so /p/:pid/more/status-page renders the
// embedded-iframe chrome in dev (same-origin docs page stands in for the
// operator's status page; exercises {{project.id}} substitution).
// prj-staging is a site that serves less: no object storage, no volume snapshots and no container registry, so its
// menu hides those pages and their URLs answer "not available" (e2e/acceptance-defects.spec.ts, e2e/registry.spec.ts).
// Its registry entry is what a custom menu item called "Registry" leaves there on a site that has no registry.
on("GET /init/:pid", ({ params }) => ({
  data: {
    ...uiMenu,
    features: {
      "svc-proxmox-1": params.pid === "prj-staging"
        ? ["serverSnapshots", "volumeRetype", "serverPassword"]
        : ["serverSnapshots", "volumeRetype", "volumeSnapshots", "subnets", "serverBackups", "serverRebuild", "serverPassword", "publicIp",
          ...(globalThis.__mockIneligibleBackupStore ? [] : ["serverBackupCreate"])],
    },
    menu: {
      ...uiMenu.menu,
      items: {
        ...uiMenu.menu.items,
        ...(params.pid === "prj-staging" ? {
          "object-store": { enabled: false },
          registry: { enabled: true, newMenuItem: true, displayName: "Registry", order: 2, renderMode: "IFRAME", url: `${window.location.origin}/docs` },
        } : {}),
        "status-page": {
          enabled: true,
          newMenuItem: true,
          displayName: "Status page",
          order: 1,
          renderMode: "IFRAME",
          // e2e/menu-placeholders.spec.ts sets __mockMenuUrl to a URL of its own.
          url: (globalThis as { __mockMenuUrl?: string }).__mockMenuUrl ?? `${window.location.origin}/docs?project={{project.id}}`,
        },
      },
    },
  },
}))
on("GET /features", () => ({ data: features }))
on("POST /user", () => ({ data: {} }))
on("POST /user/custom-info/:key", () => ({ data: {} }))
on("DELETE /user/custom-info/:key", () => ({ data: {} }))
on("GET /user/api-keys", () => ({
  data: [{ id: "pk" + "a".repeat(32), description: "terraform", createdAt: "2026-07-01T00:00:00Z" }],
}))
on("POST /user/api-keys", () => ({
  data: { id: "pk" + "b".repeat(32), token: "pk" + "b".repeat(32) + ".sk" + "c".repeat(40), description: "new", createdAt: "2026-07-23T00:00:00Z" },
}))
on("DELETE /user/api-keys/:id", () => ({ data: {} }))

on("GET /search/:pid", () => {
  const servers = db.cloud
    .filter((r) => r.type === "SERVER")
    .map((r) => ({
      type: "SERVER",
      data: {
        id: r.id,
        name: r.name,
        status: r.status,
        ipv4: r.data?.server?.addresses?.["net-private"]?.[0]?.addr,
        flavor: r.data?.server?.flavor?.original_name,
        region: "RegionOne",
      },
    }))
  const projects = db.projects.map((p) => ({ type: "PROJECT", data: { id: p.id, name: p.name, status: p.status } }))
  return { data: [...servers, ...projects] }
})
