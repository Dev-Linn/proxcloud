## 2026-12-19: Platform lifecycle: optional stateful components rule

**What changed**
- `internal/platformlife` completes the A11 lifecycle rule: `BOM.For` selects optional components from the
  installation settings (`Spec.enabledFeatures`: shared sandbox, an enabled object store block with the services
  gateway); the `deleteData` approval on an installation save and on a run lets an operator turn an enabled store
  block off and delete the store Applications, volumes and records (never enabling or managing a store); the
  `capacity` row counts selected optional stateful components on the `system` group.
- No deployed component, trust boundary or flow of the shipped platform changed: the shipped BOM still declares
  no store component and no store is provisioned.

**Why**
- A stateful feature that holds tenant data must not be dropped silently by a save, an apply or a Remove; the
  operator confirms "delete the data" after a backup of their own, and the capacity row warns before pods land on
  a system machine.

**Diagrams updated:** none (no deployed component or relation changed)
