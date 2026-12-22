package server

import (
	_ "embed"
	"net/http"
)

// openAPIJSON is the OpenAPI 3.1 document of the customer API: the routes under /api/v1 except the operator
// /admin/** and the internal /internal/** callbacks (docs/api.md). Checked against the router by
// TestOpenAPIParity; after adding or removing a route run `go test ./internal/server -run TestOpenAPIParity -update`.
//
//go:embed openapi.json
var openAPIJSON []byte

func serveOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(openAPIJSON)
}

// livez is the liveness target on the API port (cmd/api/main.go): static, no database, no authentication, and not
// the OpenAPI document, whose size and parsing a liveness probe does not need.
func livez(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("ok"))
}
