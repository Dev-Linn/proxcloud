### Security

- **The policy test module builds with `golang.org/x/net` v0.64.0** (#996, `test/policy/go.mod`): CVE-2026-97044 and
  CVE-2026-97047 (HIGH) were reported in v0.62.0 by the filesystem scan of `release/v0.15`. `main` and the root module
  already use v0.64.0; the module is a test harness and is not shipped in an image.
