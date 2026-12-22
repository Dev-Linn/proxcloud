# Organizations

Manage organizations and their memberships. Base path: `/admin-api/v1/organizations`.

## The organization object

| Field | Type | Description |
|---|---|---|
| `id` | string | Organization id. |
| `name` | string | Display name. |
| `description` | string | Description (omitted when empty). |
| `billing_profile_id` | string | Attached billing profile (omitted when none). |
| `members` | array | Members, always present. Each entry is a member object (below). |
| `created_at` | string (RFC 3339) | Creation timestamp. |
| `updated_at` | string (RFC 3339) | Last update timestamp. |

### The member object

| Field | Type | Description |
|---|---|---|
| `sub` | string | The member's subject identifier. |
| `first_name` | string | Resolved from the user record (omitted when unknown). |
| `last_name` | string | Resolved from the user record (omitted when unknown). |
| `email` | string | Resolved from the user record (omitted when unknown). |
| `role` | string | Membership role, e.g. `OWNER`. |

## GET /admin-api/v1/organizations

Lists organizations, paginated.

| Parameter | Type | Required | Description |
|---|---|---|---|
| `name` | string | no | Exact name match. |
| `member_sub` | string | no | Only organizations the given `sub` belongs to. |
| `billing_profile_id` | string | no | Only organizations with this billing profile. |
| `limit` | integer | no | Page size (default 50, max 500). |
| `marker` | string | no | Keyset cursor. |

```bash
curl --aws-sigv4 "aws:amz:us-east-1:execute-api" \
  --user "pk<access-key-id>:sk<secret-key>" \
  "https://<host>/admin-api/v1/organizations?limit=10"
```

Response `200`:

```json
{
  "data": [
    {
      "id": "665f2a1bb8d34a0012340001",
      "name": "Acme Corp",
      "description": "Primary tenant",
      "billing_profile_id": "665f2a1bb8d34a0012340002",
      "members": [
        {
          "sub": "user-9c4d1a2b3e4f5a6b7c8d9e0f1a2b3c4d",
          "first_name": "Jane",
          "last_name": "Doe",
          "email": "jane@example.com",
          "role": "OWNER"
        }
      ],
      "created_at": "2026-06-01T09:30:00Z",
      "updated_at": "2026-06-15T12:00:00Z"
    }
  ]
}
```

## GET /admin-api/v1/organizations/{id}

Fetches one organization. Response `200`: `{ "data": { ...organization } }`.

Errors: `404 NOT_FOUND`.

## POST /admin-api/v1/organizations

Creates an organization.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | Display name. |
| `description` | string | no | Description. |
| `owner_sub` | string | no | If set, must resolve to an existing user; that user is added as `OWNER`. |
| `billing_profile_id` | string | no | If set, must name an existing billing profile; that profile is attached. |

Response `200`: `{ "data": { ...organization } }`.

Errors:

| Status | Condition |
|---|---|
| `400 BAD_REQUEST` | Malformed body; `name is required` — `name` missing, empty or only spaces; `The billing profile could not be read. Send the request again.`: the billing profile check failed. |
| `404 NOT_FOUND` | `User not found` — `owner_sub` doesn't resolve to a user; `Billing profile not found` — `billing_profile_id` names no billing profile. |

A refused create stores nothing.

## PUT /admin-api/v1/organizations/{id}

Updates an organization. **Partial update:** only fields present in the body overwrite; omitted fields keep their current value.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | no | New name. |
| `description` | string | no | New description. |
| `billing_profile_id` | string | no | New billing profile id. |

A new `billing_profile_id` moves every project of the organization that has no billing profile of its own. Each is settled on both profiles, as a project move is: the profile left is charged up to the change, and the profile joined starts billing from it. When the new profile is not active yet (`NEW` or `SUSPENDED`), or the field is empty, a project that holds anything billable refuses the change (`409`), and an `ENABLED` project that holds nothing is disabled.

