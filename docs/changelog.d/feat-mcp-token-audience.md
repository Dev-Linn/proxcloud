### Upgrade notes

- **An MCP client of your own can be bound to `/mcp` now.** Nothing changes by itself: agents that sign in with another
  OAuth client than `proxcloud-mcp` go on working, and the API log names each such client once after a start. To refuse
  tokens that were not issued for `/mcp`, give those clients the audience `proxcloud-mcp` or move the agents to the
  client of that name, then set `PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE=true`. The steps are in the MCP server reference.

### Security

- **Sign-in tokens for `/mcp` can be bound to it** (#597, `internal/platform/mcp/mcp.go`,
  `deploy/charts/proxcloud/files/keycloak-sso.json`). The realm job gives the client `proxcloud-mcp` an audience mapper,
  so its tokens name `proxcloud-mcp` as their audience. With `PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE=true` a customer's
  token without that audience, of another client of the realm, is answered `401` with the reason. Personal access tokens
  and Admin API keys are not affected.
