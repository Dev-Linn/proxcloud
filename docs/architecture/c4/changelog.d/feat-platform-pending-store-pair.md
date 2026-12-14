## 2026-12-14: Platform lifecycle: compare pending store claims

**What changed**
- `platformlife.pendingStorePair` compares projected Kubernetes inventory with two independent creation
  acknowledgements from one operation. The tenant and internal roles come from the validated BOM.

**Why**
- A name alone cannot distinguish a new claim from a replacement. The check requires the original UID and
  resource version, the expected claim settings and no conflicting volume. It neither establishes ownership
  nor allows a caller to retry a creation or attach a disk.

**Diagrams updated:** none (local comparison only; no runtime caller or new cluster operation).
