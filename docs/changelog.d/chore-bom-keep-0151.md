### Changed

- **The build carries the BOM of `0.15.1`** (#965, `deploy/platform/previous/0.15.1.yaml`, sha256
  `a862301ba59aab15cb10851c23635e74a54ac30537226311b51dabde4f1be7c1`, the file of the tag byte for byte): a platform
  that `0.15.1` installed, or one moved to its BOM, is not refused (`bom_unsupported`) by a later build while the file
  is carried. Its pins are those of the branch, so from it the plan to a BOM with those pins has one change, the
  release, record only, whether or not a run built sandboxes: no `workload/sandbox` row, no seed part, no machine
  replaced. It pins tenant cluster chart 0.1.21 and sandbox chart 0.2.5, so a platform on it is taken `spec.sandbox`
  in both placements (`TestSandboxIsOffered`) and `spec.sandbox.functions` with placement `shared`
  (`TestFunctionsNeedTheChartThisBuildPins`). The branch moves to `0.15.2-dev` with the same pins. No move to that BOM
  and no apply on such a platform was run on a lab by this change.
- **The `v0.15.1` release notes name the lab round and a known issue found in it** (#965,
  `docs/releases/v0.15.1.md`, `docs/release-readiness.md`). They add what two labs verified on CI's images of `fb4498aa`
  (the portal upgrade from `v0.15.0`, new-tab sign-in, the operator console, the Admin API with a SigV4 key and a
  provider connection), what rests on CI alone, and #959: on an uncached server-paged list of the admin console the
  first click on **Next** shows page one again. The GitHub Release of `v0.15.1` keeps the notes of the tag. The section
  `0.15.1` of `CHANGELOG.md` is corrected in the next release pull request.
