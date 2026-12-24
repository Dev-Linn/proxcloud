## 2026-12-24: a platform run raises the memory limit of two Cluster API providers

**What changed**
- In component "Platform runs", `internal/platformlife/capmox.go` (`providerRoom`) sets the memory limit of the Deployments
  `capmox-system/capmox-controller-manager` (seed and platform cluster) and `kamaji-system/capi-kamaji-controller-manager`
  (platform cluster) to 512Mi in stages 7 and 9, when it is lower. The installer does it in stage 50.

**Why**
- #1094: both providers keep every Secret of their cluster in memory, and upstream's manifests limit them to 128Mi. The
  limits are in the manifests of the clusterctl image, which are applied once, so neither a chart nor a BOM value reaches an
  installed platform.

**Diagrams updated:** none; `c2-containers.md` (text on `capmox.yml`).
