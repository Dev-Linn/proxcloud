### Upgrade notes

- **Nothing changes in what anybody may do.** Roles, permissions, API tokens, sandbox keys and integrations work as before,
  and there is no setting and no data to change. A `403` keeps its status and its message; what is new is
  `errors.details`, which clients that do not know it ignore. A program that took a `401`, `403`, `404` or `500` for an answer
  while the database was away now gets a `503` in these places and can send the request again. The E2B SDKs do it by
  themselves a few times.

### Added

- **A refused request says which permission is missing.** The `403` for a missing permission names the permission, the
  project or organization, the caller's own role and the roles that can give another one, in `errors.details`, and both
  consoles show it, for a refused download too. Writing or giving a role with more than one's own is explained the same way.
  It never says who holds a role, and somebody who may not see a project learns nothing about it
  ([API reference](docs/api.md#a-missing-permission)).

### Fixed

- **A database that does not answer no longer looks like a missing right.** When a membership or a role could not be read, a
  project answered `404`, an action `403`, a sandbox API key `401` or `403`, an invitation said that its sender can no longer
  give the role, an operator was told that they are none, and the console hid everything the person may do. All of them now
  answer `503`, "Your access could not be checked right now. Try again in a moment.", and do nothing of what was asked.
- **The start page of the customer console no longer offers a member to create an organization when theirs could not be
  loaded.** It says so and offers to try again. The Projects, Audit log and Single sign-on pages say it as well.
- **An `ADMIN` can no longer change or delete a custom role above their own in the moment its definition cannot be read.**
  The rule was skipped then; now the answer is the same `503`.
