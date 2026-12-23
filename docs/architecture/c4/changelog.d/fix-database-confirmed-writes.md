## 2026-12-23: PostgreSQL with three instances confirms a write on a replica (no new element)

**What changed:** `database-cluster` 0.6.2 sets `spec.postgresql.synchronous` (`any`, 1, `preferred`) on a CloudNativePG
`Cluster` of three or more instances (postgresql, and the backend of ferretdb). One and two instances are unchanged.

**Why:** CloudNativePG confirms a write before a replica has it, so a failover lost confirmed writes (#1200). `preferred`
and not `required`: writes go on when no replica is Ready, once the operator has taken the replicas off the list. Not
with two instances: CloudNativePG also waits for a replica that is Ready and cannot follow, and with a single one that
stops every write. `failoverQuorum` stays off: it can hold a failover back without end, and nothing in the portal shows
or ends that.

**Diagrams updated:** none; no container, call or credential changed.
