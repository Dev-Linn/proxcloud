### Fixed

- **A sandbox create that cannot fit the free capacity answers 409 at once** (#1042). Creating a sandbox whose CPU or
  memory request fits no eligible sandbox node was accepted and then waited for the scheduler (`Pending`, ending in
  a 503 after the startup budget). The create now reads the cluster's Nodes and Pods once and, beside the existing
  GPU pool check, refuses with `409` and a message naming the shortfall
  (`not enough free capacity: 8 CPU and 16 GiB requested; the most free on one sandbox node is 4 CPU and 8 GiB`, or
  `no sandbox nodes are available`), before any Sandbox CR is written. Eligible nodes are Ready, not cordoned,
  tainted only with what a sandbox pod tolerates (`proxcloud.io/sandbox` in shared mode, `nvidia.com/gpu` for a GPU
  sandbox), the sandbox node group in shared mode and the GPU model label for a GPU sandbox; a node's free CPU and
  memory is its allocatable less the requests of the pods on it that are neither finished, terminating nor
  unschedulable. The check is advisory (concurrent creates may all pass; the scheduler stays the authority) and is
  skipped when the cluster cannot be read or no eligible node reports allocatable CPU and memory, so the old
  `Pending` path stays for those. The E2B-compatible create and the MCP `create_sandbox` tool answer the same 409
  (`internal/cloud/sandbox/capacity.go` `CheckCapacity`, called by `createSandboxResource` before any runtime pin commits, `internal/platform/project/cloud_sandbox.go`,
  `docs/managed-sandbox.md` §3.1, `docs/api.md`, `docs/e2b-compat.md`).
