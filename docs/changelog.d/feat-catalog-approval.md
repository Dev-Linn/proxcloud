### Added

- **Operator approval of the signed VM catalog** (#995, `internal/templateupdates/catalog_decisions.go`,
  `catalog_action.go`, `catalog_recovery.go`, `internal/platform/admin/templatecatalog.go`): one new
  collection `templateCatalogEntry` (the decision per package, created at startup like the other
  template-update tables) plus its insert-only history. The states are `builtin`, `new`,
  `approved`, `changed` (a trust-hash field moved), `rejected`, `unsupported` and `gone`; the trust
  hash covers exactly `package`, `slug`, `family`, `variant`, `os_release`, `default_user`,
  `rolling` and `min_resources`, so `display_name`, `stability`, `deprecated`, `min_portal` and
  `images` change without re-approval. New admin routes, all `admin:service:manage` and audited
  with the actor, the package, the trust hash and the serial:
  `POST /admin/template-updates/catalog/entries/{package}/approve` (a `preview` entry needs
  `acknowledgePreview`), `.../reject`, `.../reset`, and `POST /admin/template-updates/catalog/serial/reset`
  — a confirmed return to a verified, older catalog that retires the bad digest on the new local
  revocation list `templateCatalogRevoked` (refused afterwards as `catalog_revoked_locally`); the
  serial cannot be raised by hand.
- **The import gate and the preview acknowledgement** (#995, `internal/templateupdates/service.go`,
  `lifecycle.go`, `publishall.go`, `internal/platform/admin/templatelifecycle.go`,
  `templatepublishall.go`): importing a package that is neither built-in nor approved in the current
  verified catalog answers 409 `catalog_entry_not_approved` before any registry read, and a digest
  the catalog does not list for that package answers 409 `catalog_image_missing`. Approved entries
  are offered in discovery beside the built-in lines, and the artifact contract accepts any slug of
  a known family (design 5): a new family member such as `debian-14` is a catalog change only, and
  the approval gate stays the sole authority on whether it may be imported. An approved entry's
  `min_resources` rides the job payload to the template: `cores`/`memory` = max(the family default
  2 vCPU / 2048 MiB, the entry's minimum), clamped to the family caps; built-in imports keep 2/2048.
  Publish and Publish on all nodes of an image whose entry the current catalog lists as `preview`
  take `"acknowledgePreview": true`, or answer 409 `preview_not_acknowledged`; the acknowledgement
  is at Publish, never a re-approval. `GET /admin/template-updates/catalog` now reports the states,
  the approval's actor and time, the row `revision` the decision routes take, and the `recovery`
  mark of the serial reset. The admin UI for the actions ships in a later pull request.
- **Not in this release (ships with the next pull request, E2):** the refusal of digests the catalog
  lists as withdrawn upstream — 409 `digest_withdrawn_upstream` at import, smoke and publish — and
  the audit event `template_catalog.entry_display_changed` (a renamed, deprecated or
  stability-moved approved entry) are **not** implemented here; nothing in this release enforces or
  audits them. Discovery already skips a withdrawn digest with the reason
  `digest_withdrawn_upstream` (it never offers the bytes), but the import, smoke and publish gates
  do not refuse it yet.

### Upgrade notes

- On upgrade the new tables are created at startup; no data migration, and the existing receipts,
  blocklist and templates are unchanged. With the catalog in `off` mode nothing changes at all. In
  `follow`/`pinned`, catalog-only entries stay non-importable (state `new`) until an admin approves
  each one; built-in lines are unaffected. A site that accepted a bad catalog with a too-high serial
  can use `POST /admin/template-updates/catalog/serial/reset` (confirm the stored serial, name the
  verified digest to return to, give a reason) instead of waiting for a newer catalog.