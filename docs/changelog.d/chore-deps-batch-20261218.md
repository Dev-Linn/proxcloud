### Changed

- **Twenty-three dependency updates (2026-12-18)**, the open Dependabot group pull requests #983 (Go minor/patch),
  #970 (Compose PostgreSQL digest) and #971, #972 (npm minor/patch of the two consoles) taken together in one batch
  (#1014). The count is the direct updates: eight Go modules, the PostgreSQL digest and seven packages in each console.
  Go modules (`go.mod`, `go.sum`): `github.com/aws/aws-sdk-go-v2` 1.49.1 (was 1.49.0),
  `github.com/aws/aws-sdk-go-v2/credentials` 1.21.11 (was 1.21.7) and `service/ecr` 1.71.1 (was 1.70.1),
  `service/s3` 1.118.1 (was 1.117.1), `github.com/aws/smithy-go` 1.29.0 (was 1.28.13),
  `github.com/modelcontextprotocol/go-sdk` 1.9.1 (was 1.9.0), `golang.org/x/crypto` 0.61.0 (was 0.60.0) and
  `golang.org/x/net` 0.65.0 (was 0.64.0); `golang.org/x/sys`, `x/text`, `x/term` and `x/mod` follow them.
  - **`github.com/sigstore/sigstore-go` stays at 1.3.0.** Version 1.4.1 and the `github.com/sigstore/rekor-tiles/v2`
    2.4.2 it draws in both declare `go 1.27.0`, and the module minimum stays
    `go 1.26.0` while Go 1.26 is supported upstream. The update comes back when the minimum moves.
  Compose: the PostgreSQL image pin in `deploy/compose/compose.yaml` moves to the newer digest
  `69bacad2` of the same `postgres:17.12-alpine` (#970, was `f9cf3e1f`); the publisher rebuilt the tag, and
  the README lines that quote the pin and the SSO drill's Compose file (`test/sso-drill/compose.yaml`) follow it. The upgrade recreates the database container, for the two
  seconds the README measures, once. Customer console (`web/client`) and operator console (`web/admin`),
  the same seven bumps in each (#972, #971): `radix-ui` 1.9.1 (was 1.8.3), `lucide-react` 1.94.0 (was
  1.88.0), `@tanstack/react-query` 5.108.8 (was 5.108.6), `@playwright/test` 1.66.1 (was 1.65.2), `@types/node`
  26.6.12 (was 26.6.11), `oxlint` 1.98.0 (was 1.96.0) and `vite` 8.4.2 (was 8.4.1); no new lock file package
  in either console, no runtime minimum moved, both builds and lints clean.
