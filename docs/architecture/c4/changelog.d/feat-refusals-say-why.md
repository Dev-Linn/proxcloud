## 2026-12-25: one decision about access to an organization or a project

**What changed:**

- Component "RBAC": `rbac.Decide` (`internal/platform/rbac/decide.go`) answers whether a person sees an organization or a
  project and whether they may do something there. `org.Policy`, `project.Policy` and `project.Service.CanAccess` only read
  the facts and ask it. `rbac.Refusal` is the `errors.details` of the 403.
- The checks return an error next to their yes or no. A membership, role, account or project that cannot be read is a 503
  (`httpx.AccessUnchecked`) in the customer API, the E2B API, the event stream and the operator console's gate, and
  `sso_unavailable` in the SSO rules.

**Why:** the rules stood in three functions, and each took a failed read for "no", so an answer to "why was I refused"
could be wrong and a member could look like somebody who left. With one pure function every rule is tested on every role
and every permission, against the code it replaces.

**Diagrams updated:** none (docs/architecture/c4/c3-components.md, row "RBAC")
