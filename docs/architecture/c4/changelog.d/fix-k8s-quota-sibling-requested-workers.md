## 2026-12-22: Kubernetes worker quota counts sibling clusters' requested workers (#1043)

**What changed**
- `kamajiEnforceQuota` (`internal/platform/project/cloud_kamaji_create.go`) adds a gap from the live Application
  values of the project's other clusters on the same Proxmox provider (`kamaji.Service.ListClusterValues`): per key,
  max(0, what a sibling's node groups ask for less its worker rows).
- A cluster create takes `kamajiPlaceLock` for its quota check; `SET_NODE_GROUPS` checks under the same lock and keeps
  it to its values patch, so the next request reads what the first asked for. No new external call beyond the
  existing `ListApplications` read on the management cluster.

**Why**
- A worker is a server row only once the sync sees its VM; workers another cluster had asked for were invisible to
  the quota, so concurrent creates or edits could together exceed it.

**Diagrams updated:** none (same relations and components; the Components table row and the quota table now say so).

**Files:** `internal/platform/project/cloud_kamaji_create.go`, `internal/platform/project/cloud_kamaji.go`,
`internal/platform/project/cloud_kamaji_placement.go`, `test/integration/kamaji_node_groups_test.go`,
`test/integration/kamaji_quota_siblings_test.go`, `docs/managed-k8s.md`, `docs/api.md`,
`docs/architecture/c4/c3-components.md`, `docs/architecture/c4/c4-code.md`.
