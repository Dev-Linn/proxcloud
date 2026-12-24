### Changed

- **The build carries the BOM of `0.17.0-rc.1`** (#1241, `deploy/platform/previous/0.17.0-rc.1.yaml`, sha256
  `17fd72bdf17a341ffc1ad94b0ef4092d338ef633b31fb987a0898d3cbeea10ad`, the file of the candidate byte for byte): a
  platform that `v0.17.0-rc.1` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build
  while the file is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one
  change, the release, record only. The branch's BOM moves back to `0.17.0-dev`; `PortalVersion` stays there.
