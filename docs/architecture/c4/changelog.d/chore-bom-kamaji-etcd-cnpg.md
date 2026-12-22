## 2026-12-22: the platform BOM moves Kamaji, etcd and the database operator

**What changed:** the platform BOM pins Kamaji and its CRDs 26.12.4-edge, kamaji-etcd 0.19.0 with etcd v3.6.18,
cloudnative-pg 0.29.2 and plugin-barman-cloud 0.9.0, each with the version of the 0.16.0 BOM in `upgradeFrom`. The first
two rows of `thirdPartyDeltas` give the Kamaji controller its own resources and no telemetry, and give kamaji-etcd the
etcd image and a defragmentation schedule. In component "Platform BOM and renderers" the renderer places the
defragmentation pods on the `kamaji` group. In component "Platform installations" the plan's row of `kamaji-etcd` says
that the API of every tenant cluster stops. `bom_verify.py` reads an image in Helm values. The installer's stage 50 sets
the same values. In component "Platform runs" (`internal/platformlife/cluster.go`) a wave applies the components after a
`*-crds` one only when that one is in, and an Application that is Synced while its last sync was of another source counts
only after a comparison the run asks for (`compareAgain`, kept in the stage's receipt). New at run time: a CronJob that Kamaji makes in `kamaji-system`; gone: Kamaji's calls to
`telemetry.clastix.io`.

**Why:** etcd's users and roles separate the tenants in the shared etcd, and two faults in that check are fixed only in
3.6.18, which no chart ships yet. The Kamaji chart's default limits restart the controller in a loop (#1094).
kamaji-etcd's DataStore has a field that only the new CRDs know: applied together with them, ArgoCD failed to compare it
and then reported the new version Synced with the old etcd running. CloudNativePG and its backup plugin move together because both restart tenant databases.

**Diagrams updated:** none (no container or relation of the diagrams changed)
