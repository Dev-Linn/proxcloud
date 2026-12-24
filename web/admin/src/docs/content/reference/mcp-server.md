# MCP Server

ProxCloud bundles a [Model Context Protocol](https://modelcontextprotocol.io) server, so AI agents — Claude Code, Claude Desktop, or any MCP-capable client — can drive the platform through curated tools rather than raw HTTP.

- **Endpoint:** `https://<api-host>/mcp` (Streamable HTTP, stateless — safe behind multiple API replicas). `<api-host>` is the API's hostname, never a console's: a console answers `404` for `/mcp`.
- **Toolsets:** the tools you're offered depend on who you are. Operators (an admin-realm sign-in or an Admin API key) get the **admin toolset**: users, organizations, projects, billing, pricing and provider configuration. Customers (a portal sign-in or a personal access token) get the **client toolset**: their own projects, cloud resources and billing.

Every tool call runs against the very same REST endpoints documented in this reference — same permissions, same validation, same suspension and quota checks, same audit trail. MCP opens no privileged side door.

## Authentication

### 1. OAuth sign-in (interactive)

Add the server with no credentials and let your MCP client run the standard OAuth flow:

```bash
claude mcp add --transport http proxcloud https://<api-host>/mcp
```

On first use the server replies `401` with an RFC 9728 resource-metadata document naming one authorization server: the customer realm of the ProxCloud identity provider (Keycloak). Your MCP client discovers it, opens a browser window and returns to a local port with an authorization code (PKCE). Only a request without a credential gets this pointer. A key or token the server refuses gets `401` with the reason in the answer's body: a client that sends a key and runs no sign-in of its own shows that reason; a client that runs the OAuth sign-in still finds the metadata at the well-known URLs and may start it.

The MCP client needs an OAuth client in that realm:

- **`proxcloud-mcp`**, ready in the customer realm on an install whose realm job runs (the chart's `keycloakConfigCli`, the Docker Compose install): a public client (no secret), PKCE (S256) required, the standard flow only (no password grant), and redirects only to the machine that runs the agent (`http://127.0.0.1/*` and `http://localhost/*`, any port). Give `proxcloud-mcp` to your MCP client as its OAuth client id, if it asks for one. Its tokens carry the audience `proxcloud-mcp`, which says that they were issued for this server ([Only tokens issued for this server](#only-tokens-issued-for-this-server)).
- A client that can only register itself (Keycloak dynamic client registration) needs the realm's client-registration policies to allow it. Keycloak's default policies refuse it, and the sign-in ends before the browser opens.
- On a Keycloak the realm job does not manage, create the same client by hand: it is in the chart's `files/keycloak-sso.json`.

What the sign-in grants:

- A **customer account** (the customer realm) gets the **client toolset**: tool calls run as that user, under the same membership, role and suspension checks as the portal. Once any organization has per-organization SSO set up, the client must also request the `proxcloud-sso` scope, or the sign-in is refused.
- An **operator account** (the admin realm) is not offered a sign-in: the metadata names the customer realm only, because the admin routes accept operator tokens only from the admin console's own client (`auth.admin.clientId`), and the Admin API only from `auth.adminApi.clientId`. A token of the admin realm from any other client is offered the admin toolset but gets `403` on every admin tool. Operators use an API key (below).
- When the customer and operator realms are the same issuer (a development setup), every sign-in is routed to the admin toolset.

#### Only tokens issued for this server

A token counts as issued for this server when its audience (`aud`) names `proxcloud-mcp`, or when the client `proxcloud-mcp` itself signed the person in. By default a token of any other client of the customer realm is still accepted, so that agents with a client of their own go on working, and the API log names each such client once after a start: `mcp: a client signs customers in with tokens that are not issued for /mcp`. Accepting them means that any application of that realm can use its customers' tokens here. To close that:

1. Move each client the log names, in one of two ways. Either the agent uses the client id `proxcloud-mcp`, or its own client gets the audience: in Keycloak, **Clients > the client > Client scopes > its dedicated scope > Add mapper > By configuration > Audience**, with **Included Client Audience** `proxcloud-mcp` and **Add to access token** on. The change counts from the next token (a refresh is enough, a new sign-in is not needed).
2. For clients that register themselves, put the same mapper into a client scope of the realm and set that scope to **Default** under **Client scopes**. New registrations get it; add it to the clients that exist. With `auth.sso.enabled`, the realm job writes the realm's list of default scopes again whenever it applies a changed realm file, as an upgrade can bring, and takes your scope off that list: clients that have it keep it, but set it to **Default** again before new ones register.
3. Check that every client has moved. A client is named only once after a start, so a quiet log proves nothing by itself: restart the API, let every agent connect once, and read the log of every API replica. When it names no client, set `PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE=true` on the API (chart: `api.extraEnv`; Docker Compose: an override file). A token that was not issued for this server is then answered `401` with the reason.

Personal access tokens and Admin API keys are not affected, and neither are sign-ins in the admin realm.

### 2. Keys (non-interactive)

Both kinds of key are a pair joined with a dot, sent as a static bearer header:

```json
{
  "mcpServers": {
    "proxcloud": {
      "type": "http",
      "url": "https://<api-host>/mcp",
      "headers": {
        "Authorization": "Bearer pk<32hex>.sk<40hex>"
      }
    }
  }
}
```

- **Admin API key → admin toolset.** Create one under **System → API keys** in the admin console (the secret is shown once), or from a shell in the API pod: `proxcloud-api admin-key create -description "mcp agent"` prints `{id, secretKey}` once (it writes to PostgreSQL through `PROXCLOUD_DB_URL`, so it needs no admin login). Join them as `<id>.<secretKey>`. Mutations made with the key are audited with the key id as the actor. Treat the pair like any admin credential: HTTPS only, and delete it under System → API keys when it is no longer needed.
- **Personal access token → client toolset.** A customer mints one on their account page; tool calls act as that user. A token with **read** scope is refused on `/mcp` (`401`), because MCP tools can write; use a full-scope token.

## Connecting an agent

- **Direct HTTP with a static header is the recommended configuration:** the client's own Streamable HTTP transport, the URL above and `Authorization: Bearer <key>`, as in the example under Keys.
- **A bridge command is not needed.** A stdio program that speaks HTTP for the client (such as `mcp-remote`) adds its own start-up time to every connect. If you use one, the identity provider's hostname must answer from the machine that runs the agent, also when you give it a key: `mcp-remote` 0.17.4 was measured reading the identity provider's metadata before it sends the key, and it waits 5 s on each of four URLs that do not answer (about 20 s, then it connects).
- **A site on a private address needs the agent on that network.** When the API hostname resolves to a private address, an agent that runs elsewhere (a hosted one, or a laptop off the network or its VPN) cannot reach it.

### If connecting is slow

The server's part of a connect is a few requests of some milliseconds each: the tool list is fixed and needs no call to a backend. A wait of 10, 20 or 60 s is a client's own limit running out on something that does not answer.

The console checks the API's side: **System > API keys > MCP endpoint > Check**. The API asks its own public URL as a client does, through the edge in front of it: the metadata document, each metadata URL of the identity provider, `/mcp` without a key (`401`) and the first byte of the notification stream. A failed row says what did not answer, or what answered wrong; an `mcp-stream` row with no first byte while `mcp-401` passes means a proxy or CDN in front of the API holds `text/event-stream` answers (when `/mcp` does not answer at all, both rows fail; a status such as `401` or `404` is in the row's text). It tries no key, and it runs from the API's network, so it does not see a private address or a VPN on the agent's side. For those, run these from the machine that runs the agent:

```bash
# 1. The API. Expected: 401 in well under a second.
curl -s -o /dev/null -m 30 -w '%{http_code} %{time_total}s\n' -X POST -H 'Content-Type: application/json' -d '{}' https://<api-host>/mcp
# 2. The metadata document. Expected: 200 and JSON whose authorization_servers is the customer realm.
curl -s -m 30 -w '\n%{http_code} %{time_total}s\n' https://<api-host>/.well-known/oauth-protected-resource
# 3. The identity provider, at the URL under authorization_servers. Expected: 200.
curl -s -o /dev/null -m 30 -w '%{http_code} %{time_total}s\n' <authorization-server>/.well-known/openid-configuration
# 4. The key. Expected: 200.
curl -s -o /dev/null -m 30 -w '%{http_code} %{time_total}s\n' -X POST -H 'Authorization: Bearer <key>' -H 'Content-Type: application/json' -H 'Accept: application/json, text/event-stream' -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}' https://<api-host>/mcp
```

| Result | What it means |
|---|---|
| 1 times out or cannot connect | The machine does not reach the API hostname: DNS, a private address, a VPN that is down. A client waits its connect limit here and then fails. |
| 1 answers `404` (`405` from a console older than v0.14.1) | The URL names a console. Use the API hostname. |
| 1 is fast, 3 times out | Only the OAuth sign-in and bridge commands ask the identity provider. With a key and direct HTTP nothing waits for it. |
| 4 answers `401` | The key is refused. The body's `errors.message` says why: a read-scope token, a deleted, expired or mistyped key, a key of another site, an organization's sign-in rules, an API that has just started and not yet reached the identity provider (try again in a minute), or a key sent outside `Authorization: Bearer`. Drop `-o /dev/null` to read it. |
| 1 to 4 are fast, and the connect still takes a round 15 to 60 s and then works | A proxy in front of the API holds `text/event-stream` answers. A client that speaks protocol version 2026-07-28 may open a notification stream when it connects (`subscriptions/listen`) and wait for its first event; the server sends that event at once and then keeps the stream open. Every answer of `/mcp` carries `X-Accel-Buffering: no`, which nginx obeys; a proxy or CDN that ignores the header must have response buffering turned off for the API hostname. |

## The client toolset

| Area | Tools |
|---|---|
| Account and projects | `get_current_user`, `list_projects`, `get_project`, `list_project_services`, `list_organizations`, `list_org_members`, `invite_user_to_project`, `list_project_invites`, `delete_project_invite` (a pending invitation) |
| Billing | `get_project_billing`, `get_project_cost`, `list_billing_profiles`, `list_bills` |
| Resources | `list_servers`, `list_volumes`, `list_networks`, `list_floating_ips`, `list_security_groups`, `list_images`, `list_load_balancers`, `get_cloud_resource` |
| Object storage | `list_buckets`, `create_bucket`, `delete_bucket` (empty buckets only), `list_s3_keys` (without their secrets), `create_s3_key` (additional access key; the secret is shown once), `delete_s3_key` |
| Servers | `list_flavors`, `list_public_images`, `create_server`, `server_action` (reboot, start, stop), `delete_server` (keeps its data volumes unless `deleteVolumes`) |
| Volumes | `create_volume` (on a server, or standalone), `detach_volume`, `attach_volume` (a detached volume, back to its server or to another), `delete_volume` (a detached volume) |
| Backups and snapshots | `list_backups` (a server on a provider without backup storage, or a database on a service without a backup store, answers an empty list), `create_backup` (server or database), `restore_server_backup`, `delete_server_backup`, `list_server_snapshots`, `create_server_snapshot`, `rollback_server_snapshot`, `delete_server_snapshot` |
| Protection | `get_server_protection`, `enable_server_protection`, `disable_server_protection` |
| Kubernetes | `list_kubernetes_clusters`, `create_kubernetes_cluster` (the name is a free label of at most 64 characters), `get_kubeconfig`, `set_kubernetes_node_groups`, `upgrade_kubernetes_cluster`, `enable_kubernetes_ha` (three control plane replicas; there is no way back), `enable_kubernetes_block_volumes`, `delete_kubernetes_cluster` |
| Databases | `list_databases`, `create_database` (the name is a free label of at most 64 characters and need not be unique: the resource id identifies a database; backups through `list_backups` / `create_backup`; unless the database service reports `databaseBackupConfigured: true`, `list_backups` answers an empty list and `create_backup` a `400`), `get_database_connection`, `set_database_access` (its logical databases and users), `set_database_parameters` (its runtime settings), `delete_database` |
| DNS | `list_dns_zones`, `create_dns_ownership_challenge`, `get_dns_ownership`, `verify_dns_ownership`, `cancel_dns_ownership`, `create_dns_zone`, `list_dns_records`, `set_dns_record`, `delete_dns_record`, `delete_dns_zone` |
| Sandboxes | `list_sandboxes`, `list_sandbox_templates`, `create_sandbox`, `exec_in_sandbox`, `get_sandbox_logs`, `get_sandbox_access`, `set_sandbox_timeout`, `delete_sandbox` |
| Functions | `list_functions`, `get_function`, `create_function`, `update_function`, `delete_function`, `list_function_deployments`, `rollback_function`, `function_action` (suspend, resume), `get_function_logs` |

`list_buckets` takes the project `id` from `list_projects`. It returns up to 50 cached bucket resources across the project's attached stores. For the next page pass `paging.nextMarker` as `after` with the same `id`; stop when the marker is absent. Use `get_cloud_resource` with the bucket resource's `id` for a best-effort refresh. The list does not query the provider live or return objects or S3 keys.

Both bucket writes require `project:cloud_resource:manage`. Confirm the project and bucket with the user first. For `create_bucket`, supply the project `id`, `bucketName` and the attached object store's `id` from `list_project_services` as `serviceId`. For `delete_bucket`, supply the project `id` and the bucket's `id` from `list_buckets` as `resourceId`, not its name or `externalId`. Deletion is irreversible. A non-empty bucket is refused; there is no force or empty option.

`create_s3_key` requires `project:cloud_resource:api_access` (project API access), like the console's S3 access keys page: a member without it is refused. Supply the project `id` and a `name` (3–32 lowercase letters, digits and hyphens, starting and ending with a letter or digit); an optional `serviceId` from `list_project_services` picks the attached object store when there is more than one. The route creates an additional key as its own object-store user, which reaches no bucket until a bucket grants it access in the console. The answer is the new key `{id, name, rgwUid, accessKey, secretKey, createdAt}`: the secret key is returned once, lands in the agent's conversation, and no MCP tool returns it again. `list_s3_keys` lists the project's additional keys without their secrets (`GET /api/v1/project/{id}/s3-keys?secrets=false`), and `delete_s3_key` takes the `id` from there as `keyId`: what uses the key loses access at once, the grants buckets gave it are removed, and the buckets stay. Both need the same permission. Confirm the project and key with the user before a create or a delete.

`list_project_services` is where the create tools get their inputs: the service id that `create_kubernetes_cluster` and `create_database` must name, and each service's catalog (Kubernetes: versions and, only when the provider sets them, image variants and the flavors a node group may use; databases: engines; sandboxes: templates and limits).

For a new DNS zone, run `create_dns_ownership_challenge` with its attached provider and domain, publish the returned exact TXT value at the **current DNS host**, then `verify_dns_ownership` and `create_dns_zone` with that challenge id within10minutes. The value is shown once, with only a scoped hash stored. Pending challenges expire in30minutes and reserve nothing. No tenant DNS server, CNAME shortcut, raw token or `verified:true` bypasses the gate; native HTTP and MCP share it. Wait10seconds between checks and60seconds between zone-create attempts per project, allowing DNS caches to propagate. On an uncertain create, check `list_dns_zones` before starting another challenge. Operator `ownershipResolvers` overrides are trust configuration, not tool inputs or production proof from a private lab resolver.

The function tools answer only where the project's sandbox provider offers functions; elsewhere they are refused like the routes behind them. `create_function`, `update_function` and `rollback_function` take secret values and a registry password as arguments: those are write-only in the portal and never returned, but they pass through the agent's conversation. No function tool takes a GPU, a repository to build from or a hostname of its own. `create_function` and `update_function` take `exposure`, `auth` and `publicRateLimit`, but public endpoints are not offered yet: the portal refuses one as not offered. `update_function` also takes `imageFollow`, the tag of a public image that the function follows: it can switch that on and pause it, not end it. No tool mints a caller token, so no tool result carries one.

`delete_server`, `delete_volume`, `delete_kubernetes_cluster`, `delete_database`, `delete_dns_zone` and `delete_sandbox` name their type to the API (`DELETE /api/v1/project/{id}/cloud/{resourceId}?type=...`), which answers `409` and deletes nothing when the id is a resource of another type. `delete_dns_zone` deletes the zone with every record left in it; creating it again needs a new ownership challenge. `detach_volume` and `attach_volume` are the `DETACH` and `ATTACH` actions of a volume. `set_database_access` and `set_database_parameters` take the whole new set, as the console sends it: a database left out is dropped with its data, a user left out is removed, and a setting left out returns to the engine's default.

Five tools return credentials into the agent's conversation: `get_kubeconfig` (a cluster-admin kubeconfig), `get_sandbox_access` (the sandbox's access tokens), `get_database_connection` (the database's built-in user and its password), `set_database_access` (the password of each user it adds, once) and `create_s3_key` (the new S3 access key and its secret key, once). Sandbox API keys, deleting a project and the Kubernetes maintenance actions stay in the portal. A database backup cannot be deleted by hand in the portal either: it goes with its retention or its database. A resource of a type with no delete tool of its own, such as a network, a security group or a floating IP, can no longer be deleted through MCP (`delete_volume` used to take any id): delete it in the portal or through the REST route.

## The admin toolset

The core directory tools wrap the [Admin API](/docs/reference/overview):

- Reads: `list_users`, `get_user`, `list_organizations`, `get_organization`, `list_org_members`, `list_projects`, `get_project`, `list_billing_profiles`, `get_billing_profile`, `list_bills`, `get_bill`, `list_account_credits`, `get_account_credit`, `list_service_providers`, `get_service_provider`.
- Writes: `create_user`, `delete_user`, `create_organization`, `create_organization_billing_profile`, `delete_organization`, `create_project`, `provision_project`, `delete_project`, `activate_billing_profile`, `suspend_billing_profile`, `resume_billing_profile`, `create_account_credit`, `delete_account_credit`.

On top of those, the admin toolset exposes the platform's configuration surfaces (these wrap the internal admin REST routes — same permissions and audit trail as the admin console):

| Area | Tools |
|---|---|
| Pricing | `list/get/create/update_price_plan`, `list/get/create/update/delete_price_plan_rule`, `get_price_plan_rule_usage`, `list_billing_resource_types`, `list_unpriced_flavors` |
| Billing config | `get/create/update_billing_configuration`, `list_currencies` |
| Platform config | `get/update_platform_configuration`, `set_platform_regions` |
| Cloud providers | `list/get/update_cloud_provider`, `set_provider_default_quota`, `set_provider_features`, `set_metrics_config`, `test_metrics_config`, `get_gpu_capacity`, `list_live_flavors` |
| Operator checks | `test_proxmox_connection`, `test_object_store`, `get_sandbox_release_gates`, `list_billing_profile_suspensions` (all read-only) |
| Catalog | `list/get/create/update/delete_flavor_category`, `list/get/create/update/delete_image_category`, `list_image_category_groups`, `get/create/update/delete_image_group`, `list_live_images`, `list/get/create/update/delete/reactivate_instance_metadata_option` |
| Project ops | `set_project_quota`, `set_project_public_networks`, `sync_project`, `get_project_resource_counts`, `list_project_cloud_resources`, `update_project`, `set_project_status`, `list_project_members_admin` |
| Transactions | `list_account_credit_transactions`, `list_collect_transactions`, `list_billing_profile_transactions`, `refund_transaction`, `approve/reject_bank_transfer`, `record_bill_payment` |
| Campaigns and catalog | savings plans, promotion codes, price-adjustment rules, taxes, custom menu (list/create/update/delete each), `get_menu_placeholders` (the custom menu's URL placeholders); message templates (list/get/update) |
| Integrations | `list/create/update/delete_integration` (secrets are write-only, never returned) |
| Observability | `get_admin_stats`, `search_audit_log` |

Update tools that replace a stored document wholesale (`update_platform_configuration`, `set_platform_regions`, `update_billing_configuration`, `set_provider_default_quota`, `set_provider_features`, `set_project_quota`, `set_project_public_networks`, `update_price_plan`, `update_price_plan_rule`, `update_image_category`, `update_image_group`, `update_flavor_category`, `update_instance_metadata_option`, `update_message_template`, `update_tax`, `update_menu_item`, `update_savings_plan`, `update_promotion_code`, `update_price_adjustment_rule`, `update_integration`, `update_project`) say so in their descriptions — read first, merge, write back. They are marked destructive (`destructiveHint: true`), like the customer whole-set tools (`set_kubernetes_node_groups`, `set_database_access`, `set_database_parameters`, `set_dns_record`), because a field left out of the body is removed.

## Good to know

- Responses are the raw JSON envelopes from the REST API; failed calls surface as tool errors carrying the HTTP status and body.
- Each tool carries MCP hints: reads are marked read-only, and writes that destroy or replace data (deletes, restores, rollbacks, record replacement) are marked destructive, so a client can ask before running them.
- Keyset pagination behaves the same way: pass the previous page's `next_marker` back as `marker`.
- The endpoint lives on the API host/ingress at path `/mcp` — there's no extra service or port to run.
