## 2026-12-14: Platform lifecycle: compare first bindings for both stores

**What changed**
- `platformlife.boundStorePair` checks projected claims and volumes against separate PVC, CSI and PV
  creation results. It shares identity and retained-state checks with the Pending comparison, but requires
  a changed claim resource version, a Bound phase on both sides and the expected disk and topology.

**Why**
- Partial observations and reused volumes must not be mistaken for a first binding. A match cannot prove
  who supplied the records or which consumer has the disk. Both still require independent confirmation.

**Diagrams updated:** none (no new cluster calls, writer, provisioner or consumer).
