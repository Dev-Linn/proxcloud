## 2026-12-15: PR #974 VM catalog reader (read-only)

**What changed**
- The API container gained the signed-catalog reader (`internal/templateupdates/catalog_*.go`): an anonymous
  GHCR fetcher, a sigstore-go verifier on the embedded public-good trusted root (new dependency
  `github.com/sigstore/sigstore-go`, with its transitive tree), the serial policy and a state store.
- One new table `templateCatalog` (the high-water mark and the last accepted bytes), created at startup like
  the other template-update tables. No other table.
- New egress host `tuf-repo-cdn.sigstore.dev` (daily trusted-root refresh in `follow`/`pinned`); `ghcr.io`
  was already contacted for the images. Blob redirects stay on `pkg-containers.githubusercontent.com`.
- New admin route `GET /admin/template-updates/catalog` (`admin:service:read`) and a read-only panel on
  **System → Template updates**.

**Why**
- A new image of a family the portal already supports should reach sites without a portal release, with the
  trust bound to the `vm-catalog.yml` workflow on `main` and not to tags or the registry. v0.15.2 reads it
  read-only: it selects the offered digests of the built-in lines; the approval flow of a later release
  decides what a catalog-only entry may import.

**Diagrams updated:** none; the reader is an API-container component over the existing PostgreSQL and
GitHub Packages edges (c2-containers.md, c3-components.md unchanged).