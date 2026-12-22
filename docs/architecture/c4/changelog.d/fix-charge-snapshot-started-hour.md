## 2026-12-22: PR #1126 ended server snapshots and protection reach the charge

**What changed**
- Billing rating path, behaviour change, no new element: a write of a server's row that ends a snapshot or its
  protection also writes a `SERVER_ADDON` row to `cloudResourceHistory` in the same transaction
  (`internal/cloud/server_addons.go`), and `GetArchivedBillingResources` gives it to the server provider for that one
  line. Writers of a server row (sync, refresh, rename) merge these add-ons under the row lock.

**Why**
- They live in the server's data, so removing one between two charges erased what it still owed (#1109).

**Diagrams updated:** c4-code.md (C4.4 table, the server create and bill sequence)
