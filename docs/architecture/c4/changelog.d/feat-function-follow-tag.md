## 2026-12-12: Functions: plan image changes from a followed tag

**What changed**
- `internal/cloud/function/follow.go` keeps the opt-in tag and pause state outside the immutable deployment snapshot.
  `TagSync` checks the registry and tag before calling an injected digest resolver. Its only proposed change is a
  digest-pinned image. The resolver has a test double only; no scheduler, registry call or opt-in route is enabled.
- The project handler reads the preference from the function record, not from deployment history. Adopting a
  rollback pauses an existing preference in the same transaction as the serving snapshot and billing row.
- The internal handoff to the deployment path checks the selection and serving records again under the function
  lock after taking the quota lock. No registry lookup happens in this transaction. Only tests call the handoff.

**Why**
- A failed read cannot replace a serving image. Comparing the deployed pin before the runtime's platform digest
  avoids repeated proposals for a multi-platform image. Pausing on rollback keeps the tag from undoing that choice.

**Diagrams updated:** none (existing function records and deployment flow; no new component or external call).
