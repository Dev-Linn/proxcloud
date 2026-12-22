## 2026-12-22: customer API OpenAPI document and liveness path

**What changed**
- The `/openapi.json` stub became the embedded OpenAPI 3.1 document of the customer API routes (`internal/server/openapi.go`, `openapi.json`), held to the router by `TestOpenAPIParity`. The API port's liveness target is a new public static `/livez` route, asked by the `:8081` liveness probe.

**Why**
- Clients can discover the customer routes from the API itself; a liveness probe no longer depends on the document endpoint.

**Diagrams updated:** c2-containers.md (API surfaces), c3-components.md (Routers row).
