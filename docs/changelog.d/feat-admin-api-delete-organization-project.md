### Upgrade notes

- **Projects left `DELETED` by an earlier release are removed on the first run of the deletion job**, unless the platform
  still has cloud resources on record for them: those stay `DELETED` and the job logs `project_deletion_incomplete` at
  each run. Delete such a project again with `DELETE /admin-api/v1/projects/{id}` to retry its teardown.
- **A project that is scheduled for deletion or being deleted now refuses changes** (`409 This project is being
  deleted`): its name, members, organization, billing profile, quotas and networks, and new invitations. Cancel a
  scheduled deletion to change the project.
- **An organization with single sign-on configured, or with a domain claim, can no longer be deleted** in the operator or
  the customer console: remove both first. Before, the domain stayed claimed by an organization that was gone, and no
  other organization could verify it.

### Added

- **Admin API: `DELETE /admin-api/v1/projects/{id}` and `DELETE /admin-api/v1/organizations/{id}`.** The project delete
  answers `202` and hands the project to the deletion job, like the console's Delete now; a repeat is the same `202`,
  and `409 PROJECT_DELETION_UNAVAILABLE` says that the job does not run on this installation. The organization delete
  answers `204` and refuses with `409 ORGANIZATION_HAS_PROJECTS` or `409 ORGANIZATION_HAS_SSO`. Both answer `404` for an
  unknown id and write one audit event. The admin MCP tools `delete_project` and `delete_organization` call them. See
  #1046.
- **Operator console: the projects list can cancel a scheduled deletion.**

### Fixed

- **Deleting an organization leaves nothing behind.** Its pending invitations and custom roles go with its members, on
  every surface, in one transaction. A project, member, role, invitation or SSO row that is written at the same moment
  is refused with `404` instead of pointing at an organization that is gone.
- **A project's deletion also removes its invitations** and cancels their queued mail, whose text holds a join link, and
  the rows kept for its servers' outbound filters, sandbox abuse checks, DNS ownership proofs and `Idempotency-Key`s.
- **A project whose record could not be removed after its teardown no longer stays `DELETED` for good**, blocking its
  organization: the next run of the job removes it.
- **A rename, member change or billing profile change sent while a project was moved could put the project back into the
  organization it came from.** Only a move writes the project's organization now, and a billing profile change or an
  operator's project update that crosses a move is refused with `409 The project changed meanwhile. Try again`.
- **The sandbox abuse check starts its observation windows again after it could not read a cluster's telemetry**, as it
  was meant to: the delete of the earlier windows matched nothing.
