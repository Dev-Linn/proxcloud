### Added

- **Access tokens for a container registry, and the token service that a registry asks** (`internal/cloud/registry`,
  `internal/platform/project/registry_tokens.go`). The first part of a registry of each project's own: `GET` and `POST
  /api/v1/project/{id}/registry/tokens` list and make tokens that pull, or pull and push, with an end or without one, and
  `DELETE /api/v1/project/{id}/registry/tokens/{tokenId}` revokes one. A
  token is shown once and stored as its SHA-256. For each pull and push the portal signs a pass of 5 minutes for exactly
  the repositories and rights of the login, so a new token works at once and a revoked one, or a member who left, is out
  after 5 minutes at most ([details](docs/auth.md#container-registry-logins)).
- **Nothing changes on a site that updates.** No release builds the registry itself yet: without one no token can be made
  and the token service, one more public path of the API, refuses every login. No setting, address, machine or Proxmox
  permission is needed.
