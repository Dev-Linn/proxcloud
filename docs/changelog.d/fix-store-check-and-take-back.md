### Upgrade notes

- **`PUT /admin/platform/installations/{id}` without `spec.objectStore` no longer keeps the block.** Leaving the block
  out, or sending `null`, now takes back an object storage setting that no run built, and is `409
  object_store_preserved` when a run built the stores, or may have; until now it was `200` with the block kept. A
  client that saves other settings sends `spec.objectStore` as it read it. Reload an operator console page that was
  open during the upgrade: the old page leaves the block out.
- **A new Check row can stop an apply.** With object storage saved and not built yet, `object-store-claims` fails when a
  claim or volume is in the way of the stores, where the apply failed later in stage `workload-platform`, and while the
  volumes of an installed platform cannot be read.

### Added

- **The Check says before the apply when object storage cannot be enabled** (`internal/platformlife/objectstore_run.go`).
  The row `object-store-claims` reads the platform cluster's volumes by the rule of the apply, names what is in the way,
  and is never `ok` when they were not read. The apply's own refusal names the claims and volumes too (#1103).

### Fixed

- **An object storage setting that no run built can be taken back, changed and enabled again**
  (`objectstore_preserve.go`, `store.go`). In `v0.16.0` it needed the approval to delete data, and the pair could never
  be enabled again on that installation. Leave `spec.objectStore` out of the save, or send `{"enabled": false}`. A wrong
  gateway address or size can be corrected until an apply built the stores. This also undoes object storage that was
  enabled before the platform had a release with it (#1104).
- **A refused save says what holds the block**: the message of `409 object_store_preserved` names it, and the
  installation's answer lists it in `objectStoreHeldBy` (#1104).
- **The operator console follows** (`web/admin`, page **Managed services**): the stores can be switched off and corrected
  in step 1 until a run built them, and it says what holds them afterwards (#1103, #1104).
