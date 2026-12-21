### Fixed

- `mcp-gateway pull` validates every page of an upstream's tool list, so a non-object input schema on a later page
  fails the build-time probe just as it fails gateway startup (#1065, refs #1058, `cmd/mcp-gateway/main.go`).
