## 2026-12-12: Functions: plan image changes from a followed tag

**What changed**
- `internal/cloud/function/follow.go` keeps the opt-in tag and pause state outside the immutable deployment snapshot.
  `TagSync` checks the registry and tag before calling an injected digest resolver. Its only proposed change is a
  digest-pinned image. The resolver has a test double only; the portal and cluster flows are unchanged.

**Why**
- A failed read cannot replace a serving image. Comparing the deployed pin before the runtime's platform digest
  avoids repeated proposals for a multi-platform image. Pausing on rollback keeps the tag from undoing that choice.

**Diagrams updated:** none (no runtime integration, new external call or trust boundary).
