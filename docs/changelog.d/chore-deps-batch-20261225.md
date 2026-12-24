### Upgrade notes

- **Building ProxCloud from source needs Go 1.27.3 or newer** (was 1.26.0). The images, the CI and the `toolchain` line
  of `go.mod` are on Go 1.27.5 already, so an install from the published images has nothing to do. The binaries now take
  the runtime defaults of Go 1.27 instead of 1.26, with no expected effect on the Linux images. A Go 1.26 command
  downloads 1.27.5 by itself unless `GOTOOLCHAIN=local` is set, as some distributions do.

### Changed

- **Thirteen dependency updates (2026-12-25)**, the open Dependabot pull request #1187 (Go minor/patch) and the newer
  releases since the batch of 2026-12-23. The count is the direct updates: seven Go modules, three of the policy test
  module and the same three packages in each console.
  Go modules (`go.mod`, `go.sum`): `github.com/sigstore/sigstore-go` 1.4.2 (was 1.3.0), `github.com/aws/aws-sdk-go-v2`
  1.51.2 (was 1.51.1), `github.com/aws/aws-sdk-go-v2/credentials` 1.22.3 (was 1.22.2), `service/ecr` 1.72.3 (was 1.72.2)
  and `service/s3` 1.119.3 (was 1.119.2), `github.com/aws/smithy-go` 1.32.1 (was 1.31.2) and
  `github.com/moby/moby/api` 1.57.1 (was 1.56.1; the integration tests only, now listed as the direct module it is).
  - `sigstore-go` checks the signature of the VM template catalog. The new version supports ECDSA P-384 keys, which the
    public Sigstore service may move to: a portal on the old version may then refuse the catalog.
    The two batches before this one held it, because it and `github.com/sigstore/rekor-tiles/v2` 2.4.11 raise the module
    minimum to `go 1.27.3`; this one takes both.
  - The four new indirect modules are under BSD or Apache-2.0 licences.
  Policy test module (`test/policy`, which Dependabot does not watch): `k8s.io/api`, `k8s.io/apimachinery` and
  `k8s.io/apiserver` 0.35.12 (were 0.35.10). They stay on 0.35, the Kubernetes 1.35 of the installer's sandbox cluster.
  Customer console (`web/client`) and operator console (`web/admin`), the same three in each: `lucide-react` 1.96.0 (was
  1.94.0), `oxlint` 1.99.0 (was 1.98.0) and `vite` 8.4.6 (was 8.4.4).
  - **`@vitejs/plugin-react` stays at 6.3.1.** npm refuses to resolve 6.4.0 beside the Babel 7 of the other build tools
    without `--legacy-peer-deps`, and its changes are options that the consoles do not use.
