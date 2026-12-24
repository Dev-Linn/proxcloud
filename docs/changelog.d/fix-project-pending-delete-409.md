### Upgrade notes

- `POST /api/v1/project/{id}/billing/{billingProfileId}` and `PUT /api/v1/project/{id}/organization` answer
  `409 This project is being deleted` for a project that is scheduled for deletion, being deleted or deleted (#1246,
  `docs/api.md`). They answered `400` with other texts. A script that looks for that `400` or its text must look for
  the `409`.

### Fixed

- **A new billing profile or organization for a project that is being deleted is refused with `409`, as documented**
  (#1246, `internal/platform/project/status.go`). It was refused with `400`, while a rename or a member change of the
  same project got the `409`. The project was not changed before either.
