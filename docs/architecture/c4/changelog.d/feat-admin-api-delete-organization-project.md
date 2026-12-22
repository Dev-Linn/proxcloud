## 2026-12-22: Admin API delete of organizations and projects

**What changed**
- `adminapi` serves `DELETE /projects/{id}` (through `project.Service.DeleteNowIdempotent`, the deletion job's flag) and
  `DELETE /organizations/{id}` (through `org.Repo.DeleteOrganization`, which the operator console and the customer API
  now call too). The admin MCP toolset gains `delete_project` and `delete_organization`.
- `org.Repo.InOrganization` is the one way to write a row that names an organization: the existing advisory lock
  `org-members:<id>` plus an existence check in the write's transaction. Project creates and moves, member, invitation and
  role writes and the SSO writers go through it.
- `TeardownProject` gains the invitations leg (`projectinvite.Repo.DeleteForProject`, wired in `cmd/api`, a failure
  retries the pass) and removes four more kinds of per-project rows. The deletion job finishes `DELETED` projects whose
  document stayed, and keeps one that still has cloud resources on record.
- A project's organization is written by a move alone (`project.Repo.MoveIfStatus`, the console's project update). The
  customer's billing profile change (`project.Repo.ChangeBillingProfile`) and the console's update write only while the
  project is still in the organization of their read.

**Why**
- The Admin API answered `405` for both deletes, and the consoles' organization delete left invitations, roles and
  claimed domains behind. A check and a later write could also put a project or a domain into an organization deleted in
  between.

**Diagrams updated:** `c4-code.md`, sequence (c) (the invitations leg). Component rows in `c3-components.md` (Organization,
Public admin API, Teardown) and the invitation cleanup in `project-invite-outbox.md`. No container, store or external system
changes.
