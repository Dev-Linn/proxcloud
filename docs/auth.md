# Authentication & Authorization

This document describes how ProxCloud authenticates and authorizes requests. It is
aimed at contributors working on the API, the admin surface, or the MCP endpoint.

## Model: ProxCloud is an OAuth2 Resource Server

ProxCloud **validates** access tokens; it does not **issue** them. Identity lives in
an external OpenID Connect (OIDC) provider. The Helm chart bundles Keycloak by
default (`keycloakx.enabled: true`), but any standards-compliant OIDC provider can
be pointed at instead (`keycloakx.enabled: false`, then point `auth.*.issuer` at
that provider).

At startup the API discovers each configured realm's OIDC metadata in the
background, so the service never blocks on an unreachable issuer. Until discovery
succeeds a realm's verifier is `nil` and tokens for that realm are rejected `401`.
A realm that did not answer is asked again after 1, 2 and 4 seconds, then every 4
seconds for two minutes, then after 8 and 16 seconds and every 30 seconds from
there on (each wait up to a fifth shorter, so that replicas do not ask together).
A realm found starts the short waits again for the ones still missing, and is not
asked again itself. The log has one `oidc issuer discovery failed` line each time
the error of a realm changes, not one per try, and one `oidc realm discovered` line per realm.
See `internal/oidc/oidc.go` (`DiscoverUntilFound`) and `pkg/auth/auth.go` (`SetRealms`).

Token validation enforces **issuer + signature + expiry**. The client-ID check is
intentionally relaxed (`SkipClientIDCheck`) because public-client tokens carry
`aud=account` rather than the app's client id; the authorized-party (`azp`) claim
is what gates the admin surfaces (see the Admin API gate below).

Validating a token **authenticates** the caller (populating a per-request
`RequestContext`) but does **not** create a platform `User` record. Handlers that
need the domain user look it up and fail if it has not been initialized.

### Realms and clients

The service knows three realm configs: `auth.main` (customer), `auth.admin`
(operator console) and `auth.admin-api` (machine Admin API), each an issuer URI +
client id (`internal/config/config.go`, `OAuth2Realm`). The realm names come from the
issuers, so they are whatever the deployment chose:

| Config | Who | Public client | Toolset / surface | Installer realm | Dev compose realm |
|--------|-----|---------------|-------------------|-----------------|-------------------|
| `auth.main` | Customers | `proxcloud-ui` | Customer API `/api/v1`, MCP client tools | `proxcloud` | `proxcloud` |
| `auth.admin` | Operators | `proxcloud-admin` | Admin console, MCP admin tools | `proxcloud-admin` | `proxcloud` |
| `auth.admin-api` | Machines | `proxcloud-admin-api` | Admin API `/admin-api/v1` | `proxcloud-admin` | `proxcloud` |

The installer (`keycloak.main_realm` / `admin_realm`) points `auth.admin` and
`auth.admin-api` at the same operator realm, distinguished by their client id. The
dev compose stack uses one realm for all three; there the MCP gate matches the admin
issuer first, so every token gets the admin toolset.

**The customer realm must not be an operator realm.** An operator is whoever holds a
token of the operator realm; the client id in the token (`azp`) narrows that only as far
as the realm restricts who may use the client, and a customer realm with open sign-up
restricts nobody. With `auth.main` and `auth.admin` (or `auth.admin-api`) on one issuer,
every customer who signs up is a `SUPER_ADMIN` one login away. The API therefore refuses
to start when the customer issuer equals an operator issuer
(`config.Validate`, a trailing `/` ignored), with an error that names the three
variables. `PROXCLOUD_AUTH_ALLOW_SHARED_REALM=true` (`auth.allow-shared-realm` in the
config file) starts it anyway and logs a warning at every boot: it is for a development
machine, and the root `docker-compose.yml` sets it because that stack has one realm. No
installer, chart or production Compose file sets it.

### Accounts made by an operator

