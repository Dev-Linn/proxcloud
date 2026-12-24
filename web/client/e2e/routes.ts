// Route manifest for validation: every client route from src/App.tsx, with
// mock-fixture params resolved. Drives the screenshot matrix, the axe matrix,
// and the nothing-skipped tracking during the restyle. e2e/route-manifest.spec.ts
// holds it to the router: an entry per route, and no entry the router redirects.
export type RouteEntry = {
  /** Path with mock fixture ids inlined (see src/mocks/fixtures). */
  path: string
  name: string
  hasTable?: boolean
  hasChart?: boolean
  hasDialogs?: boolean
  /** Public route (no auth chrome). */
  public?: boolean
  /** The path the app sends this one to (an index or alias route). The matrices skip it: the target has its own entry. */
  redirectsTo?: string
}

const P = "/p/prj-aurora"

export const routes: RouteEntry[] = [
  // With projects, home opens the first one.
  { path: "/", name: "home", redirectsTo: `${P}/dashboard` },
  { path: P, name: "project", redirectsTo: `${P}/dashboard` },
  { path: `${P}/dashboard`, name: "dashboard", hasChart: true },

  // Compute
  { path: `${P}/servers`, name: "servers", hasTable: true, hasDialogs: true },
  { path: `${P}/servers/new`, name: "servers-new" },
  { path: `${P}/servers/res-server-001`, name: "server-detail", hasTable: true, hasDialogs: true },
  { path: `${P}/servers/res-server-001/console`, name: "server-console" },
  { path: `${P}/keypairs`, name: "keypairs", hasTable: true, hasDialogs: true },
  { path: `${P}/images`, name: "images", hasTable: true, hasDialogs: true },

  // Storage
  { path: `${P}/volumes`, name: "volumes", hasTable: true, hasDialogs: true },
  { path: `${P}/snapshots`, name: "snapshots", hasTable: true, hasDialogs: true },
  { path: `${P}/object-storage`, name: "buckets", hasTable: true, hasDialogs: true },
  { path: `${P}/object-storage/res-bucket-001`, name: "bucket-explore", hasTable: true, hasDialogs: true },
  { path: `${P}/s3-keys`, name: "s3-keys", hasTable: true, hasDialogs: true },
  { path: `${P}/file-shares`, name: "file-shares", hasTable: true, hasDialogs: true },

  // Network
  { path: `${P}/networks`, name: "networks", hasTable: true, hasDialogs: true },
  { path: `${P}/networks/res-network-001`, name: "network-detail", hasTable: true, hasDialogs: true },
  { path: `${P}/security-groups`, name: "security-groups", hasTable: true, hasDialogs: true },
  { path: `${P}/security-groups/res-security-group-001`, name: "security-group-detail", hasTable: true, hasDialogs: true },
  // Rules as they are (ping only, an operator's DROP) and a rule from the servers of another group with an outbound rule.
  { path: `${P}/security-groups/res-security-group-002`, name: "security-group-rules", hasTable: true, hasDialogs: true },
  { path: `${P}/security-groups/res-security-group-003`, name: "security-group-by-group", hasTable: true, hasDialogs: true },
  { path: `${P}/load-balancers`, name: "load-balancers", hasTable: true, hasDialogs: true },
  { path: `${P}/load-balancers/res-load-balancer-001`, name: "load-balancer-detail", hasTable: true, hasDialogs: true },
  { path: `${P}/certificates`, name: "certificates", hasTable: true, hasDialogs: true },
  { path: `${P}/dns`, name: "dns-zones", hasTable: true, hasDialogs: true },

  // Platform
  { path: `${P}/kubernetes`, name: "kubernetes", hasTable: true, hasDialogs: true },
  // A cluster that needs attention: the amber badge and card, and the reason per node group.
  { path: `${P}/kubernetes/res-pc-c-stuck`, name: "kubernetes-stuck", hasTable: true, hasDialogs: true },
  { path: `${P}/databases`, name: "databases", hasTable: true, hasDialogs: true },
  { path: `${P}/databases/res-database-cluster-001`, name: "database-detail", hasTable: true, hasDialogs: true },
  { path: `${P}/sandboxes`, name: "sandboxes", hasTable: true, hasDialogs: true },
  { path: `${P}/functions`, name: "functions", hasTable: true, hasDialogs: true },
  { path: `${P}/registry`, name: "registry", hasTable: true, hasDialogs: true },

  // Billing
  // Billing is one page with a tab per route; /billing itself redirects to the Funds tab.
  { path: `${P}/billing`, name: "billing", redirectsTo: `${P}/billing/funds` },
  { path: `${P}/billing/savings`, name: "billing-savings", hasTable: true, hasDialogs: true },
  { path: `${P}/billing/credits`, name: "billing-credits", hasTable: true, hasDialogs: true },
  { path: `${P}/billing/funds`, name: "billing-funds", hasDialogs: true },
  { path: `${P}/billing/cards`, name: "billing-cards", hasTable: true, hasDialogs: true },
  { path: `${P}/billing/history`, name: "billing-history", hasTable: true },
  { path: `${P}/billing/history/bills/bill-2026-06`, name: "bill-detail", hasTable: true },

  // Custom menu
  { path: `${P}/more/status-page`, name: "more-custom" },

  // Organization
  { path: `${P}/org/billing`, name: "org-billing", hasChart: true, hasTable: true },
  { path: `${P}/org/members`, name: "org-members", hasTable: true, hasDialogs: true },
  { path: `${P}/org/projects`, name: "org-projects", hasTable: true, hasDialogs: true },
  { path: `${P}/org/audit`, name: "org-audit", hasTable: true },
  { path: `${P}/org/roles`, name: "org-roles", hasTable: true, hasDialogs: true },
  { path: `${P}/org/sso`, name: "org-sso" },
  { path: `${P}/org/settings`, name: "org-settings", hasDialogs: true },
  { path: `${P}/account`, name: "account", hasTable: true },

  // Join flow + public docs
  { path: "/join-project", name: "join-project" },
  { path: "/join-organization", name: "join-organization" },
  // Any token but "missing" resolves to an invite in the mock (src/mocks/handlers/platform.ts).
  { path: "/join/tok-aurora", name: "join-token" },
  { path: "/docs", name: "docs", public: true },
  // Slug must match src/docs/manifest.ts — a bad slug renders the 404 state.
  { path: "/docs/getting-started/first-server", name: "docs-article", public: true },
]

export const themes = ["light", "dark"] as const
export type Theme = (typeof themes)[number]
