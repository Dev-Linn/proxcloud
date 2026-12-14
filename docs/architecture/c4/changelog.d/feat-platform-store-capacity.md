## 2026-12-14: Capacity of a proposed object storage pair

**What changed**
- `platformlife.checkStoreCapacity` evaluates supplied storage definitions and per-node measurements for
  the system group. It distinguishes a shortage from missing or inconsistent observations and refuses
  recorded stores, which need a separate growth and ownership check.

**Why**
- Both data claims can land on one node. Summing the available space of two local stores, or two views of
  the same shared pool, can admit a pair that does not fit.

**Diagrams updated:** none (pure calculation, no live reader or change to the installation flow).
