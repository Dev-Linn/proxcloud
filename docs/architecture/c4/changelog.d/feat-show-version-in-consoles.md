## 2026-12-22: Both consoles show the version of the portal

**What changed**
- `internal/version` holds the version of the running API build. The image build stamps it with the release tag or the
  commit; a build without a stamp says `X.Y.Z-dev`.
- `GET /admin/me` answers it to operators, and `GET /init/{projectId}` to customers unless
  `platformConfiguration.branding.showVersion` is false. Both consoles show it at the foot of the sidebar.

**Why**
- Nobody could read from the portal which release runs: every image, a release's too, only knew `X.Y.Z-dev`.
- The version is in answers that need a sign-in. The public platform configuration and the consoles' static files do
  not carry it.

**Diagrams updated:** c3-components.md (Platform config row).
