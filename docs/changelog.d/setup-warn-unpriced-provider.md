### Upgrade notes

- **Catalog and pricing may change from Done to Needs attention** (#1124) when a provider lacks a public price rule,
  even if private plans cover all customers. Go-live is unaffected. A paid rule added later also charges
  matching earlier usage in the open billing cycle (`docs/onboarding.md`, `docs/api.md`).

### Added

- **Platform setup warns about missing public prices** (#1124). Catalog and pricing flags each Kubernetes, database
  or object storage provider without a price rule on an enabled public plan. Only disabled providers are skipped.
  A price of 0 counts. Provider ID and region filters must match. Check each engine separately
  (`internal/platform/admin/setupstatus.go`, `internal/platform/pricing/engine.go`,
  `test/integration/admin_setup_status_test.go`,
  `web/admin/src/docs/content/platform-admin/platform-setup.md`).
