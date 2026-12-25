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

PostgreSQL and FerretDB with three instances normally confirm a write only when a second instance has it. If both others fail, writes wait and mostly go on by themselves after some minutes. **From then on the first instance confirms them alone: they can be lost if it fails too before another one has caught up.** If one fails while the other does not follow the first one, writes wait until one of them follows again. If the page names instances that do not follow, rebuild one of them. Ask your operator when writes hang for longer.

### An instance that does not follow

After a sudden power loss one instance of a PostgreSQL or FerretDB database can be left with data that went another way than the first instance's. It cannot catch up by itself. The database's page then names the instance, since when it does not follow, and why. This can take five minutes, and an instance that looks healthy and only misses changes is not always found.

Press **Rebuild** next to it to replace that one instance with a new copy of the first one. Writes that only the old copy has are lost. The other instances keep serving. The first instance is never rebuilt, and nothing is deleted while it is not ready.

**With backups**, the first instance keeps its recent changes for one that is behind, but not without end. An instance that falls too far behind reads them from your backups, some minutes behind the first one. The page names it, and **Rebuild** makes it a full copy again. If you use a replication slot of your own, for example to copy changes to another system, the same limit holds on a database with several instances: keep its reader running.

**Without backups**, the first instance keeps every change until the other one has it, so the disk can fill while an instance does not follow. Rebuild the instance, or grow the storage. Once backups are on, the first instance keeps less.

### If you prefer faster writes

On PostgreSQL with three instances, `SET synchronous_commit = local` in a session, or `ALTER ROLE <your user> SET synchronous_commit = local` for a user, confirms its writes before a second instance has them. A failover can then lose the last ones.

## When the disk is full

A PostgreSQL or FerretDB database stops when its disk is full. Its page then says so, with the button **Grow storage** beside it. Enter a larger size: the database goes on by itself, usually within a few minutes, and nothing that was confirmed is lost. You pay for the larger size from then on, and storage cannot be made smaller again.

If the page still says that the disk is full some minutes later, open the dialog again. It takes the same size once more when the first try did not reach every disk; otherwise it tells you to choose a larger one. If growing is refused, the message says why, and the size you pay for stays as it was, unless the message says that the new size is stored.

To grow before that happens, turn on **Autoscale** with a largest storage size, where your location measures the disks.

The storage of a MySQL database can grow too. Its instances can restart one after another for it, so a database with one instance can be away for a moment. If the console answers that its volumes cannot grow on its database chart, ask your operator to update the database first; until then nothing changes and you pay nothing more.

## MariaDB

Some things work differently for a MariaDB database:

- **Backups are full copies, and nothing between two of them is saved.** What you write after the last backup is not in any. A new database is backed up every day at 02:00 and keeps backups for 7 days. On most locations a schedule runs once a day at most and backups are kept for 7 days at most. There, **Back up now** takes one backup at a time, and none while three backups from the last 24 hours are there, scheduled ones included. When a request is refused, the page says why and from when on you can try again.
- **You cannot restore a backup yourself for now.** **Restore** is switched off next to a backup and in the form for a new database, because the new database would not start. Your backups are kept as usual. Ask your operator if you need one back, and keep a dump of your own of data you cannot lose.
- **The number of instances cannot be changed.** Choose it when you create the database. To get more later, create a new database with more instances and copy your data into it with a dump, for example with `mariadb-dump`. It has a new address, and it lacks what is written after the dump. Move your application, then delete the old database: until then you pay for both.
- **The version cannot be changed.** To move to another one, copy your data into a new database the same way.
- **Make a copy before you remove a logical database**: a dump, or a backup that is completed before you remove it. Removing deletes the data. For other engines the page can start the backup together with the change; for MariaDB such a backup would run too late.

The **Backups** tab lists the backups that are in the store. The name of each has the time (UTC) at which the copy started. A run that is still going, or that failed, stands above them.

- **A new schedule takes one backup at once.** The backups you have stay until they are older than the days you chose.
- If the console says that the schedule cannot change yet, your operator has to update the database's platform version first. You can still take backups and change how long they are kept.
- If the list cannot be loaded, the store does not answer at the moment. That does not mean that your backups are gone.

If your operator no longer offers MariaDB, you cannot create a new database of it. The ones you have go on, with their backups.

## Connections that are silent for long

A connection on which your application sends nothing does not notice when the database's machine is gone or its address has moved. The database's side checks a silent connection after a minute and closes a dead one after about 90 seconds (PostgreSQL and MariaDB, from version 0.6.3 in the row **Platform**). Your application's side has to check as well. Turn on TCP keepalive in your driver or pool: for PostgreSQL clients add `keepalives_idle=60 keepalives_interval=10 keepalives_count=3` to the connection string. Without it a waiting client can take hours to notice.
