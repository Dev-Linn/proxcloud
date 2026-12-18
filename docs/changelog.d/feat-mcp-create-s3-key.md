### Added

- **Customer MCP: `create_s3_key`** creates an additional S3 access key for a project through
  `POST /api/v1/project/{id}/s3-keys`. It requires `project:cloud_resource:api_access` (project API access), the
  same gate the console's S3 access keys page uses, and the project's suspension, name validation (`name`: 3–32
  lowercase letters, digits and hyphens, starting and ending with a letter or digit) and audit apply as on the
  route. The answer is the new key `{id, name, rgwUid, accessKey, secretKey, createdAt}`; the secret key is
  returned once, lands in the agent's conversation, and no MCP tool lists keys or returns a secret again. An
  optional `serviceId` (from `list_project_services`) picks the attached object store when there is more than one.

### Fixed

- **`list_backups` on a server of a Proxmox provider without `backupStorage`** answers an empty list instead of
  `409 This provider has no backup storage configured`, the same answer a managed database without a backup store
  gives. `CREATE_BACKUP`, `RESTORE_BACKUP` and `DELETE_BACKUP` keep their `409`.
