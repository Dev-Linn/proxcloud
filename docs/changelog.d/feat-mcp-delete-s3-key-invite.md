### Added

- **MCP: an agent can delete the S3 keys and the invitations it made** (#664, `internal/platform/mcp/tools_client.go`).
  `list_s3_keys` lists a project's additional S3 access keys with their ids and without their secrets, and
  `delete_s3_key` deletes one. `list_project_invites` and `delete_project_invite` do the same for pending invitations. Every
  resource an agent can create has a tool that removes it, except a database backup, which the API does not delete by hand.
- **`GET /api/v1/project/{id}/s3-keys?secrets=false`** answers the keys without `secretKey`
  (`internal/platform/project/cloud_bucket_settings.go`).
