### Security

- **The otel Go modules move to v1.47.0 and cel-go to v0.30.0.** The root module's otel, otel/metric and otel/trace go
  from v1.44.0 to v1.47.0, and `test/policy`'s otel, otel/sdk, otel/trace, the otlptrace and otlptracegrpc exporters
  (from v1.34.0) follow; `test/policy`'s `github.com/google/cel-go` goes from v0.26.0 to v0.30.0. `go mod tidy` brings
  the matching otelhttp, genproto, protobuf, grpc-gateway and go-openapi/swag versions with them. Fixes
  GHSA-q7gw-24fr-5p69 (otel: the attribute value length limit was bypassed by values made of U+FFFD runes),
  GHSA-8wmf-6v46-5gfg (otel exporters: endpoint URLs in info logs) and GHSA-gcjh-h69q-9w9g (cel-go: fields tagged
  `json:"-"` exposed through NativeTypes and ParseStructTag; the fix ships in v0.30.0, although the advisory names
  v0.29.0). cel-go is only in `test/policy`. No `go` directive changes.
- **The mcp-gateway template's npm overrides lift zod, minimatch, glob and uuid to fixed releases**: zod 4.6.7
  (GHSA-mrhx-c7xc-m3w5, high), minimatch 11.0.10 (GHSA-3924-r96c-gp9w, GHSA-c859-jr93-m5j4, GHSA-g3hv-75wg-m249),
  glob 14.0.9 (GHSA-c6wh-w8c3-cv3g, GHSA-3g3m-2fjr-6pw4) and uuid 14.0.3 (GHSA-w5hq-g745-h8pq), through `overrides`
  in package.json with the lock regenerated. The Dockerfile's version check fails the build when a copy differs.
  Two special cases:
  - minimatch is lifted only from 7 up, the versions the advisories name: serve-handler keeps minimatch 3.1.5, whose
    callable default export minimatch 11 no longer has, and readdir-glob keeps 5.1.9.
  - desktop-commander 0.3.1 declares zod 3 and builds its tool schemas with zod-to-json-schema 3.25, which reads no zod
    4 schema (all 25 of its tools lost their input schema). A build-time patch, `patch-desktop-commander.mjs`, points
    its two zod 3 readers at zod 4's own JSON Schema writer, failing the build unless the package version and every
    patched file's sha256 match; the 25 schemas come out equal to the zod 3 ones. The tree holds no zod 3, and
    `npm audit` reports no vulnerability. Only the wording of a refused argument changes (zod 4's error text).
- **mcp-gateway refuses a tool whose input schema is not an object.** The MCP SDK panics on such a tool, which ended
  `mcp-gateway serve`; now that server fails to connect with the tool named, and the build-time `pull` check fails on
  it (`cmd/mcp-gateway/main.go`).
  - **No published image changes with this.** `deploy/templates/images.yaml` still pins the current
    `sandbox-mcp-gateway` image digest until a build publishes the new one and a reviewed change pins it.
