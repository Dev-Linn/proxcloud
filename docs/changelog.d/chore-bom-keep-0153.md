### Changed

- **The build carries the BOM of `0.15.3`** (#1010, `deploy/platform/previous/0.15.3.yaml`, sha256
  `900610710ac97a376d96c0f0d3075d36a27c419daf8718840d2b86cc18a04c91`, the file of the tag byte for byte): a platform
  that `0.15.3` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the file
  is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only. The branch moves to `0.15.4-dev` with the same pins, and `templateupdates.PortalVersion` to
  `0.15.4-dev`. No move to or from that BOM ran on a lab.
