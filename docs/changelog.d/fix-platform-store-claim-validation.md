### Upgrade notes

- Invalid enabled object-store claim settings saved by an earlier release fail apply preflight and stop new applies
  at validation, including TLS changes and upgrades. Otherwise valid API PUTs can retain those settings.
  Check them and contact the maintainers before upgrading
  (#1073, refs #1059, `docs/managed-object-storage.md`).

### Fixed

- Require each enabled object-store claim to be 1–65536 GiB on `std` when a save enables the store and at apply
  preflight, naming each invalid field (#1073, refs #1059, `internal/platform/admin/platform.go`,
  `internal/platformlife/installation.go`, `internal/platformlife/objectstore_capacity.go`,
  `internal/platformlife/objectstore_claim_validation_test.go`, `test/integration/admin_platform_objectstore_test.go`,
  `internal/platformlife/objectstore_gateway_values.go`).
