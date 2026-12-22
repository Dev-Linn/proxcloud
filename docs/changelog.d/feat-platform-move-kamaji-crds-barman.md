### Added

- **A platform upgrade can move the charts `kamaji-crds` and `barman-cloud`** (`plugin-barman-cloud`) on the platform
  cluster (`thirdPartyMoves` in `internal/platformlife/plan.go`), under the rules of the other allow-listed
  third-party charts. Before, a BOM with a new version of either refused every upgrade. No pin changes here.
- **`kamaji` and `kamaji-crds` must have one version in a BOM**, with the CRDs in an earlier wave than the
  controller (`BOM.Validate`). Every BOM of an earlier release passes. The new CRDs are therefore in before the new
  controller starts.

### Changed

- **ArgoCD no longer prunes the Kamaji CRDs.** The Application `pc-platform-kamaji-crds` has prune off from the next
  apply or upgrade on: a CRD that a later chart stops rendering stays. Deleting the `TenantControlPlane` CRD would
  delete the control plane of every tenant cluster. Nothing restarts for it.
- **The upgrade plan says what the moves of `cnpg`, `barman-cloud`, `kamaji-crds` and `kamaji` restart.** A new
  CloudNativePG operator restarts every PostgreSQL and FerretDB database once; a new backup plugin restarts those
  with backups turned on. With more than one instance the replicas go first, then the primary restarts in place, with
  no switchover: the database takes no writes until the primary's pod is Ready.
- **A sanctioned values change can be nested** (`thirdPartyDeltas`): a test holds `resources.limits`,
  `resources.requests` and `telemetry.disabled` of `kamaji` for one pair of versions. The Kamaji chart's default
  limits (200m CPU, 100Mi memory) restart its controller in a loop once a tenant cluster exists (#1094); the change
  that pins the next Kamaji version sets the values.
