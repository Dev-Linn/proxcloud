## 2026-12-25: the portal reads, empties and bills the container registry

**What changed**
- New component "Container registry, repositories and usage": `internal/platform/project/registry.go` (the project's routes,
  the usage, the project's deletion) and the job `registryUsage`.
- New relation from the portal to the container registry, over its public host, with passes that the portal signs for itself.
- New row type `REGISTRY` in `cloudResource`: what a project has stored, for the page and the bill, with the changes of the
  last 7 days for the hours a charge runs late for or missed (`past`).
- A billing resource that is eligible and sets `skipInterval` has the time that rates to nothing written off
  (`pricing.updateBillItems`). The registry's row is the one that does.
- New table `registry_cleanups`: deletes that the registry failed on, which the job finishes.

**Why**
- The registry counts bytes per project and knows nothing of members, functions or prices. The portal does, so it decides who
  may read or delete, keeps what a function needs, and makes the bill from one measured number.

**Diagrams updated:** c2-containers.md (section C2e, trust boundaries), c3-components.md (component table), c4-code.md (`Engine.At`,
`ChargeResource`).
