### Changed

- **Template updates: the VM lines come from a table of OS families** (`internal/templateupdates/family.go`). The
  families `ubuntu`, `debian` and `cachyos` each own their slug grammar, the os-release the smoke test expects
  (CachyOS: rolling, `BUILD_ID=rolling` and no `VERSION_ID`), the login user, whether a Kubernetes node image exists
  (Ubuntu server slugs only), the provenance URL hosts and the template's hardware caps. The discovered packages and
  the OSes the artifact contract accepts are the built-in lines of that table, the same list as before; a template
  still gets 2 vCPU and 2048 MiB. Tags parse for any slug of a known family, so job payloads decode without the
  list; the contract still accepts the built-in OSes only. No behaviour changes for the existing lines.
- **Release tags check the portal version** (`.github/scripts/release_policy.py line`): the new constant
  `templateupdates.PortalVersion` (`0.15.2-dev` on `release/v0.15`, `0.16.0-dev` on `main`, always the next patch of
  the branch with `-dev`) must have the tag's `X.Y.Z` core, or the tag's runs refuse it
  ([docs/ci-release.md](docs/ci-release.md#the-release-procedure-on-a-release-branch)).
