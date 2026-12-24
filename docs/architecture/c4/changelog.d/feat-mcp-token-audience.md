## 2026-12-24: customer tokens are bound to `/mcp` by an audience, and the account console links nothing

**What changed**
- The realm import gives the client `proxcloud-mcp` an audience mapper, and the `/mcp` gate reads the token's audience. A customer's token of another client is named in the log, or refused with `PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE=true`.
- The realm import disables Keycloak's required action `idp_link`, and the API sets "Show in Account console" to "When linked" on the identity providers it manages.

**Why**
- Any application of the customer realm could use its customers' tokens on `/mcp` (#597). Clients the platform does not know work today, so the refusal is a switch.
- A signed-in customer could link a provider with another address to the account, outside the product's sign-in flow (#923).

**Diagrams updated:** none; the `/mcp` row of c2-containers.md.
