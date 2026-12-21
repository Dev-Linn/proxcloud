### Changed

- **The build carries the BOM of `0.16.0-rc.1`** (#1076, `deploy/platform/previous/0.16.0-rc.1.yaml`, sha256
  `44a6b31680d4fe1da038dde09f009e180935c31de23d854720d221242c232062`, the file of the tag byte for byte): a platform
  that `0.16.0-rc.1` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the
  file is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only. The branch moves back to `0.16.0-dev` with the same pins. No move to or from that BOM ran on a
  lab.
