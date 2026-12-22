## 2026-12-22: Sandbox create refuses a request that cannot fit with 409

**What changed**
- The Sandboxes component reads Nodes and Pods once before a create and refuses a sandbox whose GPU, CPU or memory
  request cannot fit any eligible sandbox node with 409 (`sandbox.ErrNoCapacity`), beside the existing GPU pool
  check (`internal/cloud/sandbox/capacity.go` `CheckCapacity`, called before a runtime pin is committed). The check is advisory: the scheduler stays the
  authority and a read failure falls back to the old Pending path. No new container, call, credential or route.

**Why**
- A create that could not fit was accepted and waited Pending until the startup budget answered 503 (#1042).

**Diagrams updated:** docs/architecture/c4/c3-components.md (Sandboxes row: CPU/memory fit check at create).
