### Fixed

- **The operator console applies, upgrades and removes a platform with object storage** (`web/admin`, page **Managed
  services**). In `v0.16.0` saving the settings with managed S3 enabled switched off **Install**, **Apply this
  release**, **Retry**, the upgrade and **Remove managed services** for good, although the API accepted all of them.
  The page now follows the server's plan: they are off only while the plan has `object_store_preserved`, and the page
  says why.
- **The console no longer lets object storage be enabled before the platform has a release with it**. After an upgrade
  of the portal the platform stays on its own release until it is upgraded in step 4. Enabled on a release before
  `0.16.0`, the pair makes the check fail every apply and upgrade, and the console cannot take it back. The switch now
  says to upgrade the platform first. Where the pair was already saved too early, the page keeps Apply, Retry and the
  upgrade off and says why; `docs/managed-object-storage.md`, "Enabled too early", has the two ways on.
- **The removal of a platform with recorded stores asks for its own approval in the console**: type `delete the data`
  next to the installation's name. The page sends it as `deleteData`. The removal deletes both stores, with the
  tenants' buckets and the database backups in them; copy what you need to another place first.
