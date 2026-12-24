# How we would like reports written

## Layout and length
- Under two pages, with these sections in this order: Summary, Attacker and preconditions, Affected code, Reproduction,
  Impact, Suggested fix.
- Start the title with the component: `api`, `auth`, `pve`, `sandbox`, `sandbox-proxy`, `k8s`, `dbaas`, `billing`,
  `console`, `installer` or `ci`.

## What every report should state
- The attacker's starting position, in the words of threat_model.md: no credential, a customer account, a member of
  the same organization with a named role, a read-only API token, code in a sandbox, the admin of a tenant cluster.
- The settings the finding needs that are not the default (a feature switched on, a sandbox placement, a provider
  type), and whether a site installed as the documentation says has them.
- The route or entry point (method and path, or the binary and its flag), then the file and function at fault, with
  the commit that was read.
- What the attacker gets, named concretely: whose data or which resource, read or write.
- Whether the reproduction ran, and against what: a Go test, the API on the local PostgreSQL, or reading the code
  only. Say plainly which steps were not run.

## Style
- Plain text and fenced code. No tables.
- One root cause per report. Routes and handlers that share it go in the same report, as a list.
- A reproducer is a Go test next to the code it breaks when that is possible, otherwise the exact `curl` commands.
- No real credentials, hosts or customer data in a report; the examples use `192.0.2.0/24` and `example.org`.
