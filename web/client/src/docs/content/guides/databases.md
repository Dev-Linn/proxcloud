# Databases

**Platform → Databases** lists your managed databases. This page says what one and several instances do when something fails. Whether your location offers several instances, and how many, is on the create form.

## One instance or several

- **One instance** is one copy on one machine. If that machine fails, the database is away until the instance runs again on its disk. Nothing takes over.
- **Several instances** are one that takes the writes and others that follow it. If the machine of the first one fails, one on another machine takes over at the same address. Until then nobody can write, and open connections are cut. With PostgreSQL this is about a minute and a half. It is six minutes or more when the platform's component that switches the instances was on the same machine.

Where a location can put several instances on one machine, the create form says so. Such instances stop together, and when all of them do, nothing takes over.

A FerretDB database is reached through one more part that runs once, with any number of instances. If its machine fails, nobody can connect until that part runs on another one, even when no write is lost.

Your application must reconnect, and should keep trying. [What stops when](/docs/guides/high-availability) has restarts and platform upgrades, and how to get more instances.

## What a failover can lose

A write is *confirmed* when your database answers that it is stored. After the sudden failure of the instance that takes the writes, the one that takes over may not have the last confirmed writes:

| Engine | Several instances |
|---|---|
| PostgreSQL, FerretDB with three instances | Loses no confirmed write when one machine fails while the other two instances are up. Each write waits until a second instance has it, so it takes longer than with one instance |
| PostgreSQL, FerretDB with two instances | Can lose the last confirmed writes |
| MySQL | Loses no confirmed write when one of three machines fails |
| MariaDB | Loses no confirmed write while a second instance answers. After 10 seconds without one, writes are confirmed without it |
| Valkey | Can lose the last confirmed writes |
| OpenSearch | Loses nothing of an index that has a replica, which is the default |
| Kafka | Loses nothing that a producer sent with `acks=all` to a topic with the default settings. A topic you made with fewer copies or a lower `min.insync.replicas` can lose the last records |

When more fails at once or shortly after another failure, confirmed writes can be lost with every engine. **Several instances do not replace backups**: a deleted table is deleted on all of them.

This holds for PostgreSQL and FerretDB from version 0.6.2 of the platform's database chart. The database's page shows its version in the row **Platform**; after an update it holds once the update has finished. With a lower one the last confirmed writes can be lost with three instances too; your operator can move the database.

A restart, a new size or a new version of a PostgreSQL or FerretDB database loses no confirmed write.

### If writes hang

PostgreSQL and FerretDB with three instances normally confirm a write only when a second instance has it. If both others fail, writes wait and mostly go on by themselves after some minutes. **From then on the first instance confirms them alone: they can be lost if it fails too before another one has caught up.** If one fails while the other does not follow the first one, writes wait until one of them follows again. Ask your operator when writes hang for longer: the console does not show an instance that does not follow.

### If you prefer faster writes

On PostgreSQL with three instances, `SET synchronous_commit = local` in a session, or `ALTER ROLE <your user> SET synchronous_commit = local` for a user, confirms its writes before a second instance has them. A failover can then lose the last ones.
