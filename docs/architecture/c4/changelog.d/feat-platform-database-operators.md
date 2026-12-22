## 2026-12-22: a database engine's operator as an optional platform component

**What changed:** component "Platform installations" gains `databases.go` and the setting `spec.databases.engines`. The
BOM has one new optional component on the platform cluster, `mariadb-operator` (feature `db-mariadb`, node group
`dbaas`, namespace `mariadb-operator`, wave 4), rendered only for an installation that names `mariadb`. A run records
the engine in `status.databaseEngines` before it applies the operator and refuses a namespace or CRD it did not make;
`tenantGate` also waits for the operator once a run has finished installing it. The databases provider and its catalog are unchanged (PostgreSQL only).

**Why:** the database chart already has templates for more engines, and their operators had to be installed by hand.
As a BOM component an operator has the platform's pins, health gate and upgrade plan, and a site that does not ask for
the engine does not run it. Each later engine is one row in `databaseEngines`, one BOM component, its values and its
allow-list row.

**Diagrams updated:** none (the operator is an optional component inside the platform cluster; no container or relation
changed)
