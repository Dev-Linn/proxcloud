### Added

- **PostgreSQL TLS guidance** appears beside **Copy connection URI** in the customer console and in the description of
  the `get_database_connection` MCP tool (#1147). The URI stays the same
  (`web/client/src/pages/platform/DatabasesPage.tsx`, `internal/platform/mcp/tools_client.go`,
  `web/client/src/mocks/handlers/cloud.ts`, `web/client/e2e/database-connection.spec.ts`,
  `internal/platform/mcp/tools_groups_test.go`).
