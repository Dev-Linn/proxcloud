## 2026-12-23: the zone of a cluster's network decides on how many Proxmox nodes it runs (#1215, no new element)

**What changed**
- `kamajiApplyPlacement` (`internal/platform/project/cloud_kamaji_placement.go`), which places every create, node group
  edit and upgrade, asks `kamajiOneNode` for the type of the zone when the request wants more room. In a `simple` zone new
  workers go to one Proxmox node, and a cluster that is on several gets no more.

**Why**
- A vnet of a `simple` zone is a separate bridge on every node. The workers of one cluster were spread over nodes that do
  not reach each other, and nothing said so.

**Diagrams updated:** none (the API reads the same SDN endpoints of Proxmox already, with the same token).

**Files:** `internal/platform/project/cloud_kamaji_placement.go`, `internal/platform/project/cloud_kamaji_create.go`,
`docs/managed-k8s.md`, `docs/managed-services.md`, `docs/architecture/c4/c4-code.md`.
