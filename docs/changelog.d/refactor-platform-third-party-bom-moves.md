### Changed

- **Platform BOM upgrades: allow-listed third-party chart moves** (`internal/platformlife/plan.go`).
  `thirdPartyMove` is now a table, `thirdPartyMoves`, of (cluster, component, chart) entries: cert-manager on
  both clusters, and on the platform cluster `cilium`, `cnpg` (chart `cloudnative-pg`), `kamaji`, `kamaji-etcd`
  and `proxmox-csi` (chart `proxmox-csi-plugin`). Each moves as class `chart` in its wave under the rules of a
  chart of the product (installed version in `upgradeFrom`; same version with another digest refused; every
  other component field unchanged), and only in a pair that changes no k3s, Kubernetes version or node image
  (the pair gate; a pair with such a row refuses each third-party row with its sentence). Every other
  third-party chart (`argocd`, `metallb`, `kamaji-crds`, `barman-cloud`, `rustfs`) stays refused. The refusal
  now names the allow-list. The tenant charts stay record only, as before.
- **A sanctioned per-pair values delta** (`thirdPartyDeltas`): a third-party move changes no values unless the
  table has a row for the pair (chart, installed and target version) and the value it allows, which the target
  BOM entry then carries; any other values change is still refused. No row is in yet; the release that pins
  Cilium 1.19 adds `upgradeCompatibility`.
- **The feature-add path opens for third-party operator charts**: a component marked `feature` of a chart on
  the allow-list is added to an installed platform as class `added`, rendered only for installations whose
  settings ask for its feature (`BOM.For`), as `sandbox` already is; one not on the allow-list, or without a
  feature, is still refused. The database operators' pin change adds the rule that marks them.
- **The read-and-render check is general**: `TestThirdPartyMoveRenders` (`upgrade_chart_test.go`) replaces
  `TestCertManagerMoveRenders`: every allowed third-party move must be a read in `thirdPartyReads` and renders
  the objects the release named (cert-manager's CRDs also at `v1`, served and stored). Plan goldens cover an
  allow-listed move, an allow-listed move next to k3s, and a refused chart. The previous-BOM walks take any
  allow-listed third-party row.

No BOM pin changes in this change: the pins come in later ones.
