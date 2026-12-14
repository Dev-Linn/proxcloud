## 2026-12-14: Object store volume inventory signals

**What changed**
- The existing Kubernetes volume reader keeps a canonical claim operation UUID and the supported filesystem
  and reclaim policy for comparison. It records incompatible options as flags instead of copying their contents.

**Why**
- Dropping a selector, data source, owner or read-only flag could make a claim look like an ordinary new one.
  Inventory can be compared with separate receipts, but never proves ownership on its own.

**Diagrams updated:** none (same bounded reads, no new client, route or write).