The operator console's **Create user** makes the login in the customer realm through the Keycloak
Admin API, with the `proxcloud-idp-admin` service account that per-organization SSO also uses, then
a platform user row keyed by the new account's id. The first login lands on that row. The response
carries a temporary password once; it is not stored, and Keycloak asks for a new one at first login.
The email counts as verified, because the operator vouches for it. An account that already holds
the email is linked, with no password. **Delete user** removes the Keycloak account too, so the user
cannot log back in, and removes the user from every organization and project
([Organization roles](#organization-roles-and-what-follows-them)).

With no service account (`auth.sso.enabled: false`, or another OIDC provider) Create user answers
501: a row alone can never log in, so those users appear at their first login instead. The machine
Admin API's `POST /admin-api/v1/users` does the same without a `sub` (the temporary password is in the
response; no service account = 400), and with a `sub` stays a pre-create for integrators who manage the
IdP themselves. Its delete also removes the Keycloak account.

## The three credential schemes

```mermaid
flowchart TD
    req[Incoming request] --> pub{Public path?}
    pub -->|yes| passthrough[Pass through; process token if present]
    pub -->|no| authz{Authorization header}
    authz -->|Bearer JWT| jwt[Verify against realm verifiers]
    authz -->|AWS4-HMAC-SHA256| sigv4[Verify SigV4 vs hmac_keys]
    authz -->|none / invalid| routed{Path served by a route?}
    routed -->|yes| unauth[401 empty body + WWW-Authenticate: Bearer]
    routed -->|no| notfound[404 envelope of the router mounted there]
    jwt -->|ok| rc[RequestContext: sub, email, issuer, azp]
    sigv4 -->|ok| rck[RequestContext: SigV4KeyID]
    rc --> handler[Handler]
    rck --> handler
```

### 1. OIDC JWT Bearer — `/api/v1` and `/admin-api/v1`

`Authorization: Bearer <jwt>`. The `Enforce` middleware
(`pkg/auth/auth.go`) tries each discovered realm verifier in turn; the first that
validates wins. Claims `sub`, `email`, `given_name`, `family_name`, `azp`, plus the
issuer, are copied into the `RequestContext` (`pkg/httpx/context.go`). A missing or
invalid token on a protected path returns `401` with an **empty body** and headers
`WWW-Authenticate: Bearer` and `X-Content-Type-Options: nosniff`. A path that no route of the
API serves, under any method, answers `404` in the envelope of the router mounted over it instead
(`not_found`; the Admin API's `NOT_FOUND` under `/admin-api/v1`), as it does with a valid credential: a client that probes for a document (`/.well-known/...`, `/register`)
is told it is not here, not asked to sign in. No handler runs for it. A path a route serves
under another method still answers `401` (`TestNoCredentialProtectedRoutesAnd404` walks every
route of the router without a credential).

### 2. AWS SigV4 — `/admin-api/v1` (machine-to-machine)

`Authorization: AWS4-HMAC-SHA256 Credential=<keyId>/<date>/<region>/<service>/aws4_request, SignedHeaders=..., Signature=...`

The verifier (`pkg/auth/sigv4.go`) parses the `Credential`, resolves `<keyId>`
against the `hmac_keys` table to its secret, checks `X-Amz-Date` is within a
5-minute skew and on the day of the credential scope, refuses a `SignedHeaders`
that leaves out `host` or `x-amz-date`, rebuilds the canonical request,
recomputes the signature through the standard SigV4 HMAC key-derivation chain,
and compares it constant-time. Region and
service are **not** pinned — they are read from the credential scope. On success the
`RequestContext` carries `SigV4KeyID`.

### 3. MCP dual auth — `/mcp`

The MCP endpoint (`internal/platform/mcp/mcp.go`) accepts either scheme:

- **OIDC JWT** — already validated by `Enforce` (the path is on the public
  whitelist, but a valid bearer is still processed into the `RequestContext`). The
  MCP gate maps the token issuer to a toolset: `master` realm → admin tools,
  `clients` realm → client tools, anything else → `403`. MCP clients obtain the
  token through the standard MCP OAuth flow (see RFC 9728 discovery below). The
  `azp` binding is skipped on `/mcp` and on the tool calls it dispatches (see
  In-process tool dispatch), because an MCP client is its own OAuth client. What binds
  a customer's token to `/mcp` is its audience `proxcloud-mcp`
  ([Tokens issued for `/mcp`](#tokens-issued-for-mcp)).
- **Key** — `Authorization: Bearer <pk>.<sk>`, matching
  `^(pk[0-9a-f]{32})\.(sk[0-9a-f]{40})$`. A client personal access token is resolved
  by `Enforce` as its user (next section) and gets the **client** toolset. Otherwise
  the gate looks the pair up in `hmac_keys`, compares the `sk` constant-time against
  the stored secret, and a match grants the **admin** toolset.

Unauthenticated requests get an RFC 9728 challenge (below), which drives compliant
MCP clients into the OAuth flow.

## Client API tokens

A customer mints personal access tokens on the account page (`POST /api/v1/user/api-keys`
`{description, scope?, expiresInDays?}`). `Authorization: Bearer <pk>.<sk>` then acts as that user
(`pkg/auth/clientkey.go`). `scope` is `full` (the default, and what a token from before scopes means) or
`read`: a read token passes safe methods and the exact `POST /api/v1/project/{id}/resource` list route, and answers
`401` on everything else: `/mcp`, because MCP tools can write, and the reads that return a live credential
(`s3-credentials`, `s3-keys`). A token past `expiresAt` answers `401`. The list route shows scope and expiry and
never the secret.

The store keeps only a SHA-256 of the secret half; tokens from before that are converted at boot. A token cannot
mint another: `POST /user/api-keys` needs a signed-in session, so a token cannot outlive its own expiry.

## Sign-in methods on the account page

The account page lists the identity-provider links Keycloak holds for the account (`GET /api/v1/account/sign-in-methods`):
provider alias, the account's name at that provider, and when it was added. The API reads them with the SSO service
account (`proxcloud-idp-admin`, Admin API `federated-identity`); without that account configured the route answers
`501`. A method is known by the provider and the provider's fixed id, never by the email address.

The API keeps the links it last saw per account (table `accountSignInMethods`). The first read only records them. A link
that was not there at the previous read is answered with `attachedAt` and writes a `CREATE` `SIGN_IN_METHOD` line in the
person's security log, once; the line is written in the same transaction as the record, so a link is never taken as
known without its line (if the line cannot be written, the read fails and the next one tries again). The page shows a
notice for such a link for 30 days. The read runs on the account page and at each sign-in to the console (`POST /api/v1/user`, posted once per Keycloak session), so the line of a link attached
during a sign-in is written at that sign-in. A removed link is forgotten, and attached again it counts as new. The page
only shows the methods: removing one is not offered yet.

## Sandbox API keys (E2B)

The E2B-compatible API under `/e2b/` (see [e2b-compat.md](e2b-compat.md)) is outside
`Enforce` (public prefix) and authenticates with a project's sandbox API key: `e2b_` +
random, minted in the customer console (Sandboxes → API keys) and sent as `X-API-Key`
or `Authorization: Bearer <key>` (`internal/platform/project/e2b.go`, `e2bAuth`). The
`sandbox_api_keys` table keeps only its SHA-256. The key acts in its project only, and
its creator must still hold cloud-resource rights there on every call: removing the
member stops their keys.

## Container registry logins

The registry asks for a pass on every pull and push. The portal is its token service
(`internal/platform/project/registry_tokens.go`, `GET /api/v1/internal/registry/token`, a public path): the client sends
its login in the Basic header, and the login is the only proof, whoever passes it on. No release builds the registry yet;
only the first login below can be made, and only once a registry exists. There are three logins:

| Login | Who | May |
|---|---|---|
| A `pcr_` token as the password, any user name | Made by a member (`POST /api/v1/project/{id}/registry/tokens`) | Pull in its project, and push when it was made with `push` |
| The same, made by the platform for one build attempt (`IssueRegistryToken`) | A function's build (nothing asks for one yet) | Pull and push one repository. The pass names the one tag its image is meant for; the registry does not hold that by itself. It ends with the attempt |
| User `fn.<function id>`, a password derived from the provider's pull key (`secret.pullKey`) | A function's instances | Pull in its project, as long as the function's record exists |

A member's token acts as that member: for every pass the member must still have `project:cloud_resource:api_access` in
the project, as when the token was made. Nothing counts the attempts. The logins hold at least 160 bits, one of the wrong
shape is refused before anything is read, and one address often stands for many innocent clients.

The pass is a JWT signed with the provider's Ed25519 key (`secret.signingKey`, `alg: EdDSA`). It names `proxcloud` as its
issuer and the registry's host as its audience, and holds for 5 minutes from the moment the login is read, or until its
login ends if that is sooner. So **a revoked token or a lost right still counts for up to 5 minutes**, and a transfer
that has begun is not cut. `iat` is a minute in the past, because the registry refuses a pass from its future and its clock is another one. Besides `access`,
which the registry reads, the claim `proxcloud` holds `project`, `kind` (`user`, `cluster`, `build`, `function`),
`quotaBytes` (what the project may store) and, for a build, `tag`.

## Organization roles and what follows them

Tenant authorization is per organization: a member holds one role there, built-in
(`OWNER`, `ADMIN`, `MEMBER`, `internal/platform/rbac/roles.go`) or custom (a named set of
permission patterns, `roleDefinition`). `org.Policy` reads it on every request. A
project adds one thing: a project membership `{sub, role}` with role `OWNER` or `MEMBER`,
where a project `OWNER` holds ADMIN-level permissions on that project whatever their
organization role (`project.Policy`).

Whether a person sees one organization or project, and whether their role holds a permission
there, is answered by one pure function, `rbac.Decide` (`internal/platform/rbac/decide.go`):
`org.Policy`, `project.Policy` and `project.Service.CanAccess` read the facts (membership, role,
what the role grants, the entry in the project) and ask it. Three rules stand outside it: the
list of projects (`project.Service.ListForSub`) selects by the same rule of who sees a project in
its query, nobody gives a role with more than their own (`rbac.Covers`), and `org.Service` lets
only an `OWNER` or `ADMIN` edit an organization and only an `OWNER` delete it, whatever a custom
role holds. Nothing is cached: a right that is taken away is gone at the next request. Two things
follow:

- **A refusal says what is missing.** The `403` carries the permission, the place and the caller's
  own role in `errors.details` ([api.md](api.md#a-missing-permission)). It never says
  who holds a role, and somebody who may not see a project learns nothing about it, not even that
  it belongs to an organization of theirs.
- **"Could not look" is not "no".** When the account, the membership, the role or the project
  cannot be read, the answer is `503`, also for a sandbox API key, the event stream, the
  acceptance of an invitation and an operator whose row of the operator list cannot be read, and
  no list or menu is shown as if the person held nothing. The SSO rules answer
  `sso_unavailable` for a break-glass owner whose membership cannot be read. A personal API token
  is looked up one step earlier, when the caller is identified: one that cannot be read is still
  a `401`.

These rules keep the organization and the project role in step
(`internal/platform/org/membership.go`, `policy.go`):

- **A project role counts only inside the project's organization.** Reaching a project
  (`project.Service.CanAccess`) and every project permission (`project.Policy`) require
  a current membership of the project's organization, for an explicit project member
  and a project `OWNER` too. A project with no organization is reached by its members.
  So a project membership is given to members of the organization only:
  `POST /project/{id}/members`, the operator's `POST /admin/projects/manage` and the
  `userIds` of the operator's project create (`POST /admin/project`) answer `400` for
  anybody else.
- **Leaving the organization leaves its projects.** Removing a member
  (`DELETE /organizations/{id}/member/{sub}`, and the operator and Admin API removals)
  deletes their memberships of the organization's projects in the same transaction.
  Removing someone who is no longer a member is allowed and clears what an earlier
  removal left. Adding a member starts from no project memberships: one left from an
  earlier time in the organization is dropped before the projects asked for are given,
  on the customer console and on the operator's add (`POST /admin/organizations/{id}/member`,
  which gives no project).
- **A demotion resets project `OWNER`.** A role change that takes permissions away turns
  the member's project `OWNER` memberships in that organization into `MEMBER`, in the
  same transaction. The membership does not record whether `OWNER` came from the
  organization role at project creation (org `OWNER`/`ADMIN` become project `OWNER`) or
  from an explicit grant, and an admin can grant themselves project `OWNER` anywhere, so
  an explicit grant is reset as well; an owner or admin grants it again where wanted.
- **`OWNER` belongs to owners.** Only an `OWNER` grants the `OWNER` role, changes the
  role of an `OWNER`, or removes one. An organization keeps at least one `OWNER`: the
  last one can be neither removed nor demoted, on every path (`400`; the Admin API
  answers `409`).
- **Deleting a user leaves every organization and project.** The operator console's and
  the Admin API's user delete remove the user's memberships through the write the customer
  console's and the Admin API's member removal use, with the user row in one transaction,
  and refuse an organization's only owner. A refusal changes nothing, except when the user
  became an organization's only owner while the delete ran: then the login is already
  gone; give the organization another owner and send the delete again. The ways past a
  refusal:
  [reference/users.md](../web/admin/src/docs/content/reference/users.md#delete-admin-apiv1usersid).
- **Nobody hands out more than they hold.** Besides `organization:manage_roles`,
  granting a role other than `MEMBER`, changing or removing a member who holds one, and
  creating, editing or deleting a custom role require that the role's permissions are
  all within the caller's own (`rbac.Covers`, compared on what the patterns expand to).
  `MEMBER` stays the role every member manager (`organization:manage_members`) may give
  and take.
- **A project `OWNER` who left can be removed.** `DELETE /project/{id}/members` refuses
  to remove a project `OWNER`, except one who is no longer in the project's organization.
- **Moving a project is an organization decision.** `PUT /project/{id}/organization`
  needs `project:update` and `project:delete` at the organization level in the source
  organization (a project `OWNER` role does not count) and `project:create` in the
  target. After the move only members of the target organization stay on the project; a
  project `OWNER` stays one only as the mover or as an `OWNER`/`ADMIN` of the target.

The cloud read routes of a project (`POST /project/{id}/resource`,
`GET /project/{id}/cloud/{resourceId}`, the catalog actions of
`POST /project/{id}/cloud/action`, `/init/{projectId}`, `/search/{projectId}`,
`cost-info`, `quota-usage`, `resources/counts`, `resource/count`, `resource-types`,
`gpu-capacity`, `instance-metadata-options`) require `project:cloud_resource:read`, not
membership alone; `MEMBER`, `ADMIN`, `OWNER` and a project `OWNER` all hold it. In
`cost-info` the balance, credits, amounts owed and bill-derived costs need `billing_profile:read`
and are left out without it, never sent as zero. In search, bills need
`billing_profile:read_invoices`. The member list of a project needs
`project:cloud_resource:read` or `project:manage_members`.
Redeeming a promotion code needs `billing_profile:update` on the profile's organization.

**What a `MEMBER` reads of billing.** The built-in `MEMBER` role holds `billing_profile:read`,
`read_invoices`, `download_invoices` and `read_transactions`, and none of the patterns that change
something: `update`, `add_funds`, `manage_payment_methods`, `create`, `delete`
(`internal/platform/rbac/roles.go`; `TestFinancialMutationPermsRestrictMember` holds `read` and the
absence of `update`, `add_funds` and `manage_payment_methods`).
The permission is the organization's, not a project's, and so is the billing profile: a `MEMBER`
reads the organization's profile, its balance, its bills and its payment history, also where a
bill covers a project they are not a member of, and changes none of it. That is one profile
paying for one organization, the normal case. Where an operator has set a profile to pay for a
second organization as well, or has moved the owner organization to another profile, every route
of the profile still asks only the profile's own organization (its `organizationId`;
`GetOrganizationForBillingProfile`): its bills and transactions, its `cost-info`, credits, cards,
bank transfers, savings and every change of it answer a member of the owner organization under
the role held there. Only the read of the profile itself reads no role: it answers any member of it (below). A person who
is a member only of another organization that pays with the profile gets the profile's `404`,
whatever their role. The profile list (`GET /billing-profile`) shows the profiles that the
caller's organizations pay with now, each where the caller holds `billing_profile:read` in its
owner: a profile its owner no longer pays with is not listed to the owner's members, who still
open it by its id. The bills cover the projects of both organizations. An organization that
wants members without those reads gives them a custom role without the `billing_profile:*`
patterns: the organization's billing routes that read a profile's bills, transactions, cards,
credits or savings then refuse them (`403`), and the profile list (`GET /billing-profile`)
answers empty. Project `cost-info` leaves out the balance, credits, amounts owed and costs;
search returns no bill. Four reads stay open under such a role. The read of one profile
(`GET /billing-profile/{billingProfileId}`) asks only that the caller is a member of the
organization that owns the profile, so it answers the profile's summary with its balance and
credits to every member of the organization, whatever their role. The project's billing summary
(`GET /project/{id}/billing`, the MCP tool `get_project_billing`) asks only that the caller can
open the project, so it answers the paying profile and its balance to every member of the project,
whatever their role. The project's resource statistics (`GET /project/{id}/resource/count`) ask
only for `project:cloud_resource:read`, and their `unpaidBills` field is the number of `SENT`
bills of the paying profile: such a member reads how many bills are unpaid, not the bills. And a
project `OWNER` holds ADMIN-level permissions on that project, so `cost-info` and search there
still show them the balance and the bills of the profile that pays for it.

Joining an organization takes the person's consent (`internal/platform/org/invite.go`).
`POST /organizations/{id}/member` stores an invitation bound to the email address, with the
role and projects asked for, and answers the same whether or not an account has the address.
It needs what giving the role needs (`organization:manage_members`, and for any role but
`MEMBER` `organization:manage_roles` and a role within the caller's own), checked again for
the sender when the invitation is accepted. Only an account whose address the identity
provider has verified as the invited one sees and accepts it, within 7 days. Holders of
`organization:manage_members` list the pending ones and revoke one (`GET` and `DELETE
/organizations/{id}/invites`); revoking an invitation takes what removing a member with its
role takes, and a revoked token admits nobody. The operator
console's and the Admin API's member add still add an account directly. Members added
without consent before this remain, so what an organization can do to a member is still
bounded by the SSO rule below.

**Invitation binding** (organization and project invitations alike, `user.MayTakeInvitation`):

- The token in the link admits nobody by itself. It finds the invitation, and the account
  that uses it must hold the invited address as its proven one (`emailConfirmedAt`, from the
  identity provider's `email_verified`). Both addresses pass through one function,
  `user.NormalEmail`: ASCII white space trimmed, ASCII letters in lower case, every other
  byte as it is. No dot or plus rewriting and no Unicode case folding, so `Kate@Example.com`
  reaches `kate@example.com` while a look-alike (a Kelvin sign for the `K`, a Cyrillic `а`, a
  trailing no-break space) or another case of a non-ASCII letter does not.
- An account that has not proven the invited address, or holds another one, gets `403`; the
  second answer names the invited address masked (`k***@example.com`). An account looks up at
  most 30 invitation tokens a minute (get, accept, decline, per kind and per API replica), then
  `429`.
- The membership is on the account's `sub`, so it holds for every sign-in method linked later.
  The accept records how the account signed in, in the audit event (`signInMethod`,
  `invitedBy`) and on the new organization membership (`joined`: kind, method, sender, time),
  which the member list answers: the alias of the provider (`google`, `org-…`), `local` for the
  account's own password, `token` for a personal access token.
- A project invitation is checked again for its sender at accept, as an organization one is:
  `project:manage_members` on the project, and in an organization that requires SSO
  (`enforceSso`) `organization:manage_members` for an address outside its verified domains,
  the rule that also applies when it is sent. Without that right a project owner cannot bring
  an employee's private address into such an organization. An invitation from the operator
  console (`invitedByOperator`) is the operator's: it records no sender (no `invitedBy` on the
  invitation, the membership or the audit event) and is not checked again.
- Accepting a project invitation adds the organization membership and the project membership
  in one transaction: a project that refuses the join (suspended) leaves no organization
  membership behind.
- A first sign-in joins nothing: membership comes from an accepted invitation, the operator, or
  the organization's own provider (JIT, below).

**Customer rows only for the customer realm.** The API makes and reads a customer's user row
(`user.Repo.Require`, `POST /user`) only for a token of `auth.main`'s issuer
(`user.Repo.SetCustomerIssuer`). A token of the operator realm on a customer route is refused
(`403`), so an operator's address never becomes a second proven row next to the customer's own
(`FindVerifiedByEmail` takes the first). A row an earlier version made that way is no longer
reached through the operator's token.

## Per-organization SSO guard

With SSO on, a guard (`internal/platform/sso/guard.go`, installed with
`authn.SetGuard`) gets the last word on every authenticated `auth.main` request,
public paths included. A refused request on a protected path answers `403` with a
code (`sso_required`, `sso_idp_disabled`, `sso_domain_not_allowed`,
`sso_idp_mismatch`, `sso_operator_refused`, `sso_scope_missing`, `sso_unavailable`);
on a public path the caller is treated as anonymous. Operators in their own realm and
hmac keys are out of its scope.

An organization's **enforcement** (`enforceSso`) applies to a person when the
organization's IdP provisioned their account (`users.ssoAlias` is its alias) or their
email is in one of the organization's verified domains (`covered` in `guard.go`). Being
a member is not enough: members were added by email without consent before invitations, and
an operator still adds directly, so enforcement by
membership would let any organization lock a stranger out of every organization they
belong to. The same test decides whose API tokens are deleted when enforcement turns on
and when a member is removed from an enforcing organization. A member with an outside
address who never signed in through the IdP therefore keeps password sign-in and their
tokens; an organization that wants every member behind its IdP gives them addresses in
a verified domain or has them sign in through the IdP once.

**Providers of the realm** (`realmProvider` in `guard.go`). The `idp` claim names
whatever provider the Keycloak session came through, and the operator may add
providers to the customer realm for everybody (Google, Microsoft, GitHub). An alias
that is no organization's is looked up in the realm itself, with the service account
that manages the organizations' providers (`GET identity-provider/instances/{alias}`,
one answer kept a minute), so the operator configures nothing in ProxCloud. The guard
then decides, on every request:

- the realm holds it and it is enabled (the answer names the alias asked about and
  says `enabled: true`; any other answer reads as turned off): the session is judged
  like a password session. No domain gate, the enforcement loop as above (`sso_required` for a
  covered person, break-glass exempt), and `sso_idp_mismatch` when the account is
  bound to an organization's provider, enforcing or not;
- the realm holds it and it is turned off, or the realm does not hold it (the
  operator deleted it): `sso_idp_disabled`, also when no organization has a provider.
  Were "not there" accepted with none, deleting a turned-off provider would let its
  sessions back in;
- the lookup fails: `sso_unavailable`.

This ends sessions whose `idp` claim names the provider, nothing else. An API token
of such an account carries no `idp` and keeps working until its owner deletes it or
it expires. While no organization has a provider, a `/mcp` token of a client without
the `proxcloud-sso` scope has no `idp` claim either and passes the shortcut for as
long as Keycloak renews it; next to an organization provider it is
`sso_scope_missing`.

An alias that starts with `org-` (`user.OrgIdPPrefix`, the prefix of every alias
ProxCloud issues) is never looked up and never one of these: it is an organization's
provider this replica's rules do not know yet, and must stay under the
verified-domain rule (refused next to an organization provider, and as before
accepted while there is none). Only an alias with that prefix is written to `users.ssoAlias`
(`user.OrgAlias` in `FromClaims`) and read back as a binding, so a provider of the
realm never binds an account and never counts in `covered`. A row where an older
version stored such an alias reads as not bound. A provider the operator named in
the `org-` prefix is the exception: with no organization provider its sessions pass
the shortcut and bind their accounts to that alias, and under any other alias these
accounts are then `sso_idp_mismatch` (the self-hosting page says what to do). First
sign-in through a provider of the realm joins nothing: `Service.Provision` acts only
on an organization's alias.
Whether the address counts as verified comes from the token's `email_verified`
alone, never from the provider's name. The realm job (`files/keycloak-sso.json`) adds
two flows for these providers: `proxcloud first login` links an address that already
has an account only after a sign-in to that account (no automatic link, no mail link,
no profile page), and `proxcloud post login` asks for the account's one-time code.
While the realm has a mail server the page of that sign-in offers "Forgot password?",
and a reset finished in the same browser counts as the sign-in. The third flow,
`proxcloud reset password`, asks for the account's one-time code between the mail and the
new password, where Keycloak's own reset flow sets up a new one without it. The job puts
the realm on it (`resetCredentialsFlow`) in the Keycloak ProxCloud installs only.
Organizations' providers get `proxcloud first login` too (`orgFirstLogin` in
`service.go`): on every save, and in the reconcile for an instance made before the
realm had it. Without the flow they get Keycloak's stock `first broker login`, logged;
no save or reconcile moves one back, also when the flows cannot be read. Their Trust Email stays the organization's. It
also keeps the address fixed (username editing off, **Update Email** disabled) and gives
the service account `view-realm`, read only.

**Pins** (`platform.go` in `internal/platform/sso`). At API start and in the 5-minute
reconcile, every instance of the kinds `google`, `microsoft` and `github` outside `org-`
gets the two flows (each only when the realm has it), sync mode `IMPORT`, Trust Email
(Google on, Microsoft and GitHub off), the essential claim `email_verified=true` on
Google, **Pass login_hint** on, link-only and stored tokens off. Each write is audited
(`sso.platform_provider_pinned`, the replaced values in `changes`). The tenant, the
client and other kinds are not touched. With the realm's `verifyEmail` on, Microsoft
and GitHub instances are turned off, audited: Keycloak would prove their unchecked
addresses by mail. In between, `realmState` answers "off" for such an instance whose
Trust Email or sync mode is not the pinned value. The sweep (`SweepForeignUsers`) also
deletes an account a provider of the realm made for an address in the verified domain
of an organization that enforces SSO, when it has no ProxCloud user, no credential and
no second link. `GET /api/v1/auth/providers` (public) lists the Google instances that
are on, not hidden, with Trust Email and sync mode at the pinned values, one answer a
minute; `GET /api/v1/admin/sso/platform`
(`admin:sso:manage`) is the operator's read-only list with its warnings. The operator's
steps are in the self-hosting
page [Single Sign-On](../web/client/src/docs/content/self-hosting/sso.md#sign-in-providers-for-everybody).
In the API log, `could not read the realm's flow list` means the list itself failed;
its `reason` distinguishes a missing endpoint, timeout, cancellation, or another
request failure. Only `flow list read successfully but expected flows are missing`
means Keycloak returned a list without the expected aliases named in `missing`.
These messages do not change how provider bindings are reconciled.

**Mail server of the customer realm** (`realmmail.go` in `internal/platform/sso`). Only
with `PROXCLOUD_SSO_KC_MANAGE_MAIL=true`, which the Compose install and the chart
(`keycloakx.enabled` with `auth.sso.enabled`) set for the Keycloak they run, together with
the role `manage-realm` of the service account in the customer realm. The bundled Keycloak
of a chart with `auth.sso.enabled` off is not touched. `SyncMail` brings the realm's `smtpServer`
to the portal's mail settings (`mail.Gateway`) at API start, in the 5-minute reconcile
and after an integration is saved or deleted, under an advisory lock so that one replica
writes at a time. It turns `resetPasswordAllowed` on with the first server and off
without one. `sso_realm_mail` holds what ProxCloud wrote last, the password encrypted: a
server in the realm that differs from it was set by hand and is left alone, and a password
changed in the portal is found there. Keycloak masks its own, so one changed only in
Keycloak is not seen, and the portal's next change overwrites it. No first server is set
while an organization's provider is on Keycloak's stock first-login flow; the link is then
off too. A write also sends back, as just read, the realm's `attributes` and its two device
code settings, which Keycloak otherwise puts back to its defaults (`KCAdmin.UpdateRealm`).
Each write is audited (`sso.realm_mail_updated`) without the password. The operators' realm is not touched:
`manage-realm` there would reach all of Keycloak. The steps for operators are in
[Password reset mail](../web/client/src/docs/content/self-hosting/sso.md#password-reset-mail).

**Provisioning** (`Service.Provision` in `internal/platform/sso/service.go`). With
`autoProvision` on, the first sign-in through an organization's IdP of someone not yet in
the organization adds them with the role the groups pick (never one that can manage
members or roles), and adds them as project `MEMBER` to each of the provider's
`defaultProjectIds` that is still a project of the organization (a project deleted or
moved since is left out). This happens only at that first sign-in: someone already in the
organization is never changed, and editing the list later neither adds members to
projects nor removes anyone. `PUT /organizations/{id}/sso` checks the list when it is
saved, `400` for an id that is not a project of the organization; a body without
`defaultProjectIds` keeps the stored list and `[]` clears it.

## The Admin API gate

`/admin-api/v1` sits behind an extra authorization gate on top of `Enforce`
(`internal/platform/adminapi/adminapi.go`, `gate`). A request passes when **either**:

- it authenticated via **SigV4** (`RequestContext.SigV4KeyID` is set), **or**
- it carries a **JWT from the admin-api realm** — `Issuer` equals the configured
  `auth.admin-api` issuer **and** `azp` equals the `auth.admin-api` client id
  (`proxcloud-admin-api`).

Everything else returns `403`. So a valid customer (`auth.main` realm) token
authenticates at the platform level but is still refused at the Admin API gate.

On the realms the chart (`keycloakConfigCli`) and the Compose install derive,
`proxcloud-admin-api` has no flow at all: no redirect and no password grant, and
`proxcloud-admin` takes the redirect only. A script or machine therefore uses an
Admin API key (SigV4, see [HMAC keys](#hmac-keys)); `deploy/seed/seed-operator.py`
and the installer do. On your own identity provider the bearer path works with
whatever flow you give that client.

```mermaid
flowchart TD
    r[Request to /admin-api/v1] --> rc{RequestContext?}
    rc -->|nil| f1[403]
    rc -->|SigV4KeyID set| ok[Allow]
    rc -->|JWT| chk{issuer == admin-api issuer<br/>AND azp == admin-api client}
    chk -->|yes| ok
    chk -->|no| f2[403]
```

## Public-path whitelist (`permitAll`)

`IsPublic` (`pkg/auth/auth.go`) lets a fixed set of paths bypass bearer
enforcement. On these paths a valid token is still processed if present (some DTOs
vary by auth), but no credential is required.

**Exact paths:**

| Path | Why |
|------|-----|
| `/error` | Error rendering |
| `/livez` | Liveness target of the API port (`cmd/api/main.go`); static `ok` |
| `/api/v1/platform-configuration/default` | Bootstrap config for the login page |
| `/api/v1/internal/registry/token` | The container registry's token service (a registry token or a function's pull login in the Basic header is the auth, see [Container registry logins](#container-registry-logins)) |
| `/.well-known/oauth-protected-resource` | RFC 9728 resource metadata for MCP |
| `/.well-known/oauth-protected-resource/mcp` | The same document, at the RFC 9728 form with the resource's path |
| `/api/v1/admin/billing/configuration/countries` | Public reference data |
| `/api/v1/admin/billing/configuration/currencies` | Public reference data |

**Prefixes:**

| Prefix | Why |
|--------|-----|
| `/openapi.json` | OpenAPI 3.1 document of the customer API |
| `/mcp` | MCP endpoint (the MCP handler runs its own dual-scheme gate) |
| `/api/v1/auth/` | Login / auth callbacks (owned by the IdP flow, not bearer-protected) |
| `/api/v1/download/` | Signed download links (the token in the URL is the auth) |
| `/api/v1/nocloud/` | Server seeds for cloud-init (the per-VM seed token in the URL is the auth) |
| `/api/v1/console/` | VNC console WebSocket proxy (the console token is the auth) |
| `/api/v1/callbacks/` | Third-party callbacks |
| `/api/v1/admin/onboarding/` | Onboarding **status** read (the setup mutations are not exposed) |
| `/api/v1/internal/sandboxes/` | sandbox-proxy's wake call (a sandbox provider's `proxyWakeToken` is the auth) |
| `/api/v1/internal/functions/` | sandbox-proxy's function wake and activity calls (a sandbox provider's `functionWakeToken` is the auth, never its `proxyWakeToken`) |
| `/e2b/` | E2B-compatible sandbox API (a project's `e2b_` sandbox API key is the auth, see below) |

`/api/v1/admin/job/` is **not** public: it needs an admin credential (a SigV4 hmac
key or a bearer from the admin / admin-api realm); a client-realm bearer gets `403`.

CORS preflight (`OPTIONS`) is answered `204` **before** enforcement, so it never
`401`s (`internal/server/server.go`, `corsMiddleware`).

## HMAC keys

HMAC key pairs authenticate the Admin API (SigV4) and the MCP admin toolset
(`pk.sk`). Shape:

- **id / access key:** `pk` + 32 hex chars (an MD5 digest) — e.g. `pk3f2a…`
- **secret key:** `sk` + 40 hex chars (a SHA-1 digest) — e.g. `sk9c81…`

Stored in the `hmac_keys` table as `{ _id: <pk>, secretKey: <sk>, description,
createdAt }`. The secret is returned **once at creation** and never re-served in
full by the read endpoints.

Create a key three ways:

- **Admin console** → System → API keys, which calls `POST /api/v1/admin/hmac-keys`
  (permission `admin:hmac_key:manage`). See `internal/platform/admin/hmackey.go`.
- **Operator management port** → `POST :8081/debug/gen-hmac-key?description=...`
  (only registered when job debug triggers are enabled). See `cmd/api/main.go`.
- **Shell in the API pod** → `proxcloud-api admin-key create -description <text>` prints
  `{id, secretKey}` once. It talks to PostgreSQL through `PROXCLOUD_DB_URL`, so it is as
  privileged as that shell and needs no first login: the installer uses it to register the
  provider ([install.md](install.md)). See `cmd/api/adminkey.go`.

Resolution at request time is a single `hmac_keys` lookup by `_id`
(`cmd/api/main.go`, `hmacLookup`), wired into both the SigV4 verifier
(`SetHmacLookup`) and the MCP gate.

SigV4 needs the secret back, so it cannot be hashed like a client token. It is stored encrypted
with the data-at-rest key (`admin.SealHmacKey`), and rows still in plain text are converted at API
start. A row that does not decrypt, because the key changed, fails authentication.

## RFC 9728 discovery (MCP OAuth)

A `/mcp` request without a credential returns:

```
401 Unauthorized
WWW-Authenticate: Bearer resource_metadata="<api-base-url>/.well-known/oauth-protected-resource"
```

A request that sends a credential the server refuses gets `401` with
`WWW-Authenticate: Bearer` and the reason in the error body
(`{"errors":{"code":401,"message":"..."}}`), and no `resource_metadata`: a sign-in
does not mend a wrong key, and a client that followed the pointer would open a
browser instead of showing the reason. The gate sees only the credential's shape
(`Enforce` makes a refused one anonymous), so there are three reasons: a key
(a `Bearer` value that starts with `pk`, so a mistyped key counts) that is
mistyped, deleted, expired, of another site, a read-scope personal access token,
refused by an organization's sign-in rules, or not checkable yet (the main realm
is not discovered in the first seconds after a restart); a token that has
expired, is of another site or realm, is refused by an organization's sign-in
rules or cannot be checked yet; a credential outside `Authorization: Bearer`
(another scheme, or a key in another header). A refused credential never reaches
a toolset.

That metadata document (served publicly, also at
`/.well-known/oauth-protected-resource/mcp`, where a client that builds the URL
from the resource's path asks) advertises the one authorization server a client
should use, the customer realm (none when `auth.main` is not set):

```json
{
  "resource": "<api-base-url>/mcp",
  "authorization_servers": ["<auth.main issuer>"],
  "bearer_methods_supported": ["header"]
}
```

Compliant MCP clients then run discovery and a PKCE loopback-redirect flow against
that realm and return with a Bearer JWT. The realm job (chart `keycloakConfigCli`,
the Docker Compose install, the development `docker-compose.yml`) creates the
public client `proxcloud-mcp` there (`files/keycloak-sso.json`): PKCE S256
required whatever `keycloakConfigCli.requirePkce` says, the standard flow only (no
password grant, no implicit flow), redirect URIs `http://127.0.0.1/*` and
`http://localhost/*` (Keycloak takes any port on these two, RFC 8252). The user
gives that client id to the MCP client. A client that only registers itself needs
the realm's client-registration policies to allow it; Keycloak's defaults refuse
it. A client-realm token drives the client toolset. The admin realm is not
advertised: an admin-realm token from an MCP client does not drive the admin
toolset, because the admin routes still require `azp` = the admin console client
(`adminContext`) and the Admin API `azp` = the admin-api client, so operators use
an API key, and a client offered two realms takes the first.

### Tokens issued for `/mcp`

The gate takes a customer's sign-in token as issued for `/mcp` when its `aud` holds
`proxcloud-mcp` or its `azp` is `proxcloud-mcp` (`bound` in `mcp.go`). The realm job gives
the client `proxcloud-mcp` an audience mapper, so its tokens hold both; the `azp` alone
is for a realm where the job has not run since. A personal access token is made for
agents and always passes. A token of the operator realm is not checked: the admin tools
need the console client's `azp` anyway.

A token of another client is let in by default, and the client is named in the log once
per start (`mcp: a client signs customers in with tokens that are not issued for /mcp`).
With `PROXCLOUD_AUTH_MCP_REQUIRE_AUDIENCE=true` it is answered `401` with the reason and
no pointer to the sign-in. The switch is off by default because agents may use clients
the platform does not know (made by hand, or registered by themselves), and only the
realm's operator can give those the audience. The steps are in the
[MCP reference](../web/admin/src/docs/content/reference/mcp-server.md#only-tokens-issued-for-this-server).

### In-process tool dispatch

MCP tools are declarative rows (`tools_client.go` and the `tools_admin*.go` files)
that map to existing REST endpoints. Each call is dispatched **through the full router
in-process**, so org/project policy, DTO shapes, and audit behave exactly like the
public API. JWT and personal-access-token principals dispatch with their own bearer,
on a context marked by `auth.WithMCPDispatch` so `verifyJWT` skips the `azp` binding
for exactly the token `/mcp` accepted (an HTTP caller cannot set the mark); API-key principals
dispatch with a SigV4 signature minted on the fly from the validated pair
(`pkg/auth/sigv4sign.go`, `SignSigV4`, using the conventional `us-east-1` /
`execute-api` scope).

## Customer SPA login (PKCE) sequence

```mermaid
sequenceDiagram
    participant U as User
    participant SPA as proxcloud-ui (SPA)
    participant KC as Keycloak (customer realm)
    participant API as ProxCloud API

    U->>SPA: Open app
    alt the tab has no session and has not asked yet
        SPA->>KC: Authorization Code + PKCE, prompt=none (redirect, once per tab)
        KC-->>SPA: Authorization code, or login_required (no session there)
    end
    opt login_required: the console's login page, then a click
        SPA->>KC: Authorization Code + PKCE (redirect)
        U->>KC: Authenticate
        KC-->>SPA: Authorization code (redirect back)
    end
    SPA->>KC: Exchange code + verifier
    KC-->>SPA: Access token (JWT)
    SPA->>API: GET /api/v1/... (Authorization: Bearer <jwt>)
    API->>API: Enforce: verify vs realm verifier (issuer+sig+exp)
    API->>API: Build RequestContext (sub, email, issuer, azp)
    API-->>SPA: 200 + data envelope
```

The admin console signs in the same way. A tab with no session of its own (a new tab, a bookmark) first
sends the authorization request with `prompt=none`, once per tab (the mark is in `sessionStorage`): with
an identity provider session it gets the code and no page is shown; without one the provider answers
`login_required` and the console shows its login page, whose button sends the request above. The page
asked for comes back in the OIDC state, as a path of the console only. An invitation link of the
customer console skips the first request and shows its own sign-in page.

## Configuring the external IdP

Each realm is a pair of issuer URI + client id. They can be set via config file
(`auth.main.oauth2.*`, `auth.admin.oauth2.*`, `auth.admin-api.oauth2.*`) or env
(`AUTH_MAIN_OAUTH2_ISSUER_URI` / `_CLIENT_ID`, and the `AUTH_ADMIN_*` /
`AUTH_ADMIN_API_*` equivalents). See `docs/configuration.md`.

In Helm, when bringing your own OIDC provider (`keycloakx.enabled: false`), set:

- `auth.main.issuer` → the **customer** realm issuer
- `auth.admin.issuer` → the **operator** realm issuer
- `auth.adminApi.issuer` → the machine **Admin API** realm issuer
- client ids stay on `auth.main.clientId` / `auth.admin.clientId` /
  `auth.adminApi.clientId` (defaults `proxcloud-ui` / `proxcloud-admin` /
  `proxcloud-admin-api`)

The auth domain and admin domain are independent and may differ. On the external
IdP you must create, per realm, a public OIDC client (standard flow + PKCE) with
the matching client id, redirect URIs, and web origins; the chart provisions
nothing on an external provider. The provider must answer a `prompt=none` request without a session
with `login_required` (or `interaction_required`, `consent_required`, `account_selection_required`):
any other error shows "The sign-in did not finish" on the login page of every new tab. See `deploy/charts/proxcloud/values.yaml` and the
chart README for the full checklist.
