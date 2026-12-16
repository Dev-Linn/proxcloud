### Changed

- **The build carries the BOM of `0.15.2`** (#993, `deploy/platform/previous/0.15.2.yaml`, sha256
  `0dc27420fe01bb3ff2b60ae013f5dc45d6e098520b5427afcf252334ec42f75d`, the file of the tag byte for byte): a platform
  that `0.15.2` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the file
  is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only. The branch moves to `0.15.3-dev` with the same pins, and `templateupdates.PortalVersion` to
  `0.15.3-dev`. No move to or from that BOM ran on a lab.
