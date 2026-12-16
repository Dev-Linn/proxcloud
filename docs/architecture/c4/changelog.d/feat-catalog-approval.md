## 2026-12-16: PR #995 VM catalog operator approval

**What changed**
- The template-update component gained the operator approval of signed-catalog entries
  (`internal/templateupdates/catalog_decisions.go`, `catalog_action.go`, `catalog_recovery.go`): two
  new tables, `templateCatalogEntry` (the decision per package) and its insert-only history, plus the
  local revocation list `templateCatalogRevoked` written by the audited serial reset. The states
  (`builtin`, `new`, `approved`, `changed`, `rejected`, `unsupported`, `gone`) derive from the current
  verified catalog against the stored decision; the trust hash covers the trust fields only.
- New admin routes under `/admin/template-updates/catalog` (`admin:service:manage`, audited):
  approve / reject / reset of one entry and the serial reset. Discovery offers approved entries;
  importing an unapproved catalog-only package answers 409 `catalog_entry_not_approved`; Publish of
  an image whose entry is `preview` needs `acknowledgePreview` (409 `preview_not_acknowledged`).

**Why**
- v0.15.2 shipped the catalog read-only; a new image of a known family should become importable only
  after an explicit operator decision bound to the entry's trust facts (package, slug, family,
  variant, os-release, default user, rolling, minimum resources), with the preview acknowledgement
  where tenants start to see a template (Publish), and with a recovery path for a catalog accepted
  with a too-high serial.

**Diagrams updated:** none; the approval is an API-container component over the existing PostgreSQL
edge (c2-containers.md, c3-components.md unchanged). No new external system or trust boundary: the
same `admin:service:manage` gate as the other Template updates mutations.
