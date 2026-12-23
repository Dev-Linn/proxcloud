## 2026-12-23: a platform upgrade restarts no tenant database

**What changed:** in component "Platform BOM and renderers" the Application of `cnpg` gets
`ENABLE_INSTANCE_MANAGER_INPLACE_UPDATES` from chart cloudnative-pg 0.29.2 on; an apply of an older BOM renders as before.
The BOM keeps plugin-barman-cloud at 0.8.1, with no version to move from. In component "Platform runs"
`shortDatabaseStops` also sets `primaryUpdateMethod: switchover` on the customers' `Cluster` objects with several
instances, and asks again after the operator's wave when the operator was down before the upgrade. The installer's stages
40 and 50 give the operator the same setting. The type `Effect` (on `Upgrade`) is declared and not filled.

**Why:** a new operator created every database pod again, all at about the same time. Updated in place, PostgreSQL keeps
running. The plugin is a sidecar that in-place updates do not cover, so its move waits for a way to keep writes.

**Diagrams updated:** none (no deployed component or relation changed)
