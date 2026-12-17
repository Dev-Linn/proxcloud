### Changed

- **The build carries the BOM of `0.15.3-rc.1`** (#1008, `deploy/platform/previous/0.15.3-rc.1.yaml`, sha256
  `991d6d62b908a3f98ee62739b7dbbbcfdc12298c41dc8e3880b29c7f20ee77b9`, the file of the tag byte for byte): a platform
  that `0.15.3-rc.1` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the
  file is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only. The branch moves back to `0.15.3-dev` with the same pins. No move to or from that BOM ran on a
  lab.
