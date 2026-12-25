# Bills

Read-only access to billing-cycle bills. Base path: `/admin-api/v1/bills`.

## The bill object

| Field | Type | Description |
|---|---|---|
| `id` | string | Bill id. |
| `status` | string | Bill status: `OPEN` (not sent yet: the current cycle's bill, or a past one whose profile is set to skip sending), `SENT` (sent to the customer, not fully paid) or `PAID`. |
| `currency` | string | Invoice currency. |
| `billing_profile_id` | string | The billed profile. |
| `items` | array | Always present. Line items (below). Empty on list responses unless `include_items=true`. |
| `start_date` | string (RFC 3339) | Billing cycle start. |
| `end_date` | string (RFC 3339) | Billing cycle end. |
| `created_at` | string (RFC 3339) | Creation timestamp. |
| `updated_at` | string (RFC 3339) | Last update timestamp. |

### The bill item object

| Field | Type | Description |
|---|---|---|
| `name` | string | Item display name. |
| `resource_id` | string | The billed resource. |
| `project_id` | string | The project the resource belongs to. |
| `resource_type` | string | The billing resource type, in lower case: `instance`, `instance_traffic`, `volume`, `floating_ip`, `image`, `kubernetes_cluster`, `database_cluster`, `bucket`, `share`, `server_protection`, `server_snapshot`, `sandbox`, `sandbox_snapshot`, `function` or `registry` (see [Resource types](/docs/platform-admin/billing/resource-types)). |
| `attributes` | object | The resource's attribute values at the last charge that billed the item (omitted when empty). |
| `currency` | string | Item currency. |
| `amount` | number | Net amount. Not rounded while the bill is `OPEN`, rounded to 2 decimals once it is sent. |
| `created_at` | string (RFC 3339) | Item creation timestamp. |
| `updated_at` | string (RFC 3339) | Item update timestamp. |

A sent bill can carry one `sandbox` item per project with no `resource_id`, `attributes`, `created_at` or `updated_at`: it stands for that project's sandbox items that each round to zero.

## GET /admin-api/v1/bills

Lists bills, paginated. Line items are **excluded** by default (`items` comes back as `[]`) to keep responses small.

| Parameter | Type | Required | Description |
|---|---|---|---|
| `billing_profile_id` | string | no | Filter by billed profile. |
| `status` | string | no | Exact, case-sensitive match on `OPEN`, `SENT` or `PAID`. Any other value is not refused: it matches no bill and the answer is `200` with an empty `data`. |
| `start_date` | string | no | RFC 3339 timestamp; only bills whose cycle starts at or after this instant. Invalid value → `400` `Invalid start_date`. |
| `end_date` | string | no | RFC 3339 timestamp; only bills whose cycle ends at or before this instant. Invalid value → `400` `Invalid end_date`. |
| `include_items` | boolean | no | `true` (exactly) to include line items in list results; any other value, or none, leaves them out. |
| `limit` | integer | no | Page size (default 50, max 500). |
| `marker` | string | no | Keyset cursor. |

```bash
curl --aws-sigv4 "aws:amz:us-east-1:execute-api" \
  --user "pk<access-key-id>:sk<secret-key>" \
  "https://<host>/admin-api/v1/bills?billing_profile_id=665f2a1bb8d34a0012340002&include_items=true"
```

Response `200`:

```json
{
  "data": [
    {
      "id": "665f4d2eb8d34a0012340020",
      "status": "SENT",
      "currency": "EUR",
      "billing_profile_id": "665f2a1bb8d34a0012340002",
      "items": [
        {
          "name": "web-1-scsi1",
          "resource_id": "665f4d2eb8d34a0012340021",
          "project_id": "665f3b0cb8d34a0012340010",
          "resource_type": "volume",
          "attributes": {
            "availability_zone": "node-1",
            "bootable": false,
            "createdAt": "2026-05-20T09:30:00Z",
            "display_name": "web-1-scsi1",
            "profile": "standard",
            "region": "region-1",
            "service_id": "665f1c2ab8d34a0012340003",
            "size": 20,
            "status": "in-use",
            "storage_class": "ssd",
            "type": "standard"
          },
          "currency": "EUR",
          "amount": 12.4,
          "created_at": "2026-06-01T00:01:00Z",
          "updated_at": "2026-07-01T00:00:00Z"
        }
      ],
      "start_date": "2026-06-01T00:00:00Z",
      "end_date": "2026-07-01T00:00:00Z",
      "created_at": "2026-06-01T00:00:05Z",
      "updated_at": "2026-07-01T00:00:12Z"
    }
  ]
}
```

## GET /admin-api/v1/bills/{id}

Fetches one bill. Line items are always included.

Response `200`: `{ "data": { ...bill } }`.

Errors: `404 NOT_FOUND`.
