## 2026-12-22: admin API delete design for organizations and projects (proposed)

**What changed**
- Docs only, no code: `docs/admin-api-delete-organization-project.md` proposes the
  `DELETE /admin-api/v1/projects/{id}` and `/organizations/{id}` semantics (preconditions,
  refusals, what billing and audit keep, MCP tools, UI, tests, lab drill). Status: Planned.

**Why**
- The Admin API answered `405` for both deletes while console and customer API each had
  their own partial path; one designed behaviour, unknown ids `404`.

**Diagrams updated:** none (index row added in `README.md`; routes are not yet in the C4
component tables).
