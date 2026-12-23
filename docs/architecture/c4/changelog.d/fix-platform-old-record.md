## 2026-12-23: an apply with an old record writes no chart

**What changed:** no container or relation. In component "Platform runs" stages 6, 7 and 9 first compare the chart versions
of the installation's live Applications on the seed with the run's BOM (`olderThanLive`), and end with `record_outdated`
when one that runs is newer. An upgrade run also compares the live
MachineDeployments (those of a separate sandbox cluster too, on the platform cluster) and the control plane with the settings in stages 1, 7 and 9, and ends with `unexpected_rollout` before it takes a
serving machine away (`takesAway`). In component "Platform installations" the plan route makes the same read (`Plan.NeedRecord`).

**Why:** the portal database is the only record of the platform's release. Restored from before an upgrade it named the
old BOM, and an ordinary apply put every chart back, the tenants' etcd included. What runs on the seed is the better
witness, and the upgrade to the build's own BOM is the repair.

**Diagrams updated:** none (no deployed component or relation changed)
