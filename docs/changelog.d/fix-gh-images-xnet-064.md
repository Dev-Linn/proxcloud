### Security

- **golang.org/x/net v0.64.0 in the source-built gh** (was v0.62.0; `deploy/security/gh/Dockerfile` and
  `deploy/templates/base/Dockerfile.controlled`). Fixes GO-2026-7051 (CVE-2026-97044) and GO-2026-7052 (CVE-2026-97047)
  in the copy of x/net these images build, as #867 did for the product. `go mod tidy` raises x/crypto v0.60.0, x/sys
  v0.50.0, x/term v0.48.0 and x/text v0.44.0 with it, and gh gains `golang.org/x/crypto/openpgp` v0.1.0-deprecated, split
  out of x/crypto. The images get the fix with their next build.
