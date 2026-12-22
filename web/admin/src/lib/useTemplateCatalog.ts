// useTemplateCatalog — the signed VM catalog state for the Template updates
// page (docs/template-updates.md §2a). GET /admin/template-updates/catalog
// never needs the GitHub integration and changes nothing; the decisions on it
// (approve / reject / reset, the serial reset) are the actions of
// TemplateCatalogPanel.

import { useQuery } from "@tanstack/react-query"
import { apiFetch } from "@/lib/api"

export type CatalogEntry = {
  package: string
  displayName: string
  family: string
  slug: string
  variant: string
  stability: string
  minPortal: string
  deprecated: boolean
  // builtin: compiled into the portal; new: only in the catalog, undecided
  // (not importable); approved: an admin approved it; changed: approved, but a
  // trust-hash field moved in a later catalog (approve again); rejected: an
  // admin decided against it (Reset undoes it); unsupported: a rule of this
  // portal refuses it, `reason` says which; gone: approved earlier, no longer
  // listed by the catalog.
  state: "builtin" | "new" | "approved" | "changed" | "rejected" | "unsupported" | "gone" | string
  reason?: string
  trustHash: string
  // revision names the decision this row carries: decisions post it back so
  // two open dialogs cannot silently overwrite one another ("" = none yet).
  revision?: string
  approvedBy?: string
  approvedAt?: string
  newest?: string
  images: number
}

export type CatalogStatus = {
  mode: string
  source: string
  serial?: string
  signedAt?: string
  ageSeconds?: number
  generatedAt?: string
  sourceCommit?: string
  runRef?: string
  digest?: string
  verification: string
  verificationNote?: string
  refusal?: string
  /** A tamper/rollback alarm refusal (catalog_equivocation / catalog_downgrade), distinct from ordinary refusals. */
  alert?: string
  /** The signed catalog an upload or a serial reset was refused for with that alarm; stands until an upload, a reset or a newer catalog is accepted. */
  refusedCandidate?: { code: string; serial: string; digest: string; actor: string; at: string }
  /** Set while the daily trusted-root refresh has failed: the embedded snapshot is in use. */
  trustedRoot?: string
  /** The stored high-water mark POST catalog/serial/reset confirms (design 6.3). */
  recovery?: { serial: string; digest: string }
  checkedAt?: string
  catalogAgeDays?: number
  /** The host catalog fetches go to: the configured mirror when set, else ghcr.io. */
  registry?: string
  /** The actor and time of the most recent accepted upload; while it is the origin, source is "uploaded". */
  lastUpload?: { actor: string; at: string }
  floor: string
  entries: CatalogEntry[]
  withdrawn?: { package: string; digest: string; since: string; reason: string; advisory?: string }[]
}

const BASE = "/admin/template-updates"

// The catalog endpoint works without the GitHub integration, so unlike the
// discovery query it is not gated on the integration being configured.
export function useTemplateCatalog(refresh: number) {
  return useQuery({
    queryKey: ["tu-catalog", refresh],
    queryFn: () => apiFetch<CatalogStatus>(refresh ? `${BASE}/catalog?refresh=1` : `${BASE}/catalog`),
    retry: false,
  })
}