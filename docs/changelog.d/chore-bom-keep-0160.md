### Changed

- **The build carries the BOM of `0.16.0`** (#1100, `deploy/platform/previous/0.16.0.yaml`, sha256
  `035d9a234e1e8c66e283a393ad95c4282bd011832bcb8f8255bbcb45adda1fa0`, the file of the tag byte for byte): a platform
  that `v0.16.0` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the file
  is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only. The branch and `PortalVersion` move to `0.16.1-dev`. On 2026-12-22, before the tag, a lab moved
  a platform from `0.16.0-rc.1` to `0.16.0` on CI's images of the release commit.

### Security

- **The notes of `v0.16.0` name the known issues of its pins** (#1100): Keycloak 26.8.2 (CVE-2026-127227), RustFS 1.0.7
  (GHSA-5w3q-7xwp-p66h and GHSA-f2x7-m8gh-p9q7), the optional tenant add-on NGINX Gateway Fabric 2.8.1, tenant clusters
  on Kubernetes versions without the fixes of CVE-2026-124275 and CVE-2026-126533, and the bundled `keycloakx` chart's
  default Keycloak 26.6.2 (CVE-2026-18963). `docs/managed-object-storage.md` no longer says that no advisory affects
  the pinned RustFS. No pin moves.
