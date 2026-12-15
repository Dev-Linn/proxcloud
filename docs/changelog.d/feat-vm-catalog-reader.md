### Added

- **Template updates: a signed VM catalog, read-only** (#974, `internal/templateupdates/catalog_*.go`,
  [docs/template-updates.md](template-updates.md#2a-the-signed-vm-catalog-read-only-v0152)). The portal reads the
  catalog `vm-catalog.yml` publishes on `ghcr.io/mutex-solutions/proxcloud-vm-catalog` and verifies it against the
  Sigstore public-good trusted root embedded at build time, accepting exactly one signer identity
  (`vm-catalog.yml@refs/heads/main` of this repository, GitHub-hosted, first run attempt, one verified tlog entry
  and timestamp), then the strict schema, the family table and the serial rules (never below the compiled floor,
  never beyond the verified signing time; no downgrade, no equivocation — every refusal audited and shown).
  Mode via `PROXCLOUD_TEMPLATE_UPDATES_CATALOG` (`follow` default, `pinned` with
  `..._CATALOG_DIGEST`, `off` = exactly v0.15.1); unreachable falls back to the last accepted catalog and then to
  the built-in list. `GET /admin/template-updates/catalog` (`admin:service:read`) and a read-only *Catalog* panel
  on **System → Template updates** show mode, source, serial, signed time, commit and run, the verification
  result or the refusal, and the entries. Equivocation and downgrade refusals are audited with a distinct
  `alert` field and shown as their own badge, so the tamper/rollback alarms filter apart from ordinary
  refresh failures; a failed daily trusted-root refresh shows as `trustedRoot: "trusted_root_outdated"`. Discovery of
  the built-in lines now takes its offered digests from the
  verified catalog; a catalog-only entry is shown (*new*) but **not importable** — the approval flow, the
  serial-reset action and the air-gapped upload are later releases.

### Upgrade notes

- The signed catalog is **read-only in v0.15.2**: nothing becomes importable from it, and the existing
  discovery, import, smoke and publish flows are unchanged (`off` mode restores the v0.15.1 behaviour exactly).
  New public egress host: `tuf-repo-cdn.sigstore.dev` (the Sigstore TUF CDN; only in `follow`/`pinned`, once a
  day, `ghcr.io` was already contacted). The release prep sets the compiled serial floor (`catalogSerialFloor`); a
  build that still carries the placeholder floor fetches nothing and reports `catalog_floor_not_set`, and the API
  starts. A reader built without its database refuses with `catalog_store_unavailable` (#980) instead of failing.
