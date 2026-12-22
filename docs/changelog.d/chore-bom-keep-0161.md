### Changed

- **The build carries the BOM of `0.16.1`** (#1165, `deploy/platform/previous/0.16.1.yaml`, sha256
  `588aa001b698d978330e0c34f400a9b11e5d8f25d363cf659dae8df445b16fd0`, the file of the tag byte for byte): a platform
  that `v0.16.1` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the file
  is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only. The branch and `PortalVersion` move to `0.16.2-dev`. The lab round before the tag, on CI's
  images of the release commit, passed, and a site then ran the published images
  and moved its platform from `0.16.0` to `0.16.1`.
