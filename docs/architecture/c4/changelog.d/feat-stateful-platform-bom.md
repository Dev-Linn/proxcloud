## 2026-12-12: Platform lifecycle: optional stateful object storage declarations

**What changed**
- `platformlife.BOM.Validate` accepts `objectstore` as one feature with two workload Applications, `objectstore`
  and `objectstore-internal`. Both require the same mirrored RustFS chart pin, distinct namespaces, group `system`
  and `stateful: true`. The Argo CD renderer keeps pruning off for stateful Applications.
- `BOM.For` selects components per feature. Shared sandboxes still select only `sandbox`. No installation setting
  enables the stores, and the shipped BOM and upgrade rules are unchanged.

**Why**
- Tenant objects and platform backups need separate stores. The platform records volume ownership by namespace.
  A single feature keeps the pair together without making either an implicit part of a sandbox installation.

**Diagrams updated:** none (no deployed component or relation changed)
