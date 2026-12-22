### Upgrade notes

- `GET /api/v1/project/{id}/cost-info` and the MCP tool `get_project_cost` now omit `data.dueAmount` when the
  caller lacks `billing_profile:read` or the amount cannot be read. They previously returned `0` in those cases.
  Treat a missing field as unknown (#1118, `docs/api.md`, `docs/auth.md`, `internal/platform/mcp/tools_client.go`).

### Fixed

- The project dashboard shows the billing profile’s outstanding amount before tax for open and issued bills. An
  unavailable amount shows as a dash (#1118).
  `web/client/src/pages/Dashboard.tsx`, `web/client/src/components/stat-card.tsx`, `web/client/src/lib/hooks.ts`,
  `web/client/src/lib/types.ts`, `web/client/src/mocks/fixtures/billing.ts`, `web/client/src/mocks/handlers/billing.ts`,
  `web/client/e2e/dashboard-billing.spec.ts`, `internal/platform/project/clientcloud.go`,
  `test/integration/project_cost_test.go`, `docs/api.md`, `docs/billing.md`.
