### Changed

- **The build carries the BOM of `0.17.1`** (#1321, `deploy/platform/previous/0.17.1.yaml`, sha256
  `2ba5c1745d4a7d2fa993987d8a83cc1f158b6d0de19987fd62edafd87bb12421`, the file of the tag byte for byte): a platform
  that `v0.17.1` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the file
  is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only. The branch and `PortalVersion` move to `0.17.2-dev`. Before the tag, on CI's images of the
  release commit, one site moved its portal and then its platform from `0.17.0` to `0.17.1` under load, to the end.