Response `200`: `{ "data": { ...organization } }`.

Errors: `404 NOT_FOUND` (also `Billing profile not found` when `billing_profile_id` names no billing profile), `400 BAD_REQUEST` (also `name is required` when `name` is sent empty or only spaces, and `The billing profile could not be read. Send the request again.` when the billing profile check failed), `409 CONFLICT` (a project would go unbilled; the message names it), `503 SERVICE_UNAVAILABLE` (a provider of a project cannot say what the project runs there).

## DELETE /admin-api/v1/organizations/{id}

Deletes an organization that has no projects and no single sign-on, with its memberships, pending invitations and custom roles. The users stay, and so do the billing profile, its bills, cards, credits and transactions, promotion redemptions and audit events. It cannot be undone.

Response `204` with an empty body.

Errors:

| Status | Condition |
|---|---|
| `400 BAD_REQUEST` | `The organization could not be deleted. Send the request again.`: the database part failed; nothing was changed. |
| `404 NOT_FOUND` | Organization not found. A repeat after a delete answers this too. |
| `409 ORGANIZATION_HAS_PROJECTS` | `Organization still has N project(s). Delete them first.` Any project counts, one being deleted too. Delete each with `DELETE /admin-api/v1/projects/{id}` and wait until its `GET` answers `404`. |
| `409 ORGANIZATION_HAS_SSO` | `Remove the organization's SSO configuration and domains first.` It has a configured identity provider or a domain claim, pending or verified. An owner removes both on the organization's SSO page; an operator can release a verified domain in the console. An SSO page that was only opened, with nothing configured, does not count. |

A refusal changes nothing.

## GET /admin-api/v1/organizations/{id}/members

Lists members. **Note:** this endpoint returns a bare JSON array, not the `data` envelope.

Response `200`:

```json
[
  {
    "sub": "user-9c4d1a2b3e4f5a6b7c8d9e0f1a2b3c4d",
    "first_name": "Jane",
    "last_name": "Doe",
    "email": "jane@example.com",
    "role": "OWNER"
  }
]
```

Errors: `404 NOT_FOUND` when the organization doesn't exist.

## POST /admin-api/v1/organizations/{id}/members

Adds a member.

| Field | Type | Required | Description |
|---|---|---|---|
| `sub` | string | yes | Must resolve to an existing user. |
| `role` | string | yes | Role to grant: `OWNER`, `ADMIN`, `MEMBER`, or the name of a custom role of this organization. |

Response `201`: `{ "data": { ...member } }`.

Errors:

| Status | Condition |
|---|---|
| `400 BAD_REQUEST` | `role is required`; `No role named '<role>' in this organization`; `The role could not be checked. Send the request again.`: the role check failed. |
| `404 NOT_FOUND` | Organization not found, or `User not found`. |
| `409 CONFLICT` | `User is already a member of this organization` |

## DELETE /admin-api/v1/organizations/{id}/members/{sub}

Removes a member. Response `204` with an empty body.

Errors:

| Status | Condition |
|---|---|
| `404 NOT_FOUND` | Organization not found, or `Member not found`. |
| `409 CONFLICT` | `Cannot remove the last owner` |

## PUT /admin-api/v1/organizations/{id}/members/{sub}/role

Changes a member's role.

| Field | Type | Required | Description |
|---|---|---|---|
| `role` | string | yes | The new role: `OWNER`, `ADMIN`, `MEMBER`, or the name of a custom role of this organization. |

Response `200`: `{ "data": { ...member } }` with the updated `role`.

Errors:

| Status | Condition |
|---|---|
| `400 BAD_REQUEST` | `role is required`; `No role named '<role>' in this organization`; `The role could not be checked. Send the request again.`: the role check failed. |
| `404 NOT_FOUND` | Organization not found, or `Member not found`. |
| `409 CONFLICT` | `Cannot change role of the last owner` — demoting the only `OWNER`. |
