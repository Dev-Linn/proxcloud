### Added

- **A platform upgrade can move the chart `kamaji-crds`** on the platform cluster (`thirdPartyMoves` in
  `internal/platformlife/plan.go`), under the rules of the other allow-listed third-party charts. Before, a BOM with a
  new version of it refused every upgrade. `barman-cloud` (`plugin-barman-cloud`) is on the list too, and no release moves
  it yet. No pin changes here.
- **`kamaji` and `kamaji-crds` must have one version in a BOM**, with the CRDs in an earlier wave than the
  controller (`BOM.Validate`). Every BOM of an earlier release passes. The new CRDs are therefore in before the new
  controller starts.

### Changed

- **ArgoCD no longer prunes the Kamaji CRDs.** The Application `pc-platform-kamaji-crds` has prune off from the next
  apply or upgrade on: a CRD that a later chart stops rendering stays. Deleting the `TenantControlPlane` CRD would
  delete the control plane of every tenant cluster. Nothing restarts for it.
- **The upgrade plan says what the moves of `cnpg`, `barman-cloud`, `kamaji-crds` and `kamaji` restart.**
- **A sanctioned values change can be nested** (`thirdPartyDeltas`): a test holds `resources.limits`,
  `resources.requests` and `telemetry.disabled` of `kamaji` for one pair of versions. The Kamaji chart's default
  limits (200m CPU, 100Mi memory) restart its controller in a loop once a tenant cluster exists (#1094); the change
  that pins the next Kamaji version sets the values.
