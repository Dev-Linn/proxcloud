## 2026-12-14: Platform lifecycle: S3 gateway declarations

**What changed**
- `platformlife.BOM.Validate` checks the identity, placement, pin and wave of the optional services gateway.
  The S3 route takes both store namespaces from their named components, not from static gateway values.
- `BOM.For` leaves the gateway out while no service selects it. No chart is pinned or installed by this change.

**Why**
- The internal store may appear first in the BOM. A gateway cannot infer its tenant backend from list order or
  its own namespace, and an installation without the stores must not acquire a gateway by default.

**Diagrams updated:** none (declaration checks only, no runtime integration or new external call).
