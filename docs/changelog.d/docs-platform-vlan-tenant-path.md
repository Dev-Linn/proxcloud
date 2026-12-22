### Fixed

- The customer console's database create and edit dialogs explain which source addresses to allow when tenant traffic is
  translated (#1117, `web/client/src/pages/platform/DatabasesPage.tsx`,
  `web/client/e2e/database-restore-location.spec.ts`).
- The operator console's sandbox Ready card gives the expected VM firewall gate timing from Kubernetes Node
  creation (#1117, `web/admin/src/pages/platform/PlatformPage.tsx`, `web/admin/e2e/platform-sandboxes.spec.ts`).
