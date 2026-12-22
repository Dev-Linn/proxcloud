## 2026-12-22: PR #1123 Project API exposes server backup create eligibility

**What changed**
- The project API and Setup status apply the backup create path's rule to the last storage detection: shared,
  accepting backup content and active on at least one node.
  The customer console uses a separate create capability and keeps existing archive actions available.
- Files: `internal/cloud/pve/{backup,capability}.go`, `internal/platform/project/clientcloud.go`,
  `internal/platform/admin/setupstatus.go`, `web/admin/src/pages/setup/NetworkStorage.tsx`,
  `web/client/src/lib/hooks.ts`, `web/client/src/pages/servers/ServerDetailPage.tsx`.

**Why**
- A configured store can hold old archives even when the API refuses to create new ones there.

**Diagrams updated:** `c3-components.md` (Server backups row).
