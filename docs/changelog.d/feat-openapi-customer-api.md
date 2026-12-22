### Added

- **The customer API publishes an OpenAPI 3.1 document at `/openapi.json`** (#1045, `internal/server/openapi.go`,
  `internal/server/openapi.json`). It lists every route registered under `/api/v1` except the operator
  `/api/v1/admin/**` routes and the provider callbacks under `/api/v1/internal/**`: method, path, path parameters,
  the `CustomHttpResponse` / error envelopes, and whether the route is public. Request and response shapes are added
  per area in later changes. `TestOpenAPIParity` fails when a registered customer route is missing from the document
  or the document names a route the router does not have; `go test ./internal/server -run TestOpenAPIParity -update`
  rewrites it. The liveness probe of the API port now asks the new static `/livez` route (public) instead of the
  document.
