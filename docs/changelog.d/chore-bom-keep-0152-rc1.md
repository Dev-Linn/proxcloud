### Changed

- **The build carries the BOM of `0.15.2-rc.1`** (#990, `deploy/platform/previous/0.15.2-rc.1.yaml`, sha256
  `926d9008c259195060cc269ec3b8f5fcb4fec31d583058094397573fec0a3e5f`, the file of the tag byte for byte): a platform
  that `0.15.2-rc.1` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the
  file is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only. The branch moves back to `0.15.2-dev` with the same pins. No move to or from that BOM ran on a
  lab.
