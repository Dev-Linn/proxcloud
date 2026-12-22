## 2026-12-22: a platform upgrade moves the Kamaji CRDs and the backup plugin

**What changed:** no component, container or relation. Component "Platform installations": `thirdPartyMoves` gains
`kamaji-crds` and `barman-cloud` (`plugin-barman-cloud`) on the platform cluster, and `thirdPartyImpact` says per chart
what a move of `cnpg`, `barman-cloud`, `kamaji-crds` and `kamaji` restarts. Component "Platform BOM and renderers":
`BOM.Validate` holds `kamaji` and `kamaji-crds` to one version with the CRDs in the earlier wave, and `Applications`
renders `pc-platform-kamaji-crds` with ArgoCD prune off.

**Why:** Kamaji and its CRDs must move together and in that order, and a pruned `TenantControlPlane` CRD would delete
the control plane of every tenant cluster. The operator must read before confirming that a new CloudNativePG operator or
backup plugin restarts tenant databases.

**Diagrams updated:** none (no deployed component or relation changed)
