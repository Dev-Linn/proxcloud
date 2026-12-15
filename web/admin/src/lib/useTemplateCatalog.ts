// useTemplateCatalog — the read-only signed VM catalog state for the Template
// updates page (docs/template-updates.md "Catalog reader"). GET
// /admin/template-updates/catalog never needs the GitHub integration and
// changes nothing; the panel has no actions in v0.15.2 (the approval flow of
// a later release decides what a catalog entry may import).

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
  // builtin: the package is compiled into the portal; new: only in the
  // catalog (not importable until the approval flow ships); unsupported: a
  // rule of this portal refuses it, `reason` says which.
  state: "builtin" | "new" | "unsupported" | string
  reason?: string
  trustHash: string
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
  /** Set while the daily trusted-root refresh has failed: the embedded snapshot is in use. */
  trustedRoot?: string
  checkedAt?: string
  catalogAgeDays?: number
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