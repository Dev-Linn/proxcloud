### Changed

- **Twenty-three dependency updates (2026-12-23)**, the open Dependabot pull requests #1183 (Go minor/patch), #1159
  (`setup-oras` action), #1158, #1156 (npm minor/patch of the two consoles) and #1157, #1155 (their `@types/react`)
  taken together in one batch. The count is the direct updates: eight Go modules, one action, eight packages in the
  customer console and six in the operator console.
  Go modules (`go.mod`, `go.sum`): `github.com/aws/aws-sdk-go-v2` 1.51.1 (was 1.49.1),
  `github.com/aws/aws-sdk-go-v2/credentials` 1.22.2 (was 1.21.11), `service/ecr` 1.72.2 (was 1.71.1) and
  `service/s3` 1.119.2 (was 1.118.1), `github.com/aws/smithy-go` 1.31.2 (was 1.29.0), `github.com/coder/websocket`
  1.8.17 (was 1.8.16), `golang.org/x/crypto` 0.62.0 (was 0.61.0) and `golang.org/x/mod` 0.44.0 (was 0.43.0); no new
  module, and the module minimum stays `go 1.26.0`.
  - The S3 client writes and reads its XML with new generated code. The requests of every S3 call the portal makes
    were compared between the two versions and are the same; the error of a missing bucket now ends in
    `NotFound: Not Found`.
  - **`github.com/sigstore/sigstore-go` stays at 1.3.0.** Version 1.4.2 and the `github.com/sigstore/rekor-tiles/v2`
    2.4.11 it draws in raise the module minimum to `go 1.27.3`, and it stays `go 1.26.0` while Go 1.26 is supported
    upstream. No published advisory affects 1.3.0. The update comes back when the minimum moves.
  Customer console (`web/client`) and operator console (`web/admin`), the same six in each: `@tanstack/react-query`
  5.108.9 (was 5.108.8), `react-router-dom` 7.18.8 (was 7.18.7), `tw-animate-css` 1.5.0 (was 1.4.0), `typescript` 7.1.2
  (was 7.0.2), `vite` 8.4.4 (was 8.4.2) and `@types/react` 19.3.4 (was 19.3.3); in the customer console also
  `@base-ui/react` 1.10.0 (was 1.9.0) and `@stripe/stripe-js` 10.5.1 (was 10.5.0). The one new lock file package in each
  is TypeScript's optional build for Android on arm64.
  Workflows: `oras-project/setup-oras` 2.0.5 (was 2.0.4), pinned by commit; the ORAS CLI it installs stays 1.3.0.
