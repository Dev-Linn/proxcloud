### Changed

- **The build carries the BOM of `0.17.0`** (#1253, `deploy/platform/previous/0.17.0.yaml`, sha256
  `ed917a3afb03882b815365eef8705d04fc29388060b0b3b1af66afd7155a71c3`, the file of the tag byte for byte): a platform
  that `v0.17.0` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the file
  is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only. The branch and `PortalVersion` move to `0.17.1-dev`. Before the tag, on CI's images of the
  release commit, four platforms moved from `0.17.0-rc.1` to `0.17.0` and two from `0.16.1`, all to the end.
