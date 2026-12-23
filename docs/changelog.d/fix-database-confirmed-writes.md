### Upgrade notes

- **Writes to a PostgreSQL or FerretDB database with three instances take longer from `database-cluster` 0.6.2 on.** Each
  one waits until a replica has it. For one client on a test cluster the median write took 4.2 to 7.8 ms instead of 2.0
  to 4.1 ms. An existing database takes the change with the chart update, without a restart.
- **Such a database can now stop writing where the old setting wrote on:** when both replicas are lost together with the
  CloudNativePG operator, as when one of two Proxmox nodes fails. Writes wait until the operator runs again, about six
  minutes with Kubernetes' defaults, or until the node is back when no other `system` machine can take it
  ([details](docs/managed-dbaas.md#when-the-cloudnativepg-operator-is-lost-too)).

### Fixed

- **A PostgreSQL or FerretDB database with three instances no longer loses confirmed writes when the primary's machine
  fails while both replicas follow it** (#1200, `database-cluster` 0.6.2). CloudNativePG's default confirms a write
  before a replica has it.
  In a test that killed the primary seven times, the old setting lost 4 confirmed writes in one of the kills and the new
  one none. While the operator runs, writes go on when no
  replica is there, after a pause. The primary then confirms alone, and those writes can be lost.
- With **two instances** nothing changes, and the last confirmed writes can still be lost: one replica that is up but
  cannot follow would stop every write. [What a failover can lose](docs/managed-dbaas.md#what-a-failover-can-lose) says
  it per engine and number of instances, and the client guide has a page about it.
