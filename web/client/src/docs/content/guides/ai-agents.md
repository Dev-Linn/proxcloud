# AI Agent Access (MCP)

ProxCloud ships a built-in [Model Context Protocol](https://modelcontextprotocol.io) server, letting AI assistants such as Claude Code or Claude Desktop operate your cloud on your behalf — listing servers, checking costs, rebooting an instance — under your own account and permissions.

- **Endpoint:** `https://<api-host>/mcp`
- **Scope:** precisely what you can do in the portal, and nothing beyond it. Every tool call travels the same API, project-membership checks, quotas and audit log as the web console.

## Connecting your account

Register the server, and sign in when your MCP client pops open a browser:

```bash
claude mcp add --transport http proxcloud https://<api-host>/mcp
```

The first call comes back with an authentication challenge. Your MCP client discovers the ProxCloud identity provider, opens the same login page you already know, and finishes by redirecting back to the client — standard OAuth with PKCE. Sign in with your usual portal credentials. If your MCP client asks for an OAuth client id, use `proxcloud-mcp` (no secret); when that id is unknown on your provider's site, ask your provider for one. A provider can refuse sign-ins made with another client id: the answer then says that the token was not issued for this server, and `proxcloud-mcp` or a personal access token works.

### With a personal access token

For an agent that runs without a browser, create a personal access token on your account page and send it as a header:

```json
{
  "mcpServers": {
    "proxcloud": {
      "type": "http",
      "url": "https://<api-host>/mcp",
      "headers": { "Authorization": "Bearer pk<32hex>.sk<40hex>" }
    }
  }
}
```

The token acts as you. It needs the **full** scope: a read-only token is refused, because the tools can make changes.

## What the tools can do

**Read:** your profile; projects, their services, organizations and members; servers, volumes, networks, floating IPs, security groups, images, load balancers; flavors and the public image catalog; Kubernetes clusters, databases, DNS zones and records, sandboxes and sandbox templates; backups and snapshots; project costs and balance; billing profiles and bills.

**Act:**

- Servers: create a server, power actions (soft/hard reboot, start, stop), back up, restore, snapshot and roll back, see whether the Protected add-on can run and turn it on or off, delete it (its data volumes are kept and still billed unless you ask for them to go too).
- Volumes: create one on a server or as a standalone volume; detach one from its server and attach it again, to that server or another; delete a detached volume (an attached one must be detached first).
- Kubernetes: create a cluster, change its node groups, upgrade it, fetch its kubeconfig, delete it.
- Object storage: list buckets, create and delete empty buckets; list your additional S3 access keys (without their secrets), create one, delete one.
- Databases: create one, get its connection details, set its databases and users and its settings, take and list backups, delete it.
- DNS: create, replace and delete records; delete a zone with all its records.
- Sandboxes: start one, run commands in it, read its output, get its access details, extend its timeout, delete it.
- Invite a teammate to a project; list the pending invitations and withdraw one.

A couple of prompts to try once you're connected:

> "List my servers in demo-project and reboot the one named web-01."
>
> "How much has this project cost so far this month, and what's driving it?"
>
> "Start a sandbox, run `python3 --version` in it, then delete it."

## Things to keep in mind

- Destructive tools (deleting, restoring, rolling back, replacing DNS records or a database's databases and users) act on whatever resource id you hand them — the assistant shows you the id before it acts, so read it.
- The delete tools for servers, volumes, Kubernetes clusters, databases, DNS zones and sandboxes refuse an id of another kind of resource, so a resource with no delete tool of its own (a network, a security group or a floating IP, for example) can no longer be deleted with these tools: delete it in the portal.
- A kubeconfig, a sandbox's access tokens, a database password or a new S3 access key's secret fetched by the assistant end up in your conversation with it. Treat that conversation like the credentials it holds; the S3 key's secret is returned once.
- Creates are billed and count against your project's quota exactly as in the portal.
- Sessions track your login token's lifetime; the client refreshes or re-prompts on its own.
- Administrators get a separate admin toolset, documented in the admin materials.
