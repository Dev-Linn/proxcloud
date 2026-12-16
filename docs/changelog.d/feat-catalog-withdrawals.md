### Added

- **Upstream withdrawals refuse new work and the display changes are audited** (#998,
  `internal/templateupdates/catalog_withdrawal.go`, `catalog_display.go`): a digest the current verified catalog
  lists in `withdrawn` is refused with 409 `digest_withdrawn_upstream` (`errors.details` carries the publisher's
  `reason`, `since` and `advisory`) at import — before any registry read — at the smoke enqueue, at Publish and at
  the advancing Publish on all nodes. A smoke test or an import job already queued when the digest is withdrawn
  fails with the same code before any provider change (an import only while it has not started its upload). The refusal reads the current verified catalog (the pin selects it in
  `pinned` mode) and does nothing with the catalog `off`, pinned elsewhere or no verified catalog: exactly the
  v0.15.1 behaviour. This is the publisher's list and stays distinct from the local blocklist
  (`digest_withdrawn`). A template already published from such a digest is never changed automatically (D5):
  `GET /admin/template-updates/catalog` keeps reporting the `withdrawn` list (package, digest, since, reason,
  advisory) for the admin UI's banner next to the existing Withdraw action, and
  `GET /admin/template-updates/templates` stays a pure listing.
- **The audit event `template_catalog.entry_display_changed`** (#998,
  `internal/templateupdates/catalog_display.go`): when a newly accepted catalog moves the `display_name` or the
  `deprecated` of an entry that is approved, one system audit event per entry records the package, the old and new
  values and the catalog serials (`resourceMetadata.serial` and `previousSerial`). It is written in the same
  transaction as the acceptance — and of a serial reset — together with the entry's new baseline: once per
  change, never on a read, and never for an entry that is not approved under the accepted catalog. An approved
  entry without a baseline (the first acceptance after the upgrade) is compared with its approval's values.
  `stability` moves stay outside the event.

### Changed

- **The catalog tables gained `templateCatalogDisplay`** (#998, created at startup like the others): the last
  accepted catalog's display fields per entry, the baseline the event diffs. The serial reset now runs the same
  display bookkeeping as an ordinary acceptance, so a rollback that renames an approved entry back is audited
  like any other acceptance.

### Upgrade notes

- On upgrade the new table is created at startup; nothing else changes. With the catalog `off` the withdrawal
  gate is inert and no event is ever written.
