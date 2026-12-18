## 2026-12-19: Customer MCP S3 access key tool

**What changed**
- The customer toolset adds `create_s3_key`, which dispatches through the existing `POST /api/v1/project/{id}/s3-keys`
  route (same `project:cloud_resource:api_access` gate, suspension check, name validation and audit). No new
  endpoint, service, data store or provider connection is introduced.
- `LIST_BACKUPS` on a server of a Proxmox provider without `config.backupStorage` answers an empty list, matching a
  managed database without a backup object store; the other backup actions keep their refusal.

**Why**
- A customer can create an app-scoped S3 access key without handing the agent the project's own credentials, and
  reads no error where there are no backups to list.

**Diagrams updated:** none (the in-process MCP to project REST path is unchanged).
